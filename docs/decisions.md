# Main decisions

Each entry says what was chosen, what else was possible, and what the choice costs. The
questions a critical reader asks first come at the end, with [what would change at a larger
scale](#scale).

## Why not the tools that exist?

Parts of this exist, and for those parts alone they are the better choice:

| Tool | What it does well | What a move needs besides |
|---|---|---|
| [Argo Rollouts](https://argo-rollouts.readthedocs.io), [Flagger](https://docs.flagger.app) | Shifts traffic step by step and goes back on bad metrics | Answers aren't compared: the one to a mirrored request is ignored. Nothing moves the database |
| [Envoy](https://www.envoyproxy.io) and meshes built on it | A proxy with far more use behind it | Mirroring is "fire and forget", so again no comparison. Holding all requests until the databases agree needs something that controls it |
| [Diffy](https://github.com/opendiffy/diffy) | Compares the answers of two versions. A second old instance shows which fields always vary; in Ferry somebody lists them | No traffic steps, no data |
| [pg_easy_replicate](https://github.com/shayonj/pg_easy_replicate) | Logical replication and a switch for PostgreSQL | Moving the application to the new database is left to you, for example by a restart or DNS, and nothing in its guide sends changes back |

Ferry is for the moment where these meet: requests have to wait exactly while the last
changes arrive, and going back must stay possible on both sides at once. That needs one
program that knows about the traffic and the data.

If you change only the code, and the database stays, use Argo Rollouts or Flagger.

## Decisions

**Move the code first, the data second.** During the traffic steps both versions
use the old database, so going back needs no data work. The other option, moving
both at once, makes every rollback a data problem.

**No double writes.** Writing to two databases from the application can leave them
different after a crash. Ferry uses PostgreSQL's logical replication, which
applies committed changes in order.

**Replicate back after the switch.** The old database keeps receiving changes
until someone finalises, so a late rollback loses nothing. The cost is that schema
changes have to wait until then.

**Two groups of new instances.** One uses the old database and one uses the new.
The switch is then a routing change instead of a restart.

**An error rather than a silent loss.** If contact is lost at the moment of the
switch, some writes are refused. A refused write can be tried again; a write
accepted by the wrong database would be lost.

**A switch has a commit deadline.** The control database refuses a switch that comes
too late. After that moment any worker can make the old database writable again,
without waiting to inherit the lease of a worker that died. Proxies let requests go
only after that, so users see a delay and not an error. This is why production needs
at least two workers.

**PostgreSQL coordinates the workers.** Leases, settings and history are rows in Ferry's own
database, so a change and its history entry are saved together and there is no second system
to run, such as etcd or a queue. The cost: if that database is down, nothing moves forward
and there is no automatic rollback by the worker. Proxies keep serving users and keep their
own error limit.

**Its own proxy, in Go.** The proxy has to hold requests, count the running ones and compare
answers. In Envoy, that would be an extension plus a service to control it. Go's standard
library has a reverse proxy that is widely used. The cost is less speed and far less
experience in production; `make perf` fails if Ferry adds 5 ms or more at p99.

**Commands to the databases are numbered.** A command can take effect long after its
sender gave up on it. Each database remembers the newest number that changed its write
block and refuses older ones, so a late "undo" of one switch can't open the database
during the next. [The model of the switch](model/README.md) found this problem before
any test did.

**Evidence, not a fixed limit.** Ferry used to go back when more than 1% of the last
requests failed. With little traffic a single failure was enough, so a healthy service
rarely got through; with a lot of traffic the limit reacted late. Now each result counts
for or against the new service (a CUSUM of likelihood ratios), measured against what is
normal for the old one. By design, chance alone goes back less than once in 5 million
requests on average. While the results look suspicious, no more traffic moves. The cost: the rule assumes that failures are independent, so a
short burst with a cause outside the new service can still trigger it. Requests that
fail on the old service at the same moment are taken into account, but at 100% there
are none to compare with.

**Slowness is judged more carefully once the old service is idle.** While both get requests,
their p95 is compared directly, because a slow shared database slows both. After that, only
the memory of the old service is left. So the new one has to be slow in three health windows
in a row, measured against the slowest p95 the old one had at the end of a step. The cost: a
slow service is used for three minutes, by default, before Ferry goes back. The p95 is only
as exact as its histogram: near a limit of 2 times, a service that is 1.5 times slower can
count as too slow.

**Create a replication slot first, and alone.** `CREATE SUBSCRIPTION` can do it by itself, but
then a transaction stays open on one server while the slot is created on the other. Creating
a slot waits for every open transaction on its server. So two moves in opposite directions
waited for each other for ever, and neither server could see why. Tests that ran side by side
found this by accident; now `TestWaitingForASlotBlocksNobody` looks for it on purpose.

**Keep the facts behind each decision.** Ferry stores the numbers it saw and not just
the reason, so anyone can repeat a decision with other limits. A replay stops at the
first decision that would have been different, because nobody knows what would have
happened after it.

**Measure performance apart from safety.** The figures that decide about a rollback are
coarse and deleted after two hours. The performance report has its own: finer (within
5%), by route, and kept. They travel in their own message, so a problem there can't delay
a rollback. An older proxy or control plane next to a new one simply measures nothing.
The report says "not known" when fewer than 10 requests are slower than a percentile, and
calls a difference below 10% the same. It doesn't cover processor or memory use, and it
can't tell whether the new code or the new database made the difference.

**Name what differs, not the values.** A count of wrong answers doesn't help anyone fix
them, but the answers may hold personal data. So proxies send only the route, the field and
the kind of difference. List positions become `*`, and so do keys that look like data, for
example an email address. That also makes the same problem in many answers one line. The
cost: to see the values, somebody has to repeat a request from the proxy's log.

**Keep the requests worth a look, not all.** Each proxy keeps failed, repeated, different, held
and traced requests and the slowest of each second, at most 46 a second. Everything else is only
in the log. So a busy service can't fill Ferry's database, and the cost is that an ordinary
request has to be looked up in the log.

**Time is spent where it was measured.** A profile showed most of the proxy's own time in hiding
secrets in log lines, in reading addresses again for each request and in tracing that nobody had
turned on. Without those, a request costs the proxy about 9 instead of 22 microseconds
(`BenchmarkProxy`). Most of what is left is the extra network hop, which a proxy can't avoid.

**The forecast can't disagree with the rules.** What a step waits for is worked out apart
from the decision, so that it can list everything at once and not just the first reason. A
test compares the two in 50,000 random situations.

**Block writes with triggers.** Replication skips ordinary triggers, so the old
database can refuse applications and still receive changes. The block ends by
itself unless the switch succeeds.

**Proxies decide safety alone.** Each has its own error limit, its own time limit
for held requests and a saved copy of its settings, so users don't depend on the
control plane.

**The old service judges the new one.** Whoever writes the new code would repeat a
misunderstanding in the tests, so expected answers come only from running the old
service. The cost is that its bugs are kept.

**No AI inside Ferry.** It prints tasks and checks results, so it costs nothing to run
and works with any assistant, or none. The cost is that somebody has to be there.

**Test the tests.** Matching answers prove little if the requests are weak. Ferry puts
small mistakes into the new code, and a route counts as proven only if the requests
notice at least 80% of them.

## <a id="scale"></a>What would change at a larger scale

- **Copying and comparing.** On a laptop, 1 million rows of about 250 bytes are copied at
  270,000 rows a second and compared at 300,000 (`BenchmarkMove` in `internal/pgmove`, one
  run, both databases in memory on the same machine). Real disks, networks and indexes are
  slower, and nobody has tried this with hundreds of gigabytes. The comparison reads every
  row, and repeats while the move waits for approval. On a large database that is a steady
  load, and the rows read first were checked hours before the switch. Comparing only what
  has changed since would be next.
- **Ferry's database.** Each proxy writes one row a second, and the worker reads the last
  health window twice a second. That suits tens of proxies, not thousands. Adding the results
  up in the control plane first would be next.
- **Rate limits** are kept in the memory of each `ferry-control`, so three replicas allow
  three times as much. They protect one replica from overload. A limit per customer would
  have to be shared, or enforced in front of Ferry.
- **One region.** A switch waits for every proxy and for both databases, so the distance
  between them adds to the delay that users notice.

## Questions a critical reader asks

**What if a worker dies in the middle of the switch?** Any other worker opens the old database
again before proxies let requests go. `TestWorkerKilledDuringSwitch`, `TestRescueNeedsNoLease`
and [the model](model/README.md) cover it. With a single worker, some writes could
fail until the block expires by itself.

**Is there really no downtime?** No request has to fail, but requests do wait once, usually
under half a second. If writes fail in the new service, a few users can see an error
before Ferry goes back. The README has the numbers.

**Why should anyone trust the rollback?** Because it is the same switch in the other direction,
and `TestRollbackAfterDataMove` runs it under load and then looks for every order that a user
got a confirmation for.
