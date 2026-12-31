# Result of the conversion

Written by Ferry on 2026-12-30, for code with fingerprint `70a6cb18e80f`. It is out of date as soon as the code changes.

**10 proven, 0 not proven, 0 not converted.**

Proven means: every recorded request got the same answer and changed the same rows, the requests notice at least 80% of the mistakes that Ferry put into the code on purpose, and no other check found anything. It is strong evidence and not a mathematical proof. Behaviour that no request triggers can still differ, so move traffic with the comparison on, starting at 1%.

| Route | Result | Requests | Hidden | Mistakes noticed |
|---|---|---|---|---|
| `GET /health` | proven | 6 | 0 | 110 of 110 |
| `GET /api/books` | proven | 175 | 0 | 179 of 193 |
| `GET /api/books/:id` | proven | 105 | 0 | 147 of 164 |
| `POST /api/books` | proven | 469 | 0 | 602 of 686 |
| `PATCH /api/books/:id` | proven | 307 | 0 | 489 of 582 |
| `DELETE /api/books/:id` | proven | 157 | 0 | 329 of 376 |
| `GET /api/loans` | proven | 19 | 0 | 56 of 56 |
| `POST /api/loans` | proven | 145 | 0 | 346 of 388 |
| `POST /api/loans/:id/return` | proven | 154 | 0 | 329 of 377 |
| `(any other request)` | proven | 227 | 0 | 240 of 266 |

## Speed

Reading requests from 16 clients for 5 seconds each, on one computer and through Ferry's relay. Compare the two columns and nothing else.

| | Old | New |
|---|---|---|
| Requests per second | 704 | 6063 |
| 95% are faster than | 59.3ms | 4.4ms |
| Most memory used | 93 MB | 12 MB |
| Failed | 0 | 0 |

## Remarks about the old service, such as suspected bugs

The new service repeats them unless it says otherwise here.

- Request bodies compressed with Brotli, and bodies in unusual character sets such as UTF-7, get 415 instead of being read. gzip and deflate work.

## Mistakes that no request noticed

Some make no difference. For the others, add a request.

