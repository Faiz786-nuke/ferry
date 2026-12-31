# Result of the conversion

Written by Ferry on 2026-12-30, for code with fingerprint `2f249d13ee64`. It is out of date as soon as the code changes.

**7 proven, 0 not proven, 0 not converted.**

Proven means: every recorded request got the same answer and changed the same rows, the requests notice at least 80% of the mistakes that Ferry put into the code on purpose, and no other check found anything. It is strong evidence and not a mathematical proof. Behaviour that no request triggers can still differ, so move traffic with the comparison on, starting at 1%.

| Route | Result | Requests | Hidden | Mistakes noticed |
|---|---|---|---|---|
| `GET /links/:id` | proven | 95 | 0 | 371 of 440 |
| `DELETE /links/:id` | proven | 138 | 0 | 347 of 410 |
| `GET /health` | proven | 2 | 0 | 74 of 85 |
| `GET /links` | proven | 166 | 0 | 359 of 429 |
| `POST /links` | proven | 244 | 0 | 493 of 579 |
| `GET /go/:code` | proven | 34 | 0 | 133 of 163 |
| `(any other request)` | proven | 132 | 0 | 403 of 477 |

## Speed

Reading requests from 16 clients for 5 seconds each, on one computer and through Ferry's relay. Compare the two columns and nothing else.

| | Old | New |
|---|---|---|
| Requests per second | 3763 | 8010 |
| 95% are faster than | 6.5ms | 3.2ms |
| Most memory used | 43 MB | 11 MB |
| Failed | 0 | 0 |

## Remarks about the old service, such as suspected bugs

The new service repeats them unless it says otherwise here.

- If the database server can't be reached at all, the old service shows its address to the client. The new one says only that the database can't be reached.

## Mistakes that no request noticed

Some make no difference. For the others, add a request.

