//! Reads bodies as express.json and express.urlencoded do.
use std::{io::Read, sync::LazyLock};

use axum::{
    body::Body,
    http::{HeaderMap, StatusCode, header::{CONTENT_ENCODING, CONTENT_LENGTH, CONTENT_TYPE, TRANSFER_ENCODING}},
};
use flate2::read::{MultiGzDecoder, ZlibDecoder};
use http_body_util::BodyExt;
use regex::Regex;
use serde_json::{Map, Value};

use super::{qs, web::Fail};
use crate::js;

const MAX: usize = 100 << 10;

/// What is still read of a body that is too large, so that the client can finish
/// sending and see the answer.
const DISCARD: usize = 1 << 20;

static MEDIA_TYPE: LazyLock<Regex> = LazyLock::new(|| {
    const TOKEN: &str = "[!#$%&'*+.^_`|~0-9A-Za-z-]+";
    js::regex(&format!(r#"^[ \t]*({TOKEN}/{TOKEN})[ \t]*((?:; *{TOKEN} *= *(?:"(?:[^"\\]|\\.)*"|{TOKEN}) *)*)$"#))
});
static CHARSET: LazyLock<Regex> = LazyLock::new(|| js::regex(r#"(?i); *charset *= *"?([^"; ]*)"#));

const UNSUPPORTED: Fail = Fail::Page(StatusCode::UNSUPPORTED_MEDIA_TYPE);
const TOO_LARGE: Fail = Fail::Page(StatusCode::PAYLOAD_TOO_LARGE);
const BROKEN: Fail = Fail::Page(StatusCode::BAD_REQUEST);

/// Without a body of these types it is an empty object. For JSON, the text comes
/// too.
pub async fn read(headers: &HeaderMap, body: Body) -> Result<(Value, String), Fail> {
    let nothing = || Ok((Value::Object(Map::new()), String::new()));
    if !headers.contains_key(TRANSFER_ENCODING) && !headers.contains_key(CONTENT_LENGTH) {
        return nothing();
    }
    let text = |name| headers.get(name).map(|v| js::header(v.as_bytes())).unwrap_or_default();
    let kind = text(CONTENT_TYPE);
    let Some(parts) = MEDIA_TYPE.captures(&kind) else { return nothing() };
    let form = match parts[1].to_ascii_lowercase().as_str() {
        "application/json" => false,
        "application/x-www-form-urlencoded" => true,
        _ => return nothing(),
    };
    let charset = CHARSET.captures_iter(&parts[2]).last().map_or_else(|| "utf-8".to_owned(), |c| c[1].to_ascii_lowercase());
    if form && charset != "utf-8" || !charset.starts_with("utf-") {
        return Err(UNSUPPORTED);
    }
    let bytes = match text(CONTENT_ENCODING).to_ascii_lowercase().as_str() {
        "" | "identity" => collect(body, MAX).await?,
        "gzip" => inflate(MultiGzDecoder::new(collect(body, 4 * MAX).await?.as_slice()))?,
        "deflate" => inflate(ZlibDecoder::new(collect(body, 4 * MAX).await?.as_slice()))?,
        _ => return Err(UNSUPPORTED),
    };
    if bytes.is_empty() {
        return nothing();
    }
    let text = decode(&bytes, &charset).ok_or(UNSUPPORTED)?;
    if form {
        return Ok((Value::Object(read_form(&text)?), String::new()));
    }
    // Only objects and lists are accepted.
    let start = text.trim_start_matches([' ', '\t', '\r', '\n']);
    let value = if start.starts_with(['{', '[']) { js::parse(start) } else { None };
    Ok((value.ok_or(BROKEN)?, text))
}

fn read_form(text: &str) -> Result<Map<String, Value>, Fail> {
    let n = text.split('&').count();
    if n > 1000 {
        return Err(TOO_LARGE);
    }
    qs::parse(text, qs::Options { depth: 32, array_limit: n.max(100), strict: true }).map_err(|_| BROKEN)
}

async fn collect(mut body: Body, most: usize) -> Result<Vec<u8>, Fail> {
    let (mut out, mut size) = (Vec::new(), 0);
    while let Some(frame) = body.frame().await {
        let Ok(data) = frame.map_err(|_| BROKEN)?.into_data() else { continue };
        size += data.len();
        if size <= most {
            out.extend_from_slice(&data);
        } else if size > DISCARD {
            break;
        }
    }
    if size > most { Err(TOO_LARGE) } else { Ok(out) }
}

fn inflate(from: impl Read) -> Result<Vec<u8>, Fail> {
    let mut out = Vec::new();
    from.take(MAX as u64 + 1).read_to_end(&mut out).map_err(|_| BROKEN)?;
    if out.len() > MAX { Err(TOO_LARGE) } else { Ok(out) }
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
