# Ferry Stage 2 Implementation Plan

> Executed inline in this session, task by task, test first for logic-heavy units.
> Code lives in the repository, not in this plan; the plan fixes boundaries,
> contracts and the proof each task needs.

**Goal:** `ferry convert` guides and checks the rewrite of a Node.js service in Go, route
by route, with the old service as the judge.

**Architecture:** Ferry runs the old and the new service in an isolated sandbox with a
fresh database each, repeats the same requests on both and compares answers and rows. It
prints one task at a time. A coding assistant or a person writes the code.

**Tech stack:** Go, Docker, PostgreSQL, Node.js for reading the old source.

## Global constraints

- **No paid API. Ferry makes no AI requests, needs no key and contains no AI client.**
- Generated code runs only in the sandbox: no internet, no user files, no credentials.
- Values from recorded requests are never printed or written to a task.
- A route is "proven" only on evidence. Anything missing means "not proven".
- Nothing is committed, pushed or deployed unasked.

## Contracts shared between tasks

- `migration.Route.StayOnOld` and `migration.Spec.UnlistedStayOnOld`;
  `Spec.PartlyMoved()` is true if either is used.
- `compare.Rules.FormFields`: values may differ, type and format may not.
- `replay.Run` stays the behaviour behind `ferry verify`; the converter uses the same
  comparison code, so both give the same verdict.
- `internal/convert/sandbox` is the only package that starts containers.
- `internal/convert/target` is the only package that knows about Go.
- Run state lives outside the project, readable by its owner only.

## Tasks

| # | Deliverable | Proof |
|---|---|---|
| 1 | Routes that stay on the old service | Proxy tests at every weight; database move refused; end-to-end move of a partly converted service with 0 failed requests |
| 2 | Compare by form; `trace`: answers and changed rows per request, learned from runs at different times | Table tests; the sample finds `created_at` and `updated_at` by itself |
| 3 | Sandbox | Escape attempts fail: internet, host files, Docker socket, memory, processes |
| 4 | Baseline and `convert check`: routes, support, reached code | Finds the 5 sample routes and the 4 unreached places |
| 5 | `start`, `next`, `try`, `skip`: tasks, hidden requests, limits, fingerprints | Prepared answers: correct, planted bugs, doesn't build, harmful, changed rules |
| 6 | Orders sample converted for real | Every route proven or listed; then the Stage 1 end-to-end test |
| 7 | Hard checks and report | Deliberate changes to the code are noticed; false "proven" results: 0 |
| 8 | Express sample and traps sample, documentation | Hand-written tests outside the tasks agree with the report |

## Order

1 → 2 → 3 → 4 → 5 → 6 → 7 → 8. Usage of the assistant's plan is measured in task 6 and
reported before task 8 starts.