- books.go:142  another text than ""
- js.go:33  leave out the condition: r == utf8.RuneError
- js.go:339  another text than "\t\n\v\f\r \u00a0\u1680\u2028\u2029\u202f\u205f\u3000\ufeff"
- js.go:344  leave out the condition: s == "+Infinity"
- js.go:344  another text than "+Infinity"
- js.go:345  one more than 1
- js.go:346  another text than "-Infinity"
- js.go:347  one more than 1
- js.go:348  leave out the condition: strings.IndexByte("xXoObB", s[1]) >= 0
- js.go:348  another text than "xXoObB"
- js.go:352  another text than "0123456789abcdef"
- js.go:353  <= in place of <: d < 0
- js.go:360  another text than "0123456789.eE+-"
- js.go:363  one more than 64
- books.go:66  one more than 0
- books.go:67  <= in place of <: x < math.MinInt32
- books.go:119  turn the condition around: err != nil
- js.go:66  leave out the condition: before[i] == '\r'
- books.go:207  one more than 0
- js.go:21  turn the condition around: !ok
- js.go:22  leave out: o.keys = append(o.keys, k)
- js.go:93  leave out the condition: c == '-'
- js.go:93  leave out the condition: c >= '0' && c <= '9'
- js.go:93  > in place of >=: c >= '0'
- js.go:96  another text than "NaN"
- js.go:96  another text than "Infinity"
- js.go:96  another text than "undefined"
- js.go:105  > in place of >=: at >= around
- js.go:108  <= in place of <: at < len(u)-around
- js.go:205  leave out the condition: p.pos >= len(p.s)
- js.go:226  leave out the condition: p.pos < len(p.s)
- js.go:229  leave out the condition: p.pos < len(p.s)
- js.go:229  > in place of >=: p.s[p.pos] >= '0'
- js.go:229  < in place of <=: p.s[p.pos] <= '9'
- js.go:241  leave out the condition: p.pos < len(p.s)
- js.go:248  one more than 64
- js.go:257  another text than ""
- js.go:265  another text than ""
- js.go:274  another text than ""
- js.go:277  another text than "\"\\/\b\f\n\r\t"
- js.go:282  another text than ""
- js.go:287  another text than ""
- js.go:294  another text than ""
- js.go:310  one more than 8
- js.go:325  one more than 0
- js.go:329  > in place of >=: math.Abs(x) >= 1e21
- js.go:330  one more than 1
- js.go:331  another text than "e-0"
- js.go:331  another text than "e-"
- js.go:331  one more than 1
- js.go:331  another text than "e+0"
- js.go:331  another text than "e+"
- js.go:333  one more than 1
- qs.go:36  one more than 1
- qs.go:38  leave out: l.set(l.length, x)
- qs.go:47  leave out: l.length = max(l.length, i+1)
- qs.go:47  one more than 1
- qs.go:55  leave out: slices.Sort(out)
- qs.go:79  leave out: out.length = from + l.length
- qs.go:77  leave out: out.at[from+i] = e
- qs.go:88  another text than "%5B"
- qs.go:88  another text than "["
- qs.go:88  another text than "%5b"
- qs.go:88  another text than "%5D"
- qs.go:88  another text than "]"
- qs.go:88  another text than "%5d"
- qs.go:90  one more than 1000
- qs.go:93  leave out the condition: (strings.Contains(part[:pos], "[") || strings.Contains(r, "]="))
- qs.go:93  leave out the condition: b+1 != pos
- qs.go:93  > in place of >=: b >= 0
- qs.go:93  one more than 0
- qs.go:93  one more than 1
- qs.go:93  another text than "["
- qs.go:102  leave out: old.set(old.length, value)
- qs.go:124  leave out: s = strings.ReplaceAll(s, "+", " ")
- qs.go:124  another text than " "
- qs.go:134  <= in place of <: open < 0
- qs.go:134  one more than 0
- qs.go:143  leave out the condition: open >= 0
- qs.go:145  <= in place of <: end < 0
- qs.go:145  one more than 0
- qs.go:155  <= in place of <: end < 0
- qs.go:156  another text than "["
- qs.go:178  leave out the condition: s[len(s)-1] == ']'
- qs.go:181  leave out the condition: err == nil
- qs.go:181  <= in place of <: i < o.arrayLimit
- qs.go:206  leave out: t.set(t.length, source)
- qs.go:215  leave out: l.conflict = 1
- qs.go:209  turn the condition around: t.conflict >= 0
- qs.go:209  one more than 0
- qs.go:215  one more than 1
- qs.go:222  turn the condition around: ok
- qs.go:223  leave out: out.conflict = out.length - 1
- qs.go:223  one more than 1
- qs.go:234  leave out: into.set(i, from.at[i])
- qs.go:235  leave out the condition: container(old)
- qs.go:235  leave out the condition: container(from.at[i])
- qs.go:247  leave out: out.set(strconv.Itoa(i), into.at[i])
- books.go:288  leave out: v = numberText(x)
- loans.go:87  leave out the condition: r.member.level == "basic"

## New code that no request ran

Mostly handling of rare errors. Review it by hand.

- books.go:179
- js.go:67
- js.go:68
- js.go:92
- js.go:93
- js.go:94
- js.go:142
- js.go:205
- js.go:226
- js.go:229
- js.go:241
- js.go:326
- js.go:328
- loans.go:46
- qs.go:168
- qs.go:209
- qs.go:210
- qs.go:211
- qs.go:238
- qs.go:249
- qs.go:250
- qs.go:258
- qs.go:259
- routes.go:57
- routes.go:58
- routes.go:59
- rules.go:149
- rules.go:195
- web.go:53
- web.go:142
- web.go:144
- web.go:200
- web.go:206

## Old code that no request ran, accepted for a reason

- src/common.ts:22 `return res.status(404).json({ message: "Not found" });`: needs a row that another request deletes between the check and the change. The new service answers 404 with its own check
- src/database.ts:10 `async onModuleDestroy() { await this.$disconnect(); }`: only runs when the service stops
- src/main.ts:13 `?? {}`: a default for nested input, which this service doesn't have
- src/main.ts:17 `?? 3000`: the default port, which the sandbox overrides

## SQL that is put together from parts

Check by hand that nothing a client sends ends up in the text.

- books.go:167
- books.go:170
- books.go:247
- books.go:294

## Lint findings that the code turned off

- js.go:88  return errors.New("Unexpected end of JSON input") //nolint:staticcheck // the text of the old service
- js.go:112  return fmt.Errorf(`Unexpected token '%s', %s"%s"%s is not valid JSON`, token, before, string(utf16.Decode(u[from:to])), after) //nolint:staticcheck // the text of the old service

## About migration.json

- Fill in the two addresses.

95 more deliberate mistakes weren't tried, to save time.

37 deliberate mistakes weren't possible, because the compiler refused them.

## Tests

`service_test.go` repeats 1744 made-up requests with the old service's answers. Recorded requests are left out, because they can hold personal data. It needs an empty database:

```bash
TEST_DATABASE_URL=postgres://... go test ./...
```
