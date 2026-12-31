# Result of the conversion

Written by Ferry on 2026-12-30, for code with fingerprint `a12b37b02cc3`. It is out of date as soon as the code changes.

**10 proven, 1 not proven, 2 not converted.**

Proven means: every recorded request got the same answer and changed the same rows, the requests notice at least 80% of the mistakes that Ferry put into the code on purpose, and no other check found anything. It is strong evidence and not a mathematical proof. Behaviour that no request triggers can still differ, so move traffic with the comparison on, starting at 1%.

| Route | Result | Requests | Hidden | Mistakes noticed |
|---|---|---|---|---|
| `GET /accounts/:id(\d+)` | proven | 15 | 0 | 143 of 158 |
| `PATCH /accounts/:id(\d+)` | proven | 33 | 0 | 185 of 207 |
| `POST /shorten` | proven | 110 | 0 | 276 of 314 |
| `POST /password` | proven | 37 | 0 | 237 of 273 |
| `GET /search` | proven | 146 | 0 | 206 of 252 |
| `POST /price` | proven | 61 | 0 | 239 of 278 |
| `GET /hello` | proven | 86 | 0 | 220 of 261 |
| `GET /votes` | not proven | 5 | 0 | 65 of 90 |
| `POST /votes/:option` | proven | 27 | 0 | 83 of 96 |
| `GET /dates/:day` | not converted | 15 | 0 | |
| `GET /go` | proven | 26 | 0 | 210 of 246 |
| `POST /formula` | not converted | 3 | 0 | |
| `(any other request)` | proven | 31 | 0 | 133 of 151 |

## Why `GET /votes` isn't proven

- its requests noticed only 65 of 90 deliberate mistakes; add more requests

## Why `GET /dates/:day` isn't proven

- not converted: new Date accepts texts by rules that only V8 defines

## Why `POST /formula` isn't proven

- not converted: runs JavaScript that the client sends

## Speed

Reading requests from 16 clients for 5 seconds each, on one computer and through Ferry's relay. Compare the two columns and nothing else.

| | Old | New |
|---|---|---|
| Requests per second | 11716 | 14365 |
| 95% are faster than | 2.3ms | 1.6ms |
| Most memory used | 31 MB | 11 MB |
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

## Mistakes that no request noticed

Some make no difference. For the others, add a request.

