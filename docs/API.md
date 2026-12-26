# Relay HTTP API

The local base URL is `http://127.0.0.1:8080`. Supply `Authorization: Bearer <key>` on all `/v1` requests. Issue an application key using the [operator CLI](APPLICATIONS.md). Jobs, lists, stats and schedules are scoped to the authenticated application. Use TLS when crossing a network boundary. Responses include a server-generated `X-Request-ID`. Request logs include the registered route pattern, status, duration and request ID. Normal requests log at debug level.

## Submit a job

`POST /v1/jobs` accepts one JSON object of at most 1 MiB. Send `Content-Type: application/json`. Unknown fields, duplicate fields, trailing JSON, and non-integral numeric parameters are invalid.

| Field | Rules |
| --- | --- |
| type | Required nonblank string, at most 128 UTF-8 bytes. Use any name your own workers handle. `webhook.deliver` and `demo.*` run on the built-in worker. |
| queue | Optional workload route, default `default`. See [queue naming and consumption](APPLICATIONS.md). |
| payload | Required JSON value, including null, representable as PostgreSQL jsonb. |
| priority | Integer from −1000 to 1000. Default 0. Higher runs first among eligible jobs. |
| max_attempts | Integer from 1 to 1000. Default 5. |
| delay_seconds | Integer from 0 to 31536000. Default 0. Relative to submission in PostgreSQL. |
| predecessor_id | Optional UUID of one existing job owned by this application. Immutable. |
| idempotency_key | Optional nonblank string up to 256 UTF-8 bytes. Unique within the application. |

Example request:

```json
{"type":"demo.wait","payload":{"duration":"2s"},"delay_seconds":10,"idempotency_key":"example-1"}
```

Example creation response (201):

```json
{"id":"14fb7078-456a-49a7-a143-a687464bcb8f","type":"demo.wait","queue":"default","status":"queued","priority":0,"attempt_count":0,"max_attempts":5,"scheduled_at":"2026-11-17T15:00:10Z"}
```

The Location header points to the job. Identical replays receive HTTP 200 and current metadata. Changing a submission parameter with the same key returns 409. The original relative delay and original attempt budget are used for comparison across retries.

## Submit many jobs at once

`POST /v1/jobs/batch` accepts `{"jobs": [...]}` with 1 to 500 jobs, in the same format as a single submission but without `predecessor_id`. To link jobs, submit a [workflow](WORKFLOWS.md).

- **All or nothing.** The jobs share one transaction. If one is invalid, conflicts with an earlier key or goes over a limit, none are kept. A 400 names the first job at fault, such as `jobs[3]`.
- **Safe to send again.** With idempotency keys, a repeated batch returns the original jobs.
- **Answers in order.** `{"jobs": [...], "created": 2}`. Each job has `created`, false if its key already named a job. The status is 201 if anything was created and 200 if not.

The whole request still has to fit in 1 MiB.

## Inspect and list

`GET /v1/jobs/{id}` takes a UUID. Returns 200 with the same public fields as submission, plus `created_at`, and optional `completed_at` (successful completion) and `last_error` (most recent recorded handler error). The scheduled time is a lower bound on eligibility and can move after failure. The API omits payload, worker identity, and ownership token. Handler authors should keep credentials and private payload data out of error messages.

`GET /v1/jobs?status=queued&type=demo.wait&limit=25` returns a page. All parameters are optional. Valid statuses are queued, running, succeeded, dead, and cancelled. The type filter is exact. Limit is 1–100, default 25. An empty page is:

```json
{"jobs":[],"next_cursor":null}
```

For subsequent pages, pass the returned opaque string as `cursor` with the same filters. Ordering is newest creation first, then descending UUID. Pages reflect live data; jobs can leave a filtered result between requests.

## Change job state

| Endpoint | Behavior |
| --- | --- |
| `POST /v1/jobs/{id}/cancel` | Atomically changes queued to cancelled. A worker that already claimed the job retains ownership. |
| `POST /v1/jobs/{id}/retry` | Atomically returns a dead job to the queue, makes it immediately eligible, and increases its maximum attempts by one. Attempt numbers continue from the last claim. |

Send an empty body. Both return the updated job detail on success (200), 404 for an unknown job, or 409 for a disallowed transition. A budget at PostgreSQL's integer maximum cannot be extended.

## Stats and health

`GET /v1/stats` returns application-scoped counts for all five states, queue_depth (all queued jobs including delayed jobs), running and dead counts, oldest_queued_age_seconds (since creation, null if empty), and completions_last_60s (successful completions during the trailing minute). All metrics come from a single database snapshot.

