use axum::http::StatusCode;
use deadpool_postgres::Transaction;
use serde_json::{Map, Value, json};
use tokio_postgres::Row;

use super::{
    auth::User,
    validate::{Rule, check, check_id, required},
    web::{Answer, Problem, client, decimal, query, send, time, with},
};
use crate::{App, db, js};

pub async fn cart(app: &App, user: &User) -> Answer {
    let sql = "SELECT c.product_id, c.quantity, p.name, p.price::text FROM cart_items c JOIN products p ON p.id = c.product_id
        WHERE c.user_id = $1 AND NOT p.archived ORDER BY c.product_id";
    let (mut items, mut total) = (Vec::new(), 0.0);
    for r in query(app, sql, &[user.id.as_deref()]).await? {
        let quantity: i32 = r.try_get("quantity")?;
        let sum = js::round(decimal(&r, "price")? * 100.0) * f64::from(quantity) / 100.0;
        total += sum;
        items.push(json!({"productId": r.try_get::<_, i64>("product_id")?, "name": r.try_get::<_, &str>("name")?, "quantity": quantity, "sum": js::num(sum)}));
    }
    send(StatusCode::OK, &json!({"items": items, "total": js::num(js::round(total * 100.0) / 100.0)}))
}

pub async fn put_item(app: &App, id: &str, user: &User, body: &Value) -> Answer {
    check_id(id)?;
    let b = check(body, &[required("quantity", Rule::Whole(1.0, 99.0))])?;
    let quantity = js::number(&b["quantity"]).map(js::string);
    let sql = "INSERT INTO cart_items (user_id, product_id, quantity) SELECT $1, id, $3 FROM products WHERE id = $2 AND NOT archived
        ON CONFLICT (user_id, product_id) DO UPDATE SET quantity = excluded.quantity RETURNING product_id";
    if query(app, sql, &[user.id.as_deref(), Some(id), quantity.as_deref()]).await?.is_empty() {
        return Err(Problem::not_found());
    }
    cart(app, user).await
}

pub async fn delete_item(app: &App, id: &str, user: &User) -> Answer {
    check_id(id)?;
    query(app, "DELETE FROM cart_items WHERE user_id = $1 AND product_id = $2", &[user.id.as_deref(), Some(id)]).await?;
    cart(app, user).await
}

const COLS: &str = "id, status, total::text, created_at";

fn order(o: &Row) -> Result<Value, Problem> {
    Ok(json!({
        "id": o.try_get::<_, i64>("id")?,
        "status": o.try_get::<_, &str>("status")?,
        "total": o.try_get::<_, &str>("total")?,
        "createdAt": time(o, "created_at")?,
    }))
}

/// Keeps the changes if the work is done, and none of them if it isn't.
async fn finish<T>(tx: Transaction<'_>, done: Result<T, Problem>) -> Result<T, Problem> {
    match done {
        Ok(_) => tx.commit().await?,
        Err(_) => {
            let _ = tx.rollback().await; // the first error says more
        }
    }
    done
}

pub async fn create(app: &App, user: &User) -> Answer {
    let mut c = client(app).await?;
    let tx = c.transaction().await?;
    let done = place(&tx, user).await;
    let o = finish(tx, done).await?;
    with(send(StatusCode::CREATED, &o), "location", &format!("/orders/{}", o["id"]))
}

