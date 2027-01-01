# The 20 production checks

"Proof" is what fails if the check breaks. All of it runs in CI.

| # | Check | How Ferry does it | Proof |
|---|---|---|---|
| 1 | Authentication | OpenID Connect for people; hashed, expiring tokens for programs | `TestSignInRejectsBadIdentities`, `TestTokensAndSessions` |
| 2 | Authorization | Roles per project; whoever requests a switch can't approve it | `TestRoleMatrix` (every role, every endpoint), `TestCutoverNeedsTwoPeople` |
| 3 | Input validation | Strict JSON, size limits, list of allowed service addresses | `FuzzDecodeSpec`, `TestInputIsStrict`, `TestDialerBlocksMetadataAddress` |
| 4 | Database transactions | A change and its history entry are saved together or not at all | `TestMutateRollsBackEverythingOnError`, `TestLostCommitAnswer` |
| 5 | API rate limiting | Per caller and per address, in each replica | `TestRateLimit` |
| 6 | Error handling | Every failure before the switch leaves the old side in use | `make model` (every order of events), `TestFaultAtEveryStepLeavesOldSideInUse`, `TestWorkerKilledJustBeforeTheMove`, `TestRescueNeedsNoLease`, `make e2e` |
| 7 | Automated testing | Unit, race, real PostgreSQL, browser and end-to-end tests | `make check`, and `make convert` for the converter |
| 8 | Secret management | Secrets come from the environment or files; Ferry stores only their names | Gitleaks, `TestLogsNeverContainCredentials` |
| 9 | Dependency scanning | govulncheck, npm audit, Trivy, Dependabot, and cargo-audit for Rust | `make vuln scan`, and `make convert` for Rust |
| 10 | Database migrations | Versioned, reversible, safe to run at the same time | `TestMigrateIsRepeatableConcurrentAndReversible`, `TestUpgradeKeepsData` |
| 11 | Deployment pipelines | GitHub Actions: test, scan, sign, approve, deploy | `make kind`; the release pipeline needs your repository |
| 12 | Application monitoring | Prometheus metrics, OpenTelemetry traces, Grafana dashboard, alerts | `make alerts`, `TestRequestsWorthALookAreKept` |
| 13 | Request logging | JSON logs with request and trace IDs, without bodies or credentials; any ID leads to its cause | `TestLogsHaveRouteNotSecrets`, `TestRequestsAPI` |
| 14 | Performance testing | k6 at 1,000 requests per second and a report of response times before and after each move | `make perf` fails if Ferry adds 5 ms or more at p99 in three measurements in a row; `TestPerformanceReport` |
| 15 | Accessibility | WCAG 2.2 AA rules, keyboard use, works without JavaScript | `make ui` (axe, light and dark) |
| 16 | Mobile responsiveness | 360, 768, 1440 and 1920 px wide, 44 px touch targets | `make ui` |
| 17 | Backup and recovery | Hourly encrypted backups | `make backup-test` restores one and compares every table |
| 18 | Rollback strategy | For a move, for its data, and for Ferry's own releases | `TestRollbackAfterDataMove`, `make kind` |
| 19 | Code review | Pull request template, owners file, one required check | **You have to turn it on:** [GitHub setup](github-setup.md) |
| 20 | Security testing | gosec, CodeQL, OWASP ZAP, authorization tests | `make lint zap`, CodeQL workflow |

Automated accessibility tools find only part of the problems, and automated
security tests don't replace a penetration test before a high-risk launch.
