//! Written by Ferry. Don't change this file.
//!
//! Small parts of JavaScript that a service usually depends on.
#![allow(dead_code)] // not every service needs all of them

use jiff::Timestamp;
use regex::Regex;
use serde_json::{Deserializer, Number, Value};

/// How deep JSON may be nested. JSON.parse has no limit, but here a full stack
/// would end the whole service.
const DEEPEST: usize = 1000;

/// For every thread that handles such JSON. An optimized build needs up to 1.5
/// MB for it, and a debug build 4. The usual 2 MB would leave too little.
pub const STACK: usize = 8 << 20;

/// JSON.parse. Numbers keep their text: read them with `number`. Half an emoji,
/// which text in Rust can't hold, becomes U+FFFD.
pub fn parse(text: &str) -> Option<Value> {
    let text = whole_characters(text)?;
    let mut d = Deserializer::from_str(&text);
    d.disable_recursion_limit();
    let v = serde::Deserialize::deserialize(&mut d).ok()?;
    d.end().ok()?;
    Some(v)
}

/// Replaces escapes such as \ud83d that have no partner, and counts the depth.
fn whole_characters(text: &str) -> Option<String> {
    let b = text.as_bytes();
    let unit = |at: usize| -> Option<u32> {
        let hex = b.get(at..at + 6)?.strip_prefix(b"\\u")?;
        hex.iter().try_fold(0, |n, h| Some(n * 16 + char::from(*h).to_digit(16)?))
    };
    let (mut out, mut from, mut i, mut depth, mut quoted) = (String::with_capacity(text.len()), 0, 0, 0_usize, false);
    while let Some(c) = b.get(i) {
        i += match c {
            b'"' => {
                quoted = !quoted;
                1
            }
            b'[' | b'{' if !quoted => {
                depth += 1;
                if depth > DEEPEST {
                    return None;
                }
                1
            }
            b']' | b'}' if !quoted => {
                depth = depth.saturating_sub(1);
                1
            }
            b'\\' if quoted => match (unit(i), unit(i + 6)) {
                (Some(0xD800..=0xDBFF), Some(0xDC00..=0xDFFF)) => 12,
                (Some(0xD800..=0xDFFF), _) => {
                    out.push_str(text.get(from..i)?);
                    out.push_str("\\ufffd");
                    from = i + 6;
                    6
                }
                _ => 2,
            },
            _ => 1,
        };
    }
    out.push_str(text.get(from..)?);
    Some(out)
}

/// The value of a JSON number, as JavaScript sees it: 1e400 is Infinity.
pub fn number(v: &Value) -> Option<f64> {
    v.as_number()?.to_string().parse().ok()
}

/// A number for JSON.stringify, which writes 1 for 1.0 and null for NaN.
pub fn num(f: f64) -> Value {
    if !f.is_finite() {
        return Value::Null;
    }
    string(f).parse::<Number>().map_or(Value::Null, Value::Number)
}

/// String(f)
pub fn string(f: f64) -> String {
    ryu_js::Buffer::new().format(f).to_owned()
}

/// Math.round
pub fn round(f: f64) -> f64 {
    if f.fract() == 0.0 { f } else { (f + 0.5).floor() }
}

/// date.toISOString(), for the years 0 to 9999.
pub fn iso(t: Timestamp) -> String {
    t.strftime("%Y-%m-%dT%H:%M:%S%.3fZ").to_string()
}

/// text.length
pub fn units(s: &str) -> usize {
    s.encode_utf16().count()
}

/// What \s and trim mean.
pub fn is_space(c: char) -> bool {
    matches!(c, '\t'..='\r' | ' ' | '\u{a0}' | '\u{1680}' | '\u{2000}'..='\u{200a}' | '\u{2028}' | '\u{2029}' | '\u{202f}' | '\u{205f}' | '\u{3000}' | '\u{feff}')
}

/// text.trim()
pub fn trim(s: &str) -> &str {
    s.trim_matches(is_space)
}

/// parseInt(text, 10). None is NaN.
pub fn parse_int(s: &str) -> Option<f64> {
    let s = s.trim_start_matches(is_space);
    let (sign, digits) = match s.strip_prefix('-') {
        Some(rest) => (-1.0, rest),
        None => (1.0, s.strip_prefix('+').unwrap_or(s)),
    };
    let end = digits.find(|c: char| !c.is_ascii_digit()).unwrap_or(digits.len());
    digits.get(..end)?.parse::<f64>().ok().map(|f| sign * f)
}

/// decodeURIComponent. None is an error.
pub fn decode(s: &str) -> Option<String> {
    let valid = |p: &str| p.get(..2).is_some_and(|h| h.bytes().all(|b| b.is_ascii_hexdigit()));
    if !s.split('%').skip(1).all(valid) {
        return None;
    }
    percent_encoding::percent_decode_str(s).decode_utf8().ok().map(Into::into)
}

