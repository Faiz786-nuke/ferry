use std::{
    collections::HashMap,
    sync::{Arc, LazyLock, Mutex},
};

use axum::{
    Router,
    extract::{Request, State},
    http::{HeaderMap, Method, StatusCode, header::ALLOW},
    response::Response,
};
use regex::Regex;
use serde_json::{Map, Value};

use crate::{App, js, send};
use handlers::Count;
use web::{Answer, Fail, HTML, header, page};

mod body;
mod handlers;
mod qs;
mod values;
mod web;

pub struct Service {
    app: Arc<App>,
    counts: Mutex<HashMap<String, Count>>,
}

/// One request, and the headers that its answer has in any case.
pub struct Call {
    headers: HeaderMap,
    param: String,
    query: Map<String, Value>,
    body: Value,
    /// The JSON body as it came: Value can't hold half an emoji.
    raw: String,
    out: HeaderMap,
}

#[derive(Clone, Copy)]
enum Route {
    Account,
    UpdateAccount,
    Shorten,
    Password,
    Search,
    Price,
    Hello,
    Votes,
    Vote,
    Redirect,
}

/// Upper and lower case are the same, and a slash at the end doesn't matter.
static TABLE: LazyLock<[(Method, Regex, Route); 10]> = LazyLock::new(|| {
    let at = |method, name: &str, rest: &str, route| (method, js::regex(&format!("^(?i-u:{name}){rest}/?$")), route);
    [
        at(Method::GET, "/accounts", "/([0-9]+)", Route::Account),
        at(Method::PATCH, "/accounts", "/([0-9]+)", Route::UpdateAccount),
        at(Method::POST, "/shorten", "", Route::Shorten),
        at(Method::POST, "/password", "", Route::Password),
        at(Method::GET, "/search", "", Route::Search),
        at(Method::POST, "/price", "", Route::Price),
        at(Method::GET, "/hello", "", Route::Hello),
        at(Method::GET, "/votes", "", Route::Votes),
        at(Method::POST, "/votes", "/([^/]+)", Route::Vote),
        at(Method::GET, "/go", "", Route::Redirect),
    ]
});

/// Returns the handler for all requests.
pub fn routes(app: Arc<App>) -> Router {
    Router::new().fallback(all).with_state(Arc::new(Service { app, counts: Mutex::default() }))
}

async fn all(State(service): State<Arc<Service>>, request: Request) -> Response {
    let (head, body) = request.into_parts();
    let mut call = Call { headers: head.headers, param: String::new(), query: Map::new(), body: Value::Null, raw: String::new(), out: HeaderMap::new() };
    let mut response = match answer(&service, &mut call, &head.method, head.uri.path(), head.uri.query().unwrap_or_default(), body).await {
        Ok(r) => r,
        Err(Fail::Page(status)) => page(status, status.canonical_reason().unwrap_or_default()),
        Err(Fail::Internal(err)) => {
            tracing::error!(%err, "request failed");
            page(StatusCode::INTERNAL_SERVER_ERROR, "Internal Server Error")
        }
    };
    for (name, value) in &call.out {
        response.headers_mut().insert(name, value.clone());
    }
    response
}

async fn answer(service: &Service, call: &mut Call, method: &Method, path: &str, query: &str, body: axum::body::Body) -> Answer {
    call.query = qs::parse(query, qs::QUERY)?;
    (call.body, call.raw) = body::read(&call.headers, body).await?;
    let mut allowed: Vec<&str> = Vec::new();
    for (verb, pattern, route) in &*TABLE {
        let Some(found) = pattern.captures(path) else { continue };
        if let Some(p) = found.get(1) {
            call.param = js::decode(p.as_str()).ok_or(Fail::Page(StatusCode::BAD_REQUEST))?; // for every method
        }
        if method == verb || method == Method::HEAD && verb == Method::GET {
            return match route {
                Route::Account => handlers::account(service, call).await,
                Route::UpdateAccount => handlers::update_account(service, call).await,
                Route::Shorten => handlers::shorten(call),
                Route::Password => handlers::password(call),
                Route::Search => handlers::search(call),
                Route::Price => handlers::price(call),
                Route::Hello => handlers::hello(call),
                Route::Votes => handlers::votes(service).await,
                Route::Vote => handlers::vote(service, call).await,
                Route::Redirect => handlers::redirect(call),
            };
        }
        allowed.push(verb.as_str());
        if verb == Method::GET {
            allowed.push("HEAD");
        }
    }
    if method == Method::OPTIONS && !allowed.is_empty() {
        let list = allowed.join(",");
        call.out.insert(ALLOW, header(&list)?);
        return Ok(send(StatusCode::OK, HTML, list));
    }
    Ok(page(StatusCode::NOT_FOUND, &format!("Cannot {method} {}", web::encode_url(path))))
}