async fn place(tx: &Transaction<'_>, user: &User) -> Result<Value, Problem> {
    let sql = "SELECT p.id::text, p.name, p.price::text, p.stock, c.quantity FROM cart_items c JOIN products p ON p.id = c.product_id
        WHERE c.user_id = $1 AND NOT p.archived ORDER BY p.id FOR UPDATE";
    let lines = db::query(&**tx, sql, &[user.id.as_deref()]).await?;
    if lines.is_empty() {
        return Err(Problem::new(StatusCode::BAD_REQUEST, "the cart is empty"));
    }
    let (mut short, mut cents) = (Map::new(), 0.0);
    for l in &lines {
        let (stock, quantity): (i32, i32) = (l.try_get("stock")?, l.try_get("quantity")?);
        if stock < quantity {
            short.insert(l.try_get("id")?, json!(format!("{}: {stock} left", l.try_get::<_, &str>("name")?)));
        }
        cents += js::round(decimal(l, "price")? * 100.0) * f64::from(quantity);
    }
    if !short.is_empty() {
        return Err(Problem::fields(StatusCode::CONFLICT, "not enough in stock", short));
    }
    let total = format!("{:.2}", cents / 100.0);
    let rows = db::query(&**tx, &format!("INSERT INTO orders (user_id, total) VALUES ($1, $2) RETURNING {COLS}"), &[user.id.as_deref(), Some(&total)]).await?;
    let o = order(rows.first().ok_or_else(Problem::not_found)?)?;
    let id = o["id"].to_string();
    for l in &lines {
        let (product, quantity) = (Some(l.try_get("id")?), l.try_get::<_, i32>("quantity")?.to_string());
        let values = [Some(id.as_str()), product, Some(&quantity), Some(l.try_get("price")?)];
        db::query(&**tx, "INSERT INTO order_items (order_id, product_id, quantity, price) VALUES ($1, $2, $3, $4)", &values).await?;
        db::query(&**tx, "UPDATE products SET stock = stock - $2 WHERE id = $1", &[product, Some(&quantity)]).await?;
    }
    db::query(&**tx, "DELETE FROM cart_items WHERE user_id = $1", &[user.id.as_deref()]).await?;
    Ok(o)
}

pub async fn list(app: &App, user: &User) -> Answer {
    let rows = query(app, &format!("SELECT {COLS} FROM orders WHERE user_id = $1 ORDER BY id DESC LIMIT 100"), &[user.id.as_deref()]).await?;
    send(StatusCode::OK, &json!({"orders": rows.iter().map(order).collect::<Result<Vec<_>, _>>()?}))
}

const OWN: &str = "FROM orders WHERE id = $1 AND (user_id = $2 OR $3)";

pub async fn get(app: &App, id: &str, user: &User) -> Answer {
    check_id(id)?;
    let admin = user.is_admin().to_string();
    let rows = query(app, &format!("SELECT {COLS} {OWN}"), &[Some(id), user.id.as_deref(), Some(&admin)]).await?;
    let mut o = order(rows.first().ok_or_else(Problem::not_found)?)?;
    let sql = "SELECT product_id::text, quantity, price::text FROM order_items WHERE order_id = $1 ORDER BY order_items.product_id";
    let mut items = Vec::new();
    for i in query(app, sql, &[Some(&o["id"].to_string())]).await? {
        items.push(json!({"product_id": i.try_get::<_, &str>("product_id")?, "quantity": i.try_get::<_, i32>("quantity")?, "price": i.try_get::<_, &str>("price")?}));
    }
    o["items"] = Value::Array(items);
    send(StatusCode::OK, &o)
}

pub async fn cancel(app: &App, id: &str, user: &User) -> Answer {
    let mut c = client(app).await?;
    let tx = c.transaction().await?;
    let done = restock(&tx, id, user).await;
    send(StatusCode::OK, &finish(tx, done).await?)
}

async fn restock(tx: &Transaction<'_>, id: &str, user: &User) -> Result<Value, Problem> {
    check_id(id)?;
    let admin = user.is_admin().to_string();
    let rows = db::query(&**tx, &format!("SELECT {COLS} {OWN} FOR UPDATE"), &[Some(id), user.id.as_deref(), Some(&admin)]).await?;
    let status: &str = rows.first().ok_or_else(Problem::not_found)?.try_get("status")?;
    if status != "placed" {
        return Err(Problem::new(StatusCode::CONFLICT, format!("the order is {status}")));
    }
    db::query(&**tx, "UPDATE products p SET stock = stock + i.quantity FROM order_items i WHERE i.order_id = $1 AND p.id = i.product_id", &[Some(id)]).await?;
    let rows = db::query(&**tx, &format!("UPDATE orders SET status = 'cancelled' WHERE id = $1 RETURNING {COLS}"), &[Some(id)]).await?;
    order(rows.first().ok_or_else(Problem::not_found)?)
}
