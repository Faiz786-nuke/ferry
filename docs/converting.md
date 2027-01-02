# Converting a Node.js service to Go or Rust

Ferry prepares the work and judges the result. The new code in between is written by
you or by a coding assistant you already use, such as Claude Code. Ferry has no AI
inside, needs no account or API key, and sends nothing anywhere.

The old service is the judge: expected answers come only from running it. A bug in
the old service is repeated in the new one, and belongs in the report.

You need Docker, about 4 GB of free memory for it, and these images (2.4 GB):

```bash
for i in golang:1.27-alpine node:24-alpine postgres:17-alpine zricethezav/gitleaks:v8.30.1 golangci/golangci-lint:v2.16.0; do docker pull $i; done
```

For Rust, also get `rust:1.101-slim-bookworm`, and allow 6 GB of memory and about 5 GB of
disk space in Docker. You don't need Go or
Rust on your computer: everything is built in Docker. The first Rust build also downloads the
packages, clippy and cargo-audit into Docker, which takes a few minutes.

## What it supports

JSON over HTTP, in JavaScript or TypeScript, with PostgreSQL. `ferry convert check` says
what it finds.

| | Supported | Tested with |
|---|---|---|
| Framework | Express, Fastify, NestJS (on Express or Fastify), plain `node:http` | Express 4 and 5, Fastify 4 and 5, NestJS 11 and 12 |
| Database package | `pg`, Knex, Drizzle on `pg`, Prisma with `@prisma/adapter-pg` | Knex 3, Drizzle 0.x, Prisma 7 |

It doesn't support Koa, Hapi, Hono, TypeORM, Sequelize, Prisma without that adapter, other
databases, file uploads, streaming or WebSockets. With `postgres.js` the comparison works,
but the tasks don't show the SQL. A route that calls another service
fails in the sandbox, which has no internet, so it can't be proven.

### Go or Rust

`ferry convert start` prepares a Go service. Add `-target rust` for a Rust one, with axum and
tokio-postgres. The old service, the requests and the rules for "proven" are the same.

| | Go | Rust |
|---|---|---|
| Rules out data races with | the race detector, on the requests it sees | the compiler: `unsafe` is forbidden in the service's own code |
| Linter, vulnerability check | golangci-lint, govulncheck | clippy, cargo-audit |
| Deliberate mistakes the compiler refuses | Left out | Left out and counted: if they are more than half for a route, it isn't proven |
| Raw `<` or `>` in an address, `"` in a query, or a backtick in a path | Works as before | The HTTP package answers 400 before the service sees the request |

**Choose Go if clients send such raw characters**, for example filters like `?price[>]=5`. Browsers
encode them, but other programs may not.

Both can be made from one old service: the second one gets its own folder and state.

## Settings

Put `ferry-convert.json` next to `package.json`. Everything in it is optional.

```json
{
  "start": ["node", "dist/server.js"],
  "build": "build",
  "schema": "schema.sql",
  "env": { "JWT_SECRET": "a value for tests only" }
}
```

`schema` creates the tables and may add starting rows. `routes` lists the routes of a
service without Express; see [the orders sample](../examples/orders-node/ferry-convert.json).

## Steps

| Command | Does |
|---|---|
| `ferry convert check DIR` | Says what is supported, and lists files that may hold secrets |
| `ferry convert start DIR -out NEW -requests recorded.jsonl` | Runs the old service, learns how it behaves, and prepares the new folder. `-target rust` for Rust |
| `ferry convert next` | Prints the next task |
| `ferry convert try` | Builds the new service, compares it and shows the first differences |
| `ferry convert prove` | Runs every check and writes `REPORT.md` and `code.json` |

Run `next`, write the code, run `try`, and repeat until `next` has nothing left. With
an assistant, ask it to "convert this service with Ferry"; `ferry convert next` tells
it the rest.

`ferry convert skip` leaves a route on the old service, `accept` records why some old
code can't be reached (say it again to correct the reason), `add` adds requests, and `note` keeps a remark for the report.
After a new remark, `report` writes the files again without a new proof.

`code.json` holds the old and the new code of each route. `ferry code MIGRATION_ID code.json`
shows them side by side in the **Code** tab of the dashboard. It contains source code, so save it
only where everybody in the project may read that. Lines that may hold a secret are left out.

**An assistant uses the plan it is signed in to.** Claude Code bills an API account
instead if `ANTHROPIC_API_KEY` is set, so `next` stops when it sees that variable.

### Requests

The result is only as good as the requests. Record real ones by putting `ferry-proxy` in
front of the old service with `FERRY_RECORD_FILE` set, and pass that file with
`-requests`. Their values are never printed, and one in five per route is hidden until the
end. Write more by hand for rare cases and pass them with `-examples`. Those are shown, so
don't put personal data in them.

One request is one line. `{{2.body.token}}` takes a value from the second answer:

```json
{"method": "GET", "path": "/me", "header": {"Authorization": "Bearer {{2.body.token}}"}}
```

## What "proven" means

