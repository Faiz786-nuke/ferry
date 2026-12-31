# Result of the conversion

Written by Ferry on 2026-12-30, for code with fingerprint `c768108c1fc0`. It is out of date as soon as the code changes.

**17 proven, 0 not proven, 0 not converted.**

Proven means: every recorded request got the same answer and changed the same rows, the requests notice at least 80% of the mistakes that Ferry put into the code on purpose, and no other check found anything. It is strong evidence and not a mathematical proof. Behaviour that no request triggers can still differ, so move traffic with the comparison on, starting at 1%.

| Route | Result | Requests | Hidden | Mistakes noticed |
|---|---|---|---|---|
| `GET /healthz` | proven | 2 | 0 | 85 of 91 |
| `POST /auth/register` | proven | 26 | 0 | 141 of 156 |
| `POST /auth/login` | proven | 9 | 0 | 115 of 131 |
| `GET /me` | proven | 29 | 0 | 69 of 81 |
| `GET /products` | proven | 102 | 0 | 111 of 130 |
| `GET /products/:id` | proven | 38 | 0 | 43 of 51 |
| `POST /products` | proven | 40 | 0 | 185 of 210 |
| `PATCH /products/:id` | proven | 16 | 0 | 177 of 197 |
| `DELETE /products/:id` | proven | 6 | 0 | 65 of 73 |
| `GET /cart` | proven | 5 | 0 | 58 of 69 |
| `PUT /cart/items/:productId` | proven | 18 | 0 | 132 of 147 |
| `DELETE /cart/items/:productId` | proven | 4 | 0 | 66 of 76 |
| `POST /orders` | proven | 9 | 0 | 97 of 109 |
| `GET /orders` | proven | 6 | 0 | 62 of 72 |
| `GET /orders/:id` | proven | 8 | 0 | 71 of 81 |
| `POST /orders/:id/cancel` | proven | 8 | 0 | 105 of 118 |
| `(any other request)` | proven | 42 | 0 | 67 of 81 |

## Speed

Reading requests from 16 clients for 5 seconds each, on one computer and through Ferry's relay. Compare the two columns and nothing else.

| | Old | New |
|---|---|---|
| Requests per second | 6505 | 9628 |
| 95% are faster than | 3.5ms | 2.6ms |
| Most memory used | 39 MB | 41 MB |
| Failed | 0 | 0 |

## Remarks about the old service, such as suspected bugs

The new service repeats them unless it says otherwise here.

- Known difference: the old service also reads bodies compressed with br or zstd, or written in UTF-7 or UTF-32. The new one answers 415.

## Mistakes that no request noticed

Some make no difference. For the others, add a request.

- auth.go:25  one more than 0
- auth.go:32  one more than 4
- routes.go:92  leave out the condition: err != nil
- web.go:89  leave out the condition: len(r.TransferEncoding) == 0
- web.go:89  one more than 0
- web.go:89  another text than ""
- routes.go:55  leave out the condition: t.method != http.MethodGet
- routes.go:56  another text than ""
- validate.go:43  leave out the condition: ok
- validate.go:89  another text than ""
- web.go:93  leave out the condition: err != nil
- web.go:106  >= in place of >: r.ContentLength > maxBody
- web.go:124  >= in place of >: len(b) > maxBody
- web.go:134  another text than " \t\r\n"
- web.go:159  leave out: x[i] = floats(x[i])
- web.go:162  one more than 64
- web.go:184  >= in place of >: len(b) > 1
- auth.go:178  one more than 1
- auth.go:178  one more than 100
- auth.go:191  leave out the condition: err != nil
- routes.go:66  another text than ""
- auth.go:92  another text than "function"
- auth.go:102  leave out the condition: !ok
- auth.go:102  > in place of >=: now >= n
- auth.go:109  leave out: id = s
- auth.go:115  leave out: id = string(b)
- products.go:35  one more than 64
- products.go:49  another text than "1"
- products.go:50  another text than "10"
- products.go:51  another text than ""
- web.go:195  another text than ""
- web.go:196  leave out: continue
- web.go:210  one more than 8
- web.go:218  another text than "\uFFFD"
- web.go:239  one more than 64
- web.go:240  leave out the condition: err != nil && !math.IsInf(n, 0)
- web.go:240  leave out the condition: !math.IsInf(n, 0)
- web.go:240  one more than 0
- routes.go:60  another text than ""
- products.go:116  another text than "stock"
- products.go:119  one more than 1
- products.go:140  another text than "price"
- products.go:140  another text than "stock"
- products.go:140  another text than "tags"
- validate.go:61  <= in place of <: math.Abs(c-round(c)) < 1e-6
- validate.go:72  leave out the condition: !ok
- validate.go:93  leave out: continue
- web.go:262  one more than 64
- web.go:113  another text than "deflate"

## New code that no request ran

Mostly handling of rare errors. Review it by hand.

- auth.go:26
- auth.go:43
- auth.go:97
- web.go:114
- web.go:175

## Old code that no request ran, accepted for a reason

- src/auth.ts:9 `throw new Error("JWT_SECRET is required");`: start, stop, a default setting or a broken connection
- src/db.ts:4 `(e) => console.error(JSON.stringify({ level: "error", msg: e.message }))`: start, stop, a default setting or a broken connection
- src/db.ts:15 `(x) => { broken = x; }`: start, stop, a default setting or a broken connection
- src/server.ts:174 `?? 3000`: start, stop, a default setting or a broken connection
- src/server.ts:175 `() => server.close(() => db_1.pool.end().then(() => process.exit(0)))`: start, stop, a default setting or a broken connection

## SQL that is put together from parts

Check by hand that nothing a client sends ends up in the text.

- products.go:69
- products.go:78
- products.go:162

## About migration.json

- Fill in the two addresses.

39 deliberate mistakes weren't possible, because the compiler refused them.

## Tests

`service_test.go` repeats 360 made-up requests with the old service's answers. Recorded requests are left out, because they can hold personal data. It needs an empty database:

```bash
JWT_SECRET='only-for-tests-0123456789abcdef' TEST_DATABASE_URL=postgres://... go test ./...
```
