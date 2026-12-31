use std::{fmt::Write, sync::LazyLock};

use axum::http::{HeaderMap, StatusCode, header::AUTHORIZATION};
use base64::{Engine, prelude::BASE64_URL_SAFE_NO_PAD};
use jiff::Timestamp;
use jsonwebtoken::{Algorithm, DecodingKey, EncodingKey, Header, crypto};
use serde_json::{Value, json};
use tokio::{sync::Semaphore, task::spawn_blocking};

use super::{
    validate::{Rule, check, required},
    web::{Answer, Problem, query, send, time, with},
};
use crate::{App, db::Error, js, setting};

pub static SECRET: LazyLock<String> = LazyLock::new(|| setting("JWT_SECRET"));

/// Four at a time, like Node. Each one needs 16 MB, so a burst of sign-ins could
/// use up the memory.
static HASHING: Semaphore = Semaphore::const_new(4);

/// Comes from the token, where both can have any type or be missing.
pub struct User {
    pub id: Option<String>,
    role: Value,
}

impl User {
    pub fn is_admin(&self) -> bool {
        self.role == "admin"
    }

    pub fn admin(&self) -> Result<(), Problem> {
        if self.is_admin() { Ok(()) } else { Err(Problem::new(StatusCode::FORBIDDEN, "not allowed")) }
    }
}

fn hex(b: &[u8]) -> String {
    b.iter().fold(String::new(), |mut s, b| {
        let _ = write!(s, "{b:02x}"); // writing to a text can't fail
        s
    })
}

async fn derive(password: &str, salt: &str) -> Result<String, Problem> {
    let other = |e: Box<dyn std::error::Error + Send + Sync>| Problem::Internal(Error::Other(e));
    let _turn = HASHING.acquire().await.map_err(|e| other(Box::new(e)))?;
    let (password, salt) = (password.to_owned(), salt.to_owned());
    spawn_blocking(move || {
        let mut key = [0; 32];
        scrypt::scrypt(password.as_bytes(), salt.as_bytes(), &scrypt::Params::new(14, 8, 1)?, &mut key)?;
        Ok::<_, Box<dyn std::error::Error + Send + Sync>>(hex(&key))
    })
    .await
    .map_err(|e| other(Box::new(e)))?
    .map_err(other)
}

async fn hash(password: &str) -> Result<String, Problem> {
    let salt = hex(&rand::random::<[u8; 8]>());
    let key = derive(password, &salt).await?;
    Ok(format!("{salt}:{key}"))
}

async fn matches(password: &str, stored: &str) -> Result<bool, Problem> {
    let (salt, want) = stored.split_once(':').unwrap_or_default();
    let got = derive(password, salt).await?;
    // It looks at every character, so the time says nothing about the key.
    let difference = got.bytes().zip(want.bytes()).fold(0, |d, (a, b)| d | (a ^ b));
    Ok(got.len() == want.len() && difference == 0)
}

fn sign(id: &str, role: &str) -> Result<String, Problem> {
    let now = Timestamp::now().as_second();
    let claims = json!({"role": role, "iat": now, "exp": now + 3600, "sub": id});
    let other = |e: jsonwebtoken::errors::Error| Problem::Internal(Error::Other(Box::new(e)));
    let key = EncodingKey::from_secret(SECRET.as_bytes()).map_err(other)?;
    jsonwebtoken::encode(&Header::default(), &claims, &key).map_err(other)
}

