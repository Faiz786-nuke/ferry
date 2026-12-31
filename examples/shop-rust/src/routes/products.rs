use axum::{http::StatusCode, response::IntoResponse};
use serde_json::{Map, Value, json};
use tokio_postgres::Row;

use super::{
    validate::{Field, Rule, check, check_id, optional, required},
    web::{Answer, Problem, decimal, query, send, time, with},
};
use crate::{App, db, js};

const COLS: &str = "id, name, description, price::text, stock, tags, updated_at";

fn product(p: &Row) -> Result<Value, Problem> {
    Ok(json!({
        "id": p.try_get::<_, i64>("id")?,
        "name": p.try_get::<_, &str>("name")?,
        "description": p.try_get::<_, Option<&str>>("description")?,
        "price": js::num(decimal(p, "price")?),
        "inStock": p.try_get::<_, i32>("stock")? > 0,
        "tags": p.try_get::<_, Vec<String>>("tags")?,
        "updatedAt": time(p, "updated_at")?,
    }))
}

/// The old service looks names up in a JavaScript object, which also has these.
/// They end up in the SQL and make it fail.
const INHERITED: [&str; 12] = [
    "constructor", "toString", "toLocaleString", "valueOf", "hasOwnProperty", "isPrototypeOf", "propertyIsEnumerable", "__proto__",
    "__defineGetter__", "__defineSetter__", "__lookupGetter__", "__lookupSetter__",
];

pub async fn list(app: &App, search: &str) -> Answer {
    let pairs: Vec<(String, String)> = js::pairs(search).take(1000).collect(); // more are ignored, as in Node
    let all = |name: &str| -> Vec<String> { pairs.iter().filter(|(k, _)| k == name).map(|(_, v)| v.clone()).collect() };
    let one = |name: &str| all(name).join(",");
    let whole = |name: &str, otherwise: f64| js::parse_int(&one(name)).filter(|n| *n != 0.0).unwrap_or(otherwise).max(1.0);
    let (page, limit) = (whole("page", 1.0), whole("limit", 10.0).min(50.0));
    let sort = match one("sort").as_str() {
        "price" => "products.price, id",
        "-price" => "products.price DESC, id",
        "name" => "products.name COLLATE \"C\", id",
        s if INHERITED.contains(&s) => return Err(db::Error::Other("this order doesn't exist".into()).into()),
        _ => "id",
    };
    let (q, tags) = (one("q"), db::array(&all("tag")));
    let (most, skip) = (js::string(limit), js::string((page - 1.0) * limit));
    let from = "FROM products WHERE NOT archived AND ($1 = '' OR name ILIKE '%' || $1 || '%') AND tags @> $2::text[]";
    let rows = query(app, &format!("SELECT {COLS} {from} ORDER BY {sort} LIMIT $3 OFFSET $4"), &[Some(&q), Some(&tags), Some(&most), Some(&skip)]).await?;
    let items = rows.iter().map(product).collect::<Result<Vec<_>, _>>()?;
    let count = query(app, &format!("SELECT count(*)::float8 AS n {from}"), &[Some(&q), Some(&tags)]).await?;
    let total: f64 = count.first().map_or(Ok(0.0), |r| r.try_get("n"))?;
    let answer = send(StatusCode::OK, &json!({"items": items, "page": js::num(page), "pages": js::num((total / limit).ceil()), "total": js::num(total)}));
    if page * limit < total {
        return with(answer, "link", &format!("</products?page={}&limit={most}>; rel=\"next\"", js::string(page + 1.0)));
    }
    answer
}

pub async fn get(app: &App, id: &str) -> Answer {
    check_id(id)?;
    let rows = query(app, &format!("SELECT {COLS} FROM products WHERE id = $1 AND NOT archived"), &[Some(id)]).await?;
    send(StatusCode::OK, &product(rows.first().ok_or_else(Problem::not_found)?)?)
}

const FIELDS: [Field; 5] = [
    required("name", Rule::Text(1, 120)),
    required("price", Rule::Money),
    required("stock", Rule::Whole(0.0, 1e6)),
    Field { name: "description", rule: Rule::Text(0, 2000), required: false, nullable: true },
    optional("tags", Rule::Tags),
];

/// Turns a checked value into one for the database.
fn column(b: &Map<String, Value>, name: &str) -> Option<String> {
    match b.get(name)? {
        Value::Null => None,
        Value::Array(l) => Some(db::array(&l.iter().filter_map(|t| t.as_str().map(Into::into)).collect::<Vec<_>>())),
        Value::String(s) => Some(s.clone()),
        v => js::number(v).map(js::string),
    }
}

pub async fn create(app: &App, body: &Value) -> Answer {
    let b = check(body, &FIELDS)?;
    let mut values = FIELDS.map(|f| column(&b, f.name));
    if let [.., tags @ None] = &mut values {
        *tags = Some("{}".into());
    }
    let sql = format!("INSERT INTO products (name, price, stock, description, tags) VALUES ($1, $2, $3, $4, $5) RETURNING {COLS}");
    let rows = query(app, &sql, &values.each_ref().map(Option::as_deref)).await?;
    let p = rows.first().ok_or_else(Problem::not_found)?;
    with(send(StatusCode::CREATED, &product(p)?), "location", &format!("/products/{}", p.try_get::<_, i64>("id")?))
}

pub async fn update(app: &App, id: &str, body: &Value) -> Answer {
    let b = check(body, &FIELDS.map(|f| Field { required: false, ..f }))?;
    if b.is_empty() {
        return Err(Problem::new(StatusCode::BAD_REQUEST, "nothing to change"));
    }
    check_id(id)?;
    let (mut set, mut values) = (String::new(), vec![Some(id.to_owned())]);
    for f in FIELDS.iter().filter(|f| b.contains_key(f.name)) {
        values.push(column(&b, f.name)); // the names come from the list above, never from the client
        set += &format!("{} = ${}, ", f.name, values.len());
    }
    let values: Vec<Option<&str>> = values.iter().map(Option::as_deref).collect();
    let rows = query(app, &format!("UPDATE products SET {set}updated_at = now() WHERE id = $1 AND NOT archived RETURNING {COLS}"), &values).await?;
    send(StatusCode::OK, &product(rows.first().ok_or_else(Problem::not_found)?)?)
}

pub async fn delete(app: &App, id: &str) -> Answer {
    check_id(id)?;
    let rows = query(app, "UPDATE products SET archived = true WHERE id = $1 AND NOT archived RETURNING id", &[Some(id)]).await?;
    if rows.is_empty() { Err(Problem::not_found()) } else { Ok(StatusCode::NO_CONTENT.into_response()) }
}
