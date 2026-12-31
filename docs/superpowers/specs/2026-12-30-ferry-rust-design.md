# Rust as a second target: design

Status: approved on 2026-12-30. Step 7 of the [converter design](2026-12-30-ferry-converter-design.md).

## 1. Goal

`ferry convert start DIR -target rust` leads to a Rust service, proven in the same way as a
Go one. Without `-target` the result is Go, as today.

**The proof stays as strict:** the old service is the judge, every recorded answer and
database change must match, and a route's own requests must notice at least 80% of the
deliberate mistakes.

Not included: other source languages, other databases, converting Ferry's Go services to
Rust, file uploads, streaming, WebSockets.

## 2. What changes

Recording, sandbox, comparing, unseen requests, reports and Stage 1 don't depend on the new
language and stay as they are. The `target` package becomes an interface with two
implementations:

| Part | Go today | Rust |
|---|---|---|
| Starting point | net/http, pgx | axum, tokio-postgres with a connection pool, TLS through rustls |
| Allowed packages | A fixed list with go.sum | A fixed list with Cargo.lock |
| Build | `go vet`, `go build` | `cargo build --locked --offline` |
| Lint | golangci-lint with security rules | clippy, warnings are errors; no `unwrap`, `expect` or `panic!` outside tests |
| Known vulnerabilities | govulncheck | cargo-audit with the RustSec list |
| Data races | Race detector | `unsafe` is forbidden in the service's code, so the compiler rules them out |
| Parallel requests | Compared for crashes, memory and a clean stop | The same |
| Delivered tests, Dockerfile | Go test, small image | Rust test, small image |

A few places outside `target` also know about Go: the task text, the reading of compiler
messages and crash logs, and the search for comments that switch off lint rules. They move
behind the interface first, and all Go samples must still pass before any Rust is added.

The forbidden `unsafe` covers the service's own code, not the packages it uses. Neither
language's check finds mistakes in the order of database changes; that is the same limit as
today.

## 3. Deliberate mistakes in Rust

This is the hard part. For Go, Ferry reads the code with Go's own parser, puts in all
mistakes at once, each behind a switch, and drops those the compiler refuses.

For Rust, a small helper program finds the places with the `syn` parser. It is part of
Ferry, and is built and run inside the sandbox. Ferry then inserts the switches and reads the
compiler's messages as it does for Go. The kinds of mistakes are the same: another
comparison, a condition left out, another text or number, a statement left out. Rust has two
places for conditions that Go doesn't, so there are two more kinds: a case of a `match` left
out, and an `if let` skipped.

Rust's compiler is stricter, so it may refuse more of them. That could make a proof look
better than it is, so there are two rules:

- The report shows how many mistakes were refused.
- If more than half of a route's mistakes are refused, the route is **not proven**.

**Alternatives:** cargo-mutants builds the program again for every mistake. With hundreds of
mistakes per service that takes too long. Searching with text patterns instead of a
parser would miss places and break code.

## 4. Known traps for the guide

- `serde_json` writes `1.0` where JavaScript writes `1`, and `1e21` where it writes `1e+21`.
- It sorts object keys unless told not to.
- `len()` counts bytes, JavaScript counts UTF-16 units.
- The `regex` package has no look-ahead or back-references.
- tokio-postgres checks a parameter's type before sending it. PostgreSQL then never gives
  the error that the old service passed on. Values have to be sent as text.
- A missing field and `null` both become `None`.
- A panic ends only one request's task, so it must be turned into an answer of 500.

## 5. Samples and tests

Three existing old services are converted to Rust: **Orders** (simple, and used for the full
move in Stage 1), **Shop** (sign-in, validation, transactions) and **Traps** (JavaScript's
oddities). Their recorded and unseen requests exist already, so the results can be compared
with Go directly. The other three would mainly test the reading of old frameworks, which
doesn't depend on the target.

- Unseen requests are used only after a sample matches, and first-run mistakes are reported.
- Tests for the helper: each kind of mistake is found, builds, and is noticed.
- Prepared answers for CI: correct, planted mistakes, doesn't build, harmful.
- The end-to-end move of Orders also runs with the Rust version.
- The old Go samples are proven again, because shared code changes.

## 6. Build order

1. **Trial:** the helper on a small Rust version of Orders. If more than half of the mistakes
   are refused, or a build with all mistakes takes over 10 minutes, work stops there and you
   get the numbers and options.
2. The interface, with Go unchanged in results.
3. The Rust target, with lint, vulnerability check, tests and Dockerfile.
4. Orders, then Shop, then Traps.
5. Documentation, all tests, final report.

## 7. What approval covers

- **Downloads, only into Docker:** the official `rust` image (about 280 MB compressed), Rust
  packages from crates.io, clippy if the image lacks it, cargo-audit and the RustSec list.
  Nothing is installed on the Mac itself, which has no Rust today.
- **Cost:** no paid API, account or key.
- **Time:** Rust compiles more slowly than Go, so proofs will probably take longer. The trial
  measures it.

## 8. Risks

| Risk | What happens |
|---|---|
| Rust refuses too many deliberate mistakes | Found by the trial, before the rest is built |
| Builds need more than the sandbox's 2 GB of memory | The limit is raised for builds only; the service keeps its own |
| axum's HTTP layer answers odd requests by itself | Reported as a difference, or listed as a known limit |
| Some routes stay unproven | The report says so, as for Traps in Go (10 of 13) |

## 9. What turned out differently

- Cargo decides by date what to build again, and all files in the sandbox have the same date.
  It once used an old program for new code. Ferry now makes cargo forget the service before
  every build, and a test checks that the newest source is what runs.
- Three packages of the first draft had findings of cargo-audit (`rsa` and `crypto-bigint`,
  used for tokens, and `chrono`). Tokens now use `aws-lc-rs`, and dates use `jiff`.
- The starting point has a file with what JavaScript does and Rust doesn't: `js.rs`.
- JSON nested 1,000 levels deep needs up to 1.5 MB of a thread's 2 MB stack, and more in a
  debug build, which crashed. Threads now get 8 MB.
- The delivered Rust test first sent some requests differently from Ferry (a raw `\` in an
  address, no `Content-Length` for an empty body). The converted services were right. A test
  now runs the delivered tests of all three samples.
- axum's HTTP layer refuses some addresses that Node accepts, as section 8 expected. It
  can't be changed, so it is listed as a known limit in the guide.
