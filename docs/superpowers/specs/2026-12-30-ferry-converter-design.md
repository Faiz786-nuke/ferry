# Ferry Stage 2: the converter

Date: 2026-12-30
Status: approved 2026-12-30, then changed the same day: the user wants no API costs, so
Ferry makes no AI requests itself (sections 5, 7, 9 to 12, 14 and 15). Steps 1 to 5
are built. This text was corrected where the result differs from the plan
Builds on: [Stage 1 design](2026-12-30-ferry-design.md), section 11

## 1. Goal

`ferry convert` reads a Node.js service and writes a Go service that behaves the
same, with evidence for each route. Stage 1 then moves traffic to it.

The result is a new folder next to the old service, for a person to review. The
converter never deploys, never moves traffic and never touches a production system.

### Stage 2 is done when

1. The three sample services in section 10 are converted, and every route is either
   proven or clearly listed as not proven. No route is reported as proven while a
   hidden test shows a difference.
2. At least 90% of the sample routes that can be converted are proven without a person
   editing code.
3. The converted orders service passes the Stage 1 end-to-end test: moved under
   load with zero failed requests.
4. Generated code can't reach the internet, the user's files or their credentials.
5. Ferry needs no AI account or key and never makes a paid request.

The results are in [Converting](../../converting.md#results-so-far).

## 2. Main idea: the old service is the judge

An AI model can write code that looks right and is wrong. So the model never
decides whether its own work is correct, and never writes an expected answer.

- **Expected answers come only from running the old service.** The model may suggest
  a request to try. What the correct answer is, the old service says.
- **The test is kept apart from the code.** Recorded requests, comparison rules and
  results are stored outside the project, and Ferry notices if they were changed.
- **Some requests are hidden from it.** One in five per route is kept back and used
  only at the end, to catch code written to pass the visible ones.
- **What wasn't tested is said out loud.** Ferry measures which lines of the old
  service the requests reached. Code that was never reached is listed as not proven.

If the old service has a bug, the new one gets the same bug. That is intended:
moving and fixing at the same time makes every difference ambiguous. Suspected bugs
go in the report.

## 3. What it supports

| | First version | Later | Not planned |
|---|---|---|---|
| Source | JavaScript and TypeScript on Express 4 and 5, or plain `node:http` | Fastify, NestJS (done, step 6) | Frontends, server-rendered pages |
| Database | PostgreSQL through `pg` | Prisma, Drizzle, Knex (done, step 6) | Other databases |
| Target | Go | Rust (done, step 7) | |
| Interface | HTTP with JSON | File uploads, streaming (not started) | gRPC, WebSockets |

Express comes first because it is by far the most used: about 206 million downloads
last week, against 26 million for Fastify and 24 million for NestJS. `pg` had 120
million, Drizzle 59 million and Prisma's client 25 million (npm, December 2026).

`ferry convert check` tells the user what is supported before any AI is used.

Scheduled jobs, queue consumers and calls to other services are found and listed.
Routes that call another service can be converted, but are proven only if the user
provides sample answers for that service, because the sandbox has no internet. Giving
such answers isn't built yet, so these routes stay "not proven".

## 4. How a conversion works

| Step | What happens | AI | Stops if |
|---|---|---|---|
| 1. Prepare | Copy the files Git tracks, leave out secrets, list what the assistant will be given | No | A secret is found and not resolved |
| 2. Baseline | Run the old service in the sandbox and learn how it behaves | No | It doesn't start, or doesn't match itself |
| 3. List routes | Read them from the running router and from the source | Fills gaps | The two lists disagree and a person doesn't settle it |
| 4. Collect requests | Recorded ones, then new ones for unreached code | Suggests requests | |
| 5. Foundation | Settings, logging, errors, database pool, health check, shutdown | Yes | It doesn't build |
| 6. Routes | One at a time: write, build, compare, repair | Yes | See the limits in section 5 |
| 7. Hard checks | Section 6 | Repairs only | |
| 8. Report | A report, tests, a Dockerfile and a Stage 1 migration file | No | |

Each step saves its result, so a stopped run continues where it was.

### The baseline

Three things are learned from the old service before any code is written.

**What changes by itself.** The old service is compared with a second copy of itself.
Fields that differ, such as timestamps and random IDs, can't be compared by value.
They are compared by form instead: same type, same format.

The copies must run at different times. In a trial on the sample service, running both
at the same moment found nothing, because their timestamps were equal to the
millisecond. Starting the second 1.5 seconds later found `created_at` and
`updated_at` on every route that returns them. The baseline is repeated three times
with different delays.

**What the requests reach.** Node.js records which code ran. The 31 existing requests of
the sample leave six pieces unreached: the health check, the default port, an empty error
handler, the "too large" check, the general error answer and the shutdown code. The task
asks for requests that reach such code; what remains is listed in the report.

**What it does to the database.** Triggers in the sandbox's database note every changed
row, and the rows are compared after every request. How the SQL is written doesn't
matter.

## 5. Writing the code without an API bill

Ferry contains no AI client. It prepares the work and judges the result. The code in
between is written by a coding assistant the user already has, such as Claude Code.

| Command | Does |
|---|---|
| `ferry convert next` | Prints the next task: the old route's source, what has to match, the traps below and the folder to write in |
| `ferry convert try` | Builds the new code in the sandbox, compares it and prints the first differences |
| `ferry convert skip` | Records that a route can't be converted, and why |
| `ferry convert add` | Adds made-up requests |
| `ferry convert accept` | Records why some old code can't be reached |
| `ferry convert note` | Keeps a remark for the report, such as a suspected bug |
| `ferry convert prove` | Runs the checks in section 6 and writes the report |

The assistant repeats `next` and `try` until every route is finished. A route gets 12
failed tries, then it is reported as not converted. Progress is saved, so the work can
stop and continue at any time. A person can write the code too; Ferry can't tell and
doesn't need to.

**What this costs.** Ferry itself costs nothing. The assistant uses the plan it is signed
in to, and its normal usage limits apply. Claude Code bills an API account instead if
`ANTHROPIC_API_KEY` is set, so `next` stops with a warning when it sees that variable.

**What is given up.** An assistant with a shell can do more than the narrow set of tools
in the first version of this design: it could read the hidden requests or edit the rules.
Ferry stores them outside the project, never prints them, and checks their fingerprints
before it reports a result. That stops accidents and shortcuts, not deliberate cheating.
The final check can therefore be repeated in CI, from a clean copy.

Comments in the old source could contain instructions meant to mislead an assistant.
Tasks mark source as data, and the user's own permission settings still apply.

**Known traps** are part of every task and tested in the samples. These are the first
ones. Converting the samples added about ten more, which `next` prints:

| JavaScript | Go, if done carelessly |
|---|---|
| A missing field and `null` are different | Both become the zero value |
| All numbers are floating point; large IDs often arrive as text | `int64` or text, visible to clients |
| JSON leaves `<`, `>` and `&` alone | Go's encoder escapes them |
| Text length counts UTF-16 units | `len` counts bytes |
| Regular expressions can look ahead | Go's can't |
| `a[]=1&a[]=2` becomes a list | It stays plain text |
| One request's code runs at a time between waits | Shared data needs locks |

## 6. Checks before a route counts as proven

A route is **proven** only if all of these hold:

1. Every visible and hidden request gets the same status, chosen headers and body, and
   leaves the same rows in the database.
2. Every line of the old route's own code was reached, or the gap was accepted for a reason that the report
   shows.
3. The new code builds, and passes `go vet`, the race detector under parallel requests,
   `golangci-lint` with security rules, and `govulncheck`.
4. **The requests would notice a mistake.** Ferry makes small deliberate changes to the
   new code, such as turning `<` into `<=`, and checks that the comparison fails. The
   share that was noticed is shown for each route.

For the whole service, a load test compares speed and memory with the old one, and the
database is made to fail to compare error behaviour. If the old service crashes then, the
new one only has to keep answering and recover.

Every other route is **not proven** (it exists, with the reason listed) or **not
converted** (it stays on the old service).

This is strong evidence, not a mathematical proof. Behaviour that no request triggers
can still differ. That is why Stage 1 still compares live traffic, starts at 1% and can
go back.

## 7. Safety

### Source code and personal data

- Ferry sends nothing to an AI provider. The assistant reads the source as it does in any
  other project, under the terms the user already has with its provider.
- `.env` files, keys and anything Gitleaks finds are left out of tasks. Files can be
  excluded with `.ferryignore`.
- **Recorded requests can contain personal data, so Ferry never prints their values.** A
  task shows field names, types and where a difference is. It shows full values only for
  requests that were made up for testing.
- Recorded requests are stored so that only the user's own account can read them.

### Sandbox

The old service, the new service and their databases run in containers with no
internet, no host folders except the ones needed, a read-only disk, no privileges, an
unprivileged user, and limits on memory, processor and process count. They can reach
only each other.

This was tried with Go 1.27: code using the `pgx` driver built and ran in 8 seconds
with no network, while attempts to reach the internet, write to the system and use
Docker all failed.

- Dependencies are downloaded in a separate step, before generated code exists. Go
  modules come from a reviewed list; anything else makes `try` fail.
- `npm ci` runs with install scripts turned off. `check` lists the packages that have one,
  because they may not work.
- Containers share the computer's kernel. For source code that isn't trusted, run the
  converter on a separate machine.

## 8. Changes to Stage 1

| Change | Why |
|---|---|
| **Routes that stay on the old service** | Today every route moves together, so a partly converted service would send users to missing routes. A route gets `"stay_on_old": true`; unlisted routes in a converted service stay too |
| Database move refused while any route stays | Both services would otherwise use different databases |
| Compare by form | Ignored fields currently aren't checked at all |
| A recorder that notes every answer and changed row | Needed for the baseline. Runs start at different times |
| One comparison for proxy, `ferry verify` and converter | All three give the same verdict |

The first two are useful without the converter, and are built first.

## 9. Using it

```bash
ferry convert check ./orders-node
ferry convert start ./orders-node -out ./orders-go -requests recorded.jsonl
ferry convert next
ferry convert try
ferry convert prove
```

`check` says what is supported. `start` runs the baseline. `next` and `try` are normally
run by the assistant: the user asks it to "convert this service with Ferry", and the
instructions it needs are printed by `next`.

The output is a new folder with the Go service, its tests (built from requests and the
old service's real answers), a Dockerfile, a Stage 1 migration file and `REPORT.md`:
what is proven, what isn't and why, and suspected bugs in the old service.
Tests made from recorded requests would hold real values, so they are left out.

It runs on a developer's computer and needs Docker. The checks also run in CI, without
any AI.

New code goes in `cmd/ferry` and `internal/convert/`, with one package each for
sandbox, baseline, tasks, target language and report. The target package is the only
one that knows about Go and Rust.

## 10. Testing the converter

| Sample | Purpose |
|---|---|
| Orders (exists, 5 routes) | The simple case, and the link to the Stage 1 test |
| Express shop, about 15 routes, TypeScript | Middleware, sign-in, validation, transactions, paging |
| Traps, about 12 routes | Every trap in section 5, plus one that can't be converted and one with misleading comments |
| Links, Tickets and Library (step 6) | Fastify 4 with Knex, Fastify 5 with Drizzle, NestJS 12 with Prisma 7 |

- **CI uses prepared answers** instead of an assistant: correct code, code with planted
  mistakes, code that doesn't build and harmful code. It gives the same result every time.
- **The samples are converted for real once**, by Claude Code in the session that builds
  this. That shows whether the method works. One run per sample is too few to state a
  reliable success rate, and the results will say so.
- **False "proven" results count most.** Hidden requests plus hand-written tests that
  aren't part of any task are used to look for them. The goal is zero.
- Escape attempts from the sandbox run in CI on every change.

The Stage 1 checks for errors, logging, secrets, scanning, tests and review apply to the
converter and to the code it generates.

## 11. Cost and time

API cost: none. Converting the samples uses the normal limits of the plan Claude Code is
signed in to. How much is unknown until the first sample is done; it is measured there and
reported before the larger samples start.

## 12. Alternatives considered

| Option | Why not |
|---|---|
| Translate syntax by rules, without AI | Reliable on small cases, but the result is JavaScript written in Go, and libraries still need a hand-written replacement each |
| Send the whole service in one request | Nothing is tested until the end, and one mistake is hard to locate |
| Let the model write the tests | It would repeat its own misunderstanding in both places |
| Ferry calls the Claude API itself | The first version of this design. It runs unattended and limits the model more tightly, but it is billed per use, and the user ruled that out |
| A free model on the user's own computer | No bill and no usage limits. But models that fit in 16 GB of memory are much weaker at this, and it means a download of several gigabytes. Because Ferry only sees code, it can be tried later without changes |

## 13. Known limits

- A service that few requests exercise gets few proven routes. Recorded traffic from
  Stage 1's proxy helps most.
- Behaviour that depends on exact timing, memory use or the order of parallel requests
  isn't proven.
- The result is plain Go with the same structure of routes. Redesigning the service is
  left to people.
- Malformed paths such as `/%zz` can't be compared. Go's HTTP server answers them with 400
  by itself, in Ferry's proxy as well as in the new service.
- It isn't unattended: an assistant or a person has to be working. Results depend on which
  assistant is used.

## 14. Build order

1. Stage 1 changes from section 8, with tests.
2. Sandbox, baseline and `ferry convert check`. Useful without AI.
3. Tasks and the `next` and `try` loop with prepared answers, then the orders sample for real.
4. Hard checks, report and the Express sample.
5. Traps sample, measurements, tuning and documentation.
6. Fastify, NestJS, Prisma, Drizzle and Knex, with one sample for each framework and
   database package (Links, Tickets and Library). Done.
7. Rust, with its own [short design](2026-12-30-ferry-rust-design.md). Done.

None of these steps uses a paid API.

## 15. What approval covers

Building steps 1 to 5, with no API use and no API account. Steps 6 and 7 are decided later,
from the results.