- ajv.go:47  another text than "type"
- ajv.go:74  leave out the condition: !math.IsInf(x, 0)
- ajv.go:74  leave out the condition: x == math.Trunc(x)
- ajv.go:74  one more than 0
- ajv.go:92  another text than "object"
- ajv.go:95  leave out the condition: ok
- ajv.go:139  leave out the condition: math.IsInf(f, 0)
- ajv.go:139  one more than 0
- ajv.go:156  one more than 0
- ajv.go:165  another text than "maximum"
- ajv.go:166  leave out the condition: s.min != nil
- ajv.go:167  another text than "minimum"
- ajv.go:221  <= in place of <: len(o.keys) < s.fewest
- fastify.go:72  leave out the condition: r.Method == http.MethodGet
- fastify.go:72  leave out the condition: r.Method == http.MethodHead
- fastify.go:142  leave out the condition: !both
- fastify.go:142  another text than ""
- fastify.go:143  leave out: continue
- fastify.go:178  leave out the condition: err != nil
- fastify.go:185  >= in place of >: r > 0x7f
- js.go:40  leave out the condition: r == utf8.RuneError
- js.go:124  another text than " \t\r\n"
- js.go:238  leave out the condition: p.pos < len(p.s)
- js.go:257  one more than 64
- js.go:285  another text than `"\/bfnrt`
- js.go:286  another text than "\"\\/\b\f\n\r\t"
- js.go:323  one more than 8
- js.go:339  >= in place of >: x > 0
- js.go:343  one more than 1
- js.go:344  one more than 1
- js.go:344  another text than "e+0"
- js.go:344  another text than "e+"
- js.go:346  one more than 1
- js.go:352  another text than "\t\n\v\f\r \u00a0\u1680\u2028\u2029\u202f\u205f\u3000\ufeff"
- js.go:358  one more than 1
- js.go:360  one more than 1
- js.go:361  another text than "xXoObB"
- js.go:365  another text than "0123456789abcdef"
- js.go:366  <= in place of <: d < 0
- js.go:373  another text than "0123456789.eE+-"
- js.go:376  one more than 64
- js.go:397  leave out the condition: math.IsInf(x, 0)
- js.go:397  leave out the condition: math.IsNaN(x)
- js.go:397  one more than 0
- js.go:405  another text than "\"\\\b\f\n\r\t"
- js.go:408  <= in place of <: r < 0x20
- links.go:68  leave out the condition: !errors.As(err, &away)
- links.go:123  another text than ""
- links.go:145  leave out the condition: n != "0"
- links.go:145  another text than "0"
- routes.go:37  another text than ""
- routes.go:47  leave out the condition: strings.Count(path, "/") != 2
- routes.go:47  leave out the condition: err != nil
- routes.go:47  leave out the condition: strings.Contains(path[min(len(dir)+2, len(path)):], "/")
- routes.go:47  one more than 2
- routes.go:47  another text than "/"
- routes.go:48  another text than ""
- routes.go:68  another text than ""
- routes.go:69  another text than "?;#"
- routes.go:69  > in place of >=: i >= 0
- routes.go:69  one more than 0
- routes.go:93  turn the condition around: f.status >= http.StatusInternalServerError
- routes.go:93  > in place of >=: f.status >= http.StatusInternalServerError
- routes.go:134  leave out the condition: path[i] == '%'
- routes.go:134  leave out the condition: i+2 < len(path)
- routes.go:134  one more than 2
- routes.go:135  leave out the condition: err == nil
- routes.go:135  another text than "%#$&+,/:;=?@"
- fastify.go:76  leave out the condition: r.ContentLength == 0
- fastify.go:76  leave out the condition: r.Header.Get("Content-Length") == ""
- fastify.go:76  another text than "Content-Length"
- fastify.go:79  another text than ""
- fastify.go:91  leave out the condition: r.ContentLength > most
- fastify.go:91  leave out the condition: int64(len(b)) > most
- fastify.go:98  leave out the condition: r.ContentLength >= 0
- fastify.go:98  > in place of >=: r.ContentLength >= 0
- fastify.go:112  leave out the condition: (protoKey.Match(b) || constructs.Match(b))
- fastify.go:129  leave out the condition: k == "constructor"
- js.go:74  leave out the condition: before[i] == '\r'
- js.go:101  leave out the condition: c == '-'
- js.go:101  leave out the condition: c >= '0' && c <= '9'
- js.go:101  > in place of >=: c >= '0'
- js.go:113  > in place of >=: at >= around
- js.go:116  <= in place of <: at < len(u)-around
- js.go:238  > in place of >=: p.s[p.pos] >= '0'
- js.go:238  < in place of <=: p.s[p.pos] <= '9'
- js.go:250  leave out the condition: p.pos < len(p.s)
- js.go:266  another text than ""
- js.go:274  another text than ""
- js.go:283  another text than ""
- js.go:291  another text than ""
- js.go:296  another text than ""
- js.go:304  another text than ""
- fastify.go:63  another text than `^\s*([\w!#$%&'*+.^|~-]+/[\w!#$%&'*+.^|~-]+)\s*((?:; *[\w!#$%&'*+.^`
- links.go:28  another text than "search"
- routes.go:32  another text than ""
- fastify.go:150  leave out: o.m[k] = append(old, v)
- fastify.go:160  leave out the condition: u != ""
- fastify.go:160  leave out the condition: err == nil
- fastify.go:160  another text than ""
- js.go:40  leave out the condition: n < len(b)
- js.go:341  another text than "NaN"
- ajv.go:148  leave out the condition: v == false
- ajv.go:148  leave out the condition: v == 0.0
- ajv.go:169  another text than "exclusiveMaximum"
- ajv.go:178  another text than "maxLength"
- ajv.go:180  another text than "minLength"
- ajv.go:182  another text than "pattern"
- ajv.go:195  leave out the condition: s.longest != nil
- ajv.go:196  another text than "maxItems"
- ajv.go:204  >= in place of >: i > 0
- ajv.go:207  another text than "uniqueItems"
- ajv.go:226  another text than "required"
- ajv.go:232  leave out: o.remove(k)
- js.go:30  leave out: delete(o.m, k)
- js.go:31  leave out: o.keys = slices.DeleteFunc(o.keys, func(x string) bool { return x == k...
- js.go:40  <= in place of <: n < len(b)
- js.go:307  leave out: p.pos = back
- links.go:189  another text than `"\ud83d"`
- links.go:192  leave out: v = numberText(x)
- routes.go:39  another text than ""
- links.go:280  another text than ""
- routes.go:55  leave out the condition: dir == "go"
- routes.go:41  turn the condition around: path == "/links"
- routes.go:41  another text than "/links"
- routes.go:42  another text than ""
- routes.go:58  another text than ""

## New code that no request ran

Mostly handling of rare errors. Review it by hand.

- ajv.go:156
- ajv.go:157
- ajv.go:183
- ajv.go:184
- ajv.go:190
- ajv.go:222
- fastify.go:95
- fastify.go:190
- fastify.go:191
- js.go:75
- js.go:76
- js.go:100
- js.go:101
- js.go:102
- js.go:238
- js.go:250
- js.go:398
- links.go:151
- links.go:157
- routes.go:65
- routes.go:66
- routes.go:99
- routes.go:103
- routes.go:100
- routes.go:101
- routes.go:134

## Old code that no request ran, accepted for a reason

- server.js:6 `() => {}`: only runs when an idle database connection breaks
- server.js:96 `?? 3000`: the default port, which the sandbox overrides
- server.js:97 `() => app.close().then(() => db.destroy())`: only runs when the service stops

## SQL that is put together from parts

Check by hand that nothing a client sends ends up in the text.

- links.go:135
- links.go:148
- links.go:202
- links.go:216

## Lint findings that the code turned off

- js.go:96  return errors.New("Unexpected end of JSON input") //nolint:staticcheck // the text of the old service
- js.go:120  return fmt.Errorf(`Unexpected token '%s', %s"%s"%s is not valid JSON`, token, before, string(utf16.Decode(u[from:to])), after) //nolint:staticcheck // the text of the old service

## About migration.json

- Fill in the two addresses.

30 deliberate mistakes weren't possible, because the compiler refused them.

## Tests

`service_test.go` repeats 781 made-up requests with the old service's answers. Recorded requests are left out, because they can hold personal data. It needs an empty database:

```bash
TEST_DATABASE_URL=postgres://... go test ./...
```
