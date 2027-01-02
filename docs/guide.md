# The Ferry guide

Ferry replaces a running service with a Go or Rust version, and moves its PostgreSQL
database, while users keep using it. This guide explains every part of it: what it does, how
it works inside, and how to use it.

![The sign-in page of Ferry: one stream of users splits into the old and the new service](images/sign-in.png)

**Where to start**

| You want to | Read |
|---|---|
| See it work | [Try it](#try-it) |
| Understand the idea | [How it fits together](#how-it-fits-together) and [A move from start to end](#a-move-from-start-to-end) |
| Know how one thing works | [What each part does](#what-each-part-does) |
| Move your own service | [Prepare a move](#prepare-a-move), then the [runbook](runbooks/operations.md) |
| Look something up | [Dashboard](#the-dashboard), [command line](#command-line), [API](#api), [settings](#settings) |
| Change Ferry | [Work on Ferry](#work-on-ferry) |

**All sections**

- [Try it](#try-it)
- [How it fits together](#how-it-fits-together)
- [A move from start to end](#a-move-from-start-to-end)
  - [Prepare a move](#prepare-a-move)
- [What each part does](#what-each-part-does)
  - [Sending each request to the right service](#sending-each-request-to-the-right-service)
  - [Comparing answers](#comparing-answers)
  - [Shifting traffic](#shifting-traffic)
  - [Going back by itself](#going-back-by-itself)
  - [Copying and checking the database](#copying-and-checking-the-database)
  - [Switching the database](#switching-the-database)
  - [Observing, going back later, and finishing](#observing-going-back-later-and-finishing)
  - [Moving only part of a service](#moving-only-part-of-a-service)
  - [Testing with recorded requests](#testing-with-recorded-requests)
  - [Converting Node.js code to Go or Rust](#converting-nodejs-code-to-go-or-rust)
  - [Following one request](#following-one-request)
- [The dashboard](#the-dashboard)
- [People, roles and tokens](#people-roles-and-tokens)
- [Command line](#command-line)
- [API](#api)
- [Settings](#settings)
- [Install and run](#install-and-run)
- [What Ferry stores](#what-ferry-stores)
- [When something stops](#when-something-stops)
- [Work on Ferry](#work-on-ferry)
- [Limits](#limits)

## Try it

You need Docker with Compose. Nothing else is installed, and nothing leaves your computer
except the download of the images.

```bash
./demo/run.sh
```

This starts a small Node.js shop service under load, a Go version of it, two PostgreSQL
databases and Ferry. Then open these:

| | Address | |
|---|---|---|
| Dashboard | <http://localhost:8081> | Sign in as `alex@example.com` with the password `password` |
| The service, through Ferry | <http://localhost:8080/orders?customer=user-1> | |

1. Open the migration `orders-to-go` and choose **Start comparing**. Ferry does the next
   steps by itself, in about two minutes.
2. At **Ready to switch**, request the database switch as Alex.
3. Sign in as `robin@example.com` (same password), for example in a private window, and approve it.
   The person who asks can't also approve.

`./demo/run.sh --auto` does all of this for you, and prints how many requests failed.
`./demo/run.sh --stop` deletes the demo.

## How it fits together

![ferry-proxy sits between the users and three groups of services; ferry-control, ferry-worker and Ferry's own database steer it](images/architecture.svg)

| Program | Does | If it stops |
|---|---|---|
| `ferry-proxy` | Carries every user request, and sends it to the old or the new service | Run at least two behind your load balancer |
| `ferry-control` | The dashboard, the API, approvals and the history | Users notice nothing. Proxies keep their last settings |
| `ferry-worker` | Applies the rules, copies the data and runs the switch | Another worker takes over within 10 seconds |
| `ferry` | The command line, for people and scripts | |

Ferry has its own PostgreSQL database for settings, history and measurements. The worker and
the control plane never talk to each other directly: everything goes through that database, so
a change and its history entry are saved together.

**Two groups of the new service.** You run the new service twice: one group uses the old
database, the other the new one. So changing databases is a change of route, and nothing has
to restart at that moment.

**Code first, data second.** While traffic shifts, both versions use the old database. Going
back then needs no work on the data. [Main decisions](decisions.md) explains this and every
other choice, with what it costs.

## A move from start to end

Ferry calls one move a **migration**. It goes through these phases:

![The nine phases, with who moves each one on, which service and database users get, and how to go back](images/phases.svg)

| Phase | In the API | What happens | It moves on when |
|---|---|---|---|
| Draft | `draft` | Ferry measures the old service. The settings can still change | Somebody chooses **Start comparing** |
| Comparing | `shadow` | Copies of reads go to the new service, and the answers are compared | 1,000 answers were compared in at least 10 minutes, and none differ |
| Shifting traffic | `canary` | The new service gets 1, 5, 25, 50, then 100% of the users | Each step lasted 10 minutes and had 100 requests, and nothing looks suspicious |
| Copying data | `replicating` | Existing rows and live changes are copied to the new database | All rows are there, and less than 1 MB of changes is on its way |
| Checking data | `verifying` | Every row is compared | No row differs |
| Ready to switch | `ready` | Ferry waits, and repeats the check | One person asks, and another approves |
| Switching database | `cutover` | Requests wait for a moment while the databases change roles | All eight steps worked |
| Observing | `observing` | Everything runs on the new side. Changes flow back to the old database | After 24 hours, an approver chooses **Finish the migration** |
| Finished | `finalised` | The move is over. Ferry can't go back any more | |
| Rolled back | `rolled_back` | Everybody is on the old service again | |

The numbers are the defaults, and you can [change them all](#settings-of-a-migration). Without
a `data` section in the settings, only the code moves: **Shifting traffic** then leads directly
to **Observing**.

In no phase does missing information move a migration forward. If a proxy goes quiet or
hasn't got the newest settings, Ferry waits for it.

### Prepare a move

1. **Deploy the new service**, once with the old database and once with the new one.
2. **Create the new database**: the same tables, no rows.
3. **Set `wal_level = logical`** on both databases. The old one needs a restart for that.
4. **Write the settings.** This is a complete example, for a service with three routes:

```json
{
  "legacy": { "url": "http://orders-old:3000" },
  "candidate": { "url": "http://orders-new:8080" },
  "sticky": { "header": "X-User" },
  "routes": [
    { "method": "GET", "path": "/orders/{id}", "read_only": true, "form_fields": ["updated_at"] },
    { "method": "GET", "path": "/orders", "read_only": true },
    { "method": "POST", "path": "/orders", "idempotency_header": "Idempotency-Key" }
  ],
  "data": {
    "source_ref": "env:FERRY_DSN_OLD",
    "target_ref": "env:FERRY_DSN_NEW",
    "candidate_url": "http://orders-new-db:8080",
    "disk_confirmed": true
  }
}
```

5. **Create the migration**, in the dashboard or with the command line:

```bash
ferry create -name orders-to-go -spec migration.json
```

6. **Put the proxy in place**, and point your load balancer at it. At first, everything still
   goes to the old service.

The [runbook](runbooks/operations.md#before-a-move) has the details of each step.

## What each part does

### Sending each request to the right service

`ferry-proxy` decides for every single request:

![Flow chart: a request waits during a switch, then goes to the old or the new service; a failed one can be repeated on the old service](images/request.svg)

**The same user always gets the same service.** Ferry turns the user into a position from 0 to
99. At 25%, positions 0 to 24 get the new service, and at 50% they are still there. A user is
recognised by the header or cookie that you name under `sticky`, and otherwise by the client
address. The position also depends on the migration, so it isn't always the same people who go first.

**A failure of the new service is often invisible.** The old service answers instead if nothing
has reached the user yet and one of these is true:

- The route is marked `read_only`.
- The request carries the route's `idempotency_header`, and its body is at most 1 MB.
- The new service never received the request, for example because nothing listens there.

This ends with the database switch, because the old database may then be behind.

**Only promises you make are used.** A request that matches no route counts as a write: it is
never copied and never repeated. `read_only` can be set only for `GET` and `HEAD`.

**Each proxy can protect users alone.** If the new service clearly fails more often than
normal, a proxy stops using it at once, without waiting for the rest of Ferry.

**Speed.** In `make perf`, at 1,000 requests a second on a laptop, Ferry added 0.17 ms to the
slowest 1%. The check fails at 5 ms.

### Comparing answers

Before any user gets the new service, Ferry asks it the same questions and compares:

![Sequence: the user gets the old service's answer; afterwards the proxy asks the new service and compares](images/comparison.svg)

- Users never wait for it. If there is too much to do, comparisons are dropped and not users.
- Only `GET` routes marked `read_only` are compared. Writes would happen twice.
- JSON is compared by its content: the order of keys doesn't matter, and numbers are compared
  exactly as written.
- A difference counts only if it is still there after asking both services again, up to twice,
  because the data can change between two reads.

Some fields differ for good reasons. Say so for each route:

| Setting | Effect | Use it for |
|---|---|---|
| `form_fields` | Type and format must match, the value may differ | Times, random IDs |
| `ignore_fields` | Not compared at all | Fields that don't matter |
| `compare_headers` | These response headers must match too | `Content-Type`, `Location` |

A path such as `items.*.price` means the `price` of every entry of the list `items`.

The **Differences** tab shows what is wrong, by route and field:

![The Differences tab: 57 of 9,400 answers differ, with the fields items.*.price and created_at](images/differences.png)

Ferry never stores the values, because they can be personal data. To fix a difference, correct
the new service, deploy it, and choose **Restart this step**. See
[the runbook](runbooks/operations.md#differences).

### Shifting traffic

![The overview of a migration at 25%, with the traffic of both services and what the next step waits for](images/overview.png)

The new service gets a growing share of users: 1, 5, 25, 50, then 100%. **Before the next
step** lists everything the step still waits for, and about how long that takes. Reads of the
users who are still on the old service are compared during this phase too.

You can **pause** at any step. Traffic then stays as it is, and Ferry still goes back by itself
if something breaks.

### Going back by itself

Ferry sends everybody back to the old service when the new one is clearly worse. "More than 1%
failed" would be a poor rule: with little traffic one unlucky request is enough, and with a lot
of traffic it reacts late. So Ferry collects **evidence**:

- Every failed request adds to a score, and every good one takes a little away.
- It is measured against what is normal for the old service, and against failures that the old
  service has at the same moment.
- Above half of the limit, no more traffic moves. At the limit, Ferry goes back.
- The limit is set so that a service as good as the old one reaches it by chance less than once in
  5 million requests, on average. This assumes that failures are independent of each other.

It also goes back when the new service gets **too slow**: 95% of its requests are faster than
some time, and that time is more than twice the old service's and above 50 ms.

The **Decisions** tab shows the score over time, and the numbers behind each decision:

![The Decisions tab: the evidence rises at 25% of the traffic, crosses the limit, and Ferry goes back](images/decisions.png)

**What if the limits were different?** Enter others and Ferry judges the recorded numbers again.
This changes nothing. It stops at the first decision that would have been different, because
nobody knows what would have happened afterwards.

![The same history with a limit of 5%: Ferry would have waited instead of going back](images/other-limits.png)

The same on the command line:

```console
$ ferry why MIGRATION_ID
2027-01-02 10:59:24  shadow       evidence   0%  go to canary: responses match
2027-01-02 11:02:24  canary       evidence   0%  go to canary: healthy at 1%
2027-01-02 11:05:24  canary       evidence   0%  go to canary: healthy at 5%
2027-01-02 11:08:29  canary       evidence 125%  go to rolled_back: 13 of 1000 requests to the new service failed (1.30%), the old one's normal is 0.02%
```

### Copying and checking the database

Once everybody uses the new service, Ferry copies the data with PostgreSQL's own logical
replication: first all rows, then every change, in order. The application never writes to two
databases.

![Three pictures: changes flow from the old to the new database, then back, and then nowhere](images/data.svg)

**Before copying,** during the comparison already, Ferry checks both databases and lists every
problem at once. The databases need:

- PostgreSQL 16 or later, `wal_level = logical`, 5 free replication slots and
  `max_logical_replication_workers` of at least 4
- the same tables, columns and text sorting; the new tables are empty
- a primary key in every table; no unlogged tables and no large objects
- a user for Ferry that owns the tables and has the role `pg_create_subscription`

**After copying,** it compares every row of both databases by its hash, while both are in use.
Rows that look different are checked again, because a change may still be on its way. This is
repeated every half an hour while the move waits for approval, and a switch needs a check
that is less than an hour old. If a later check finds different rows, the request for a switch is withdrawn.

Meanwhile, a **write block** on the new database refuses everything except the copy. So a script
with the wrong address gets an error and can't spoil the data.

### Switching the database

This is the only moment when users wait: usually under half a second, and 3 seconds at most.
One person requests it, and another approves it.

![The page of a migration that is ready: Sam requested the switch, and this person can approve it](images/approve.png)

Then these eight steps run:

![Sequence of the eight steps, between the proxies, the worker, the old and the new database](images/switch.svg)

- **Why wait for running requests?** They may still write. A write that is accepted after the
  last change was copied would be lost.
- **How does Ferry know that everything has arrived?** It writes a marker into the old database
  after blocking it. Changes arrive in order, so once the marker is in the new database, so is
  everything before it.
- **What if something fails?** Until the last step, the old database is made writable again and
  the requests go on there. Users see a delay and no error, and you can request the switch again.
- **What if the worker dies?** The switch has a deadline that Ferry's database enforces. After
  it, any other worker may clean up. The proxies also stop waiting by themselves.
- **What if a command arrives late?** Commands are numbered. The databases refuse an older one.

`make model` checks this design by trying every order in which things can stop or be slow. It
found three problems before any test did. See [the model](model/README.md).

### Observing, going back later, and finishing

![The overview while observing: everybody is on the new service, and a rollback is still possible](images/observing.png)

After the switch, each change is copied back to the old database. So you can still go back,
with one short wait, and lose nothing. Ferry also does it by itself if the new service gets worse.

| When | What a rollback does |
|---|---|
| Before the switch | Everybody gets the old service at once |
| During the switch | The switch is finished or undone first |
| While observing | The same switch runs in the other direction |
| After finishing | Not possible any more |

**Finish the migration** ends the move. Ferry removes the replication and its own tables from the live
database. The old database stays blocked, so that nothing writes to it by mistake. Schema changes
have to wait until then.

### Moving only part of a service

If the new service doesn't have every route yet, keep the others on the old one:

```json
{
  "unlisted_stay_on_old": true,
  "routes": [
    { "method": "GET", "path": "/orders/{id}", "read_only": true },
    { "method": "POST", "path": "/reports", "stay_on_old": true }
  ]
}
```

Requests to routes that stay don't count for or against the new service. The database can't
move while any route stays, because the two services would then use different databases.

### Testing with recorded requests

Comparing live answers covers reads only. To test **writes** before a user does, record
requests and repeat them against copies of the database:

1. Set `FERRY_RECORD_FILE` on `ferry-proxy` for a while. The file holds request bodies, so treat
   it as personal data.
2. Start each service on its own copy of the same database.
3. Compare the answers, and the rows too:

```bash
FERRY_DSN_LEGACY=postgres://… FERRY_DSN_CANDIDATE=postgres://… \
  ferry verify -legacy-url http://localhost:3000 -candidate-url http://localhost:8080 -requests recorded.jsonl
```

### Converting Node.js code to Go or Rust

`ferry convert` guides the rewrite and checks the result. It has no AI inside, needs no API key
and sends nothing anywhere. You write the new code, or a coding assistant you already use does.

![The loop: start records the old service, next gives a task, you write code, try compares, prove checks everything](images/converter.svg)

```bash
ferry convert check examples/orders-node
```

```bash
ferry convert start examples/orders-node -out orders-go -target go
```

Then, inside the new folder, repeat `ferry convert next`, write the code, and run
`ferry convert try` until nothing is left. `ferry convert prove` runs every check.

A route is **proven** if every recorded request got the same answer and changed the same rows, and
if the requests notice at least 80% of the small mistakes that Ferry puts into the new code on
purpose. This is strong evidence and not a mathematical proof. [Converting a service](converting.md) has the
supported frameworks, all steps and the measured results.

The **Code** tab shows the old and the new code of each route side by side:

![The Code tab: 64 lines of JavaScript became 360 lines of Go, every route proven, with both versions of POST /orders](images/code.png)

```bash
ferry code MIGRATION_ID code.json
```

### Following one request

Every answer has an ID in its `X-Request-Id` header. That ID leads to the cause:

![From one answer to the request, the settings, the change that made them and the evidence behind it; the same ID is in every log](images/tracing.svg)

![One request: the new service answered with status 503, and the old one saved it](images/request.png)

```console
$ ferry trace MIGRATION_ID 01kdv000000000000000000001
2027-01-02 11:14:25  01kdv000000000000000000001  GET /orders/{id}
The new service failed, and the user got the old one's answer with status 200 after 41.2 ms.

!   0.09 ms  +30.1 ms   New service: Answered with status 503. Ferry didn't pass this on and asked the old service.
    30.3 ms  +10.8 ms   Old service: Answered with status 200.

Why: 25% of the users were on the new service, which are positions 0 to 24. This user has position 11, so they get the new service.
Decided by ferry-worker on 2027-01-02 10:56:04 (version 3): Comparing to Shifting traffic: healthy
Trace 4bf92f3577b34da6a3ce929d0e0e4736
```

Ferry keeps the requests that are worth a look, for 7 days: failed, answered by the old service
instead, different, held during a switch, and the slowest of each second. To keep a certain one,
send it with a sampled `traceparent` header. All others have a line in the log of `ferry-proxy`.

![The list of kept requests, with the reason for each](images/requests.png)

For traces in a tool of your own, set `OTEL_EXPORTER_OTLP_ENDPOINT` on all three programs. They
have the same trace IDs.

## The dashboard

It works with a keyboard, on a phone, without JavaScript, and in light and dark mode.

| In dark mode | On a phone |
|---|---|
| ![The overview in dark mode](images/overview-dark.png) | <img src="images/overview-phone.png" alt="The overview on a phone" width="260"> |

**A project** lists its migrations. **Waiting for you** shows those that need a person.

![A project with seven migrations in different phases](images/project.png)

| Tab of a migration | Answers the question |
|---|---|
| Overview | Where are we, and what does the next step wait for? |
| [Differences](#comparing-answers) | Which answers aren't the same? |
| Performance | Is the new service faster? |
| [Decisions](#going-back-by-itself) | Why did Ferry do that? |
| [Requests](#following-one-request) | What happened to this one request? |
| [Code](#converting-nodejs-code-to-go-or-rust) | What changed in the code? |

**Performance** compares response times before and after the move, for everything and for each
route. A difference below 10% counts as the same. **Download report** gives you a Markdown file, and so
does `ferry report MIGRATION_ID`.

![The Performance tab: typical requests are 63% faster, slow ones take as long as before](images/performance.png)

**Activity** is the history of a project: every change, by a person or by Ferry. Entries can't be
edited or deleted.

![The activity of a project](images/activity.png)

## People, roles and tokens

People sign in with your company's identity provider (OpenID Connect). Programs use tokens. Each
project has its own members.

![People and tokens of a project, with what each role can do](images/people.png)

| Role | See | Create, start, pause, roll back | Approve a switch, finish | Manage people and tokens | Run a proxy |
|---|---|---|---|---|---|
| `viewer` | ✓ | | | | |
| `operator` | ✓ | ✓ | | | |
| `approver` | ✓ | ✓ | ✓ | | |
| `admin` | ✓ | ✓ | ✓ | ✓ | |
| `proxy` (tokens only) | | | | | ✓ |

**Two people for a switch.** Nobody can approve their own request, not even an admin. A token
counts as the person who owns it, so a second token doesn't help.

**Tokens** are shown once, stored only as a hash, belong to one project and role, and end after 1
to 365 days. A session ends after 8 hours.

[The threat model](threat-model.md) lists what Ferry protects against, and what remains.

## Command line

`make build` puts `ferry` into `bin/`. It needs three settings:

```bash
export FERRY_CONTROL_URL=https://ferry.example.com FERRY_PROJECT_ID=… FERRY_TOKEN_FILE=~/.ferry-token
```

| Command | Does |
|---|---|
| `ferry list` | Lists the migrations of the project |
| `ferry create -name N -spec FILE` | Creates a migration from a JSON file |
| `ferry status ID` | Shows one migration. `-json` for everything |
| `ferry watch ID -until ready` | Follows it until it ends or reaches a phase |
| `ferry do ID ACTION -reason "…"` | Starts, pauses, rolls back and so on, see [actions](#actions) |
| `ferry differences ID` | Says where the answers differ |
| `ferry why ID` | Explains the decisions. Try other limits with `-max-errors` (percent), `-max-slower` (times) and `-ignore-below` (milliseconds) |
| `ferry requests ID` | Lists the requests worth a look |
| `ferry trace ID REQUEST` | Follows one request |
| `ferry report ID` | Performance before and after, as Markdown |
| `ferry code ID FILE` | Saves the code of both services for the Code tab |
| `ferry verify` | Repeats recorded requests against both services |
| `ferry convert` | Guides a rewrite |

```console
$ ferry list
771743c6-f110-4946-acd8-f9aea69aaa49  orders-to-go             canary        25%
248a820c-dca9-40ba-90ed-feff9c59ba0e  moved                    observing    100%

$ ferry status 771743c6-f110-4946-acd8-f9aea69aaa49
orders-to-go  canary  25% on the new service  waiting for the minimum step time
```

`ferry-control` has commands for the first setup. They use Ferry's database directly:

| Command | Does |
|---|---|
| `ferry-control migrate` | Creates or updates Ferry's tables |
| `ferry-control create-project -name N -admin EMAIL` | Adds a project and its first admin |
| `ferry-control create-token -project N -name T -role R -owner EMAIL -days 90` | Adds a token and prints it once |
| `ferry-control healthcheck URL` | Exits with 0 if the address is healthy |

## API

Everything in the dashboard is also available as JSON over HTTP. Send a token with each request:

```bash
curl -H "Authorization: Bearer $FERRY_TOKEN" https://ferry.example.com/v1/projects
```

```json
{"projects":[{"id":"74ddbafd-875d-4809-ad28-f117a5024e8f","name":"webshop","role":"admin"}]}
```

Addresses below start with `/v1/projects/PROJECT_ID`. "Needs" is the lowest role that may use them.

| Method and address | Needs | Does |
|---|---|---|
| `GET /migrations` | viewer | Lists migrations |
| `POST /migrations` | operator | Creates one from `{"name", "spec"}` |
| `GET /migrations/ID` | viewer | One migration with its settings |
| `PUT /migrations/ID` | operator | Changes the settings in a draft: `{"version", "spec"}` |
| `GET /migrations/ID/status` | viewer | Also the measurements, the proxies, and what the next step waits for |
| `POST /migrations/ID/actions` | operator or approver | Does an [action](#actions) |
| `GET /migrations/ID/events` | viewer | The history, newest first |
| `GET /migrations/ID/decisions` | viewer | The decisions. Try limits with `max_errors_percent`, `max_latency_ratio`, `latency_floor_ms` |
| `GET /migrations/ID/differences` | viewer | Differences by route and field |
| `GET /migrations/ID/performance` | viewer | Response times before, during and after |
| `GET /migrations/ID/requests` | viewer | The newest 100 kept requests. Filter with `kept=failed`, which can be repeated |
| `GET /migrations/ID/requests/REQUEST` | viewer | One request and its cause |
| `GET`, `PUT /migrations/ID/code` | viewer, operator | The code of both services |
| `DELETE /migrations/ID/proxies/PROXY` | operator | Forgets a proxy that is gone for good |
| `GET /events` | viewer | The history of the project |
| `GET`, `PUT /members` | admin | People. An empty role removes somebody |
| `GET`, `POST /tokens` | admin | Tokens, from `{"name", "role", "days"}` |
| `DELETE /tokens/ID` | admin | Revokes a token |

Proxies use four more under `/proxy/`, with a token of the role `proxy`. They are internal and can
change.

### Actions

```bash
curl -H "Authorization: Bearer $FERRY_TOKEN" -H "Content-Type: application/json" \
  https://ferry.example.com/v1/projects/PROJECT_ID/migrations/ID/actions \
  -d '{"action": "pause", "version": 3, "reason": "release on the same day"}'
```

| Action | Button | Possible in | Needs |
|---|---|---|---|
| `start` | Start comparing | `draft` | operator |
| `pause` | Pause | `shadow` to `ready` | operator |
| `resume` | Resume | while paused | operator |
| `restart_step` | Restart this step | `shadow`, `canary` | operator |
| `request_cutover` | Request the database switch | `ready` | operator |
| `approve_cutover` | Approve the database switch | `ready`, after somebody else asked | approver |
| `rollback` | Roll back | `shadow` to `observing` | operator |
| `finalise` | Finish the migration | `observing`, after the observation time | approver |

`version` is the `version` of the migration you looked at. If somebody changed it since, you get
`version_conflict` and nothing happens. Only `rollback` works without it.

### Errors

Errors follow [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457):

```json
{
  "type": "about:blank",
  "title": "Some fields are not valid",
  "status": 422,
  "code": "invalid_fields",
  "request_id": "LKWGLYASXXCRQJ3SWPDZNQJSR7",
  "fields": [
    {"field": "legacy.url", "message": "must be an http or https address without credentials or a query"}
  ]
}
```

| Status | `code` | Meaning |
|---|---|---|
| 400 | `invalid_request` | Not valid JSON, an unknown field, or a wrong parameter |
| 401 | `unauthenticated` | No token, or one that is wrong, expired or revoked |
| 403 | `forbidden` | Your role doesn't allow this |
| 403 | `cross_site` | A browser sent this from another site |
| 404 | `not_found` | Doesn't exist, or you aren't a member of the project |
| 404 | `not_kept` | Ferry has no record of this request |
| 409 | `not_possible` | Not in this phase. `detail` says why |
| 409 | `version_conflict` | Somebody else changed it first |
| 409 | `exists` | The name is already used |
| 409 | `last_admin` | A project needs at least one admin |
| 413 | `too_large` | The body is larger than allowed: 1 MB for most requests |
| 415 | `unsupported_type` | Send `Content-Type: application/json` |
| 422 | `invalid_fields` | `fields` lists every problem |
| 429 | `rate_limited` | Wait for the seconds in `Retry-After` |
| 500 | `internal` | A fault in Ferry. The log has the details under `request_id` |

**Rate limits**, for each copy of `ferry-control`: 50 requests a second for each caller, and 200 for
each address, with short bursts of twice that.

**Pages.** `/events` returns 100 entries. For older ones, send the last `id` as `before`:
`/events?before=1234`.

## Settings

### Settings of a migration

Only `legacy`, `candidate` and `routes` are required. They can change until the migration
starts. Ferry reports every mistake at once.

| Setting | Default | Meaning |
|---|---|---|
| `legacy.url`, `candidate.url` | | The old service, and the new one that uses the old database |
| `routes` | | See [below](#settings-of-a-route). At least one `GET` with `read_only` |
| `unlisted_stay_on_old` | `false` | Requests that match no route stay on the old service |
| `sticky.header`, `sticky.cookie` | client address | How to recognise a user |
| `min_proxies` | `1` | How many proxies must report before anything moves |
| `shadow.sample_percent` | `100` | Share of reads to compare |
| `shadow.min_compared` | `1000` | Answers to compare before traffic moves |
| `shadow.min_duration` | `10m` | Shortest time to compare |
| `shadow.max_mismatch_ratio` | `0` | Share of answers that may differ |
| `canary.steps` | `[1, 5, 25, 50, 100]` | Share of users in each step, ending with 100 |
| `canary.step_min_time` | `10m` | Shortest time for each step |
| `canary.step_min_requests` | `100` | Requests to the new service in each step |
| `health.max_error_ratio` | `0.01` | The smallest rise in failures that matters |
| `health.max_latency_ratio` | `2` | How many times slower is too slow |
| `health.latency_floor` | `50ms` | Always fast enough below this |
| `health.window` | `1m` | Time over which response times are judged |
| `health.min_requests` | `20` | Requests needed to judge response times |
| `observe` | `24h` | Shortest time between the switch and finishing |
| `data` | none | See below. Leave it out to move only the code |
| `data.source_ref`, `data.target_ref` | | Names of the secrets with the connection strings, such as `env:FERRY_DSN_OLD` or `file:old` |
| `data.source_from_target_ref`, `data.target_from_source_ref` | the same | If the databases reach each other at other addresses |
| `data.candidate_url` | | The new service that uses the new database |
| `data.schemas` | `["public"]` | Schemas to move |
| `data.max_lag_bytes` | `1048576` | Changes that may still be on their way |
| `data.hold_limit` | `3s` | Longest time that requests may wait. 3 seconds is also the maximum |
| `data.disk_confirmed` | | Must be `true`: you checked the free space for the new database |

### Settings of a route

The first route that matches is used. `{id}` stands for one part of a path, and `{rest...}` at the
end for everything after it.

| Setting | Meaning |
|---|---|
| `method`, `path` | For example `GET` and `/orders/{id}` |
| `read_only` | Changes nothing, so it may be copied and repeated. Only for `GET` and `HEAD` |
| `idempotency_header` | A request with this header may be repeated |
| `form_fields`, `ignore_fields`, `compare_headers` | See [Comparing answers](#comparing-answers) |
| `stay_on_old` | Keeps the route on the old service |

### Settings of the programs

Programs read environment variables. Each `FERRY_` variable can also be a file: set `NAME_FILE` to
its path, which is safer for secrets. Only `FERRY_LOG_LEVEL` and `FERRY_DSN_…` can't.

| Variable | For | Meaning |
|---|---|---|
| `FERRY_DATABASE_URL` | control, worker | Ferry's own database |
| `FERRY_BASE_URL` | control | The public address of the dashboard |
| `FERRY_UPSTREAM_ALLOW` | control | Which services may be used, for example `orders-*:8080` |
| `FERRY_OIDC_ISSUER`, `FERRY_OIDC_CLIENT_ID`, `FERRY_OIDC_CLIENT_SECRET` | control | Your identity provider. Without it, only tokens work |
| `FERRY_AUTO_MIGRATE` | control | `true` updates Ferry's tables at the start |
| `FERRY_DSN_…` | worker | Connection strings of the databases being moved |
| `FERRY_SECRETS_DIR` | worker | Folder for `file:` names |
| `FERRY_CONTROL_URL`, `FERRY_PROJECT_ID`, `FERRY_TOKEN` | proxy, CLI | Where Ferry is, and who is asking |
| `FERRY_MIGRATION_ID` | proxy | Which migration this proxy serves |
| `FERRY_CACHE_FILE` | proxy | Keeps the last settings, for a start without `ferry-control` |
| `FERRY_RECORD_FILE` | proxy | Records requests **with their bodies** |
| `FERRY_TLS_CERT_PATH`, `FERRY_TLS_KEY_PATH` | proxy | Turns on TLS |
| `FERRY_TRUSTED_PROXIES` | proxy, control | Networks of your load balancer. Only its forwarding headers are believed |
| `FERRY_LISTEN` | control, proxy | Where it listens. Default `:8080` |
| `FERRY_ADMIN_LISTEN` | all three | Health and metrics. Default `:9090` |
| `FERRY_LOG_LEVEL` | all three | `debug`, `info`, `warn` or `error` |
| `FERRY_CONVERT_HOME` | CLI | Folder for the state of conversions |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | all three | Sends traces to your collector. Off without it |

## Install and run

![Kubernetes: two copies of ferry-control and ferry-worker, three of ferry-proxy, each with its own secret](images/kubernetes.svg)

Ferry comes with a Helm chart. Two values are required:

```bash
helm install ferry deploy/helm/ferry \
  --set control.baseURL=https://ferry.example.com \
  --set control.upstreamAllow='orders-*:8080'
```

[values.yaml](../deploy/helm/ferry/values.yaml) explains every value, and the
[runbook](runbooks/operations.md#install) has the whole procedure. Only the worker gets the
passwords of your databases.

**Health.** Each program answers `/healthz`, `/readyz` and `/metrics` on port 9090.

**Alerts.** [Seven alerts](../deploy/monitoring/alerts.yaml) link to the matching section of the
runbook. The most important ones:

| Alert | Means |
|---|---|
| `FerryProxyDown` | No proxy is running while a migration is active |
| `FerryUserErrors` | More than 1% of user requests fail |
| `FerryBreakerOpen` | A proxy stopped using the new service |
| `FerryWorkerStuck` | No worker is looking after migrations, so automatic rollback is off |
| `FerryReplicationLag` | The databases are more than 100 MB apart |

**Dashboards.** Import [grafana-dashboard.json](../deploy/monitoring/grafana-dashboard.json) into
Grafana.

**Logs** are JSON, with a request ID in each line. Bodies, credentials and query strings are left
out. The log of `ferry-proxy` does contain paths, which can hold personal data, such as an ID.

**Backups** of Ferry's own database are encrypted and made every hour, if you turn them on. Practise
[restoring one](runbooks/operations.md#backups-of-ferrys-database).

## What Ferry stores

![Tables for people and access, for coordination, and for what Ferry saw, around the table migrations](images/tables.svg)

Ferry doesn't store the values of your users' answers, and no paths, headers or bodies of their
requests. These are deleted by themselves:

| Data | After |
|---|---|
| Results by second | 2 hours, or the end of the step if that is later |
| Kept requests | 7 days, and all but the newest 2,000 of each kind |
| Decisions, and response times over time | 90 days after the migration ended |

The history and the totals of the performance report stay. In your two databases, Ferry uses a schema
named `ferry`.

## When something stops

| What stops | What users notice | What Ferry does |
|---|---|---|
| The new service | Nothing for reads. Some writes may fail | Goes back |
| One proxy | What your load balancer does in that case | The migration waits until the proxy is back, or you remove it |
| `ferry-control` | Nothing | Proxies use their last settings. Nothing moves |
| `ferry-worker` | Nothing | Another one takes over. Without one, automatic rollback is off, but each proxy still has its own limit |
| Ferry's database | Nothing | Nothing moves until it is back |
| The worker, during a switch | A delay | Another worker undoes the switch |
| A database, during a switch | A delay. Writes fail if it is the one in use | Undoes the switch |

The [runbook](runbooks/operations.md) says what to do in each case.

## Work on Ferry

You need Go and Docker to start. `make check` also needs Node.js, Java, Helm, k6 and
golangci-lint.

```bash
make build
```

```bash
make unit
```

| Folder | Holds |
|---|---|
| `cmd/` | The four programs |
| `internal/migration/` | The rules: phases, evidence, forecast, replay. No input or output, so easy to test |
| `internal/proxy/`, `internal/routing/`, `internal/compare/` | Carrying requests, choosing a service, comparing answers |
| `internal/worker/`, `internal/cutover/`, `internal/pgmove/` | Moving phases forward, the eight steps, PostgreSQL |
| `internal/store/` | Ferry's own database, with its versioned tables |
| `internal/httpapi/` | The API and the dashboard |
| `internal/auth/`, `internal/ops/`, `internal/secrets/` | Roles, actions of people, secrets |
| `internal/perf/`, `internal/trail/`, `internal/codeview/` | The performance report, single requests, the code side by side |
| `internal/convert/`, `internal/replay/` | The converter, and repeating recorded requests |
| `deploy/`, `demo/`, `examples/`, `test/` | The chart and monitoring, the demo, sample services, tests |

The checks:

| Command | Checks |
|---|---|
| `make unit` | Everything in Go, with real PostgreSQL and the race detector |
| `make e2e` | Whole moves under load, with programs killed in between |
| `make model` | The design of the switch, in every order of events |
| `make ui` | The dashboard: accessibility, screen sizes, keyboard |
| `make convert` | The converter, with real containers |
| `make perf` | That Ferry adds less than 5 ms |
| `make backup-test`, `make kind` | Restoring a backup; installing, upgrading and going back in Kubernetes |
| `make lint vuln scan zap` | Code style, known vulnerabilities, security |

[The 20 production checks](production-checks.md) say which test proves what. The dashboard
follows [DESIGN.md](../DESIGN.md).

**To update this guide:** `make docs-images` takes the pictures again from sample data. The diagrams
are SVG files in `docs/images/` that can be edited as text.

## Limits

- **Nobody has used Ferry in production yet.** It has been tested on one computer and in
  automatic tests.
- It moves PostgreSQL databases and HTTP services only. Scheduled jobs and queue consumers
  [have to be moved by hand](runbooks/operations.md#jobs).
- If **writes** start failing in the new version, a few users can see an error before Ferry goes back.
- **Connections that stay open**, such as WebSockets, can
  [prevent the switch](runbooks/operations.md#open). Live streams on `read_only` routes don't.
- The copying was measured with a million rows, and not with hundreds of gigabytes.
  [What would change at a larger scale](decisions.md#scale) says more.

## More

- [Runbook](runbooks/operations.md): step by step, for every task and alert
- [Main decisions](decisions.md): why it is built this way, and what each choice costs
- [Converting a service](converting.md)
- [Threat model](threat-model.md)
- [The 20 production checks](production-checks.md)
- [The checked model of the switch](model/README.md)
- [GitHub setup](github-setup.md)
