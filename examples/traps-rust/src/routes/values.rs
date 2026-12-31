//! What JavaScript does with values of any type. None is undefined.
use std::sync::LazyLock;

use regex::Regex;
use serde::Deserialize;
use serde_json::{Map, Value, value::RawValue};

use super::web::{Fail, type_error};
use crate::js;

pub fn truthy(v: Option<&Value>) -> bool {
    match v {
        None | Some(Value::Null) => false,
        Some(Value::Bool(b)) => *b,
        Some(Value::String(s)) => !s.is_empty(),
        Some(v @ Value::Number(_)) => js::number(v).is_some_and(is_true),
        Some(_) => true,
    }
}

pub fn is_true(n: f64) -> bool {
    n != 0.0 && !n.is_nan()
}

/// String(v). It fails for objects whose own toString isn't a function.
pub fn text(v: Option<&Value>) -> Result<String, Fail> {
    Ok(match v {
        None => "undefined".into(),
        Some(Value::String(s)) => s.clone(),
        Some(v @ Value::Number(_)) => js::number(v).map(js::string).unwrap_or_default(),
        Some(Value::Array(l)) => {
            let parts = l.iter().map(|e| if e.is_null() { Ok(String::new()) } else { text(Some(e)) });
            parts.collect::<Result<Vec<_>, _>>()?.join(",")
        }
        Some(Value::Object(o)) => {
            if o.contains_key("toString") {
                return Err(type_error());
            }
            "[object Object]".into()
        }
        Some(v) => v.to_string(), // null, true or false
    })
}

/// Number(v)
pub fn number(v: Option<&Value>) -> Result<f64, Fail> {
    Ok(match v {
        None => f64::NAN,
        Some(Value::Null) => 0.0,
        Some(Value::Bool(b)) => f64::from(u8::from(*b)),
        Some(v @ Value::Number(_)) => js::number(v).unwrap_or(f64::NAN),
        v => text_number(&text(v)?),
    })
}

static DECIMAL: LazyLock<Regex> = LazyLock::new(|| js::regex(r"^[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?$"));

fn text_number(s: &str) -> f64 {
    let s = js::trim(s);
    for (prefix, base) in [("0x", 16), ("0X", 16), ("0o", 8), ("0O", 8), ("0b", 2), ("0B", 2)] {
        if let Some(digits) = s.strip_prefix(prefix) {
            return whole(digits, base).unwrap_or(f64::NAN);
        }
    }
    match s {
        "" => 0.0,
        "Infinity" | "+Infinity" => f64::INFINITY,
        "-Infinity" => f64::NEG_INFINITY,
        s if DECIMAL.is_match(s) => s.parse().unwrap_or(f64::NAN), // too large numbers become Infinity
        _ => f64::NAN,
    }
}

/// Reads a whole number, rounded once like a decimal one.
fn whole(digits: &str, base: u32) -> Option<f64> {
    if digits.is_empty() {
        return None;
    }
    let bits = base.ilog2();
    let (mut n, mut lost, mut more) = (0_u128, 0, false);
    for c in digits.chars() {
        let d = c.to_digit(base)?;
        if n >> 100 == 0 {
            n = (n << bits) | u128::from(d);
        } else {
            lost += bits;
            more = more || d != 0;
        }
    }
    // The last bit is far below what a float keeps, and tells just over half from half.
    #[allow(clippy::cast_precision_loss)]
    let n = (n | u128::from(more)) as f64;
    Some(n * 2_f64.powi(i32::try_from(lost).unwrap_or(i32::MAX)))
}

/// Number(x.toFixed(2)). An exact half goes up, away from zero.
pub fn two_decimals(x: f64) -> f64 {
    let size = x.abs();
    if x.is_nan() || size >= 1e21 {
        return x;
    }
    // Only odd eighths are exact halves, and format! rounds those to even.
    let half = (size * 8.0).fract() == 0.0 && (size * 4.0).fract() != 0.0;
    let size = if half { size.next_up() } else { size };
    format!("{size:.2}").parse().unwrap_or(size).copysign(x)
}

/// The numbers of JSON as JavaScript writes them again.
pub fn again(v: &Value) -> Value {
    match v {
        Value::Number(_) => js::number(v).map_or(Value::Null, js::num),
        Value::Array(l) => l.iter().map(again).collect(),
        Value::Object(o) => o.iter().map(|(k, v)| (k.clone(), again(v))).collect::<Map<_, _>>().into(),
        v => v.clone(),
    }
}

/// A text field of a JSON object in the units of JavaScript, where half an emoji
/// is possible.
pub fn halves(raw: &str, name: &str, read: &str) -> Vec<u16> {
    #[derive(Deserialize)]
    struct Fields<'a>(#[serde(borrow)] std::collections::HashMap<String, &'a RawValue>);
    let fields = serde_json::from_str::<Fields<'_>>(raw.trim_start_matches('\u{feff}')).ok();
    let field = fields.as_ref().and_then(|f| f.0.get(name)).and_then(|r| r.get().strip_prefix('"')?.strip_suffix('"'));
    field.map_or_else(|| read.encode_utf16().collect(), unquote)
}

fn unquote(s: &str) -> Vec<u16> {
    let (mut out, mut rest) = (Vec::new(), s);
    while let Some(c) = rest.chars().next() {
        let after = &rest[c.len_utf8()..];
        if c != '\\' {
            out.extend(c.encode_utf16(&mut [0; 2]).iter());
            rest = after;
            continue;
        }
        if let Some(unit) = after.strip_prefix('u').and_then(|h| u16::from_str_radix(h.get(..4)?, 16).ok()) {
            out.push(unit);
            rest = &after[5..];
            continue;
        }
        let e = after.bytes().next().unwrap_or_default();
        out.push(u16::from(match e {
            b'n' => b'\n',
            b't' => b'\t',
            b'r' => b'\r',
            b'b' => 8,
            b'f' => 12,
            e => e,
        }));
        rest = after.get(1..).unwrap_or_default();
    }
    out
}

/// JSON.stringify of such a text.
pub fn quote(units: &[u16]) -> String {
    let mut out = String::from("\"");
    for c in char::decode_utf16(units.iter().copied()) {
        match c {
            Ok(c) => {
                let quoted = Value::String(c.into()).to_string();
                out += quoted.strip_prefix('"').and_then(|q| q.strip_suffix('"')).unwrap_or_default();
            }
            Err(half) => out += &format!("\\u{:04x}", half.unpaired_surrogate()),
        }
    }
    out + "\""
}
