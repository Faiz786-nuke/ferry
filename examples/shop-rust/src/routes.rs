use std::sync::{Arc, LazyLock};

use axum::{
    Router,
    extract::{Request, State},
    http::{HeaderValue, Method, StatusCode, header::CACHE_CONTROL},
    response::Response,
};
use serde_json::json;

use crate::{App, js};
use web::{Answer, Problem};

mod auth;
mod body;
mod orders;
mod products;
mod validate;
mod web;

/// Returns the handler for all requests.
pub fn routes(app: Arc<App>) -> Router {
    LazyLock::force(&auth::SECRET); // it can't start without
    Router::new().fallback(all).with_state(app)
}

async fn all(State(app): State<Arc<App>>, request: Request) -> Response {
    let mut response = answer(&app, request).await.unwrap_or_else(Problem::answer);
    response.headers_mut().insert(CACHE_CONTROL, HeaderValue::from_static("no-store"));
    response
}

/// Finds the route like Express: upper and lower case are the same, and a slash
/// at the end doesn't matter. The path is compared before it is decoded.
async fn answer(app: &App, request: Request) -> Answer {
    let (head, body) = request.into_parts();
    let body = body::read(&head.headers, body).await?;
    let path = head.uri.path();
    let path = path.strip_suffix('/').unwrap_or(path);
    let lower = path.to_ascii_lowercase();
    let lower: Vec<&str> = lower.split('/').skip(1).collect();
    // The parameter in the path is always the part with this number.
    let part = |n: usize| js::decode(path.split('/').nth(n + 1).unwrap_or_default()).ok_or(Problem::new(StatusCode::BAD_REQUEST, "bad request"));
    let user = || auth::signed_in(&head.headers);
    let method = if head.method == Method::HEAD { Method::GET } else { head.method.clone() };
    match (method.as_str(), lower.as_slice()) {
        ("GET", ["healthz"]) => {
            web::query(app, "SELECT 1", &[]).await?;
            web::send(StatusCode::OK, &json!({"status": "ok"}))
        }
        ("POST", ["auth", "register"]) => auth::register(app, &body).await,
        ("POST", ["auth", "login"]) => auth::login(app, &body).await,
        ("GET", ["me"]) => auth::me(app, &user()?).await,
        ("GET", ["products"]) => products::list(app, head.uri.query().unwrap_or_default()).await,
        ("GET", ["products", id]) if !id.is_empty() => products::get(app, &part(1)?).await,
        ("POST", ["products"]) => {
            user()?.admin()?;
            products::create(app, &body).await
        }
        ("PATCH", ["products", id]) if !id.is_empty() => {
            let id = part(1)?;
            user()?.admin()?;
            products::update(app, &id, &body).await
        }
        ("DELETE", ["products", id]) if !id.is_empty() => {
            let id = part(1)?;
            user()?.admin()?;
            products::delete(app, &id).await
        }
        ("GET", ["cart"]) => orders::cart(app, &user()?).await,
        ("PUT", ["cart", "items", id]) if !id.is_empty() => orders::put_item(app, &part(2)?, &user()?, &body).await,
        ("DELETE", ["cart", "items", id]) if !id.is_empty() => orders::delete_item(app, &part(2)?, &user()?).await,
        ("POST", ["orders"]) => orders::create(app, &user()?).await,
        ("GET", ["orders"]) => orders::list(app, &user()?).await,
        ("GET", ["orders", id]) if !id.is_empty() => orders::get(app, &part(1)?, &user()?).await,
        ("POST", ["orders", id, "cancel"]) if !id.is_empty() => orders::cancel(app, &part(1)?, &user()?).await,
        _ => Err(Problem::new(StatusCode::NOT_FOUND, "no such page")),
    }
}
