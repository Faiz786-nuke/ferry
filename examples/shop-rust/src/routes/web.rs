use axum::{
    http::{HeaderValue, StatusCode, header::WWW_AUTHENTICATE},
    response::Response,
};
use jiff::Timestamp;
use serde_json::{Map, Value, json};
use tokio_postgres::Row;

use crate::{
    App,
    db::{self, Error},
    js,
};

/// Why a request wasn't done.
pub enum Problem {
    /// The client may see this.
    Client { status: StatusCode, message: String, fields: Map<String, Value>, challenge: Option<&'static str> },
    Internal(Error),
}

pub type Answer = Result<Response, Problem>;

impl<E: Into<Error>> From<E> for Problem {
    fn from(e: E) -> Self {
        Self::Internal(e.into())
    }
}

impl Problem {
    pub fn new(status: StatusCode, message: impl Into<String>) -> Self {
        Self::Client { status, message: message.into(), fields: Map::new(), challenge: None }
    }

    pub fn fields(status: StatusCode, message: &str, fields: Map<String, Value>) -> Self {
        Self::Client { status, message: message.into(), fields, challenge: None }
    }

    pub fn unauthorized(message: &str, challenge: &'static str) -> Self {
        Self::Client { status: StatusCode::UNAUTHORIZED, message: message.into(), fields: Map::new(), challenge: Some(challenge) }
    }

    pub fn not_found() -> Self {
        Self::new(StatusCode::NOT_FOUND, "not found")
    }

    pub fn answer(self) -> Response {
        match self {
            Self::Internal(err) => {
                tracing::error!(%err, "request failed");
                write(StatusCode::INTERNAL_SERVER_ERROR, &json!({"error": "internal"}))
            }
            Self::Client { status, message, fields, challenge } => {
                let mut v = json!({"error": message});
                if !fields.is_empty() {
                    v["fields"] = Value::Object(fields);
                }
                let mut r = write(status, &v);
                if let Some(c) = challenge {
                    r.headers_mut().insert(WWW_AUTHENTICATE, HeaderValue::from_static(c));
                }
                r
            }
        }
    }
}

fn write(status: StatusCode, v: &Value) -> Response {
    crate::send(status, "application/json; charset=utf-8", v.to_string())
}

#[allow(clippy::unnecessary_wraps)] // every route ends with it
pub fn send(status: StatusCode, v: &Value) -> Answer {
    Ok(write(status, v))
}

/// Adds a header to an answer.
pub fn with(answer: Answer, name: &'static str, value: &str) -> Answer {
    let mut r = answer?;
    r.headers_mut().insert(name, HeaderValue::from_str(value).map_err(|e| Error::Other(Box::new(e)))?);
    Ok(r)
}

pub async fn client(app: &App) -> Result<deadpool_postgres::Object, Problem> {
    let pool = app.db.as_ref().ok_or_else(|| Error::Other("no database is set".into()))?;
    Ok(pool.get().await?)
}

pub async fn query(app: &App, sql: &str, values: &[Option<&str>]) -> Result<Vec<Row>, Problem> {
    Ok(db::query(&**client(app).await?, sql, values).await?)
}

/// A time as toISOString writes it.
pub fn time(r: &Row, name: &str) -> Result<String, Problem> {
    Ok(js::iso(r.try_get::<_, Timestamp>(name)?))
}

/// A numeric column that was read as text.
pub fn decimal(r: &Row, name: &str) -> Result<f64, Problem> {
    r.try_get::<_, &str>(name)?.parse().map_err(|e| Problem::Internal(Error::Other(Box::new(e))))
}