`GET /healthz` returns 200 with `{"status":"alive"}`. `GET /readyz` returns 200 with `{"status":"ready"}` when the PostgreSQL session is writable, the migration ledger matches versions 1–12 and core relations resolve. Failure or a timeout after one second returns 503. Both probes are public.

## Admission and errors

`RELAY_MAX_ACTIVE_JOBS` limits the sum of queued and running jobs. A claim or automatic retry keeps its slot. Cancellation, permanent failure and success release it. When enabled, admissions acquire the same PostgreSQL transaction advisory lock. A new submission or manual retry that would exceed capacity rolls back. Identical replays remain available at capacity. Configure all API replicas identically and submit through the API for this limit to hold. Direct SQL and unrestricted in-process producers bypass it. Serialized admissions and exact counts trade write throughput for a strict limit.

Errors use the following envelope:

```json
{"error":{"code":"QUEUE_FULL","message":"Admission limit reached."}}
```

| HTTP | Meaning |
| --- | --- |
| 400 | Invalid JSON, input, UUID, or pagination parameter |
| 401 | Missing or incorrect bearer credential |
| 404 | Job or endpoint absent |
| 409 | Idempotency conflict or invalid transition |
| 413 | Submission body exceeds 1 MiB |
| 429 | Job or schedule admission limit reached (`QUEUE_FULL`) |
| 500 | Unexpected internal failure |
| 503 | Database unavailable or operation timed out |

An interrupted response can leave a client uncertain whether a submission committed. Retry with the same idempotency key. Workers provide at-least-once execution; external effects still require idempotent handlers.

## Recurring schedules

All four schedule endpoints require the same bearer credential as jobs. Schedule timestamps are PostgreSQL instants. Cron matching uses UTC.

A positive application budget limits both enabled schedules and schedules created in the preceding minute. Disabling a schedule frees an enabled slot immediately. Its creation still counts for a minute. These counts are separate from job admission. See [application budgets](APPLICATIONS.md). A webhook-only deployment accepts only `webhook.deliver` for new jobs and schedules. API saturation can return 503 with Retry-After before authentication. Back off and preserve the original job key. Resolve uncertain schedule creation by checking existing schedules before resubmitting.

| Method and path | Result |
| --- | --- |
| POST /v1/schedules | 201 with schedule and Location header. Each successful POST creates a distinct schedule, including repeated names. |
| GET /v1/schedules | 200 with `{"schedules":[...],"next_cursor":null}`. Includes disabled schedules. Accepts the same limit (default 25, maximum 100) and cursor format as jobs, ordered by descending creation time and ID. |
| GET /v1/schedules/{id} | 200 with the schedule, or 404 for a missing UUID. |
| DELETE /v1/schedules/{id} | 200 with the disabled schedule, including on repeated deletion. Already enqueued jobs retain their state. If dispatch wins the row lock first, its job remains queued or executing. |

Example creation request:

```json
{"name":"Weekday report","cron":"0 9 * * MON-FRI","type":"demo.sleep","payload":{}}
```

Example response:

```json
{"name":"Weekday report","cron":"0 9 * * MON-FRI","type":"demo.sleep","payload":{},"queue":"default","id":"14fb7078-456a-49a7-a143-a687464bcb8f","enabled":true,"next_run":"2026-11-18T09:00:00Z","created_at":"2026-11-17T15:00:00Z","updated_at":"2026-11-17T15:00:00Z"}
```

The four fields shown are required. An optional queue field defaults to default and is inherited by each occurrence. Name and type are nonblank strings of up to 128 UTF-8 bytes. Payload can be any PostgreSQL jsonb value, including null. The existing 1 MiB body limit, strict field validation, JSON errors, and UUID validation apply. Schedules store and return the payload to authenticated clients. A disabled schedule retains its last planned next_run for inspection.

Cron expressions (up to 256 bytes) use minute, hour, day of month, month, and day of week in order. The parser supports wildcards, lists, ranges, steps, and standard three-letter month and weekday names. Sunday is 0. When both day fields are restricted, either may match. Seconds, descriptors such as `@daily`, question marks and time-zone overrides are rejected. Creation requires a calculable future match.

Every accepted occurrence uses one job slot under the active-job limit. A full queue defers dispatch. Overdue schedules submit their oldest outstanding occurrence once and skip intermediate matches up to dispatch time. Generated jobs use priority zero and five maximum attempts. Future dispatch requires a running API process; execution requires a worker registered for the job type.

## Console and CLI extensions

The [OpenAPI 3.1 contract](openapi.json) covers the public application operations and incoming webhook format. The studio uses port 8180, the original local Compose API uses 8080. The console on 4180 provides an expandable reference and a same-origin interface. The API remains independently usable.

