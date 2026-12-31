//! Written by Ferry. Don't change this file, except POOL_SIZE. The routes are
//! in routes.rs.
mod db;
mod js;
mod routes;

use std::{error::Error, net::Ipv6Addr, sync::Arc, time::Duration};

use axum::{
    Router,
    body::Body,
    extract::Request,
    http::StatusCode,
    middleware::{Next, from_fn},
    response::{IntoResponse, Response},
};
use hyper::server::conn::http1;
use hyper_util::{
    rt::{TokioIo, TokioTimer},
    server::graceful::GracefulShutdown,
    service::TowerToHyperService,
};
use tokio::{net::TcpListener, signal::unix::{SignalKind, signal}, time::{Instant, sleep, timeout}};

/// The default of the pg package. Use the old service's number if it sets one.
const POOL_SIZE: usize = 10;

#[allow(dead_code)] // not every service has a database
pub struct App {
    /// None if {{DATABASE_ENV}} isn't set.
    pub db: Option<db::Pool>,
}

fn main() {
    tracing_subscriber::fmt().json().flatten_event(true).with_target(false).init();
    let runtime = tokio::runtime::Builder::new_multi_thread().enable_all().thread_stack_size(js::STACK).build();
    if let Err(err) = runtime.map_err(Into::into).and_then(|r| r.block_on(run())) {
        tracing::error!(%err, "stopped");
        std::process::exit(1);
    }
}

/// A setting that the service can't start without.
#[allow(dead_code, clippy::exit)]
pub fn setting(name: &str) -> String {
    match std::env::var(name) {
        Ok(v) if !v.is_empty() => v,
        _ => {
            tracing::error!("{name} is required");
            std::process::exit(1)
        }
    }
}

async fn run() -> Result<(), Box<dyn Error>> {
    let db = match std::env::var("{{DATABASE_ENV}}") {
        Ok(url) if !url.is_empty() => {
            // The reason could show the password.
            Some(db::pool(&url, POOL_SIZE).map_err(|_| "{{DATABASE_ENV}} is not valid")?)
        }
        _ => None,
    };
    let port = match std::env::var("PORT") {
        Ok(p) if !p.is_empty() => p.parse()?,
        _ => 3000,
    };
    let router = routes::routes(Arc::new(App { db }));
    serve(TcpListener::bind((Ipv6Addr::UNSPECIFIED, port)).await?, router).await
}

async fn serve(listener: TcpListener, router: Router) -> Result<(), Box<dyn Error>> {
    let service = TowerToHyperService::new(router.layer(from_fn(logged)));
    let mut http = http1::Builder::new();
    // For the headers, and for idle connections: longer than a proxy keeps them.
    http.timer(TokioTimer::new()).header_read_timeout(Duration::from_secs(95));
    let connections = GracefulShutdown::new();
    let (mut term, mut int) = (signal(SignalKind::terminate())?, signal(SignalKind::interrupt())?);
    loop {
        let stream = tokio::select! {
            r = listener.accept() => match r {
                Ok((stream, _)) => stream,
                Err(err) => { // such as too many open files
                    tracing::error!(%err, "accept a connection");
                    sleep(Duration::from_millis(100)).await;
                    continue;
                }
            },
            _ = term.recv() => break,
            _ = int.recv() => break,
        };
        let _ = stream.set_nodelay(true);
        let connection = connections.watch(http.serve_connection(TokioIo::new(stream), service.clone()));
        tokio::spawn(async move {
            let _ = connection.await; // the client went away
        });
    }
    drop(listener);
    timeout(Duration::from_secs(20), connections.shutdown()).await.map_err(|_| "requests were still running after 20 seconds")?;
    Ok(())
}

/// Writes one line for each request, without queries, bodies or credentials.
/// The work is a task of its own: a panic becomes an answer, and a client that
/// goes away doesn't stop a change halfway.
async fn logged(request: Request, next: Next) -> Response {
    let (start, method, path) = (Instant::now(), request.method().clone(), request.uri().path().to_owned());
    let response = tokio::spawn(next.run(request)).await.unwrap_or_else(|_| StatusCode::INTERNAL_SERVER_ERROR.into_response());
    let ms = u64::try_from(start.elapsed().as_millis()).unwrap_or(u64::MAX);
    tracing::info!(%method, path, status = response.status().as_u16(), ms, "request");
    response
}

/// An answer with a content type, exactly as given.
#[allow(dead_code)]
pub fn send(status: StatusCode, content_type: &str, body: impl Into<Body>) -> Response {
    (status, [("content-type", content_type)], body.into()).into_response()
}