- Every request gets the same status, body and important headers, and changes the same rows.
- Every line of the route's old code ran, or the gap was accepted for a reason. Read those
  reasons in the report: an assistant can write them too.
- At least 80% of the small mistakes that Ferry puts into the new code are noticed.
- The checks for data races, risky code and known vulnerabilities find nothing, and errors are
  handled the same way while the database is down.

It is strong evidence and not a mathematical proof. The samples were tried with requests
that were made afterwards and never shown while the code was written:

| Unseen requests | Different answers |
|---|---|
| 826 written by hand to find mistakes | **14**, in code that had matched every request until then |
| 612 made by changing the examples at random, after those 14 were fixed | 0 |

That was Orders, Shop and Traps. Ten of the 14 needed a token signed with the service's own
secret, or a price such as `1e400`. The others were rare too, but they were real differences.

Links, Tickets and Library, in the order it happened:

| Unseen requests | Mistakes found |
|---|---|
| 820 written by hand to find mistakes | **8** |
| 951 random changes | **1** |
| 951 other random changes, after those 9 were fixed | **1** |
| 3,783 other random changes, after the proof below was reached | 0 |

These mistakes were in code that had matched every request until then. Most routes were *not*
proven at first either, because their requests noticed only about 75% of the deliberate mistakes.
Fixing that brought seven more differences to light, such as the wording of a JSON error and
an answer that showed the database's address while it was down.

The three Rust versions got the same unseen requests, and new random ones:

| Unseen requests to the Rust versions | Different answers |
|---|---|
| 1,438 that the Go versions had got before | 1: Traps answers 400 to `/search?a[>=]=1`, the known limit of the HTTP package |
| 3,306 new random changes | 0 |

Don't read that as Rust being safer. The author already knew what had gone wrong in Go.

So move traffic with the comparison on, starting at 1%. `prove` writes the
`migration.json` for that. Routes that aren't converted stay on the old service.

Known limits:

- ETags, the order of the keys in a JSON object, and the order in which parallel requests
  finish aren't compared.
- A path such as `/%zz` can't be compared: Go's HTTP server answers it with 400 before
  any route runs.
- If the old service crashes when its database fails, the new one can't be compared at
  that point. It then only has to keep answering and recover.
- The number of database connections (`MaxConns` in `main.go`, `POOL_SIZE` in `src/main.rs`) isn't checked. Compare it
  with the old service's pool size yourself.
- Example requests are never hidden, because the author has seen them.

## Results so far

"Any other request" counts as a route, because unknown paths need an answer too.

| Sample | Routes | Proven | Stays on the old service |
|---|---|---|---|
| [Orders](../examples/orders-converted/REPORT.md), `node:http` | 6 | 6 | |
| [Shop](../examples/shop-converted/REPORT.md), Express 5, TypeScript, sign-in | 17 | 17 | |
| [Links](../examples/links-converted/REPORT.md), Fastify 4, Knex | 7 | 7 | |
| [Tickets](../examples/tickets-converted/REPORT.md), Fastify 5, Drizzle, TypeScript | 10 | 10 | |
| [Library](../examples/library-converted/REPORT.md), NestJS 12, Prisma 7, TypeScript | 10 | 10 | |
| [Traps](../examples/traps-converted/REPORT.md), Express 4, written to be hard | 13 | 10 | 3: one runs JavaScript from the client, one depends on V8's own date rules, and one shows its result only through the order of JSON keys |

Three of them were also converted to Rust, with the same recorded requests:

| Sample in Rust | Routes | Proven | Stays on the old service |
|---|---|---|---|
| [Orders](../examples/orders-rust/REPORT.md) | 6 | 6 | |
| [Shop](../examples/shop-rust/REPORT.md) | 17 | 16 | 1: unknown addresses, because one recorded request has a raw `<` in its query |
| [Traps](../examples/traps-rust/REPORT.md) | 13 | 10 | The same 3 as in Go |

Rust's compiler refused only one of the deliberate mistakes, in Traps.

The new services were at least as fast in every load test. How much faster isn't clear:
the tests last five seconds, and the old Shop alone varied between 7,300 and 12,100
requests per second from one run to the next.
Orders and Traps needed about a third of the memory, and the three newer samples a ninth to
a quarter. The Shop needed as much as before, because signing in uses most of it. In
Rust, Orders and Traps needed 7 MB, in Go 13 and 11. The speed of Go and Rust was too close to
call a winner. Known
differences are listed in the reports, such as request encodings that hardly any client uses.

The old Links service has known vulnerabilities, because Fastify 4 gets no more fixes. It is
there as an example of what to move away from: don't put it on the internet.

All six, and the three in Rust, were converted by Claude Code, in the session that built
Ferry. The Rust versions were written with the Go versions at hand, so they say little about
how hard a first conversion to Rust is. The
samples and the converter have the same author, so expect less on code that Ferry has
never seen. That hasn't been measured.

## Files

The state of a conversion is kept outside both projects, in your user configuration
folder (or `FERRY_CONVERT_HOME`), readable only by you. It holds the recorded
requests. Delete the folder when you're done.
