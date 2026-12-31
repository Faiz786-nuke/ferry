use std::sync::LazyLock;

use axum::{
    extract::Request,
    http::{HeaderMap, StatusCode},
    response::Response,
};
use bytes::Bytes;
use http_body_util::{BodyExt, Limited};
use jiff::Timestamp;
use regex::Regex;
use serde::Serialize;
use serde_json::Value;
use tokio_postgres::Row;

use crate::{
    App,
    db::{self, Error},
    js,
    routes::{json, problem},
};

const MAX_BODY: usize = 65536;

static PRICE: LazyLock<Regex> = LazyLock::new(|| js::regex(r"^[0-9]{1,10}\.[0-9]{2}$"));

#[derive(Serialize)]
struct Order {
    id: i64,
    customer: String,
    item: String,
    quantity: i32,
    price: String,
    status: String,
    created_at: String,
    updated_at: String,
}

fn order(r: &Row) -> Result<Order, Error> {
    let time = |n: &str| -> Result<String, Error> { Ok(js::iso(r.try_get::<_, Timestamp>(n)?)) };
    Ok(Order {
        id: r.try_get("id")?,
        customer: r.try_get("customer")?,
        item: r.try_get("item")?,
        quantity: r.try_get("quantity")?,
        price: r.try_get("price")?,
        status: r.try_get("status")?,
        created_at: time("created_at")?,
        updated_at: time("updated_at")?,
    })
}

async fn query(app: &App, sql: &str, values: &[Option<&str>]) -> Result<Vec<Order>, Error> {
    let pool = app.db.as_ref().ok_or_else(|| Error::Other("no database is set".into()))?;
    let sql = sql.replace("{cols}", "id, customer, item, quantity, price::text, status, created_at, updated_at");
    db::query(&**pool.get().await?, &sql, values).await?.iter().map(order).collect()
}

fn internal(err: &Error) -> Response {
    tracing::error!(%err, "request failed");
    problem(StatusCode::INTERNAL_SERVER_ERROR, "internal")
}

/// Parses the body like JSON.parse. The limit counts UTF-16 units.
async fn read(request: Request) -> Option<Value> {
    let bytes: Bytes = Limited::new(request.into_body(), 3 * MAX_BODY).collect().await.ok()?.to_bytes();
    let body = String::from_utf8_lossy(&bytes);
    if js::units(&body) > MAX_BODY {
        return None;
    }
    js::parse(&body)
}

fn text(v: &Value) -> Option<&str> {
    v.as_str().filter(|s| (1..=200).contains(&js::units(s)))
}

/// Accepts numbers too, because RegExp.test turns its argument into text. A
/// list with one price also passes, and then fails in the database.
fn price(v: &Value) -> Option<String> {
    match v {
        Value::Array(l) if l.len() == 1 => l.first().and_then(price).map(|s| format!("{{{s}}}")),
        Value::Number(_) => js::number(v).map(js::string),
        Value::String(s) => Some(s.clone()),
        _ => None,
    }
    .filter(|s| PRICE.is_match(s.trim_matches(['{', '}'])))
}

pub async fn create(app: &App, request: Request) -> Response {
    let key = header(request.headers(), "idempotency-key");
    let Some(b) = read(request).await else {
        return problem(StatusCode::BAD_REQUEST, "invalid JSON");
    };
    let quantity = js::number(&b["quantity"]).filter(|q| q.fract() == 0.0 && *q >= 1.0);
    let (Some(customer), Some(item), Some(quantity), Some(price)) = (text(&b["customer"]), text(&b["item"]), quantity, price(&b["price"])) else {
        return problem(StatusCode::BAD_REQUEST, "invalid order");
    };
    let quantity = js::string(quantity);
    let sql = "INSERT INTO orders (customer, item, quantity, price, idempotency_key) VALUES ($1,$2,$3,$4,$5)
        ON CONFLICT (idempotency_key) DO UPDATE SET idempotency_key = excluded.idempotency_key RETURNING {cols}";
    let values = [Some(customer), Some(item), Some(&quantity), Some(&price), key.as_deref()];
    one(query(app, sql, &values).await, StatusCode::CREATED)
}

pub async fn list(app: &App, search: &str) -> Response {
    let customer = first(search, "customer");
    match query(app, "SELECT {cols} FROM orders WHERE customer = $1 ORDER BY id DESC LIMIT 20", &[Some(&customer)]).await {
        Ok(orders) => json(StatusCode::OK, &serde_json::json!({"orders": orders})),
        Err(err) => internal(&err),
    }
}

pub async fn get(app: &App, id: &str) -> Response {
    one(query(app, "SELECT {cols} FROM orders WHERE id = $1", &[Some(id)]).await, StatusCode::OK)
}

pub async fn update(app: &App, id: &str, request: Request) -> Response {
    let Some(b) = read(request).await else {
        return problem(StatusCode::BAD_REQUEST, "invalid JSON");
    };
    let Some(status) = b["status"].as_str().filter(|s| ["new", "paid", "shipped"].contains(s)) else {
        return problem(StatusCode::BAD_REQUEST, "invalid status");
    };
    let sql = "UPDATE orders SET status = $2, updated_at = now() WHERE id = $1 RETURNING {cols}";
    one(query(app, sql, &[Some(id), Some(status)]).await, StatusCode::OK)
}

fn one(found: Result<Vec<Order>, Error>, status: StatusCode) -> Response {
    match found {
        Ok(l) => l.first().map_or_else(|| problem(StatusCode::NOT_FOUND, "not found"), |o| json(status, o)),
        Err(err) => internal(&err),
    }
}

/// Reads a header like Node, which takes each byte as one character.
fn header(headers: &HeaderMap, name: &str) -> Option<String> {
    let l: Vec<String> = headers.get_all(name).iter().map(|v| js::header(v.as_bytes())).collect();
    Some(l.join(", ")).filter(|s| !s.is_empty())
}

/// URLSearchParams.get: "+" is a space, ";" separates nothing, and a broken
/// escape stays as it is.
fn first(search: &str, name: &str) -> String {
    js::pairs(search).find(|(k, _)| k == name).map(|(_, v)| v).unwrap_or_default()
}