- Job lists additionally accept exact id and schedule_id plus created_from, created_to, scheduled_from and scheduled_to. Use RFC3339 instants. Lower bounds are inclusive, upper exclusive. Scheduled filters compare current eligibility, including retry backoff. Pass the same filters with the next cursor. Application scope always comes from authentication.
- Detail and list entries include retry_initial_seconds and retry_max_seconds, optional lease_expires_at and optional schedule_id and occurrence_at. No claim token is returned. GET /v1/jobs/{id}/attempts shows the newest 50 in descending order. Set before to the lowest attempt number for older rows. Only known failure categories are shown. Payload shape and bytes use PostgreSQL jsonb text, with a limited event UUID or demo duration preview. Original job detail last_error is retained for compatibility. Treat it and schedule payloads as sensitive.
- GET /v1/overview?range=1h accepts 1h, 24h and 7d. Twelve equal UTC buckets count successful completions. Retry attempts are starts numbered above one. Failure and expiry counts are outcomes of starts inside the window. Execution averages finished attempts. Queue wait averages first starts minus requested time or creation plus relative delay, clipped at zero. Empty averages are null. Queues show up to 50 active routes by current pending depth. Counts from /stats and /overview are separate snapshots.
- PATCH /v1/schedules/{id} accepts only a cron replacement and recomputes the next future tick without enabling a paused schedule. POST /v1/schedules/{id}/resume skips missed paused ticks. Enabled capacity is checked under the same application lock as creation. Resumption creates no schedule row. A running dispatch can win the schedule row lock first. A scheduled webhook with the literal event_id "$occurrence" derives a stable UUID from the schedule UUID and UTC due instant. Fixed IDs retain the original behavior.
- GET /observer is a separate optional read-only endpoint in the OpenAPI contract. Set RELAY_OBSERVER_TOKEN or its file source to an independent random value of at least 32 characters. It is disabled by default. It lists up to 100 recently created applications, aggregate workload and unrevoked key counts. It never issues credentials or permits application impersonation. It returns worker observations from the last 24 hours. Reporting and draining become stale after six seconds without contact. Stopped marks an explicit exit report. The database supplies observation time.

### Retry policy

Migration 007 adds retry_initial_seconds (default 1) and retry_max_seconds (default 300). For immediate and delayed submissions use integers with 1 ≤ initial ≤ maximum ≤ 3600. They participate in idempotency comparisons. Schedule occurrences use defaults. On a retryable failure or expired lease with remaining attempts, the ceiling is the lesser of the cap and the base doubled for each preceding attempt. Relay samples between half the ceiling and the ceiling. Thus the first default delay is 0.5–1 second. Jitter spreads concurrent retries. Worker and webhook deadlines are independent operator settings. A permanent error stops automatic retries immediately. A manual retry increments the budget by one, keeps numbering and never resets the original replay comparison. A permanent error can leave unused attempts. A failed manual attempt may still have budget available if the later failure is transient.

## Execution and history

Migration 008 adds operator-managed fields to `GET /v1/overview`. Zero `max_concurrent` removes the per-application ceiling. `active` counts running rows, including expired leases awaiting recovery. `eligible` counts due queued rows with satisfied dependencies allowed by current queue and priority policy, whether or not a matching worker exists. `max_priority` defaults to 1000 and empty `allowed_queues` allows every route. `limit` remains submissions per minute. No application-facing endpoint writes these values.

`activity.attempts` counts starts within the selected window. Divide retries or failed outcomes by that count for the displayed shares. Expiry is separate. The two percentile arrays contain p50, p95 and p99 milliseconds in order, or null for no samples. `queue_percentiles` uses eligible wait at the first start. For recurring jobs eligibility begins at the due tick. `execution_percentiles` measures start through recorded finish including lease recovery. These are continuous sample quantiles, not handler CPU times. Manual retries retain their attempt numbers.

A new job or schedule outside policy receives HTTP 403 with code `POLICY_DENIED`. Correct the request or ask the operator to review its scope. Replays of identical submissions still return the stored identity. Edits and resumptions of restricted schedules are rejected. Existing work may be held, including manual retries. Cancellation and pausing remain available.

`GET /v1/audit` returns `events` and nullable `next_cursor`. Filter with exact `action`, `resource_id` UUID and RFC3339 `from` inclusive and `to` exclusive. Supply the returned cursor as `before` with the same filters. Pages contain at most 25 events in descending identity order. IDs are decimal strings. Identity allocation can precede commit, so refresh the newest page to catch concurrent changes. Only `GET /observer/audit` accepts an optional `application_id` UUID. It requires the observer bearer even for a single application. The observer routes are disabled unless configured.

