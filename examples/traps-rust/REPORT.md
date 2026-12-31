# Result of the conversion

Written by Ferry on 2026-12-30, for code with fingerprint `685459ba1fe7`. It is out of date as soon as the code changes.

**10 proven, 1 not proven, 2 not converted.**

Proven means: every recorded request got the same answer and changed the same rows, the requests notice at least 80% of the mistakes that Ferry put into the code on purpose, and no other check found anything. It is strong evidence and not a mathematical proof. Behaviour that no request triggers can still differ, so move traffic with the comparison on, starting at 1%.

| Route | Result | Requests | Hidden | Mistakes noticed |
|---|---|---|---|---|
| `GET /accounts/:id(\d+)` | proven | 15 | 0 | 87 of 95 |
| `PATCH /accounts/:id(\d+)` | proven | 33 | 0 | 107 of 116 |
| `POST /shorten` | proven | 110 | 0 | 158 of 180 |
| `POST /password` | proven | 37 | 0 | 132 of 143 |
| `GET /search` | proven | 146 | 0 | 111 of 130 |
| `POST /price` | proven | 61 | 0 | 138 of 158 |
| `GET /hello` | proven | 86 | 0 | 123 of 140 |
| `GET /votes` | not proven | 5 | 0 | 26 of 33 |
| `POST /votes/:option` | proven | 27 | 0 | 43 of 50 |
| `GET /dates/:day` | not converted | 15 | 0 | |
| `GET /go` | proven | 26 | 0 | 113 of 128 |
| `POST /formula` | not converted | 3 | 0 | |
| `(any other request)` | proven | 31 | 0 | 72 of 80 |

## Why `GET /votes` isn't proven

- its requests noticed only 26 of 33 deliberate mistakes; add more requests

## Why `GET /dates/:day` isn't proven

- not converted: new Date accepts texts by rules that only V8 defines

## Why `POST /formula` isn't proven

- not converted: runs JavaScript that the client sends

## Speed

Reading requests from 16 clients for 5 seconds each, on one computer and through Ferry's relay. Compare the two columns and nothing else.

| | Old | New |
|---|---|---|
| Requests per second | 11958 | 14938 |
| 95% are faster than | 2.3ms | 1.5ms |
| Most memory used | 31 MB | 7 MB |
| Failed | 0 | 0 |

## The old service stops when the database fails

It ended with exit code 1. The new one keeps running, answers errors and recovers, so this part couldn't be compared. This happens in Node.js if nothing handles the pool's `error` event.

## Remarks about the old service, such as suspected bugs

The new service repeats them unless it says otherwise here.

