# Ferry: design

Date: 2026-12-30
Status: approved 2026-12-30
"Ferry" is a working name.

## 1. Goal

Move a running backend service from its current language to Go or Rust, and
optionally move its PostgreSQL database, without users seeing failed requests.
Allow a rollback at any point until the migration is finalised.

The work has two stages:

- **Stage 1, the migrator.** Moves live traffic and data from an old service to
  a replacement that already exists. Includes all 20 production checks.
- **Stage 2, the converter.** Uses an AI model to draft the replacement from the
  old source code, then uses Stage 1's comparison tools to judge the draft.

This document specifies Stage 1 in full. Stage 2 is outlined in section 11 and
gets its own spec once Stage 1 works.

### Stage 1 is done when

1. A sample Node.js and PostgreSQL service is moved to Go, and then to a new
   database, under constant load with zero failed requests.
2. A deliberately broken Go version is detected and rolled back automatically.
3. Killing any single Ferry process mid-migration loses no data, and the
   migration can resume or roll back.
4. Each of the 20 checks in section 8 has working code or configuration, and
   its listed proof passes.

### Supported in Stage 1

HTTP/1.1 and HTTP/2 services, JSON responses, and PostgreSQL 16 or later.

### Not supported in Stage 1

gRPC, WebSockets, message-queue consumers, other databases, and moving
scheduled jobs. A scheduled job must be switched by hand so that it never runs
in both services at once.

## 2. Main decision: move code first, data second

The reference project writes every change to two databases. That is risky in a
real system: one write can succeed while the other fails, and two services
writing to two databases can overwrite each other.

Ferry never changes the code and the database at the same time:

1. **Code move.** The old and new services both use the *old* database, so there
   is one source of truth while traffic shifts.
2. **Data move.** Once the new service handles all traffic, PostgreSQL logical
   replication copies the data to the new database and keeps it current. Ferry
   then switches over.

Either step can be used alone. A team changing only the language skips step 2.

### Alternatives considered

| Approach | Why not |
|---|---|
| Dual writes in the application | Partial failures leave the databases different, and the old service's code must change |
| Service mesh (Istio, Envoy) for traffic | Mature at splitting traffic, but adds a large dependency and has no response comparison or data cutover |
| Custom change-data-capture engine | PostgreSQL already provides this, and a custom version adds risk without a benefit |

## 3. Components

| Component | Responsibility | Depends on |
|---|---|---|
| `ferry-proxy` | Sits in front of both services. Routes, mirrors, compares and pauses requests | Last known routing config |
| `ferry-control` | API, dashboard, migration state machine, approvals, audit log | Ferry's own PostgreSQL database |
| `ferry-worker` | Sets up replication, verifies data, runs cutover steps | Control database, source and target databases |
| `ferry` | Command-line client for people and CI | Control API |

All four are Go programs in one repository. The dashboard is server-rendered
HTML with a small amount of JavaScript for live updates, and is embedded in
`ferry-control`.

The proxy keeps serving from its last known config if `ferry-control` is down.
A control-plane outage therefore stops migration *progress*, not user traffic.

```
            users
              |
        ferry-proxy  <--- routing config ---  ferry-control --- control DB
         /        \                                 |
   old service   new service                  ferry-worker
         \        /                             /        \
          old DB  ------- replication ------> new DB
```

## 4. Migration phases

| Phase | What happens | Leaves the phase when |
|---|---|---|
| `draft` | Services, routes and limits are configured and checked | The configuration is valid and a person starts it |
| `shadow` | Users get old responses. Safe reads are copied to the new service and compared | Enough samples, mismatches are below the limit, and the database checks in section 6 pass |
| `canary` | The new service gets 1, 5, 25, 50, then 100% of traffic | Each step stays healthy for its set time |
| `replicating` | Existing rows are copied and new changes stream across | Copy complete and lag is low |
| `verifying` | Every row is compared by checksum | No confirmed differences |
| `ready` | Waits for a person to approve | A second person approves |
| `cutover` | The switch in section 6 | All steps succeed |
| `observing` | The new database is live, and changes stream back to the old one | The observation time passes and a person finalises |
| `rolling_back` | After a data move only: the switch runs in reverse | All steps succeed |
| `finalised` | Replication is removed. Automatic rollback is no longer available | End state |
| `rolled_back` | The old service and database are live | End state |

A code-only migration goes from `canary` at 100% to `observing`. A rollback is
allowed from every phase between `shadow` and `observing`.

