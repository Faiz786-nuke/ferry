//! Written by Ferry. It repeats made-up requests, and expects the answers that
//! the old service gave.
use std::{
    collections::BTreeMap,
    net::{SocketAddr, TcpListener},
    process::{Child, Command},
    time::Duration,
};

use http_body_util::{BodyExt, Full};
use hyper::{Request, body::Bytes, client::conn::http1};
use hyper_util::rt::TokioIo;
use regex::{Captures, Regex};
use serde::Deserialize;
use serde_json::Value;
use tokio::{net::TcpStream, time::sleep};

#[path = "../src/js.rs"]
mod js; // reads half an emoji too

#[derive(Deserialize)]
struct Case {
    method: String,
    path: String,
    #[serde(default)]
    body: String,
    #[serde(default)]
    header: Option<BTreeMap<String, String>>,
    #[serde(default)]
    headers: Option<BTreeMap<String, String>>,
    status: u16,
    #[serde(default)]
    answer: Value,
    #[serde(default)]
    changing: Option<Vec<String>>,
}

struct Stop(Child);

impl Drop for Stop {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}

#[tokio::test]
async fn like_the_old_service() -> Result<(), Box<dyn std::error::Error>> {
    let Ok(dsn) = std::env::var("TEST_DATABASE_URL") else {
        eprintln!("skipped: set TEST_DATABASE_URL to an empty database");
        return Ok(());
    };
    let (db, connection) = tokio_postgres::connect(&dsn, tokio_postgres::NoTls).await?;
    tokio::spawn(connection);
    db.batch_execute(&std::fs::read_to_string("testdata/schema.sql")?).await?;
    let cases: Vec<Case> = serde_json::from_str(&std::fs::read_to_string("testdata/ferry.json")?)?;

    let port = TcpListener::bind("127.0.0.1:0")?.local_addr()?.port();
    let _service = Stop(Command::new(env!("CARGO_BIN_EXE_service")).env("{{DATABASE_ENV}}", &dsn).env("PORT", port.to_string()).spawn()?);
    let address = SocketAddr::from(([127, 0, 0, 1], port));

    let reference = Regex::new(r"\{\{(\d+)\.body\.([^{}]+)\}\}")?;
    let mut answers: Vec<Value> = Vec::new();
    let mut wrong = Vec::new();
    for (i, mut c) in cases.into_iter().enumerate() {
        let fill = |s: &str| {
            let value = |m: &Captures| {
                let earlier = m[1].parse::<usize>().ok().and_then(|n| answers.get(n - 1));
                match earlier.and_then(|a| at(a, &m[2].split('.').collect::<Vec<_>>())) {
                    None | Some(Value::Null) => m[0].to_owned(),
                    Some(Value::String(s)) => s.clone(),
                    Some(v) => v.to_string(),
                }
            };
            reference.replace_all(s, value).into_owned()
        };
        let mut request = Request::builder().method(c.method.as_str()).uri(fill(&c.path)).header("host", format!("127.0.0.1:{port}"));
        for (k, v) in c.header.iter().flatten() {
            request = request.header(k, fill(v).as_bytes());
        }
        let body = fill(&c.body);
        if body.is_empty() && ["POST", "PUT", "PATCH"].contains(&c.method.as_str()) {
            request = request.header("content-length", "0"); // hyper leaves it out, and some services look at it
        }
        let request = request.body(Full::new(Bytes::from(body)))?;
        let mut tries = 0;
        let stream = loop {
            match TcpStream::connect(address).await {
                Ok(s) => break s,
                Err(e) if tries > 100 => return Err(e.into()),
                Err(_) => sleep(Duration::from_millis(100)).await, // it is still starting
            }
            tries += 1;
        };
        let (mut client, connection) = http1::handshake(TokioIo::new(stream)).await?;
        tokio::spawn(connection);
        let answer = client.send_request(request).await?;
        let (status, headers) = (answer.status().as_u16(), answer.headers().clone());
        let bytes = answer.into_body().collect().await?.to_bytes();
        let whole = std::str::from_utf8(&bytes).ok().and_then(js::parse).unwrap_or_else(|| match (bytes.is_empty(), &c.answer) {
            (true, Value::Null) => Value::Null,
            _ => String::from_utf8_lossy(&bytes).into(),
        });
        let mut got = whole.clone();
        answers.push(whole);
        for p in c.changing.iter().flatten() {
            let path: Vec<&str> = p.split('.').skip(1).collect();
            blank(&mut got, &path);
            blank(&mut c.answer, &path);
        }
        let name = format!("{} {} {:.80}", i + 1, c.method, c.path);
        if status != c.status || !same(&got, &c.answer) {
            wrong.push(format!("{name}:\n got {status} {got:.500}\nwant {} {:.500}", c.status, c.answer));
        }
        for (k, v) in c.headers.iter().flatten() {
            let g = headers.get_all(k).iter().map(|v| text(v.as_bytes())).collect::<Vec<_>>().join("\n");
            if g != *v {
                wrong.push(format!("{name}: header {k} is {g:?}, want {v:?}"));
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
    Ok(())
}

/// Reads a header that isn't UTF-8 as Latin-1, which Node.js writes.
fn text(b: &[u8]) -> String {
    std::str::from_utf8(b).map_or_else(|_| b.iter().map(|b| char::from(*b)).collect(), str::to_owned)
}

fn at<'a>(v: &'a Value, path: &[&str]) -> Option<&'a Value> {
    path.iter().try_fold(v, |v, k| match v {
        Value::Array(l) => l.get(k.parse::<usize>().ok()?),
        v => v.get(k),
    })
}

/// Replaces a value that changes by itself with the name of its type.
fn blank(v: &mut Value, path: &[&str]) {
    let mut v = v;
    for k in path {
        let next = match v {
            Value::Array(l) => k.parse::<usize>().ok().and_then(|i| l.get_mut(i)),
            v => v.get_mut(k),
        };
        let Some(next) = next else { return };
        v = next;
    }
    *v = match v {
        Value::Null => "null",
        Value::Bool(_) => "bool",
        Value::Number(_) => "number",
        Value::String(_) => "text",
        Value::Array(_) => "list",
        Value::Object(_) => "object",
    }
    .into();
}

/// Numbers can be written in several ways, such as 1 and 1.0.
fn same(a: &Value, b: &Value) -> bool {
    match (a, b) {
        (Value::Number(a), Value::Number(b)) => a == b || a.to_string().parse::<f64>().ok() == b.to_string().parse::<f64>().ok(),
        (Value::Array(a), Value::Array(b)) => a.len() == b.len() && a.iter().zip(b).all(|(a, b)| same(a, b)),
        (Value::Object(a), Value::Object(b)) => a.len() == b.len() && a.iter().all(|(k, v)| b.get(k).is_some_and(|w| same(v, w))),
        _ => a == b,
    }
}
