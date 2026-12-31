use std::sync::PoisonError;

use axum::{
    http::{
        StatusCode,
        header::{LOCATION, SET_COOKIE, VARY},
    },
    response::{IntoResponse, Response},
};
use jiff::Timestamp;
use percent_encoding::{AsciiSet, NON_ALPHANUMERIC, utf8_percent_encode};
use serde_json::{Map, Value, json};
use tokio_postgres::Row;

use super::{
    Call, Service,
    values::{again, halves, is_true, number, quote, text, truthy, two_decimals},
    web::{Answer, Fail, HTML, TEXT, accepts, escape, header, json, type_error},
};
use crate::{
    db::{self, Error},
    js, send,
};

async fn query(service: &Service, sql: &str, values: &[Option<&str>]) -> Result<Vec<Row>, Fail> {
    let pool = service.app.db.as_ref().ok_or_else(|| Error::Other("no database is set".into()))?;
    Ok(db::query(&**pool.get().await?, sql, values).await?)
}

pub async fn account(service: &Service, call: &Call) -> Answer {
    let sql = "SELECT id::text, name, nick, balance::text, rate::text, data::text, since FROM accounts WHERE id = $1";
    let rows = query(service, sql, &[Some(&call.param)]).await?;
    let Some(a) = rows.first() else {
        return Ok(send(StatusCode::NOT_FOUND, TEXT, "Not Found"));
    };
    let column = |name| a.try_get::<_, Option<&str>>(name);
    Ok(json(
        StatusCode::OK,
        &json!({
            "id": column("id")?,
            "name": column("name")?,
            "nick": column("nick")?,
            "balance": column("balance")?, // too large for a number in JavaScript
            "rate": column("rate")?,
            "data": column("data")?.and_then(js::parse).as_ref().map(again), // its numbers lose digits
            "since": js::iso(a.try_get::<_, Timestamp>("since")?),
        }),
    ))
}

pub async fn update_account(service: &Service, call: &Call) -> Answer {
    let (nick, name) = (call.body.get("nick"), call.body.get("name"));
    if nick.is_some_and(|n| !n.is_null() && !n.is_string()) {
        return Ok(json(StatusCode::BAD_REQUEST, &json!({"error": "nick"})));
    }
    let given = nick.is_some().to_string();
    let name = database_text(name)?;
    let sql = "UPDATE accounts SET nick = CASE WHEN $2 THEN $3 ELSE nick END, name = coalesce($4, name) WHERE id = $1 RETURNING id::text, name, nick";
    let rows = query(service, sql, &[Some(&call.param), Some(&given), nick.and_then(Value::as_str), name.as_deref()]).await?;
    let Some(a) = rows.first() else {
        return Ok(json(StatusCode::NOT_FOUND, &Value::Null));
    };
    let column = |name| a.try_get::<_, Option<&str>>(name);
    Ok(json(StatusCode::OK, &json!({"id": column("id")?, "name": column("name")?, "nick": column("nick")?})))
}

/// How the pg package sends a value of any type for a text column. Everything
/// that counts as false becomes null.
fn database_text(v: Option<&Value>) -> Result<Option<String>, Fail> {
    if !truthy(v) {
        return Ok(None);
    }
    v.map(parameter).transpose()
}

fn parameter(v: &Value) -> Result<String, Fail> {
    match v {
        Value::Array(l) => {
            let parts = l.iter().map(|e| match e {
                Value::Null => Ok("NULL".into()),
                Value::Array(_) => parameter(e),
                e => Ok(format!("\"{}\"", parameter(e)?.replace('\\', "\\\\").replace('"', "\\\""))),
            });
            Ok(format!("{{{}}}", parts.collect::<Result<Vec<_>, Fail>>()?.join(",")))
        }
        Value::Object(_) => Ok(again(v).to_string()),
        v => text(Some(v)),
    }
}

