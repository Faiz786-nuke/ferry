# Runbook

## Install

1. Create a PostgreSQL database for Ferry, separate from the ones you move.
2. Create the secrets. Use your secret manager in production.
   - `ferry-control`: `FERRY_DATABASE_URL`, `FERRY_OIDC_CLIENT_SECRET`
   - `ferry-databases`: `FERRY_DSN_OLD`, `FERRY_DSN_NEW` (any name after `FERRY_DSN_`)
3. Install the chart. `control.baseURL` and `control.upstreamAllow` are required.
4. Create a project and its first admin:

```bash
kubectl exec deploy/ferry-control -- ferry-control create-project -name shop -admin you@example.com
```

## Before a move

- Deploy the new service twice: once using the old database, once using the new.
- Create the new database with the same schema and no rows.
- Set `wal_level = logical` on both databases. This needs a restart on the old
  one, so plan it.
- Check that the new database's disk has room for the data.
- Ferry's first check stops the move if the old database has large objects or
  unlogged tables, because PostgreSQL can't copy those. Materialized views aren't
  refreshed by the copy: refresh them on the new database before the switch.
- Record some real requests, by setting `FERRY_RECORD_FILE` on `ferry-proxy`, and run
  `ferry verify` against two copies of the database. It is the only check that covers
  writes before users do. The file holds request bodies, so delete it afterwards.
- A service converted with [`ferry convert`](../converting.md) comes with a
  `migration.json`. Fill in its two addresses.

## Put the proxy in place

1. Create the migration and a token with the `proxy` role. Enable `proxy` in the
   chart with at least two replicas.
2. Send one request through the proxy and compare it with a direct one.
3. Point your load balancer at `ferry-proxy`, a small share first if it can do
   that. Everything still goes to the old service.
4. To undo this, point the load balancer back. That is safe until traffic uses the
   new database.

Set `proxy.trustedProxies` to your load balancer's network. Otherwise the services
see the load balancer's address as the client.

## <a id="differences"></a>Answers that differ

No user moves while more answers differ than `shadow.max_mismatch_ratio` allows. Open the
**Differences** tab, or run:

```bash
ferry differences MIGRATION_ID
```

1. The list names each route and field, such as `items.*.price differs`. For one example,
   search the log of `ferry-proxy` for `responses differ`: it has the request ID.
2. If the new service is wrong, correct it, deploy it, and choose **Restart this step**.
   That clears the list and starts counting again.
3. If the field changes by itself, such as a time or a random ID, roll back and create the
   migration again with the field in the route's `form_fields`. Its format is then still
   compared. `ignore_fields` leaves it out completely.

Proxies and the control plane can be updated in any order. The list stays empty until both
are new.

## <a id="trace"></a>Following one request

Every answer has an `X-Request-Id` header. With it, or with a trace ID, open the **Requests**
tab or run:

```bash
ferry trace MIGRATION_ID REQUEST_ID
```

It shows what each service did, why the request went there, and which change of the migration
was the cause. `ferry requests MIGRATION_ID` lists those that Ferry kept: failed, answered by
the old service instead, different, held during a switch, and the slowest of each second.

- **Ferry didn't keep it?** Search the log of `ferry-proxy` for the ID. Every request has a line.
- **To keep a certain request,** send it with a `traceparent` header that has the sampled flag.
- **A change in the history** has an ID too. `ferry trace` and the logs of `ferry-control` and
  `ferry-worker` find it.
- **For traces in your own tool,** set `OTEL_EXPORTER_OTLP_ENDPOINT` on all three programs. The
  trace IDs are the same as in Ferry. It makes each request a little slower.

Ferry stores the route and never the path, a header or a body. It deletes requests after 7 days.

## <a id="performance"></a>Performance before and after

Ferry measures the old service from the first request through a proxy, so let a
representative stretch of traffic pass before you choose **Start comparing**, ideally a
busy hour. The **Performance** tab then compares it with the new service, or:

```bash
ferry report MIGRATION_ID > report.md
```

Changing the configuration in draft throws all measurements away, and restarting a traffic
step those of the new service. The totals are kept; the picture over time is deleted
90 days after the end.

## <a id="jobs"></a>Scheduled jobs and queue consumers

Ferry sees only HTTP. Stop jobs in the old service before starting them in the new
one. Stop everything that writes to the old database before the switch; Ferry
refuses those writes afterwards, so a forgotten job fails instead of losing data.

## <a id="part"></a>Moving only some routes

If the new service doesn't have every route yet, mark the others:

- `"stay_on_old": true` on a route keeps it on the old service.
- `"unlisted_stay_on_old": true` in the migration does the same for every request that
  matches no route. Use it whenever the new service is incomplete.

