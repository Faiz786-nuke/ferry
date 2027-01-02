# Ferry

Ferry replaces a running service with a Go or Rust version, and moves its
PostgreSQL database, while users keep using it.

It sits in front of both versions, compares their answers, moves traffic over in
small steps, copies the data, and goes back by itself if the new version is
worse. A second person has to approve the database switch.

> **Status:** moving traffic and data is built, and so is guiding and checking the
> rewrite of a Node.js service in Go or Rust. Nobody has used it in production yet.

**[Read the guide](docs/guide.md)** for every feature, with pictures and diagrams.

![A move in progress: 25% of the users are on the new service](docs/images/overview.png)

## See it work

You need Docker with Compose.

```bash
./demo/run.sh --auto
```

This puts a Node.js service under load, moves it to Go and to a new database, and
prints how many requests failed. It takes about two minutes. Leave out `--auto`
to click through it yourself. `./demo/run.sh --stop` deletes the demo.

## From Node.js to Go or Rust

`ferry convert` runs the old service in a sandbox, records what it does, and hands out
the rewrite as small tasks. You or your coding assistant write the new code, and Ferry
compares every answer and every changed row. The report says which routes are proven,
which aren't, and why. Ferry has no AI inside and needs no API key.

It supports Express, Fastify, NestJS and plain `node:http`, with PostgreSQL through `pg`,
Knex, Drizzle or Prisma.

```bash
bin/ferry convert check examples/shop-node
```

[Converting a service](docs/converting.md) has the steps, the limits and the results.

## How a move goes

| Phase | What happens | What users notice |
|---|---|---|
| Comparing | Reads are copied to the new service and the answers compared | Nothing |
| Shifting traffic | The new service gets 1, 5, 25, 50, then 100% | Nothing; failed reads are answered by the old service |
| Copying and checking data | Existing rows and live changes are copied, then every row is compared | Nothing |
| Switching database | Requests wait while the last changes arrive | One short delay, usually under half a second, about 3 seconds at most |
| Observing | Changes flow back to the old database, so you can still go back | Nothing |

The dashboard says what each step still waits for and about how long that takes. If answers
differ, the **Differences** tab or `ferry differences` names the routes and fields, never the
values. **Activity** lists every change, and admins manage people and tokens under **People**.

Three things keep this safe, and you can check each of them:

- **Ferry goes back on evidence.** It weighs every result against what is normal for the
  old service, so one unlucky failure isn't enough and a broken service is found within
  a few requests.
- **It explains itself.** The dashboard and `ferry why` show the numbers behind every
  decision, and what other limits would have done.
- **The switch is modeled.** `make model` tries every order in which workers, proxies and
  databases can stop or be slow, and checks that no confirmed write is lost.

**What happened to this one request?** Every answer carries its ID in `X-Request-Id`, and the
same ID is in the logs of Ferry and of both services. The **Requests** tab, or `ferry trace`,
shows each service that was asked and for how long, which settings sent it there, and who or
which rule made those settings.

**What changed in the code?** For a converted service, the **Code** tab shows the old and the new
code of each route side by side, with the proof that they behave the same.

**Was it worth it?** The Performance tab, or `ferry report`, compares response times,
failures and every route before and after the move. You can download it as Markdown.

The dashboard follows [DESIGN.md](DESIGN.md).

## What it can't do

- **It can't make a broken new service harmless.** If writes start failing in the
  new version, a few users can see an error before Ferry goes back. In the tests
  that was 8 of about 14,000 requests, 4 at each of two proxies. `ferry verify` finds such bugs
  before any user is involved.
- It moves PostgreSQL databases only. Every table needs a primary key, and the
  schema must not change during the data move.
- **Connections that stay open can prevent the database switch.** The switch waits for
  running requests, because they may still write. Live streams on routes marked
  `read_only` don't count. For WebSockets, uploads that take long and streams on other
  routes, see [the runbook](docs/runbooks/operations.md#open).
- It handles HTTP. Scheduled jobs and queue consumers have to be moved by hand; see
  [the runbook](docs/runbooks/operations.md#jobs).

## Programs

| Program | Does |
|---|---|
| `ferry-proxy` | Handles user traffic. Keeps working if the rest of Ferry is down |
| `ferry-control` | Dashboard, API, approvals and history |
| `ferry-worker` | Moves phases forward, copies data and runs the switch |
| `ferry` | Command line |

## Develop

```bash
make check
```

This needs Go, Node.js, Java, Docker, Helm, k6 and golangci-lint; `make kind` also needs kind. For the dashboard
tests, run `npx playwright install chromium` in `test/ui` once, or set
`PW_CHANNEL=chrome` to use an installed Chrome. `make kind` tests the
Kubernetes install.

## More

- [The guide](docs/guide.md): how every part works, the API, all settings
- [Converting a service](docs/converting.md) from Node.js to Go or Rust
- [Runbook](docs/runbooks/operations.md): installing, moving a service, and every alert
- [The 20 production checks](docs/production-checks.md) and how each is proven
- [Threat model](docs/threat-model.md)
- [The checked model of the database switch](docs/model/README.md)
- Design of [the move](docs/superpowers/specs/2026-12-30-ferry-design.md) and [the converter](docs/superpowers/specs/2026-12-30-ferry-converter-design.md), and [main decisions](docs/decisions.md)
- [GitHub setup](docs/github-setup.md): the review and release settings files can't turn on
