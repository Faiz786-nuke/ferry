//! Turns on one deliberate mistake at a time.
use std::{
    collections::BTreeSet,
    sync::{LazyLock, Mutex, OnceLock, PoisonError},
};

use axum::{
    extract::Request,
    middleware::Next,
    response::{IntoResponse, Response},
};

static ACTIVE: LazyLock<usize> = LazyLock::new(|| std::env::var("FERRY_CHANGE").ok().and_then(|v| v.parse().ok()).unwrap_or(usize::MAX));
static SEEN: Mutex<BTreeSet<usize>> = Mutex::new(BTreeSet::new());

pub fn on(n: usize) -> bool {
    if *ACTIVE == 0 {
        SEEN.lock().unwrap_or_else(PoisonError::into_inner).insert(n);
    }
    n == *ACTIVE
}

pub trait Int {
    fn one_more(self) -> Self;
}

macro_rules! ints {
    ($($t:ty)*) => { $(impl Int for $t { fn one_more(self) -> Self { self.wrapping_add(1) } })* };
}
ints!(i8 i16 i32 i64 i128 isize u8 u16 u32 u64 u128 usize);

pub fn int<T: Int>(n: usize, v: T) -> T {
    if on(n) { v.one_more() } else { v }
}

/// Only one mistake is on, but its text can have several values in a macro.
pub fn text(n: usize, v: &'static str) -> &'static str {
    static OTHER: OnceLock<String> = OnceLock::new();
    if on(n) { OTHER.get_or_init(|| format!("{v}~")) } else { v }
}

pub fn string(n: usize, v: String) -> String {
    if on(n) { v + "~" } else { v }
}

/// Answers which changes were reached since the last question.
pub async fn reached(request: Request, next: Next) -> Response {
    if request.uri().path() != "/__ferry/reached" {
        return next.run(request).await;
    }
    let seen = std::mem::take(&mut *SEEN.lock().unwrap_or_else(PoisonError::into_inner));
    format!("{:?}", seen.into_iter().collect::<Vec<_>>()).into_response()
}
