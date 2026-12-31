# Main decisions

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