Then **keep the old service running, also after finalising.** The database can't be moved
while any route stays, because the two services would use different databases. Update every
proxy before you use these settings: an older proxy ignores them.

## <a id="open"></a>The switch is undone because requests don't finish

"not every proxy confirmed in time" means that a proxy still had running requests. Nothing
was lost: the old database is in use and you can request the switch again.

- **Live streams** (Server-Sent Events, NDJSON, or any answer with the header
  `X-Accel-Buffering: no`) don't count if their route is marked `read_only`. They stay
  connected to the old service, so clients should reconnect before you stop it.
- **WebSockets, long uploads and other streams** do count, because they may write. Close
  them on the old service for the moment of the switch, or send that path past Ferry if it
  doesn't touch the database.

If starting replication fails because "a transaction that is still open" is in the way, look
for it in `pg_stat_activity` on that server. It can belong to any database there. Ferry tries
again by itself.

## <a id="rollback"></a>Going back

Choose **Roll back** on the migration, or:

```bash
ferry do MIGRATION_ID rollback -reason "what you saw"
```

- **Before the database switch:** the old service gets all traffic at once.
- **After it:** the switch runs in reverse, with one short delay. New data is kept.
- **After finalising:** Ferry can't go back.

If `FerryRollingBackTooLong` fires, look at the worker's log. Usually one database
can't be reached, or a proxy isn't reporting. Ferry retries by itself once that is
fixed. If the new database is lost for good, changes that hadn't reached the old
one are lost too. Recover that database from its own backup first.

To try again after a rollback, empty the tables in the new database and create a
new migration.

## <a id="errors"></a>User errors, or a proxy stopped using the new service

1. Look at **Traffic** on the migration. Are failures on the old or the new service?
2. If they are on the new one, Ferry goes back by itself once chance can't explain them.
   If it hasn't and users notice, roll back.
3. If both fail, the cause is shared, often the database. Ferry doesn't roll back
   while the old service gets requests too, because that wouldn't help.
4. Find a failing request by the `X-Request-ID` in the logs.

**Why did Ferry go back, or why does it wait?** Choose **Why Ferry decided this** on the
migration, or run `ferry why MIGRATION_ID`. Both show the numbers behind each decision and
let you try other limits, which changes nothing:

```bash
ferry why MIGRATION_ID -max-errors 2
```

- `max_error_ratio` is the smallest rise in failures that matters to you. A lasting rise
  of about half that size is often found as well.
- Ferry learns what is normal from the old service during the earlier steps. If the old
  service had an outage in this step, choose **Restart this step**, so that the outage
  doesn't count as normal.
- Once nobody uses the old service, `max_latency_ratio` compares with what was normal for it
  before, and the new one has to be too slow in three health windows in a row.
- Decisions are deleted 90 days after a migration ends.

## <a id="proxies"></a>Proxies not running or not reporting

Users are affected only if no proxy runs. Check the pods, then the load balancer.
A proxy that runs but doesn't report can't reach `ferry-control`, or its token has
expired. It keeps its last settings, and the database switch waits until every
proxy reports.

## <a id="worker"></a>Worker stuck

Traffic keeps flowing, but nothing moves forward and automatic rollback is off.
Each proxy's own error limit still works. Check the worker's log and Ferry's
database. Restarting a worker is always safe.

## <a id="replication"></a>Databases apart, or rows that differ

- **Growing lag:** the new database can't keep up, or a long transaction is open on
  the old one. The old database keeps its change log until the new one has read
  it, so **watch its free disk space**. If it runs low, roll back; that removes the
  replication slot.
- **Rows that differ:** something other than replication wrote to the new database.
  Find it, roll back, empty the new tables and start again.

## Backups of Ferry's database

Keep the private key outside the cluster. Without it the backups can't be read.

```bash
age-keygen -o ferry-backup.key
```

Put the public key in `backup.recipient`. Use storage in another zone or region.

To restore, create an empty database and run the backup image with
`restore /backups/FILE`, `FERRY_DATABASE_URL` and `AGE_KEY_FILE`. Point Ferry at
the result.

**If a database move was running,** Ferry's versions are now lower than the ones the
databases have seen, and they refuse its commands ("a later step of this migration has
taken over"). Once no worker runs, clear that memory in the old and the new database:

```sql
DELETE FROM ferry.turn;
```

**Before restarting the workers,** compare each active migration with reality. If a
switch happened after the backup, Ferry's record is out of date and would send
traffic to the old database. Scale the workers and `ferry-control` to zero and get
help from whoever maintains Ferry. The proxies keep serving with their last
settings in the meantime.
