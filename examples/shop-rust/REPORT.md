# Result of the conversion

Written by Ferry on 2026-12-30, for code with fingerprint `897b1b51efcf`. It is out of date as soon as the code changes.

**16 proven, 0 not proven, 1 not converted.**

Proven means: every recorded request got the same answer and changed the same rows, the requests notice at least 80% of the mistakes that Ferry put into the code on purpose, and no other check found anything. It is strong evidence and not a mathematical proof. Behaviour that no request triggers can still differ, so move traffic with the comparison on, starting at 1%.

| Route | Result | Requests | Hidden | Mistakes noticed |
|---|---|---|---|---|
| `GET /healthz` | proven | 2 | 0 | 16 of 18 |
| `POST /auth/register` | proven | 26 | 0 | 88 of 97 |
| `POST /auth/login` | proven | 9 | 0 | 72 of 81 |
| `GET /me` | proven | 29 | 0 | 49 of 51 |
| `GET /products` | proven | 102 | 0 | 47 of 49 |
| `GET /products/:id` | proven | 38 | 0 | 27 of 27 |
| `POST /products` | proven | 40 | 0 | 100 of 107 |
| `PATCH /products/:id` | proven | 16 | 0 | 96 of 102 |
| `DELETE /products/:id` | proven | 6 | 0 | 42 of 42 |
| `GET /cart` | proven | 5 | 0 | 40 of 40 |
| `PUT /cart/items/:productId` | proven | 18 | 0 | 77 of 82 |
| `DELETE /cart/items/:productId` | proven | 4 | 0 | 48 of 48 |
| `POST /orders` | proven | 9 | 0 | 67 of 67 |
| `GET /orders` | proven | 6 | 0 | 36 of 36 |
| `GET /orders/:id` | proven | 8 | 0 | 51 of 51 |
| `POST /orders/:id/cancel` | proven | 8 | 0 | 67 of 72 |
| `(any other request)` | not converted | 42 | 0 | |

## Why `(any other request)` isn't proven

- not converted: one recorded request has a raw < in its query. The Rust packages answer 400 to that by themselves, and the old service answers 404

## Speed

Reading requests from 16 clients for 5 seconds each, on one computer and through Ferry's relay. Compare the two columns and nothing else.

| | Old | New |
|---|---|---|
| Requests per second | 6322 | 9027 |
| 95% are faster than | 3.5ms | 2.6ms |
| Most memory used | 39 MB | 39 MB |
| Failed | 0 | 0 |

## Remarks about the old service, such as suspected bugs

The new service repeats them unless it says otherwise here.

- Known difference: the old service also reads bodies compressed with br or zstd, or written in UTF-7 or UTF-32. The new one answers 415.
- Known difference: the Rust packages answer 400 to a raw <, > or ` in the path, and to a raw <, > or " in the query. The old service accepts them on every route.

## Mistakes that no request noticed

Some make no difference. For the others, add a request.

- src/routes.rs:23  leave out: LazyLock::force(&auth::SECRET);
- src/routes.rs:48  leave out: web::query(app, "SELECT 1", &[]).await?;
- src/routes/body.rs:34  leave out the condition: !headers.contains_key(TRANSFER_ENCODING) && !headers.contains_key(CONT...
- src/routes/body.rs:34  leave out the condition: !headers.contains_key(TRANSFER_ENCODING)
- src/routes/body.rs:46  one more than 4
- src/routes/body.rs:69  one more than 0
- src/routes/body.rs:73  < in place of <=: size <= most
- src/routes/body.rs:79  >= in place of >: size > most
- src/routes/body.rs:84  one more than 1
- src/routes/body.rs:95  one more than 0xFE
- src/routes/body.rs:95  one more than 0xFF
- src/routes/auth.rs:70  leave out the condition: got.len() == want.len()
- src/routes/auth.rs:134  one more than 1
- src/routes/auth.rs:134  one more than 100
- src/routes/body.rs:75  >= in place of >: size > DISCARD
- src/routes/auth.rs:98  > in place of >=: now >= n
- src/routes/auth.rs:103  another text than "function"
- src/routes/products.rs:33  one more than 1000
- src/routes/products.rs:42  another text than "this order doesn't exist"
- src/routes/products.rs:76  leave out the case: Value::Null
- src/routes/validate.rs:61  <= in place of <: (n * 100.0 - js::round(n * 100.0)).abs() < 1e-6

## New code that no request ran

Mostly handling of rare errors. Review it by hand.

- src/routes/auth.rs:95
- src/routes/body.rs:47
- src/routes/body.rs:76
- src/routes/body.rs:85
- src/routes/web.rs:85

## Old code that no request ran, accepted for a reason

- src/auth.ts:9 `throw new Error("JWT_SECRET is required");`: only runs if the setting is missing
- src/db.ts:4 `(e) => console.error(JSON.stringify({ level: "error", msg: e.message }))`: only runs when an idle database connection breaks
- src/db.ts:15 `(x) => { broken = x; }`: only runs when the connection breaks during a transaction
- src/server.ts:174 `?? 3000`: the default port, which the sandbox overrides
- src/server.ts:175 `() => server.close(() => db_1.pool.end().then(() => process.exit(0)))`: only runs when the service stops

## SQL that is put together from parts

Check by hand that nothing a client sends ends up in the text.

- src/routes/orders.rs:93
- src/routes/orders.rs:107
- src/routes/orders.rs:116
- src/routes/orders.rs:137
- src/routes/orders.rs:143
- src/routes/products.rs:48
- src/routes/products.rs:50
- src/routes/products.rs:61
- src/routes/products.rs:90
- src/routes/products.rs:107
- src/routes/web.rs:90

## Lint findings that the code turned off

- src/routes/web.rs:72  #[allow(clippy::unnecessary_wraps)] // every route ends with it

## About migration.json

- Fill in the two addresses.
- Some requests stay on the old service, so keep it running. The database can't move until everything has moved.

## Tests

`tests/service.rs` repeats 326 made-up requests with the old service's answers. Recorded requests are left out, because they can hold personal data. It needs an empty database:

```bash
JWT_SECRET='only-for-tests-0123456789abcdef' TEST_DATABASE_URL=postgres://... cargo test --locked
```