/// Where a cut at `end` is in a text, as slice(0, end) sees it.
#[allow(clippy::cast_possible_truncation, clippy::cast_sign_loss, clippy::cast_precision_loss)]
fn cut(length: usize, end: f64) -> usize {
    let end = end.trunc();
    let from_start = if end < 0.0 { length as f64 + end } else { end }; // below 0 it counts from the end
    (from_start.max(0.0) as usize).min(length)
}

#[allow(clippy::cast_precision_loss)]
pub fn shorten(call: &Call) -> Answer {
    let Some(v) = call.body.get("text").and_then(Value::as_str) else {
        return Ok(send(StatusCode::UNPROCESSABLE_ENTITY, HTML, "text is missing"));
    };
    let max = call.body.get("max").map_or(Ok(10.0), |m| number(Some(m)))?;
    let mut t = halves(&call.raw, "text", v);
    let length = t.len();
    let words = String::from_utf16_lossy(&t).split(js::is_space).filter(|w| !w.is_empty()).count();
    if length as f64 > max {
        t.truncate(cut(length, max - 1.0));
        t.extend("…".encode_utf16());
    }
    let body = format!("{{\"text\":{},\"length\":{length},\"words\":{words}}}", quote(&t));
    Ok(send(StatusCode::OK, "application/json; charset=utf-8", body))
}

pub fn password(call: &Call) -> Answer {
    let given = call.body.get("password");
    let p = match given {
        Some(Value::String(s)) => halves(&call.raw, "password", s),
        v => text(v)?.encode_utf16().collect(),
    };
    let has = |from: char, to: char| p.iter().any(|c| (from..=to).contains(&char::from_u32(u32::from(*c)).unwrap_or_default()));
    let line_end = p.iter().any(|c| [0x0A, 0x0D, 0x2028, 0x2029].contains(c));
    let three = p.windows(3).any(|w| w.iter().all(|c| Some(c) == w.first()));
    let ok = (8..=64).contains(&p.len()) && has('a', 'z') && has('A', 'Z') && has('0', '9') && !line_end && !three;
    let status = if ok { StatusCode::OK } else { StatusCode::BAD_REQUEST };
    Ok(json(status, &json!({"ok": ok})))
}

pub fn search(call: &Call) -> Answer {
    let a = match call.query.get("a") {
        None => Vec::new(),
        Some(Value::Array(l)) => l.clone(),
        Some(v) => vec![v.clone()],
    };
    let least = number(call.query.get("f").and_then(|f| f.get("min")))?;
    let mut given: Vec<&String> = call.query.keys().collect();
    given.sort_by(|a, b| a.encode_utf16().cmp(b.encode_utf16()));
    Ok(json(StatusCode::OK, &json!({"a": a, "min": js::num(if least.is_nan() { 0.0 } else { least }), "given": given})))
}

pub fn price(call: &Call) -> Answer {
    let field = |name| call.body.get(name);
    let (price, discount, codes) = (field("price"), field("discount"), truthy(field("codes")));
    if !truthy(discount) && !codes && !price.is_some_and(Value::is_number) {
        return Err(type_error()); // the old service calls toFixed on it
    }
    let mut total = number(price)?; // calculating makes a number of anything
    if truthy(discount) {
        total -= total * (number(discount)? / 100.0);
    }
    if codes {
        total -= 1.0;
    }
    Ok(json(StatusCode::OK, &json!({"total": js::num(two_decimals(total)), "free": !is_true(total), "raw": js::num(total)})))
}

pub fn hello(call: &Call) -> Answer {
    let given = call.query.get("name");
    let name = if truthy(given) { text(given)? } else { "you".into() };
    if accepts(&call.headers, ["text/html", "application/json"]) == Some("application/json") {
        return Ok(json(StatusCode::OK, &json!({"hello": given})));
    }
    let safe: String = name.chars().map(|c| if "&<>\"'".contains(c) { format!("&#{};", u32::from(c)) } else { c.into() }).collect();
    Ok(send(StatusCode::OK, HTML, format!("<p>Hello, {safe}!</p>")))
}