/// Checks the token by hand, because the old service accepts payloads that the
/// package doesn't: any JSON value, and only the times in it matter.
fn verify(token: &str) -> Option<User> {
    let (message, signature) = token.rsplit_once('.')?;
    let (header, payload) = message.split_once('.')?;
    let read = |s: &str| js::parse(&String::from_utf8_lossy(&BASE64_URL_SAFE_NO_PAD.decode(s).ok()?));
    if read(header)?["alg"] != "HS256" {
        return None;
    }
    if !crypto::verify(signature, message.as_bytes(), &DecodingKey::from_secret(SECRET.as_bytes()).ok()?, Algorithm::HS256).ok()? {
        return None;
    }
    let payload = read(payload)?;
    let now = js::number(&json!(Timestamp::now().as_second()))?;
    if payload.get("nbf").is_some_and(|v| js::number(v).is_none_or(|n| n > now)) {
        return None;
    }
    if payload.get("exp").is_some_and(|v| js::number(v).is_none_or(|n| now >= n)) {
        return None;
    }
    let id = match &payload {
        Value::Null => return None,
        Value::String(_) => Some("function".into()), // in JavaScript, every text has a function named sub
        p => p.get("sub").filter(|v| !v.is_null()).map(|v| v.as_str().map_or_else(|| v.to_string(), Into::into)),
    };
    Some(User { id, role: payload["role"].clone() })
}

pub fn signed_in(headers: &HeaderMap) -> Result<User, Problem> {
    let header = headers.get(AUTHORIZATION).map(|v| js::header(v.as_bytes())).unwrap_or_default();
    let mut parts = header.split(' ');
    let scheme = parts.next().unwrap_or_default();
    match parts.next() {
        Some(token) if scheme.eq_ignore_ascii_case("bearer") && !token.is_empty() => {
            verify(token).ok_or_else(|| Problem::unauthorized("invalid token", "Bearer error=\"invalid_token\""))
        }
        _ => Err(Problem::unauthorized("sign in first", "Bearer")),
    }
}

pub async fn register(app: &App, body: &Value) -> Answer {
    let b = check(body, &[required("email", Rule::Email), required("name", Rule::Text(1, 80)), required("password", Rule::Text(8, 100))])?;
    let password = hash(b["password"].as_str().unwrap_or_default()).await?;
    let sql = "INSERT INTO users (email, name, password) VALUES (lower($1), $2, $3)
        ON CONFLICT (email) DO NOTHING RETURNING id::text, email, name, role";
    let rows = query(app, sql, &[b["email"].as_str(), b["name"].as_str().map(js::trim), Some(&password)]).await?;
    let u = rows.first().ok_or_else(|| Problem::new(StatusCode::CONFLICT, "this email address is taken"))?;
    let (id, role): (&str, &str) = (u.try_get("id")?, u.try_get("role")?);
    let user = json!({"id": id, "email": u.try_get::<_, &str>("email")?, "name": u.try_get::<_, &str>("name")?, "role": role});
    with(send(StatusCode::CREATED, &json!({"user": user, "token": sign(id, role)?})), "location", "/me")
}

pub async fn login(app: &App, body: &Value) -> Answer {
    let b = check(body, &[required("email", Rule::Email), required("password", Rule::Text(1, 100))])?;
    let wrong = || Problem::new(StatusCode::UNAUTHORIZED, "wrong email address or password");
    let rows = query(app, "SELECT id::text, role, password FROM users WHERE email = lower($1)", &[b["email"].as_str()]).await?;
    let u = rows.first().ok_or_else(wrong)?;
    if !matches(b["password"].as_str().unwrap_or_default(), u.try_get("password")?).await? {
        return Err(wrong());
    }
    send(StatusCode::OK, &json!({"token": sign(u.try_get("id")?, u.try_get("role")?)?, "expiresIn": 3600}))
}

pub async fn me(app: &App, user: &User) -> Answer {
    let rows = query(app, "SELECT id::text, email, name, role, created_at FROM users WHERE id = $1", &[user.id.as_deref()]).await?;
    let u = rows.first().ok_or_else(Problem::not_found)?;
    let text = |name| u.try_get::<_, &str>(name);
    send(StatusCode::OK, &json!({"id": text("id")?, "email": text("email")?, "name": text("name")?, "role": text("role")?, "created_at": time(u, "created_at")?}))
}