/// The keys and values of a query or a form. "+" is a space, and a broken escape
/// stays as it is.
pub fn pairs(query: &str) -> impl Iterator<Item = (String, String)> {
    let read = |s: &str| percent_encoding::percent_decode_str(&s.replace('+', " ")).decode_utf8_lossy().into_owned();
    query.split('&').filter(|p| !p.is_empty()).map(move |p| {
        let (k, v) = p.split_once('=').unwrap_or((p, ""));
        (read(k), read(v))
    })
}

/// A header as Node reads it: each byte is one character.
pub fn header(b: &[u8]) -> String {
    b.iter().map(|b| char::from(*b)).collect()
}

/// A regular expression for a static. A wrong one ends the request with 500.
#[allow(clippy::expect_used)]
pub fn regex(pattern: &str) -> Regex {
    Regex::new(pattern).expect("a regular expression")
}

#[cfg(test)]
#[allow(clippy::unwrap_used)]
mod tests {
    use super::*;

    fn again(s: &str) -> Option<String> {
        parse(s).map(|v| v.to_string())
    }

    #[test]
    fn json() {
        for (text, want) in [
            (r#"{"b":1,"a":2,"b":3}"#, Some(r#"{"b":3,"a":2}"#)),
            (r#""\ud83d\ude00""#, Some("\"😀\"")),
            (r#""a\ud83d!\ude00\\ud83d""#, Some("\"a\u{fffd}!\u{fffd}\\\\ud83d\"")),
            (r#""\ud83d\ud83d\ude00""#, Some("\"\u{fffd}😀\"")),
            (" null ", Some("null")),
            ("1 2", None),
            ("01", None),
            ("\"\\ud83\"", None),
            ("{\"a\":1,}", None),
            ("", None),
        ] {
            assert_eq!(again(text).as_deref(), want, "{text}");
        }
        assert!(parse(&"[".repeat(100_000)).is_none());
        assert!(parse(&("[".repeat(1001) + &"]".repeat(1001))).is_none());
        assert!(parse(&format!("\"{}\"", "[".repeat(5000))).is_some());
        assert_eq!(number(&parse("1e400").unwrap()), Some(f64::INFINITY));
        assert_eq!(number(&parse("\"1\"").unwrap()), None);
    }

    #[test]
    fn numbers() {
        for (f, want) in [(1.0, "1"), (-0.0, "0"), (0.1 + 0.2, "0.30000000000000004"), (1e21, "1e+21"), (1e-7, "1e-7"), (123_456_789_012.5, "123456789012.5")] {
            assert_eq!(string(f), want);
            assert_eq!(num(f).to_string(), want);
        }
        assert_eq!(num(f64::NAN), Value::Null);
        for (f, want) in [(2.5, 3.0), (-2.5, -2.0), (0.49, 0.0), (7.0, 7.0), (9_007_199_254_740_991.0, 9_007_199_254_740_991.0)] {
            assert_eq!(round(f), want);
        }
        for (s, want) in [("12px", Some(12.0)), ("\u{a0} -3.9", Some(-3.0)), ("+7", Some(7.0)), ("x1", None), ("", None), ("-", None), ("1e3", Some(1.0))] {
            assert_eq!(parse_int(s), want, "{s}");
        }
    }

    #[test]
    fn dates() {
        for (t, want) in [(0, "1970-01-01T00:00:00.000Z"), (951_868_799_999_999, "2000-02-29T23:59:59.999Z"), (-1, "1969-12-31T23:59:59.999Z")] {
            assert_eq!(iso(Timestamp::from_microsecond(t).unwrap()), want);
        }
    }

    #[test]
    fn texts() {
        assert_eq!(units("a😀"), 3);
        assert_eq!(trim("\u{feff}\t a b\u{2029}"), "a b");
        assert_eq!(trim("\u{85}x"), "\u{85}x"); // a space in Rust, not in JavaScript
        assert_eq!(decode("a%20%C3%BC+"), Some("a ü+".into()));
        for bad in ["%", "%2", "%zz", "%ff", "%+1"] {
            assert_eq!(decode(bad), None, "{bad}");
        }
        let got: Vec<_> = pairs("a=1+2&&b&%zz=%ff=").collect();
        assert_eq!(got, [("a", "1 2"), ("b", ""), ("%zz", "\u{fffd}=")].map(|(k, v)| (k.to_owned(), v.to_owned())));
        assert_eq!(header("ü".as_bytes()), "Ã¼");
    }

    #[test]
    fn deep_json_fits_with_room_to_spare() {
        let deep = || {
            for text in ["[".repeat(1000) + &"]".repeat(1000), "{\"a\":".repeat(1000) + "1" + &"}".repeat(1000)] {
                let v = parse(&text).unwrap();
                assert_eq!(v.clone(), v);
                assert_eq!(serde_json::to_string(&v).unwrap(), text);
            }
        };
        std::thread::Builder::new().stack_size(STACK * 3 / 4).spawn(deep).unwrap().join().unwrap();
    }
}