Each phase change and its audit entry are saved in one database transaction. A
version number on the migration rejects conflicting updates.

## 5. Traffic handling

**Consistent users.** A hash of a configured cookie or header decides which
service a user reaches, so they don't bounce between versions.

**Comparison.** Only routes explicitly marked read-only are mirrored, because
some GET endpoints have side effects. Ferry compares the status, chosen headers
and JSON body. Fields such as timestamps can be ignored by rule. Mirroring runs
on a bounded queue and is dropped under load, so it never delays users.

**Writes.** Live writes are never mirrored, because that would apply them twice.
`ferry verify` replays recorded requests instead. It runs each service against
its own cloned database, then compares both the responses and the changed rows.

**Failures during canary.**

- Reads that fail on the new service are retried on the old one, so the user
  sees a normal response.
- Writes are retried only if the request never reached the new service, or if
  the route supports idempotency keys. Retrying any other write could apply it
  twice.
- Each proxy stops using the new service as soon as its error limit is reached,
  without waiting for `ferry-control`.

**Automatic rollback** (this rule was replaced later, see
[Evidence, not a fixed limit](../../decisions.md)) compares the new service with the old one over a sliding
window, using error rate, p95 latency and mismatches. It requires a minimum
number of samples to avoid reacting to noise.

**Known limit.** A bug that makes writes fail in the new service can affect a
few users before the rollback triggers. `ferry verify` and a 1% first step keep
that number small, but no tool can promise zero for a broken service.

## 6. Database cutover

Two groups of new-service instances run: one connected to the old database and
one connected to the new database. The switch is then only a routing change.

1. Confirm that replication lag is low and verification is clean.
2. Tell every proxy to hold new requests, and wait for each to confirm.
3. Wait for running requests to finish.
4. Block writes on the old database, so that a forgotten script can't change it.
   The block expires by itself at the hard limit unless Ferry makes it permanent
   just before step 8.
5. Write a marker row to the old database and wait for it to appear in the new
   one. Changes are applied in order, so everything before it has arrived.
6. Advance the ID sequences on the new database. Logical replication doesn't
   copy them.
7. Stop forward replication and set up reverse replication, new to old.
8. Route to the instances on the new database, then release the held requests.

Users see a short delay instead of an error. The target is under 1 second, with
a hard limit of 3 seconds. If any step before 8 fails or exceeds the limit,
Ferry unblocks the old database and releases the requests to it.

The switch must be committed within three quarters of the hard limit. After that
any worker unblocks the old database at once, before the proxies release requests.

Every step is recorded and safe to repeat. If the worker dies, its replacement
aborts, or finishes the cleanup if step 8 had already happened. Proxies also release held requests to the old database on
their own at the hard limit, and step 8 is rejected once any proxy is known to
have done so.

The write block is a set of database triggers. PostgreSQL's replication skips
ordinary triggers, so the old database can still receive changes from the new one
while rejecting writes from applications.

**Known limit.** If a proxy or worker loses contact at the moment of the switch,
some writes may reach the old database while it is blocked. Those writes
return an error. Ferry chooses this deliberately: a visible error can be retried,
but a write accepted by the wrong database would be silently lost.

Rolling back during `observing` runs the same steps in the other direction, so
writes made after the cutover are kept.

**Preflight checks:** logical replication is enabled, every table has a primary
key, both schemas and text-sorting rules match, and enough replication slots are
free. PostgreSQL can't report free disk space over SQL, so Ferry shows the size
needed and the operator confirms it. Schema changes are not allowed between `replicating` and
`finalised`, because logical replication doesn't copy them.

## 7. Error handling

- API errors use the standard problem format (RFC 9457), with a stable code and
  request ID. Internal details go only to the logs.
- Every network call has a timeout. Retries use backoff with jitter and a limit.
- Only one worker acts on a migration at a time, enforced by a database lease.
- Uncertainty is treated as failure: missing metrics or an unreachable proxy
  block progress.

## 8. The 20 production checks