/// The keys that an object in JavaScript puts first, by size.
fn index(key: &str) -> u32 {
    key.parse::<u32>().ok().filter(|n| n.to_string() == key).unwrap_or(u32::MAX)
}

pub async fn votes(service: &Service) -> Answer {
    let rows = query(service, "SELECT option, n FROM votes", &[]).await?;
    let mut all = rows.iter().map(|r| Ok((r.try_get("option")?, r.try_get("n")?))).collect::<Result<Vec<(&str, i32)>, Error>>()?;
    all.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| a.0.encode_utf16().cmp(b.0.encode_utf16())));
    all.sort_by_key(|v| index(v.0));
    Ok(json(StatusCode::OK, &all.into_iter().map(|(k, n)| (k.to_owned(), n.into())).collect::<Map<_, _>>().into()))
}

/// The old service counts in a plain object, which already has a "constructor"
/// and a "__proto__". Adding 1 to the first gives a text.
pub enum Count {
    Number(u64),
    Text(String),
}

pub async fn vote(service: &Service, call: &Call) -> Answer {
    let option = call.param.to_lowercase();
    let count = add(service, &option);
    let sql = "INSERT INTO votes VALUES ($1, 1) ON CONFLICT (option) DO UPDATE SET n = votes.n + 1";
    query(service, sql, &[Some(&option)]).await?;
    Ok(json(StatusCode::CREATED, &json!({"option": option, "sinceStart": count})))
}

fn add(service: &Service, option: &str) -> Value {
    if option == "__proto__" {
        return json!({}); // it can't be replaced by a text
    }
    let mut counts = service.counts.lock().unwrap_or_else(PoisonError::into_inner);
    let count = counts.entry(option.into()).or_insert_with(|| match option {
        "constructor" => Count::Text("function Object() { [native code] }".into()),
        _ => Count::Number(0),
    });
    match count {
        Count::Number(n) => {
            *n += 1;
            json!(n)
        }
        Count::Text(t) => {
            t.push('1');
            json!(t)
        }
    }
}

/// encodeURIComponent
fn component(s: &str) -> String {
    const ESCAPED: &AsciiSet = &NON_ALPHANUMERIC.remove(b'-').remove(b'_').remove(b'.').remove(b'!').remove(b'~').remove(b'*').remove(b'\'').remove(b'(').remove(b')');
    utf8_percent_encode(s, ESCAPED).to_string()
}

pub fn redirect(call: &mut Call) -> Answer {
    let home = json!("home");
    let (to, status) = match call.query.get("to") {
        to if truthy(to) => (to, StatusCode::FOUND),
        _ => (Some(&home), StatusCode::MOVED_PERMANENTLY),
    };
    let seen = match to {
        Some(Value::String(s)) => s.clone(),
        to => format!("j:{}", json!(to)),
    };
    let end = Timestamp::from_second(Timestamp::now().as_second() + 60).map_err(|e| Error::Other(Box::new(e)))?;
    let expires = end.strftime("%a, %d %b %Y %H:%M:%S GMT");
    let cookie = format!("seen={}; Max-Age=60; Path=/; Expires={expires}; HttpOnly; SameSite=Lax", component(&seen));
    call.out.insert(SET_COOKIE, header(&cookie)?);
    let place = format!("/hello?name={}", component(&text(to)?)); // an error keeps the cookie, as in the old service
    call.out.insert(LOCATION, header(&place)?);
    call.out.insert(VARY, header("Accept")?);
    let message = format!("{}. Redirecting to ", status.canonical_reason().unwrap_or_default());
    Ok(match accepts(&call.headers, ["text/plain", "text/html"]) {
        Some("text/plain") => send(status, TEXT, message + &place),
        Some(_) => send(status, HTML, format!("<p>{message}{}</p>", escape(&place))),
        None => empty(status),
    })
}

fn empty(status: StatusCode) -> Response {
    status.into_response()
}
