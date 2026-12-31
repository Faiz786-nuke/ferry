# Result of the conversion

Written by Ferry on 2026-12-30, for code with fingerprint `3f36a4e703b0`. It is out of date as soon as the code changes.

**6 proven, 0 not proven, 0 not converted.**

Proven means: every recorded request got the same answer and changed the same rows, the requests notice at least 80% of the mistakes that Ferry put into the code on purpose, and no other check found anything. It is strong evidence and not a mathematical proof. Behaviour that no request triggers can still differ, so move traffic with the comparison on, starting at 1%.

| Route | Result | Requests | Hidden | Mistakes noticed |
|---|---|---|---|---|
| `GET /healthz` | proven | 3 | 0 | 30 of 33 |
| `POST /orders` | proven | 77 | 3 | 83 of 97 |
| `GET /orders` | proven | 29 | 0 | 60 of 64 |
| `GET /orders/:id` | proven | 17 | 0 | 45 of 50 |
| `PATCH /orders/:id` | proven | 19 | 0 | 56 of 63 |
| `(any other request)` | proven | 25 | 0 | 48 of 54 |

## Speed

Reading requests from 16 clients for 5 seconds each, on one computer and through Ferry's relay. Compare the two columns and nothing else.

| | Old | New |
|---|---|---|
| Requests per second | 10289 | 12215 |
| 95% are faster than | 2.3ms | 1.9ms |
| Most memory used | 38 MB | 13 MB |
| Failed | 0 | 0 |

## Mistakes that no request noticed

Some make no difference. For the others, add a request.

- routes.go:48  leave out: p = strings.ReplaceAll(p, `\`, "/")
- routes.go:48  another text than `\`
- routes.go:48  another text than "/"
- orders.go:59  leave out the condition: err != nil
- orders.go:59  leave out the condition: len(b) > 3*maxBody
- orders.go:59  >= in place of >: len(b) > 3*maxBody
- orders.go:59  one more than 3
- orders.go:78  leave out the condition: ok
- orders.go:86  leave out the condition: isList
- orders.go:88  another text than "{"
- orders.go:93  one more than 1
- orders.go:95  leave out the condition: ok
- orders.go:109  leave out the condition: err != nil
- orders.go:118  another text than ", "
- orders.go:139  one more than 8
- routes.go:59  one more than 1
- routes.go:66  another text than ""
- routes.go:50  another text than "/"

## New code that no request ran

Mostly handling of rare errors. Review it by hand.

- orders.go:161
- orders.go:162
- orders.go:179

## Old code that no request ran, accepted for a reason

- server.js:6 `() => {}`: start, stop, a default setting or a broken connection
- server.js:69 `?? 3000`: start, stop, a default setting or a broken connection
- server.js:70 `() => server.close(() => pool.end().then(() => process.exit(0)))`: start, stop, a default setting or a broken connection

## About migration.json

- Fill in the two addresses.

3 deliberate mistakes weren't possible, because the compiler refused them.

## Tests

`service_test.go` repeats 139 made-up requests with the old service's answers. Recorded requests are left out, because they can hold personal data. It needs an empty database:

```bash
TEST_DATABASE_URL=postgres://... go test ./...
```