| # | Check | Implementation | Proof |
|---|---|---|---|
| 1 | Authentication | OIDC sign-in for people; hashed, expiring tokens for the CLI and proxies | Tests for expired, revoked and forged credentials |
| 2 | Authorization | Viewer, operator, approver and admin roles per project; the person requesting a cutover can't approve it | Test of every role against every endpoint |
| 3 | Input validation | Strict JSON, size limits, and an allowlist for upstream addresses | Fuzz tests and address-bypass tests |
| 4 | Database transactions | State, audit entry and pending work saved together | Crash and concurrent-update tests |
| 5 | API rate limiting | Limits per token and per IP address | Test that excess calls get a 429 with `Retry-After` |
| 6 | Error handling | Section 7 | Fault-injection tests |
| 7 | Automated testing | Unit, race, integration (real PostgreSQL) and end-to-end tests | All pass in CI |
| 8 | Secret management | Secrets read from files or environment, stored only as references, and hidden in logs | Secret scan and log-redaction test |
| 9 | Dependency scanning | govulncheck, Trivy and Dependabot | CI fails on high-severity findings that have a fix |
| 10 | Database migrations | Versioned, embedded, backward-compatible SQL migrations | Upgrade test from the previous version with data |
| 11 | Deployment pipelines | GitHub Actions: test, scan, build, sign, deploy with Helm | Deployment to a temporary Kubernetes cluster in CI |
| 12 | Application monitoring | Prometheus metrics, OpenTelemetry traces, Grafana dashboard, alerts | Alert rule tests |
| 13 | Request logging | Structured JSON logs with request IDs; no bodies or credentials | Log format and redaction tests |
| 14 | Performance testing | k6 load tests | Proxy adds under 5 ms at p99 at 1,000 requests per second |
| 15 | Accessibility | WCAG 2.2 AA target, full keyboard use, status never shown by colour alone | axe scan and keyboard tests |
| 16 | Mobile responsiveness | Layouts for phone, tablet and desktop | Browser tests at 360, 768 and 1440 px |
| 17 | Backup and recovery | Scheduled, encrypted backups of Ferry's database | Automated restore test |
| 18 | Rollback strategy | Migration rollback, plus rollback of Ferry's own releases | Both tested end to end |
| 19 | Code review | CODEOWNERS, pull request template, required checks | Needs branch protection enabled on the GitHub repository |
| 20 | Security testing | gosec, CodeQL, OWASP ZAP and the authorization tests | CI fails on high-severity findings |

An automated accessibility scan finds only some problems, and automated security
tests don't replace a professional penetration test before a high-risk launch.

## 9. Testing the zero-downtime claim

The end-to-end test runs a sample orders service in Node.js, its Go replacement,
two PostgreSQL databases and a load generator that records every request.

| Scenario | Expected result |
|---|---|
| Full code and data move | Zero failed requests; every acknowledged order is in the new database exactly once |
| New service returns wrong data | Blocked in `shadow` |
| New service starts failing reads | Users see no errors; automatic rollback |
| New service starts failing writes | Automatic rollback; the number of failed writes is reported |
| `ferry-control` killed | Traffic is unaffected |
| `ferry-worker` killed during cutover | Resumes or aborts; no lost writes |
| One proxy can't be reached at cutover | Cutover aborts safely |
| Rollback after cutover | Writes made since the cutover are kept |

## 10. Repository layout

```
cmd/            ferry, ferry-control, ferry-proxy, ferry-worker
internal/       one package per responsibility (migration, routing, compare,
                replication, verify, cutover, auth, audit, store, httpapi)
web/            dashboard templates and assets
migrations/     SQL for Ferry's own database
examples/       orders service in Node.js and Go
deploy/         Docker Compose, Helm chart, Grafana and alert rules
test/           end-to-end, load, accessibility and security tests
docs/           architecture decisions, runbooks, threat model
.github/        CI workflows, CODEOWNERS, pull request template
```

## 11. Stage 2 outline: the converter

> Replaced by the [Stage 2 design](2026-12-30-ferry-converter-design.md). Ferry makes no
> AI requests itself, so the cost limit and opt-in below no longer apply.

`ferry convert` starts with Node.js (Express) to Go, then adds Rust as a target.

1. List the routes, data access and dependencies in the old source.
2. Generate the new service one route at a time.
3. Compile it, run static checks, then run `ferry verify` against the old one.
4. Send failures back to the model for repair, within a fixed attempt and cost
   limit.
5. Produce a branch and a report of what matched, what didn't and what was
   skipped.

Generated code runs in a sandbox without internet access. Source code is sent to
an AI provider only if the user opts in, and detected secrets are removed first.
A person must review the result before it can receive live traffic.

## 12. Putting Ferry in place

Ferry can manage traffic only after the team points its load balancer or DNS at
`ferry-proxy`. At that point the proxy passes everything to the old service. The
runbook covers this step and how to reverse it. At least two proxies should run,
so that the proxy isn't a single point of failure.
