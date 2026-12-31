# Result of the conversion

Written by Ferry on 2026-12-30, for code with fingerprint `824bbab3c45d`. It is out of date as soon as the code changes.

**6 proven, 0 not proven, 0 not converted.**

Proven means: every recorded request got the same answer and changed the same rows, the requests notice at least 80% of the mistakes that Ferry put into the code on purpose, and no other check found anything. It is strong evidence and not a mathematical proof. Behaviour that no request triggers can still differ, so move traffic with the comparison on, starting at 1%.

| Route | Result | Requests | Hidden | Mistakes noticed |
|---|---|---|---|---|
| `GET /healthz` | proven | 3 | 0 | 16 of 17 |
| `POST /orders` | proven | 77 | 3 | 51 of 54 |
| `GET /orders` | proven | 29 | 0 | 29 of 31 |
| `GET /orders/:id` | proven | 17 | 0 | 32 of 34 |
| `PATCH /orders/:id` | proven | 19 | 0 | 37 of 39 |
| `(any other request)` | proven | 25 | 0 | 34 of 37 |

## Speed

Reading requests from 16 clients for 5 seconds each, on one computer and through Ferry's relay. Compare the two columns and nothing else.

| | Old | New |
|---|---|---|
| Requests per second | 9880 | 10916 |
| 95% are faster than | 2.4ms | 2.1ms |
| Most memory used | 34 MB | 7 MB |
| Failed | 0 | 0 |

## Mistakes that no request noticed

Some make no difference. For the others, add a request.

- src/routes.rs:55  another text than "/"
- src/routes/orders.rs:66  one more than 3
- src/routes/orders.rs:139  another text than ", "
- src/routes.rs:31  another text than ""
- src/routes.rs:74  another text than ""
- src/routes.rs:57  another text than ""

## New code that no request ran

Mostly handling of rare errors. Review it by hand.

- src/routes/orders.rs:54
- src/routes.rs:43

## Old code that no request ran, accepted for a reason

- server.js:6 `() => {}`: only runs when an idle database connection breaks
- server.js:69 `?? 3000`: the default port, which the sandbox overrides
- server.js:70 `() => server.close(() => pool.end().then(() => process.exit(0)))`: only runs when the service stops

## SQL that is put together from parts

Check by hand that nothing a client sends ends up in the text.

- src/routes/orders.rs:56

## About migration.json

- Fill in the two addresses.

## Tests

`tests/service.rs` repeats 139 made-up requests with the old service's answers. Recorded requests are left out, because they can hold personal data. It needs an empty database:

```bash
TEST_DATABASE_URL=postgres://... cargo test --locked
```
