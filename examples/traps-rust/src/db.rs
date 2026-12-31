//! Written by Ferry. Don't change this file.
//!
//! Values go to PostgreSQL as text, without a type, as the pg package for
//! Node.js sends them. So PostgreSQL gives the same errors for wrong values.
#![allow(dead_code)] // not every service has a database

use std::{error::Error as StdError, fmt, str::FromStr, sync::Arc, time::Duration};

use bytes::BytesMut;
use deadpool_postgres::{Hook, HookError, Manager, Metrics, Runtime};
use tokio_postgres::{
    Config, GenericClient, Row,
    types::{Format, IsNull, ToSql, Type, to_sql_checked},
};
use tokio_postgres_rustls::MakeRustlsConnect;

pub use deadpool_postgres::Pool;

/// What can go wrong with a query.
#[derive(Debug)]
pub enum Error {
    /// PostgreSQL refused it. The error has a code and a message.
    Database(Box<tokio_postgres::error::DbError>),
    /// The database can't be reached, or an answer can't be read.
    Other(Box<dyn StdError + Send + Sync>),
}

impl fmt::Display for Error {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Database(e) => write!(f, "{} ({})", e.message(), e.code().code()),
            Self::Other(e) => write!(f, "{e}"),
        }
    }
}

impl StdError for Error {}

impl From<tokio_postgres::Error> for Error {
    fn from(e: tokio_postgres::Error) -> Self {
        match e.as_db_error() {
            Some(d) => Self::Database(Box::new(d.clone())),
            None => Self::Other(Box::new(e)),
        }
    }
}

impl From<deadpool_postgres::PoolError> for Error {
    fn from(e: deadpool_postgres::PoolError) -> Self {
        match e {
            deadpool_postgres::PoolError::Backend(e) => e.into(),
            e => Self::Other(Box::new(e)),
        }
    }
}

#[derive(Debug)]
struct Text<'a>(Option<&'a str>);

impl ToSql for Text<'_> {
    fn to_sql(&self, _: &Type, out: &mut BytesMut) -> Result<IsNull, Box<dyn StdError + Sync + Send>> {
        Ok(match self.0 {
            Some(s) => {
                out.extend_from_slice(s.as_bytes());
                IsNull::No
            }
            None => IsNull::Yes,
        })
    }

    fn accepts(_: &Type) -> bool {
        true
    }

    fn encode_format(&self, _: &Type) -> Format {
        Format::Text
    }

    to_sql_checked!();
}

/// Runs one query on a client or in a transaction. None is NULL.
pub async fn query(client: &impl GenericClient, sql: &str, values: &[Option<&str>]) -> Result<Vec<Row>, Error> {
    let values: Vec<Text<'_>> = values.iter().map(|v| Text(*v)).collect();
    let values: Vec<(&(dyn ToSql + Sync), Type)> = values.iter().map(|v| (v as &(dyn ToSql + Sync), Type::UNKNOWN)).collect();
    Ok(client.query_typed(sql, &values).await?)
}

/// A list for a parameter such as $1::text[].
pub fn array(l: &[String]) -> String {
    let l: Vec<String> = l.iter().map(|s| format!("\"{}\"", s.replace('\\', "\\\\").replace('"', "\\\""))).collect();
    format!("{{{}}}", l.join(","))
}

/// Makes the pool. It connects when the first query comes.
pub fn pool(url: &str, size: usize) -> Result<Pool, Box<dyn StdError>> {
    let mut config = Config::from_str(url)?;
    if config.get_connect_timeout().is_none() {
        config.connect_timeout(Duration::from_secs(10));
    }
    let mut roots = rustls::RootCertStore::empty();
    roots.add_parsable_certificates(rustls_native_certs::load_native_certs().certs); // SSL_CERT_FILE names others
    let tls = rustls::ClientConfig::builder_with_provider(Arc::new(rustls::crypto::aws_lc_rs::default_provider()))
        .with_safe_default_protocol_versions()?
        .with_root_certificates(roots)
        .with_no_client_auth();
    // After a database restart, idle connections are dead. Without a check, each
    // of them would make one request fail.
    let check = Hook::async_fn(|client: &mut deadpool_postgres::ClientWrapper, metrics: &Metrics| {
        Box::pin(async move {
            if metrics.last_used() > Duration::from_millis(50) {
                client.simple_query("").await.map_err(HookError::Backend)?;
            }
            Ok(())
        })
    });
    Ok(Pool::builder(Manager::new(config, MakeRustlsConnect::new(tls))).max_size(size).runtime(Runtime::Tokio1).pre_recycle(check).build()?)
}
