use std::sync::LazyLock;

use axum::http::StatusCode;
use regex::Regex;
use serde_json::{Map, Value};

use super::web::Problem;
use crate::js;

#[derive(Clone, Copy)]
pub enum Rule {
    Text(usize, usize),
    Email,
    Whole(f64, f64),
    Money,
    Tags,
}

#[derive(Clone, Copy)]
pub struct Field {
    pub name: &'static str,
    pub rule: Rule,
    pub required: bool,
    pub nullable: bool,
}

pub const fn required(name: &'static str, rule: Rule) -> Field {
    Field { name, rule, required: true, nullable: false }
}

pub const fn optional(name: &'static str, rule: Rule) -> Field {
    Field { name, rule, required: false, nullable: false }
}

static EMAIL: LazyLock<Regex> = LazyLock::new(|| {
    const C: &str = r"[^\t-\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}@]+";
    js::regex(&format!(r"^{C}@{C}\.{C}$"))
});
static TAG: LazyLock<Regex> = LazyLock::new(|| js::regex("^[a-z0-9-]{1,20}$"));
static ID: LazyLock<Regex> = LazyLock::new(|| js::regex("^[1-9][0-9]{0,17}$"));

impl Rule {
    /// Returns what is wrong with a value.
    fn problem(self, v: &Value) -> Option<String> {
        let (ok, text) = match self {
            Self::Text(least, most) => {
                let Some(s) = v.as_str() else {
                    return Some("must be a text".into());
                };
                if js::units(js::trim(s)) < least {
                    return Some(format!("needs at least {least} characters"));
                }
                (js::units(s) <= most, format!("can have at most {most} characters"))
            }
            Self::Email => (v.as_str().is_some_and(|s| js::units(s) <= 254 && EMAIL.is_match(s)), "must be an email address".into()),
            Self::Whole(least, most) => {
                let ok = js::number(v).is_some_and(|n| n.fract() == 0.0 && (least..=most).contains(&n));
                (ok, format!("must be a whole number from {least} to {most}"))
            }
            Self::Money => {
                let two_decimals = |n: f64| (n * 100.0 - js::round(n * 100.0)).abs() < 1e-6;
                (js::number(v).is_some_and(|n| (0.0..1e8).contains(&n) && two_decimals(n)), "must be an amount with two decimals".into())
            }
            Self::Tags => {
                let tag = |t: &Value| t.as_str().is_some_and(|t| TAG.is_match(t));
                (v.as_array().is_some_and(|l| l.len() <= 10 && l.iter().all(tag)), "must be a list of up to 10 short words".into())
            }
        };
        if ok { None } else { Some(text) }
    }
}

/// Returns the known fields. Null counts as missing, unless the field is
/// nullable.
pub fn check(body: &Value, fields: &[Field]) -> Result<Map<String, Value>, Problem> {
    let input = body.as_object().ok_or_else(|| Problem::new(StatusCode::BAD_REQUEST, "send a JSON object"))?;
    let (mut out, mut wrong) = (Map::new(), Map::new());
    for f in fields {
        let problem = match input.get(f.name) {
            Some(Value::Null) if f.nullable => None,
            None | Some(Value::Null) if f.required => Some("is required".into()),
            None | Some(Value::Null) => continue,
            Some(v) => f.rule.problem(v),
        };
        match problem {
            Some(text) => wrong.insert(f.name.into(), Value::String(text)),
            None => out.insert(f.name.into(), input[f.name].clone()),
        };
    }
    if wrong.is_empty() { Ok(out) } else { Err(Problem::fields(StatusCode::UNPROCESSABLE_ENTITY, "invalid fields", wrong)) }
}

pub fn check_id(id: &str) -> Result<(), Problem> {
    if ID.is_match(id) { Ok(()) } else { Err(Problem::not_found()) }
}