- qs.go:43  one more than 1
- qs.go:88  another text than "%5b"
- qs.go:88  another text than "%5d"
- qs.go:88  another text than "]"
- qs.go:93  one more than 0
- qs.go:181  leave out the condition: err == nil
- qs.go:258  leave out the condition: err == nil
- web.go:61  another text than "&#34;"
- web.go:61  another text than "&quot;"
- web.go:72  another text than `[^!#$%&'()*+,\-./0-9:;=?@A-Z\[\]_a-z~]|%[^0-9A-Fa-f]|%[0-9A-Fa-f][^0-...
- web.go:94  leave out: r.body = map[string]any{}
- web.go:95  leave out the condition: len(r.TransferEncoding) == 0
- web.go:95  one more than 0
- web.go:95  another text than ""
- web.go:314  leave out the condition: err != nil
- handlers.go:122  leave out the condition: err != nil
- handlers.go:126  another text than `\`
- handlers.go:126  another text than `\\`
- js.go:55  one more than 1
- web.go:99  leave out the condition: kind != "application/json" && kind != "application/x-www-form-urlencod...
- web.go:106  leave out the condition: !strings.HasPrefix(charset, "utf-")
- web.go:140  another text than " \t\r\n"
- web.go:179  one more than 64
- js.go:88  another text than ""
- js.go:120  another text than ""
- js.go:127  leave out the condition: s[0] == '0'
- js.go:127  >= in place of >: len(s) > 2
- js.go:138  one more than 64
- js.go:168  < in place of <=: r <= 0x200A
- js.go:185  one more than 1
- js.go:216  one more than 16
- qs.go:36  one more than 1
- qs.go:93  leave out the condition: b+1 != pos
- qs.go:93  > in place of >=: b >= 0
- qs.go:93  one more than 1
- qs.go:143  leave out the condition: open >= 0
- qs.go:144  one more than 1
- qs.go:145  one more than 0
- qs.go:155  <= in place of <: end < 0
- qs.go:155  one more than 0
- qs.go:178  leave out the condition: s[len(s)-1] == ']'
- web.go:209  leave out the condition: raw[0] == '"'
- web.go:209  >= in place of >: len(raw) > 1
- web.go:209  one more than 1
- handlers.go:171  < in place of <=: c <= to
- js.go:65  another text than "null"
- js.go:67  another text than "undefined"
- qs.go:145  <= in place of <: end < 0
- js.go:123  one more than 1
- js.go:125  one more than 1
- js.go:127  another text than "xXoObB"
- js.go:129  > in place of >=: n.Sign() >= 0
- js.go:129  one more than 0
- js.go:129  another text than "+_"
- qs.go:102  leave out: old.set(old.length, value)
- qs.go:181  leave out the condition: name != s
- qs.go:215  leave out: l.conflict = 1
- qs.go:209  > in place of >=: t.conflict >= 0
- qs.go:209  one more than 0
- qs.go:215  one more than 1
- qs.go:223  one more than 1
- qs.go:235  leave out the condition: container(from.at[i])
- qs.go:249  > in place of >=: into.conflict >= 0
- qs.go:249  one more than 0
- qs.go:258  leave out the condition: strconv.Itoa(n) == k
- qs.go:258  > in place of >=: out.conflict >= 0
- qs.go:258  one more than 0
- js.go:144  > in place of >=: math.Abs(x) >= 1e21
- web.go:222  another text than ", "
- web.go:232  one more than 1
- web.go:240  one more than 0
- web.go:242  leave out: fit += 4
- web.go:242  one more than 4
- web.go:247  one more than 2
- web.go:254  >= in place of >: q > c.q
- web.go:254  leave out the condition: at > c.at
- web.go:263  another text than ""
- web.go:279  another text than ""
- web.go:285  leave out the condition: v[0] == '"'
- web.go:285  >= in place of >: len(v) > 1
- web.go:285  one more than 1
- web.go:289  one more than 64
- web.go:292  leave out the condition: plain
- web.go:302  leave out: quoted = !quoted
- handlers.go:276  leave out: v = slices.Clone(v)
- handlers.go:277  leave out: slices.SortStableFunc(v, func(a, b struct { option string n int }) int...
- handlers.go:271  one more than 10
- handlers.go:271  one more than 32
- handlers.go:271  leave out the condition: strconv.FormatUint(n, 10) == s
- handlers.go:271  leave out the condition: err == nil
- handlers.go:271  leave out the condition: n < math.MaxUint32
- handlers.go:271  <= in place of <: n < math.MaxUint32
- handlers.go:283  <= in place of <: x < y
- handlers.go:284  one more than 1
- handlers.go:285  >= in place of >: x > y
- handlers.go:286  one more than 1
- handlers.go:288  one more than 0
- handlers.go:324  leave out: slices.SortFunc(all, func(a, b struct { option string n int }) int { i...
- handlers.go:328  turn the condition around: a.n != b.n
- web.go:315  another text than ""

## New code that no request ran

Mostly handling of rare errors. Review it by hand.

- js.go:53
- js.go:82
- web.go:79
- web.go:80
- web.go:82
- web.go:254

## Old code that no request ran, accepted for a reason

- app.js:98 `|| 3000`: start, stop, a default setting or a broken connection

## About migration.json

- Fill in the two addresses.
- Some requests stay on the old service, so keep it running. The database can't move until everything has moved.

44 deliberate mistakes weren't possible, because the compiler refused them.

## Tests

`service_test.go` repeats 564 made-up requests with the old service's answers. Recorded requests are left out, because they can hold personal data. It needs an empty database:

```bash
TEST_DATABASE_URL=postgres://... go test ./...
```
