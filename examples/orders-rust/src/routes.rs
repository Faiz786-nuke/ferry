use std::sync::{Arc, LazyLock};

use axum::{
    Router,
    extract::{Request, State},
    http::{Method, StatusCode},
    response::Response,
};
use regex::Regex;
use serde::Serialize;

use crate::{App, js, send};

mod orders;

static ORDER_PATH: LazyLock<Regex> = LazyLock::new(|| js::regex(r"^/orders/([0-9]{1,15})$"));

/// Returns the handler for all requests. The router of axum would answer 405.
pub fn routes(app: Arc<App>) -> Router {
    Router::new().fallback(all).with_state(app)
}

async fn all(State(app): State<Arc<App>>, request: Request) -> Response {
    let target = request.uri().to_string();
    let path = pathname(&target);
    let id = ORDER_PATH.captures(&path).map(|c| c[1].to_owned());
    let method = request.method().clone();
    match (method, path.as_str(), id) {
        (Method::GET, "/healthz", _) => json(StatusCode::OK, &serde_json::json!({"ok": true})),
        (Method::POST, "/orders", _) => orders::create(&app, request).await,
        (Method::GET, "/orders", _) => orders::list(&app, target.split_once('?').map_or("", |(_, q)| q)).await,
        (Method::GET, _, Some(id)) => orders::get(&app, &id).await,
        (Method::PATCH, _, Some(id)) => orders::update(&app, &id, request).await,
        _ => problem(StatusCode::NOT_FOUND, "not found"),
    }
}

pub fn json(status: StatusCode, v: &impl Serialize) -> Response {
    match serde_json::to_string(v) {
        Ok(body) => send(status, "application/json", body),
        Err(err) => {
            tracing::error!(%err, "write an answer");
            problem(StatusCode::INTERNAL_SERVER_ERROR, "internal")
        }
    }
}

pub fn problem(status: StatusCode, text: &str) -> Response {
    send(status, "application/json", format!("{{\"error\":\"{text}\"}}"))
}

/// What new URL(req.url, "http://x").pathname gives: "\" is "/", dot segments
/// are resolved, and after "//" comes the name of a host.
fn pathname(target: &str) -> String {
    let mut path = target.split('?').next().unwrap_or_default().replace('\\', "/");
    if path.starts_with("//") {
        let rest = path.trim_start_matches('/').split_once('/').map_or("", |(_, rest)| rest);
        path = format!("/{rest}");
    }
    let mut out: Vec<&str> = Vec::new();
    let mut parts = path.split('/').skip(1).peekable();
    while let Some(part) = parts.next() {
        match part.to_lowercase().replace("%2e", ".").as_str() {
            ".." => {
                out.pop();
            }
            "." => {}
            _ => {
                out.push(part);
                continue;
            }
        }
        if parts.peek().is_none() {
            out.push("");
        }
    }
    format!("/{}", out.join("/"))
}
