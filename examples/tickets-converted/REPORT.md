# Result of the conversion

Written by Ferry on 2026-12-30, for code with fingerprint `463dd981468b`. It is out of date as soon as the code changes.

**10 proven, 0 not proven, 0 not converted.**

Proven means: every recorded request got the same answer and changed the same rows, the requests notice at least 80% of the mistakes that Ferry put into the code on purpose, and no other check found anything. It is strong evidence and not a mathematical proof. Behaviour that no request triggers can still differ, so move traffic with the comparison on, starting at 1%.

| Route | Result | Requests | Hidden | Mistakes noticed |
|---|---|---|---|---|
| `GET /v1/tickets/stats` | proven | 8 | 0 | 66 of 79 |
| `POST /v1/tickets/:id/comments` | proven | 159 | 0 | 233 of 263 |
| `GET /v1/tickets/:id` | proven | 126 | 0 | 196 of 243 |
| `PATCH /v1/tickets/:id` | proven | 220 | 0 | 285 of 331 |
| `DELETE /v1/tickets/:id` | proven | 138 | 0 | 184 of 213 |
| `GET /v1/tickets` | proven | 178 | 0 | 214 of 257 |
| `POST /v1/tickets` | proven | 223 | 0 | 234 of 269 |
| `GET /health` | proven | 5 | 0 | 121 of 132 |
| `GET /v1/me` | proven | 14 | 0 | 62 of 74 |
| `(any other request)` | proven | 137 | 0 | 123 of 142 |

## Speed

Reading requests from 16 clients for 5 seconds each, on one computer and through Ferry's relay. Compare the two columns and nothing else.

| | Old | New |
|---|---|---|
| Requests per second | 1440 | 7506 |
| 95% are faster than | 15.8ms | 3.5ms |
| Most memory used | 53 MB | 13 MB |
| Failed | 0 | 0 |

## Mistakes that no request noticed

Some make no difference. For the others, add a request.

- fastify.go:61  another text than "QUERY"
- fastify.go:164  leave out the condition: err != nil
- fastify.go:172  another text than "%#$&+,/:;=?@"
- fastify.go:187  >= in place of >: r > 0x7f
- js.go:85  >= in place of >: r > 0xFFFF
- people.go:23  another text than ", "
- routes.go:43  another text than ""
- routes.go:67  another text than "/"
- routes.go:79  another text than ""
- routes.go:80  another text than "?#"
- routes.go:80  > in place of >=: i >= 0
- routes.go:80  one more than 0
- routes.go:87  one more than 1
- ajv.go:95  another text than "object"
- ajv.go:98  leave out the condition: ok
- ajv.go:142  leave out the condition: math.IsInf(f, 0)
- ajv.go:142  one more than 0
- ajv.go:159  one more than 0
- fastify.go:65  leave out the condition: !typed
- fastify.go:65  another text than "QUERY"
- fastify.go:75  another text than ""
- js.go:37  leave out the condition: r == utf8.RuneError
- js.go:97  one more than 0
- js.go:101  leave out the condition: math.Abs(x) >= 1e21
- js.go:101  leave out the condition: math.Abs(x) < 1e-6
- js.go:101  <= in place of <: math.Abs(x) < 1e-6
- js.go:105  one more than 1
- js.go:111  another text than "\t\n\v\f\r \u00a0\u1680\u2028\u2029\u202f\u205f\u3000\ufeff"
- js.go:132  another text than "0123456789.eE+-"
- js.go:135  one more than 64
- tickets.go:233  leave out the condition: err == nil
- tickets.go:306  leave out the condition: err != nil
- tickets.go:310  leave out the condition: err == nil
- js.go:98  another text than "Infinity"
- js.go:98  another text than "-Infinity"
- js.go:98  >= in place of >: x > 0
- js.go:101  > in place of >=: math.Abs(x) >= 1e21
- js.go:102  one more than 1
- js.go:103  another text than "e-0"
- js.go:103  another text than "e-"
- js.go:103  one more than 1
- js.go:103  another text than "e+0"
- js.go:103  another text than "e+"
- js.go:117  one more than 1
- js.go:119  one more than 1
- js.go:120  leave out the condition: strings.IndexByte("xXoObB", s[1]) >= 0
- js.go:120  another text than "xXoObB"
- js.go:124  another text than "0123456789abcdef"
- js.go:125  <= in place of <: d < 0
- tickets.go:256  leave out: r.w.Header().Set("Etag", tag)
- tickets.go:256  another text than "Etag"
- tickets.go:257  another text than ", "
- ajv.go:77  one more than 0
- ajv.go:121  another text than ""
- ajv.go:151  leave out the condition: v == false
- ajv.go:151  leave out the condition: v == 0.0
- ajv.go:159  leave out the condition: !ok
- ajv.go:196  leave out the condition: s.longest != nil
- js.go:28  leave out: o.keys = slices.DeleteFunc(o.keys, func(x string) bool { return x == k...
- tickets.go:199  one more than 0
- tickets.go:205  one more than 2
- tickets.go:275  leave out the condition: status != ""
- tickets.go:275  another text than ""
- fastify.go:128  leave out the condition: !both
- fastify.go:128  another text than ""
- fastify.go:129  leave out: continue
- fastify.go:146  leave out the condition: u != ""
- fastify.go:146  leave out the condition: err == nil
- fastify.go:146  another text than ""
- tickets.go:118  another text than ""
- tickets.go:147  >= in place of >: len(found) > n
- js.go:37  leave out the condition: n < len(b)
- js.go:37  <= in place of <: n < len(b)
- tickets.go:23  another text than "normal"
- routes.go:47  another text than ""
- routes.go:87  >= in place of >: len(path) > 1

## New code that no request ran

Mostly handling of rare errors. Review it by hand.

- fastify.go:66
- fastify.go:90
- fastify.go:136
- fastify.go:192
- fastify.go:193
- js.go:86
- js.go:100
- routes.go:76
- routes.go:77
- tickets.go:153
- tickets.go:245

## Old code that no request ran, accepted for a reason

- src/db.ts:6 `() => { }`: only runs when an idle database connection breaks
- src/schema.ts:18 `() => people.id`: a foreign key that only Drizzle's migration tool reads
- src/schema.ts:33 `() => tickets.id`: a foreign key that only Drizzle's migration tool reads
- src/schema.ts:34 `() => people.id`: a foreign key that only Drizzle's migration tool reads
- src/server.ts:42 `?? 3000`: the default port, which the sandbox overrides
- src/server.ts:43 `async () => { await app.close(); await pool.end(); }`: only runs when the service stops

## SQL that is put together from parts

Check by hand that nothing a client sends ends up in the text.

- tickets.go:138
- tickets.go:214
- tickets.go:285

## About migration.json

- Fill in the two addresses.

25 deliberate mistakes weren't possible, because the compiler refused them.

## Tests

`service_test.go` repeats 1188 made-up requests with the old service's answers. Recorded requests are left out, because they can hold personal data. It needs an empty database:

```bash
TEST_DATABASE_URL=postgres://... go test ./...
```