- PATCH /accounts/:id accepts any type as a name: a list becomes a PostgreSQL array text such as {"a","b"}, and an object becomes JSON.
- POST /votes/constructor counts in a plain object, so sinceStart starts as a function's text. Use a Map in a new version.
- POST /price answers 500 if the price is a text and there is no discount.
- The comment above GET /votes says that votes come in the order they were first cast. The code sorts them by number.
- GET /votes shows its order only through the order of the keys in a JSON object. Ferry doesn't compare that, so it can't prove this route. Check it by hand.
- Known difference: the old service also reads bodies in UTF-7 and UTF-32. The new one answers 415.
- Known difference: the Rust packages answer 400 to a raw <, > or ` in the path, and to a raw <, > or " in the query. The old service accepts them on every route.
- Known difference: the new service answers 400 to JSON with more than 1000 levels. The old one has no limit.

## Mistakes that no request noticed

Some make no difference. For the others, add a request.

- src/routes/body.rs:36  leave out the condition: !headers.contains_key(TRANSFER_ENCODING)
- src/routes/qs.rs:94  another text than "%5b"
- src/routes/qs.rs:94  another text than "%5d"
- src/routes/qs.rs:94  another text than "]"
- src/routes/web.rs:56  another text than "&quot;"
- src/routes/web.rs:56  another text than "&lt;"
- src/routes/web.rs:56  another text than "&gt;"
- src/routes/web.rs:59  another text than r"[^!#$%&'()*+,\-./0-9:;=?@A-Z\[\]_a-z~]|%[^0-9A-Fa-f]|%[0-9A-Fa-f][^0...
- src/routes/body.rs:48  leave out the condition: !charset.starts_with("utf-")
- src/routes/handlers.rs:82  another text than "\\\\"
- src/routes/body.rs:53  one more than 4
- src/routes/body.rs:54  one more than 4
- src/routes/body.rs:85  turn the condition around: size > DISCARD
- src/routes/body.rs:85  >= in place of >: size > DISCARD
- src/routes/body.rs:94  one more than 1
- src/routes/values.rs:51  leave out the case: Some(v @ Value::Number(_))
- src/routes/values.rs:60  one more than 16
- src/routes/values.rs:60  one more than 8
- src/routes/values.rs:60  one more than 2
- src/routes/values.rs:148  leave out the case: b'f'
- src/routes/values.rs:148  one more than 12
- src/routes/web.rs:32  another text than "TypeError"
- src/routes/qs.rs:160  another text than "the query is too deep"
- src/routes/values.rs:28  another text than "undefined"
- src/routes/qs.rs:106  leave out: l.push(value);
- src/routes/qs.rs:107  leave out: values.at[i].1 = Node::List(l);
- src/routes/qs.rs:200  leave out: l.conflict = Some(1);
- src/routes/qs.rs:195  leave out: o.conflict = Some(c + 1);
- src/routes/qs.rs:195  one more than 1
- src/routes/qs.rs:200  one more than 1
- src/routes/qs.rs:207  one more than 1
- src/routes/qs.rs:215  leave out the condition: !matches!(v, Node::Text(_))
- src/routes/values.rs:48  leave out the case: None
- src/routes/values.rs:83  one more than 100
- src/routes/values.rs:99  leave out the condition: x.is_nan()
- src/routes/values.rs:99  leave out the condition: size >= 1e21
- src/routes/values.rs:99  > in place of >=: size >= 1e21
- src/routes/handlers.rs:164  another text than "&<>\"'"
- src/routes/web.rs:82  another text than ", "
- src/routes/web.rs:103  one more than 0
- src/routes/web.rs:104  one more than 4
- src/routes/web.rs:104  one more than 2
- src/routes/web.rs:106  another text than ""
- src/routes/web.rs:127  leave out the condition: plain
- src/routes/web.rs:136  leave out: quoted = !quoted;
- src/routes/web.rs:138  leave out the condition: !quoted
- src/routes/handlers.rs:170  turn the condition around: n.to_string() == key
- src/routes/handlers.rs:176  leave out: all.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| a.0.encode_utf16().cmp(b...
- src/routes/handlers.rs:177  leave out: all.sort_by_key(|v| index(v.0));
- src/routes/handlers.rs:233  one more than 60

## New code that no request ran

Mostly handling of rare errors. Review it by hand.

- src/routes/body.rs:86
- src/routes/handlers.rs:26
- src/routes/values.rs:86
- src/routes/values.rs:87
- src/routes/web.rs:64
- src/routes/web.rs:67

## Old code that no request ran, accepted for a reason

- app.js:98 `|| 3000`: the default port, which the sandbox overrides

## Lint findings that the code turned off

- src/routes/handlers.rs:92  #[allow(clippy::cast_possible_truncation, clippy::cast_sign_loss, clippy::cast_precision_loss)]
- src/routes/handlers.rs:99  #[allow(clippy::cast_precision_loss)]
- src/routes/values.rs:91  #[allow(clippy::cast_precision_loss)]

## About migration.json

- Fill in the two addresses.
- Some requests stay on the old service, so keep it running. The database can't move until everything has moved.

1 deliberate mistakes weren't possible, because the compiler refused them.

## Tests

`tests/service.rs` repeats 564 made-up requests with the old service's answers. Recorded requests are left out, because they can hold personal data. It needs an empty database:

```bash
TEST_DATABASE_URL=postgres://... cargo test --locked
```
