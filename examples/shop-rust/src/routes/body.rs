//! Reads bodies as express.json does.
use std::{io::Read, sync::LazyLock};

use axum::{
    body::Body,
    http::{HeaderMap, StatusCode, header::{CONTENT_ENCODING, CONTENT_LENGTH, CONTENT_TYPE, TRANSFER_ENCODING}},
};
use flate2::read::{MultiGzDecoder, ZlibDecoder};
use http_body_util::BodyExt;
use regex::Regex;
use serde_json::Value;

use super::web::Problem;
use crate::js;

const MAX: usize = 20 << 10;

/// What is still read of a body that is too large, so that the client can finish
/// sending and see the answer.
const DISCARD: usize = 1 << 20;

static MEDIA_TYPE: LazyLock<Regex> = LazyLock::new(|| {
    const TOKEN: &str = "[!#$%&'*+.^_`|~0-9A-Za-z-]+";
    js::regex(&format!(r#"^[ \t]*({TOKEN}/{TOKEN})[ \t]*((?:; *{TOKEN} *= *(?:"(?:[^"\\]|\\.)*"|{TOKEN}) *)*)$"#))
});
static CHARSET: LazyLock<Regex> = LazyLock::new(|| js::regex(r#"(?i); *charset *= *"?([^"; ]*)"#));

/// Null if there is no JSON body, which isn't an error here.
pub async fn read(headers: &HeaderMap, body: Body) -> Result<Value, Problem> {
    let text = |name| headers.get(name).map(|v| js::header(v.as_bytes())).unwrap_or_default();
    let kind = text(CONTENT_TYPE);
    let parts = MEDIA_TYPE.captures(&kind);
    let json = parts.as_ref().is_some_and(|c| c[1].eq_ignore_ascii_case("application/json"));
    if !json || !headers.contains_key(TRANSFER_ENCODING) && !headers.contains_key(CONTENT_LENGTH) {
        return Ok(Value::Null);
    }
    let parameters = parts.map(|c| c[2].to_owned()).unwrap_or_default();
    let charset = CHARSET.captures_iter(&parameters).last().map_or_else(|| "utf-8".to_owned(), |c| c[1].to_ascii_lowercase());
    let media = || Problem::new(StatusCode::UNSUPPORTED_MEDIA_TYPE, "bad request");
    if !charset.starts_with("utf-") {
        return Err(media());
    }
    let encoding = text(CONTENT_ENCODING).to_ascii_lowercase();
    let bytes = match encoding.as_str() {
        "" | "identity" => collect(body, MAX).await?,
        "gzip" => inflate(MultiGzDecoder::new(collect(body, 4 * MAX).await?.as_slice()))?,
        "deflate" => inflate(ZlibDecoder::new(collect(body, 4 * MAX).await?.as_slice()))?,
        _ => return Err(media()),
    };
    if bytes.is_empty() {
        return Ok(Value::Object(serde_json::Map::new()));
    }
    let text = decode(&bytes, &charset).ok_or_else(media)?;
    // Only objects and lists are accepted.
    let start = text.trim_start_matches([' ', '\t', '\r', '\n']);
    let value = if start.starts_with(['{', '[']) { js::parse(start) } else { None };
    value.ok_or_else(|| Problem::new(StatusCode::BAD_REQUEST, "invalid JSON"))
}

fn too_large() -> Problem {
    Problem::new(StatusCode::PAYLOAD_TOO_LARGE, "too large")
}

fn broken() -> Problem {
    Problem::new(StatusCode::BAD_REQUEST, "bad request")
}

async fn collect(mut body: Body, most: usize) -> Result<Vec<u8>, Problem> {
    let (mut out, mut size) = (Vec::new(), 0);
    while let Some(frame) = body.frame().await {
        let Ok(data) = frame.map_err(|_| broken())?.into_data() else { continue };
        size += data.len();
        if size <= most {
            out.extend_from_slice(&data);
        } else if size > DISCARD {
            break;
        }
    }
    if size > most { Err(too_large()) } else { Ok(out) }
}

fn inflate(from: impl Read) -> Result<Vec<u8>, Problem> {
    let mut out = Vec::new();
    from.take(MAX as u64 + 1).read_to_end(&mut out).map_err(|_| broken())?;
    if out.len() > MAX { Err(too_large()) } else { Ok(out) }
}

/// None if the charset isn't supported.
fn decode(bytes: &[u8], charset: &str) -> Option<String> {
    let big = match charset {
        "utf-8" => {
            let text = String::from_utf8_lossy(bytes);
            return Some(text.strip_prefix('\u{feff}').unwrap_or(&text).to_owned());
        }
        "utf-16" => bytes.starts_with(&[0xFE, 0xFF]),
        "utf-16le" => false,
        "utf-16be" => true,
        _ => return None,
    };
    let units = bytes.as_chunks::<2>().0.iter().map(|b| if big { u16::from_be_bytes(*b) } else { u16::from_le_bytes(*b) });
    let text: String = char::decode_utf16(units).map(|c| c.unwrap_or(char::REPLACEMENT_CHARACTER)).collect();
    Some(text.strip_prefix('\u{feff}').unwrap_or(&text).to_owned())
}