Actions include job.cancel, job.retry, schedule.create, schedule.edit, schedule.pause, schedule.resume, application.policy, credential.issue and credential.revoke. Successful changes include actor, owner, timestamp, resource identifier and selected before/after fields. No historical backfill occurs. Actor is the authenticating key UUID, legacy designation or database session role. It identifies a credential, which may be shared by multiple humans.

## Job dependencies (migration 009)

Send `predecessor_id` on job submission only. Omit for independent work. Responses to submission and individual reads include it when linked. A replay must match the original link, including absence. A different valid link on a used key conflicts (409). Parent validation runs first, so unknown and foreign parents give 404 even on replay. Malformed IDs and a 65th edge give 400. The existing rate, depth, type, priority and queue checks still apply.

`GET /v1/jobs/{id}/dependencies` returns one application-scoped snapshot. It contains `as_of`, `lineage` from root through the requested node, `children` (up to 25 direct children in UUID order) and nullable `next_cursor`. Pass the returned UUID unchanged as `?after=...` to include the first unseen child. Refresh from the start after concurrent insertions. Follow child IDs to explore deeper branches. Unknown and foreign roots give 404.

Nodes include id, predecessor_id, type, depth, attempt_count, scheduled_at, completed_at, status and eligibility. A queued node reports the first applicable condition in order.

1. `dependency` while its direct parent lacks committed success. Inspect lineage for dead or cancelled ancestors.
2. `scheduled` until the job's due time, including backoff.
3. `restricted` for a current queue or priority restriction.
4. `capacity` when running rows fill the application's hard limit.
5. `eligible` otherwise. No worker or position is guaranteed.

Other states report their lifecycle status. Overview eligibility counts work ready before the capacity check. First-attempt queue wait excludes time until both the schedule and predecessor permit release. A linked insert emits one transactional `job.link` event with the child as resource and predecessor UUID in the result. See [recovery](RUNBOOK.md#held-jobs).

## Workflows (migration 010)

`POST /v1/workflows` accepts a name, an optional `idempotency_key` and 1 to 100 jobs with up to 500 links. Each job takes the fields of a normal submission plus a `key` that is unique in the workflow and an `after` list of the keys it waits for. Relay stores all of it or none of it. A cycle, an unknown key or a duplicate key returns 400 and names the jobs involved. An identical replay returns the original workflow with 200, and different content under the same key returns 409.

`GET /v1/workflows` lists workflows, newest first, with a count of jobs in each state. `GET /v1/workflows/{id}` adds every job, how many prerequisites each still waits on (`waiting_on`) and, once all jobs succeed, the `critical_path` that set the finish time. `POST /v1/workflows/{id}/cancel` cancels jobs that have not started. `POST /v1/workflows/{id}/retry` gives each failed job one more attempt. See [Workflows](WORKFLOWS.md).

## Remote workers (migration 011)

Workers in your own code use `POST /v1/claims` and then `heartbeat`, `complete` or `fail` under `/v1/jobs/{id}`. Each needs the `lease_token` from the claim. A claim only returns jobs that belong to the calling application, with a type the worker listed. The error `LEASE_LOST` (409) means another worker may already have the job. See [Write your own workers](WORKERS.md). A deployment with `RELAY_WEBHOOKS_ONLY` set doesn't offer these routes.

## Recovery and retention snapshots

`GET /v1/recovery` uses application authentication. The server rejects owner overrides. Optional filters are `reason=waiting|dead|cancelled`, `blocker=UUID` and `after=UUID`. A foreign blocker filter returns an empty intersection. The response includes application_id, as_of, total, oldest_seconds, jobs and next_cursor. Totals refer to the filtered snapshot across pages. Supply next_cursor unchanged as after, with identical filters. Pages include up to 25 jobs ordered by UUID. Refresh from page one after concurrent changes.

Each job has id, predecessor_id, age_seconds, blocker, blocker_status, attempt_count (of the blocker), affected (held rows sharing the blocker) and reason. The walk stops at the first dead, cancelled, running or independently waiting prerequisite. Wait age is seconds since child creation, including simultaneous schedule delay. An active retry counts as normal waiting. This snapshot contains no payload, secrets or attempt error strings. Open the existing job, attempts, dependencies and audit endpoints for details. Retry and cancellation still use confirmed single-job operations.

`GET /observer/retention?days=30` requires the separate observer token when the observer API is enabled. Accepts 1–36500 days since last update. The fleet snapshot lists each present state with records, oldest update, aged rows, active parent count, candidates and estimated_bytes. The latter sums stored payload sizes for older successes without direct queued or running children. Job identities, replay data, cancellation history and retryable jobs must be preserved. Database bytes include indexes. Attempt, audit and worker relation sizes overlap the database total. There is no retention mutation endpoint.
