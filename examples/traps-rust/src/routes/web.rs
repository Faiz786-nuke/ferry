//! What Express does around the routes.
use std::sync::LazyLock;

use axum::{
    http::{HeaderMap, HeaderValue, StatusCode, header::ACCEPT},
    response::Response,
};
use regex::{Captures, Regex};
use serde_json::Value;

use crate::{db::Error, js, send};

pub const HTML: &str = "text/html; charset=utf-8";
pub const TEXT: &str = "text/plain; charset=utf-8";

pub enum Fail {
    /// Express answers with a small page.
    Page(StatusCode),
    Internal(Error),
}

pub type Answer = Result<Response, Fail>;

impl<E: Into<Error>> From<E> for Fail {
    fn from(e: E) -> Self {
        Self::Internal(e.into())
    }
}

/// JavaScript can't do this with such a value.
pub fn type_error() -> Fail {
    Fail::Internal(Error::Other("TypeError".into()))
}

pub fn json(status: StatusCode, v: &Value) -> Response {
    send(status, "application/json; charset=utf-8", v.to_string())
}

pub fn header(value: &str) -> Result<HeaderValue, Fail> {
    HeaderValue::from_str(value).map_err(|e| Fail::Internal(Error::Other(Box::new(e))))
}

/// What Express sends for errors.
pub fn page(status: StatusCode, message: &str) -> Response {
    let body = format!(
        "<!DOCTYPE html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<title>Error</title>\n</head>\n<body>\n<pre>{}</pre>\n</body>\n</html>\n",
        escape(message)
    );
    let mut r = send(status, HTML, body);
    r.headers_mut().insert("content-security-policy", HeaderValue::from_static("default-src 'none'"));
    r.headers_mut().insert("x-content-type-options", HeaderValue::from_static("nosniff"));
    r
}

pub fn escape(s: &str) -> String {
    s.replace('&', "&amp;").replace('"', "&quot;").replace('\'', "&#39;").replace('<', "&lt;").replace('>', "&gt;")
}

static NOT_IN_URL: LazyLock<Regex> = LazyLock::new(|| js::regex(r"[^!#$%&'()*+,\-./0-9:;=?@A-Z\[\]_a-z~]|%[^0-9A-Fa-f]|%[0-9A-Fa-f][^0-9A-Fa-f]|%.?$"));

/// Escapes what can't be in an address and leaves escapes alone.
pub fn encode_url(s: &str) -> String {
    let escape = |b: u8| match b {
        b'%' | 0..=b' ' | 0x7F.. | b'"' | b'<' | b'>' | b'\\' | b'^' | b'`' | b'{' | b'|' | b'}' => format!("%{b:02X}"),
        b => char::from(b).to_string(),
    };
    NOT_IN_URL.replace_all(s, |c: &Captures<'_>| c[0].bytes().map(escape).collect::<String>()).into_owned()
}

static MEDIA_TYPE: LazyLock<Regex> = LazyLock::new(|| js::regex(r"^\s*([^\s/;]+)/([^;\s]+)\s*(?:;(.*))?$"));
static NUMBER: LazyLock<Regex> = LazyLock::new(|| js::regex(r"^[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?"));

#[derive(Clone, Copy)]
struct Choice {
    q: f64,
    fit: u8,
    at: Option<usize>,
}

/// Returns the type that the client likes most.
pub fn accepts<'a>(headers: &HeaderMap, types: [&'a str; 2]) -> Option<&'a str> {
    let header = headers.get_all(ACCEPT).iter().map(|v| js::header(v.as_bytes())).collect::<Vec<_>>().join(", ");
    if header.is_empty() {
        return Some(types[0]);
    }
    let mut best: Option<(Choice, &str)> = None;
    for t in types {
        let c = choice(&header, t);
        let better = best.is_none_or(|(b, _)| c.q.total_cmp(&b.q).then(c.fit.cmp(&b.fit)).then(b.at.cmp(&c.at)).is_gt());
        if c.q > 0.0 && better {
            best = Some((c, t));
        }
    }
    best.map(|(_, t)| t)
}

/// Finds the part of the header that fits a type best.
fn choice(header: &str, t: &str) -> Choice {
    let mut best = Choice { q: 0.0, fit: 0, at: None };
    let (main, sub) = t.split_once('/').unwrap_or_default();
    for (at, part) in split_quoted(header, ',').into_iter().enumerate() {
        let Some(m) = MEDIA_TYPE.captures(part.trim()) else { continue };
        let fits = |given: &str, own: &str, points: u8| if given.eq_ignore_ascii_case(own) { Some(points) } else { (given == "*").then_some(0) };
        let (Some(a), Some(b)) = (fits(&m[1], main, 4), fits(&m[2], sub, 2)) else { continue };
        // None asks for a parameter that our types don't have.
        let Some(q) = quality(m.get(3).map_or("", |p| p.as_str())) else { continue };
        let fit = a + b;
        if fit > best.fit || fit == best.fit && q >= best.q {
            best = Choice { q, fit, at: Some(at) };
        }
    }
    best
}

fn quality(parameters: &str) -> Option<f64> {
    if parameters.is_empty() {
        return Some(1.0);
    }
    let mut plain = true;
    for p in split_quoted(parameters, ';') {
        let (k, v) = p.trim().split_once('=').unwrap_or((p.trim(), ""));
        let v = v.strip_prefix('"').and_then(|v| v.strip_suffix('"')).unwrap_or(v);
        if k.eq_ignore_ascii_case("q") {
            let q = NUMBER.find(v.trim()).and_then(|m| m.as_str().parse().ok()).unwrap_or(0.0);
            return plain.then_some(q);
        }
        plain = plain && (v.is_empty() || v == "*");
    }
    plain.then_some(1.0)
}

fn split_quoted(s: &str, by: char) -> Vec<&str> {
    let mut quoted = false;
    s.split(|c| {
        if c == '"' {
            quoted = !quoted;
        }
        c == by && !quoted
    })
    .collect()
}
