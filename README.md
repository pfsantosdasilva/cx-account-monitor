# cx-account-monitor

[![CI](https://github.com/pfsantosdasilva/cx-account-monitor/actions/workflows/ci.yml/badge.svg)](https://github.com/pfsantosdasilva/cx-account-monitor/actions/workflows/ci.yml)

Watches what each customer account is doing in real time — API calls, errors, response times, logins — and opens
an incident before the customer has to complain. Incidents are announced on the CX platform's event bus
(`incident.detected`), so the case pipeline opens a proactive support case.

Service 2 of 5 of a customer-support (CX) platform. Go on AWS serverless (Lambda, API Gateway, SQS, DynamoDB,
EventBridge), runs fully locally with Docker Compose. Work in progress: not deployed yet, so nothing here has been
measured on AWS.

[Design](#design) · [Behaviour under pressure](#behaviour-under-pressure) · [Cost](#cost) ·
[Run locally](#run-locally) · [Load test](#load-test)

## Design

```mermaid
flowchart LR
  client[Customer systems] -->|POST /v1/events| api[API]
  sim[Scheduled simulator] --> queue[(SQS queue)]
  api --> queue
  queue --> worker[Worker]
  queue -.->|after 3 receives| dlq[(Dead-letter queue)]
  worker --> table[(DynamoDB)]
  worker --> archive[(S3 raw archive)]
  evaluator[Evaluator, every minute] <--> table
  evaluator -->|incident.detected| bus[EventBridge cx-bus]
  bus --> cases[cx-case-pipeline]
  browser[Dashboard] -->|read API| api
  table --> api
```

The API, worker, evaluator and simulator are separate Lambda functions. Of the infrastructure code, the
[deployment roles](#deployment-roles) and the storage (`infra/`: table, queues, archive bucket) are written, not applied.

| Decision | Why | Price |
| --- | --- | --- |
| A queue between the API and the metrics | A burst makes the queue longer instead of losing events. | Metrics lag behind during a burst. |
| Dedupe marker and counters in one transaction | An event delivered twice is counted once, even after a crash. | About 9 write units per event, the largest cost. |
| Minute buckets keyed by event time | Late and out-of-order events land in the right minute. | A late event does not reopen a window already judged. |
| Latency histogram, not raw latencies | A minute has a constant size and buckets add up into any window. | p95 is a bucket's upper bound, not exact. |
| Rules evaluated on a schedule, not per event | Silence produces no event, so something has to look for it. | Up to about a minute of delay, and reads that grow with the number of accounts. |
| Outbox for `incident.detected` | An incident is never stored without its announcement, or the reverse. | Consumers must dedupe on `event_id`. |

## Behaviour under pressure

When events arrive faster than the worker can record them, the metrics get late, not wrong:

| Situation | What happens |
| --- | --- |
| Traffic above the worker's capacity | The API keeps answering 202 and the queue grows. Events are recorded late, but in the minute they happened. |
| The backlog lasts for days | A message waits up to 4 days (the SQS default retention, which the deployment must keep). Older messages are lost. |
| Many events for one account at once | Workers conflict on the same counters. Each retries up to 4 times with backoff, then hands the message back to the queue. |
| The table or archive is unavailable | Messages return to the queue. After 3 receives they move to the dead-letter queue, from which they can be sent again. |
| The queue is unavailable | The API answers `503` with `Retry-After`. Sending the same `event_id`s again is safe. |
| The backlog exceeds 15 minutes | Active accounts can look silent and get a false `inactivity` incident, resolved once the worker catches up. |
| More accounts than one evaluator run can judge | The run stops after 40 s and the last accounts are not judged. |

`make load` reproduces the backlog and the false silence; see the [load test](#load-test) for results.

## Cost

Target: at most US$ 1 a month. **This is an estimate, not a bill**: it uses AWS list prices for us-east-1 read in
December 2026 (DynamoDB on demand: US$ 0.625 per million write units, US$ 0.125 per million read units) and the public
demo's traffic, which is 4 simulated accounts and at most 3,000 events a day.

| Item | Per 30 days | Estimate |
| --- | --- | --- |
| Recording events | 90,000 events × 9 write units | US$ 0.51 |
| Evaluator | 43,200 runs × 9.5 read units | US$ 0.05 |
| Dashboard, open all day, every day | 259,200 snapshots × 8.5 read units, per running API instance | US$ 0.28 |
| Analytics at its daily cap | 15,000 queries × (2.5 read units + 1 write unit) | US$ 0.01 |
| **Total** | | **US$ 0.85** |

- **Not priced yet:** SQS requests (including idle polling), S3 requests, API Gateway, logs and storage. They will be
  measured after the first deployment. Lambda should fit its free tier (1 million requests and 400,000 GB-seconds a
  month).
- **What bounds it:** `SIM_DAILY_CAP` and `ANALYTICS_DAILY_CAP` per UTC day, the ingest token, and a 10-second cache
  for the dashboard. The cache is per instance, so the deployment must also cap the API's concurrency.
- **What makes it grow:** events cost about US$ 5.60 per million in writes, and the evaluator adds about US$ 0.01 a
  month per account.

## Run locally

Needs Go and Docker Compose (`make e2e` also uses `curl` and `jq`); no AWS account. DynamoDB Local and ElasticMQ
stand in for DynamoDB and SQS.

```sh
make dev                              # start the stack, create the table, serve on 127.0.0.1:8080
curl -s localhost:8080/healthz        # process is alive
curl -s localhost:8080/readyz         # table and telemetry queue are reachable
```

Stop the API with Ctrl+C, then `make down`. Settings come from `.env` if present, otherwise `.env.example`.

## Send telemetry

`POST /v1/events` takes one event, or up to 100 as `{"events":[...]}` (256 KiB at most), with a bearer token
(`INGEST_TOKEN`). Fields are defined in [the event schema](contracts/events/telemetry.event.json). `occurred_at`
must be at most 7 days old and at most 5 minutes in the future, so this example stamps the current time (the
[batch sample](contracts/events/samples/telemetry.batch.json) shows the same shape with fixed dates):

```sh
TOKEN=$(grep '^INGEST_TOKEN=' .env.example | cut -d= -f2-)   # use .env if you have one
NOW=$(date -u +%Y-%m-%dT%H:%M:%SZ)
curl -s -X POST localhost:8080/v1/events \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"events":[
    {"event_id":"tel-demo-0002","account_id":"acct-demo-001","type":"api_call","status":"error",
     "latency_ms":2300,"occurred_at":"'"$NOW"'","endpoint":"/v1/payments"},
    {"event_id":"tel-demo-0003","account_id":"acct-demo-002","type":"login","status":"ok","occurred_at":"'"$NOW"'"}
  ]}'
# 202 {"accepted":2}
```

| Status | `error.code` | Meaning |
| --- | --- | --- |
| 202 | — | Queued for processing. |
| 400 | `invalid_json`, `invalid_request`, `invalid_events` | `details` lists bad request fields; `events` lists bad events by index. |
| 401 | `unauthorized` | Missing or wrong token. |
| 413 | `payload_too_large` | Body over 256 KiB. |
| 415 | `unsupported_media_type` | `Content-Type` is not `application/json`. |
| 503 | `unavailable` | Could not queue; retry after `Retry-After` seconds. |

A request is all or nothing: if any event is invalid, none are accepted. After a 503 some events may already be
queued; send the whole request again with the same `event_id`s, because processing is deduplicated on
`event_id`.

To send fresh sample events without writing JSON, with `make dev` running:

```sh
make emit-telemetry                                  # 3 events, every second one an error
make emit-telemetry ARGS="-n 250 -status error -dup" # 3 requests, then the same events again
```

## Simulator

`cmd/simulator` sends synthetic traffic of a fleet of accounts (`acct-sim-001`…) to `POST /v1/events`:

| `-scenario` | Traffic | What the [default rules](#alert-rules) see |
| --- | --- | --- |
| `normal` (default) | Mostly fast API calls and some logins, few errors. | Nothing. |
| `spike` | As `normal`, but in the last 5 complete minutes half of the first account's calls fail and all are slow. | `error-rate` and `latency-p95` on that account. |
| `silent` | As `normal`, but the first account stopped 15 minutes ago. | `inactivity` on that account. |
| `load` | As `normal`, at `-rate` events per second for `-duration`. | Nothing. |

`normal`, `spike` and `silent` send the last `-minutes` complete minutes at once, so they can be evaluated right away.
Run the evaluator within a couple of minutes: the spike soon leaves the 5-minute window, and an account that gets no
more traffic counts as silent 15 minutes later. `normal -live` sends in real time until `-duration` ends or Ctrl+C.
`load` keeps at most 8 requests in flight; if the API cannot keep up, it sends less than asked and reports the rate it
achieved.

| Flag | Default | Meaning |
| --- | --- | --- |
| `-accounts`, `-prefix` | 5, `acct-sim-` | The fleet. |
| `-per-minute` | 10 | Events per account and minute (not `load`). |
| `-minutes` | 10 (`silent`: 20) | Complete minutes to send. |
| `-rate`, `-duration` | 50, 30s | `load`; `-duration` also ends `-live`. |
| `-run` | new | Run id. Event ids derive from it, so repeating one within the same minutes is deduplicated. |
| `-max-events` | 10000 | **Cost guard:** a run that would send more does not start, and an endless `-live` run stops there. On AWS every event costs money. |

To see incidents open, with each of the first two commands in its own terminal:

```sh
make dev                                # API
make worker                             # queue consumer
make simulate ARGS="-scenario spike"
make simulate ARGS="-scenario silent -prefix acct-quiet-"
make evaluator ARGS="-once"             # once the worker has caught up
```

### Scheduled demo traffic

`cmd/simschedule` is a Lambda entry point meant to run every 5 minutes (the schedule itself is not deployed yet). A run
sends the last complete 5-minute slot of four accounts (`acct-demo-sim-001`…`004`) straight to the telemetry
queue. The traffic is a pure function of the clock:

- all accounts send 2 events per slot;
- at 03, 09, 15 and 21 h UTC, account 001 spikes (8 events a minute, half failing, all slow) for 10 minutes;
- at 06 and 18 h UTC, account 002 is silent for 40 minutes.

A repeated slot (retry, duplicate schedule) has the same event ids, so the worker counts it once. Locally,
`make sim-schedule` sends one slot.

**Daily cap:** before sending, a run reserves its events in DynamoDB; `SIM_DAILY_CAP` (default 3000, at most 10000)
bounds what is sent on a UTC day, and a full schedule needs 2576. A run over the cap sends nothing. A failed publish
keeps its reservation, so the cap holds even with retries.

**Cost:** an event takes about 9 write units, so 3,000 a day is about 90,000 events a month, roughly US$ 0.50
(see [Cost](#cost)).

## How events are processed

The API puts one message per event on the queue. In another terminal, with `make dev` running, `make worker`
consumes it and `make metrics ARGS="-account acct-demo-001"` prints what was stored.

For each event the worker writes, in one DynamoDB transaction, a dedupe marker (`event_id`, kept 12 days: longer
than the 7 days in which an event is accepted plus the 4 days a message can wait in the queue), the account's bucket
for the minute of `occurred_at` (totals, errors, latency histogram, kept 48 h after that minute), the account's totals
for the UTC day of `occurred_at` and the account's event count. Then it archives the raw events of the batch.

- **Duplicates** (resent requests, redelivered messages) find the marker, so the whole transaction is refused and
  nothing is counted twice.
- **Out-of-order** events go to the minute in which they happened, not the minute they arrived, and the account's
  last-seen time only moves forward.
- **Backlogs** do not make events too old: the age limit of an event is checked against the time it was queued, not the time the
  worker gets to it.
- **Failures** are retried per message: only the failed ones of a batch return to the queue, and after 3 receives
  they move to the dead-letter queue. Messages that can never be valid are logged and dropped.

## Window metrics, p95 and silent accounts

`make metrics ARGS="-account acct-demo-001 -window 5m"` sums the minute buckets of the last 5 minutes into the
error rate, the p95 latency and the time since the account was last seen. p95 comes from a histogram with fixed
buckets (25 ms to 10 s, plus one above): it is the upper bound of the bucket that holds the 95th-percentile event,
so the error is at most that bucket's width, and a result of 10000 means 10 s or more. In exchange, a minute has a
constant size however much traffic it saw, buckets merge by addition into any window, arrival order does not
matter, and no latency is stored per event.

An account that goes silent writes nothing, so it cannot be noticed from new data. Each account's summary item is
in a sparse, keys-only index (`gsi1`), written once when the account is first seen; `make metrics ARGS="-accounts"`
lists it. An account drops out when its summary expires, 12 days after its last event.

## Raw archive and analytics

| What | Where | Kept | Guarantee |
| --- | --- | --- | --- |
| Daily totals and errors per account | DynamoDB, `ACCT#<id>` / `DAY#<yyyy-mm-dd>` | 9 days from the start of the day | exactly once |
| Every valid raw event | `raw/dt=<yyyy-mm-dd>/hour=<HH>/<unix-nanos>-<random>.jsonl.gz` | 8 days (S3 lifecycle rule on AWS; the telemetry is synthetic simulator traffic) | at least once |

The archive is gzipped JSON Lines, one event per line, one object per worker batch. Locally it is written under
`ARCHIVE_DIR` (`./dist/archive`); with `ARCHIVE_BUCKET` set, to that S3 bucket. The date and hour in the key are
those of processing (UTC), not of `occurred_at`. The partitions are Hive-style, so the data can be queried with
Athena later.

- **Rollups are exactly once** because they are written in the same transaction as the dedupe marker.
- **The archive is at least once**: redelivered and resent events are written again, so consumers of the archive
  must dedupe by `event_id`. If the archive cannot be written, the whole batch returns to the queue; the retry is
  a duplicate for the metrics and is archived then.

"Which accounts had the most errors last week" is answered from the rollups: list the accounts, then one query per
account over its day items, without reading a single raw event. The raw archive is for ad-hoc questions that no
rollup was built for. Try it with `make metrics ARGS="-top-errors 7d"` (today and the 6 days before).

## Alert rules

`internal/rules` defines when an account is in trouble and evaluates that from its metrics; the
[evaluator](#incidents) runs it. A rule set is a JSON document, `{"rules":[...]}`, of 1 to 20 rules; the built-in one is
[default.json](internal/rules/default.json). Parsing is strict: an unknown field, a field that does not apply to the
type, a duplicate id or a value out of range rejects the whole document.

| Field | Meaning |
| --- | --- |
| `id` | Stable slug, `^[a-z0-9][a-z0-9-]{0,39}$`, unique. |
| `type` | `error_rate`, `latency_p95` or `inactivity`. |
| `threshold` | `error_rate`: fraction between 0 and 1 (`0.1` is 10%). `latency_p95`: milliseconds, below 10000. `inactivity`: whole minutes of silence, 1 to 10080. |
| `window_minutes` | 1 to 60 complete minutes, not counting the current one. Not allowed for `inactivity`. |
| `min_events` | At least 1: events in the window (`error_rate`), events with a latency in the window (`latency_p95`), events in the account's lifetime (`inactivity`). |
| `severity` | `low`, `medium`, `high` or `critical`. |

`error_rate` and `latency_p95` are breached strictly above the threshold, `inactivity` from the threshold on. p95 is a
bucket upper bound, so latency thresholds work best on a bucket bound (25, 50, 100, 200, 300, 500, 750, 1000, 2000,
5000).

A rule is `breached`, `healthy` or `insufficient_data`. Too few events, or an account never seen, is
`insufficient_data`, never `healthy`: silence does not show that a problem is over.

| Default rule | Breached when | Needs | Severity |
| --- | --- | --- | --- |
| `error-rate` | error rate above 10% over 5 minutes | 20 events | high |
| `latency-p95` | p95 above 2000 ms over 5 minutes | 20 latency samples | medium |
| `inactivity` | silent for 15 minutes | 20 events in total | medium |

## Incidents

The evaluator judges every account against the rules and keeps at most one incident per account and rule. With the
API and `make worker` running, `make evaluator` runs it once a minute (`make evaluator ARGS="-once"` runs it once).
`cmd/evaluator` also has a Lambda handler for a one-minute schedule, but nothing is deployed. Opened incidents are
[announced](#announcing-incidents) on the event bus; resolved ones are not, as there is no contract for that.

| Rule result | No incident, or expired | Open | Resolved |
| --- | --- | --- | --- |
| `breached` | open one | keep it | ignore during the cooldown, then open a new one |
| `healthy` | — | resolve it and start the cooldown | — |
| `insufficient_data` | — | — | — |

- **One per problem.** Opening, resolving and extending are conditional writes, so overlapping or repeated runs
  cannot open the same incident twice.
- **Cooldown.** An account that flaps does not get a new incident right after one was resolved.
- **Expiry.** An incident is kept 24 h after it was opened, resolved or last confirmed. A problem that lasts is
  extended when less than 12 h are left. An open incident that can no longer be judged (too little data) simply
  expires; until then, the same rule opens no other incident for that account.

| Variable | Default | Meaning |
| --- | --- | --- |
| `ALERT_RULES` | empty | Inline JSON rule set; empty means the built-in rules. |
| `INCIDENT_COOLDOWN` | `30m` | Go duration, from `1m` to `24h`. |
| `EVENT_BUS_NAME` | empty | EventBridge bus that receives the events; required on Lambda. Empty uses the local queue. |
| `BUS_OUT_QUEUE_NAME` | `cx-account-monitor-bus-out` | Local stand-in for the bus, used when `EVENT_BUS_NAME` is empty. |

**Limitation:** an account's last-seen time moves only when the worker has processed an event, so a queue backlog
longer than the inactivity threshold can make active accounts look silent.

### Announcing incidents

Each opened incident is announced as [`incident.detected`](contracts/events/incident.detected.json) with source
`cx.incident-service` and `event_id` `<incident_id>:incident.detected`.

- **Outbox.** The incident and its event are written in one transaction, so there is never one without the other.
- **Flush.** After every run, failed or not, the evaluator publishes up to 100 pending events, oldest first, and
  deletes each one the bus accepted. There is no separate sweeper: what a crash or a bus outage left behind goes out
  on a later run. A run stops after 3 failures, and an event not delivered within 24 h is given up.
- **At least once.** An event is sent again, with the same `event_id`, when it could not be removed after publishing,
  and overlapping runs may both send it. Consumers must dedupe on `event_id`.

Locally the events go to the `cx-account-monitor-bus-out` queue of ElasticMQ, in the envelope EventBridge would
deliver. A stack started before this queue was added needs `make down` once.

## Read API

Two public, read-only endpoints (no token; the data is synthetic) for a dashboard that polls about every 15 s.

```sh
curl -s localhost:8080/v1/accounts
# {"generated_at":"2026-01-02T12:00:00Z","truncated":false,"accounts":[{"account_id":"acct-sim-001",
#  "status":"alerting","last_seen_at":"2026-01-02T11:59:58Z","inactive_seconds":2,"events_total":80,"open_incidents":1,
#  "window":{"minutes":5,"total":40,"errors":20,"error_rate":0.5,"p95_latency_ms":5000}}]}

curl -s 'localhost:8080/v1/incidents?status=open'   # status is optional: open or resolved
# {"generated_at":"2026-01-02T12:00:00Z","truncated":false,"incidents":[{"id":"INC-…","account_id":"acct-sim-001",
#  "rule_id":"error-rate","severity":"high","status":"open","summary":"…","value":0.5,
#  "opened_at":"2026-01-02T11:59:00Z","resolved_at":null}]}
```

- `window` covers the last 5 complete minutes. Accounts are `alerting` while they have an open incident, and incidents
  are listed open first, then newest first.
- **Cache.** Both endpoints read one in-memory snapshot, rebuilt at most every 10 s (per running instance) by one
  request at a time. If a rebuild fails, the last snapshot is served while it is under 60 s old, then `503`.
- **Limits.** At most 50 accounts, in id order; `truncated` says there are more, whose incidents are left out too. One
  build takes 1 + 3 × accounts DynamoDB requests and at most 5 s.

## Analytics API

A public, read-only ranking of the accounts with the most errors over a range of UTC days.

```sh
curl -s 'localhost:8080/v1/analytics/top-errors?from=2026-01-01&to=2026-01-02'
# {"generated_at":"2026-01-02T12:00:00Z","from":"2026-01-01","to":"2026-01-02",
#  "accounts":[{"account_id":"acct-sim-001","errors":20,"total":40}]}
```

- **Limits.** `from` and `to` are both required and inclusive: at most 8 days, `to` no later than today and `from` no
  earlier than 8 days ago. At most 10 accounts.
- **Cache.** Each range is cached in memory for 60 s (per running instance).
- **Daily cap.** Each uncached query uses one unit of `ANALYTICS_DAILY_CAP` (default 500, 1 to 5000). Once it is used
  up, uncached ranges get `429 daily_limit_reached`, with `Retry-After` set to the next UTC midnight.

## Dashboard

The API serves a public page at `/` that shows the open incidents, the accounts and the recently resolved incidents.
It is embedded in the binary (plain HTML, CSS and JavaScript, nothing from a CDN) and polls the
[read API](#read-api) every 15 s while the tab is visible.

Run `make dev`, then open <http://127.0.0.1:8080/>. To see an incident locally, keep `make dev` running and, in other
terminals:

```sh
make worker                             # queue consumer
make simulate ARGS="-scenario spike"
make evaluator ARGS="-once"             # once the worker has caught up
```

## Load test

`make load` runs the built API, worker and evaluator against a fresh local stack and removes it afterwards. It needs
Docker, `curl` and free ports, and refuses to start if the API port or the compose stack is already in use. A run took
about 2 to 3 minutes on the machine below. It fails only when an invariant breaks; times and rates are reported,
never asserted.

| Phase | What it does | Must hold |
| --- | --- | --- |
| 1. Backlog | Sends 200 events/s for 10 s over 20 accounts, with no worker running. | No failed request; queue depth equals the accepted events. |
| 2. Drain | Starts one worker and times it until the queue is empty. | The accounts' stored totals add up to the accepted events; no dead letters. |
| 3. False silence | Queues fresh events of an account last seen 20 minutes ago, and evaluates before and after the drain. | An `inactivity` incident opens, then resolves. |
| 4. Evaluator | Adds 300 active accounts and times one `evaluator -once`. | Every account is evaluated, none fails. |

Results of one run on a 2-core laptop with 3.7 GB of RAM, with DynamoDB Local and ElasticMQ on the same machine:

| Measure | Result |
| --- | --- |
| Backlog | 2000 events accepted at 198.1 events/s (200 asked), 0 failed, queue depth 2000 |
| Drain, one worker | 2000 events in 36.0 s (55 events/s), 2000 stored, 0 dead letters |
| False silence | incident opened with 10 events still queued, resolved after the drain |
| One evaluator run | 321 accounts in 1.9 s (6.0 ms per account, including process start) |

**These are local numbers. They say nothing about the throughput or latency of the service on AWS**, where nothing
has been measured. On AWS, the roughly 3,500 events of a run would cost about US$ 0.02 in DynamoDB writes (an estimate
from list prices).

- **A backlog can raise false alarms.** Phase 3 shows the [limitation of the evaluator](#incidents): last-seen moves
  only when the worker processes an event, so an account whose new events are still queued looks silent. The incident
  resolves on the first run after the worker catches up.
- **The evaluator has a time limit.** It judges accounts one after another and a run stops evaluating after 40 s
  (publishing the pending events then has 10 s more). The next run starts from the first account again, so with a fleet
  too large for one run the last accounts would never be judged.

## Deployment roles

`infra/bootstrap` defines the two IAM roles GitHub Actions uses through OIDC, so no AWS key is stored anywhere. The
owner applies it by hand (`make bootstrap-plan`, then `make bootstrap-apply`, with `AWS_PROFILE` set); CI never does.
It has not been applied yet.

| Role | Used by | Can |
| --- | --- | --- |
| `cx-account-monitor-deploy` | Jobs approved for the `prod` environment | Manage this project's resources, matched by name prefix where AWS allows it. |
| `cx-account-monitor-plan` | Pull requests | Read configuration. Secrets, table items, messages, log events and other projects' files are denied. |

Every role the pipeline creates must carry a permissions boundary that lists the most a function may do, so a
compromised pipeline cannot give itself administrator rights. It cannot change its own roles, the boundary or the
bootstrap state either. `make tf-test` checks these rules offline.

## Development

```sh
make fmt lint test build
make test-integration   # against the compose stack
make e2e                # end to end: API, queue, worker, metrics, incidents and events; stop `make dev` first
make tf-fmt tf-test     # Terraform format, validation and policy tests; no AWS access
make load               # local load test, see above; stop `make dev` first
```

## License

MIT — see [LICENSE](LICENSE).
