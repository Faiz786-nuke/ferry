# Ferry Stage 1 Implementation Plan

> Executed inline in this session, task by task, test first for logic-heavy units.
> Code lives in the repository, not in this plan; the plan fixes boundaries,
> contracts and the proof each task needs.

**Goal:** Move a live HTTP + PostgreSQL service to a Go/Rust replacement, and
optionally to a new database, with no failed requests and a working rollback.

**Architecture:** `ferry-proxy` carries traffic using a config computed by
`ferry-control` from a persisted state machine. `ferry-worker` holds a lease per
migration, evaluates health, and drives replication, verification and cutover.

**Tech stack:** Go, PostgreSQL 16+, pgx, goose, go-oidc, Prometheus client,
OpenTelemetry, server-rendered HTML, Playwright + axe, k6, Helm, GitHub Actions.

## Global constraints

- PostgreSQL 16 or later. HTTP/1.1 and HTTP/2, JSON.
- Hold target < 1 s, hard limit 3 s. Proxy overhead < 5 ms p99 at 1,000 rps.
- Live writes are never mirrored. Unsafe writes are never retried.
- Missing data (metrics, proxies, lease) blocks progress.
- Secrets are stored as references only. Nothing is committed or pushed unasked.

## Contracts shared between tasks

- `migration.Phase`: draft, shadow, canary, replicating, verifying, ready,
  cutover, observing, rolling_back, finalised, rolled_back.
- `migration.Decide(m Migration, obs Observation, now time.Time) Decision` is pure.
- `routing.Config` is the only thing the proxy knows. `routing.FromMigration(m)`
  is pure.
- `store.Store` is the only package that writes SQL to the control database.
- `pgmove.Mover` owns all SQL against source and target databases.
- `cutover.Run(ctx, Deps)` only sequences steps through interfaces.

## Tasks

| # | Deliverable | Proof |
|---|---|---|
| 1 | `internal/migration`: spec validation, state machine, health rules | Table tests; no path skips approval; missing data never advances |
| 2 | `internal/store` + `migrations/`: schema, transactions, leases, audit | Integration tests: conflict, append-only audit, lease takeover |
| 3 | `internal/auth`: tokens, OIDC, sessions, roles | Role x endpoint matrix; forged, expired and revoked credentials |
| 4 | `internal/httpapi`: API, validation, problem errors, rate limits, logs | Handler tests, fuzz tests, redaction test |
| 5 | `internal/routing` + `internal/proxy`: routing, gate, retry, mirror, breaker | Race tests: no request passes a hold; writes are not sent twice |
| 6 | `internal/pgmove`: preflight, replication, fence, sequences, verify | Integration tests on two real servers, including corrupted rows |
| 7 | `internal/cutover` + `internal/worker` | Fault at every step leaves the old side writable |
| 8 | `cmd/*`, dashboard, `ferry verify`, sample Node.js and Go services | Dashboard browser tests; verify finds a planted bug |
| 9 | `test/e2e`: every scenario in spec section 9 | All scenarios pass under constant load |
| 10 | CI, Helm, Compose demo, monitoring, backup, docs | Lint, scans, kind deploy, restore drill, k6 threshold |

## Order

1 → 2 → 3 → 4 → 5 → 6 → 7 → 8 → 9 → 10. Task 9 is the acceptance gate.
