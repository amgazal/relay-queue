# Relay operator runbook

## Bring up the local stack

Follow the [quick start](../README.md#quick-start) to issue an application credential and start Compose. PostgreSQL must become healthy and the one-shot migration must exit successfully before the application services start. Use the same Compose project name and credentials across restarts.

```sh
docker compose ps -a
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8080/readyz
docker compose logs --tail=40 migrate api worker
docker compose up -d --scale worker=2
```

Health checks process liveness; readiness checks a writable session, migration ledger and core relations within one second. Check runtime grants separately. Each worker generates its own ID. To stop and retain the database, run `docker compose --profile demo down`. The default 35-second worker container stop deadline leaves time for its 20-second drain period.

Set POSTGRES_USER, POSTGRES_DB, POSTGRES_PASSWORD and POSTGRES_PORT before initializing a volume. Issue API credentials with relay-admin. RELAY_API_KEY is optional legacy access. Tune RELAY_CONCURRENCY, RELAY_LEASE and RELAY_HANDLER_TIMEOUT together: a long handler needs capacity and heartbeats throughout execution. RELAY_MAX_ACTIVE_JOBS counts queued and running jobs. Match this setting across API replicas. See the [full environment table](DEPLOYMENT.md#configuration) and [metrics settings](OBSERVABILITY.md).

## Walk through retry and scheduling

From the quick-start shell, use the following helper to call the local authenticated API. These commands create demonstration records. Use a development database.

```sh
relay() { curl -fsS -H "$auth" -H 'Content-Type: application/json' "$@"; }
id() { python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])'; }

failed=$(relay -d '{"type":"demo.fail","payload":{},"max_attempts":2}' "$base/jobs" | id)
relay "$base/jobs/$failed"
relay "$base/jobs?status=dead"
```

Poll the job URL until it reaches dead. Inspect its attempt_count, max_attempts and last_error. After addressing a real failure's cause, use the retry endpoint. For demo.fail another failure is intentional.

```sh
relay -X POST "$base/jobs/$failed/retry"
schedule=$(relay -d '{"name":"Minute demo","cron":"* * * * *","type":"demo.sleep","payload":{}}' "$base/schedules" | id)
relay "$base/schedules/$schedule"
```

After the next UTC minute and poll interval, inspect the jobs, then disable further dispatch. Existing jobs continue.

```sh
relay "$base/jobs?type=demo.sleep"
relay -X DELETE "$base/schedules/$schedule"
```

For a signed webhook, follow the [Compose demo](DEPLOYMENT.md#optional-webhook-profile) and submit its fixed event ID twice. Inspect the unique inbox row. For repeatable assertions use `make smoke` and `make bench-chaos` in separate, automatically named projects. Neither command removes the project's development database.

## Diagnose stalled work

1. Check `/readyz`, migration exit status and worker logs. Look for database connectivity errors, a full admission budget (HTTP 429), or a handler name missing from the registry.
2. Inspect `GET /v1/stats`, then list queued and running jobs. Check scheduled_at before interpreting queued jobs as stalled. Admission and backlog include delayed jobs.
3. Compare oldest eligible age, active handlers, completion rate, retry reasons and expired-lease recoveries. An unavailable database snapshot omits depth and age; the API exports relay_queue_snapshot_up=0. Use one database depth series per queue.
4. For a particular job, inspect attempt_number, worker_id, started_at, finished_at and outcome in job_attempts. Treat stored errors as private. Never share a claim token or payload when reporting a failure.
5. After a worker crash, allow lease expiration, the next reaper scan and retry backoff. A dead job needs a manual retry; a running job cannot be cancelled through the API.

To inspect the container-local API metrics listener:

```sh
docker run --rm --network "container:$(docker compose ps -q api)" curlimages/curl:8.12.1 \
  -fsS http://127.0.0.1:9091/metrics
```

## Protect and restore state

Follow the [recovery checklist](PHASE12.md#recovery) before enabling any consumers.

A named Docker volume preserves data across ordinary restarts. Back up the database separately and protect backups as sensitive data: they contain payloads, attempt history and receiver event IDs. Example for the local default database, from a shell with a private backup directory outside the repository:

```sh
umask 077
backup="$HOME/relay-backups/relay-$(date +%Y%m%d-%H%M%S).dump"
mkdir -p "$HOME/relay-backups"
docker compose exec -T db pg_dump -U relay -d relay -Fc > "$backup" &&
  docker compose exec -T db pg_restore --list < "$backup" >/dev/null
```

A readable archive is only the first check. Restore into a fresh database in an isolated environment, with network egress disabled and workers and schedulers stopped. Use pg_restore with --exit-on-error, validate the schema version and row counts, then test a disposable job before a planned cutover. Restore the matching configuration and signing secrets through a separate secure channel. A database snapshot cannot roll back effects committed by an external receiver. Reconcile those effects before resuming delivery.

The local deployment has one database, separately issued application credentials, and operator-managed storage and TLS. It includes neither automated failover nor a tested recovery-time objective. A dashboard could later provide a read-only view of queue depth, eligible age and attempt histories; the current CLI walkthrough and failure evidence already demonstrate the backend behavior.

## Execution policy

Back up and test restoration, drain workers and stop API processes before applying 008, 009 and 010. Budget for blocking index builds. Reapply runtime and operator grants, keep the schema trusted and verify migrations 1–10. Start matching binaries and check reporting workers, submitted canaries, attempt history and audit visibility. Rollback requires a coordinated database restore. Keep API and worker logins separate from the migration owner and operator.

With an operator database connection and the administrative binary, patch only the required fields.

```sh
relay-admin policy "$APP_ID" --concurrency 3 --priority 0 --queues default,reports --budget 600
relay-admin policy "$APP_ID" --concurrency 0 --priority 1000 --queues '*'
```

The second command retains the budget. Zero budget removes the per-minute and associated schedule ceilings. Priority ceilings range from 0 to 1000. Supply at most 64 valid routes without spaces. Concurrent changes to separate fields compose. On the same field the last serialized writer wins. Verify using the application overview or observer audit. Reducing capacity drains naturally. To suspend intake use the existing credential controls. Disabling application authentication alone does not cancel durable work.

For a backlog check UTC eligibility, queue/priority permission, running rows versus cap, worker routing, heartbeats and lease expiry in order. A stale worker might still be executing. Never delete a lease based on monitoring. Restore database access and let the reaper fence expired tokens. Before a manual retry, reconcile the receiver's receipt. Check the audit trail for recent policy changes. A previously restricted schedule can dispatch an overdue occurrence when reauthorized. Pause unwanted schedules first.

## Held jobs

Use `./relay dependencies ID --json` with the owning application's credentials. Follow the earliest unfinished ancestor. Check its attempts and receiver receipts before intervening. A dead parent can receive one extra attempt via `./relay retry ID --yes`. Pending children continue after success, so cancel unwanted pending branches first. Cancellation never cascades. For a cancelled parent inspect each page of children and cancel remaining queued descendants individually with `./relay cancel ID --yes`. Submit a replacement chain with new request keys only after reconciling existing effects. Retain the receiver's business deduplication identity for any replay of the same effect.

Held jobs consume admission depth until resolved. For eligible backlog check worker heartbeat, queue subscriptions, hard limits, lease expiry and database health. A fresh poll sees committed success without running a repair script. Back up the complete database including ancestors and event history. Restore compatible application receipts before enabling delivery. Never delete parent rows to clear a backlog.

## Recovery and retention

On the API metrics target inspect `relay_recovery_snapshot` with fixed measure values held, dead_parents, cancelled_parents, oldest_seconds and parent_actions_1h. Parent counts are distinct immediate terminal parents of queued children. The action gauge counts cancel and retry events over the last hour for resources which currently have children. These are fleet observations. Use max across replicas. Check relay_queue_snapshot_up before interpreting missing series. The collection deadline is one second.

* RelayPrerequisiteBlocked fires after two minutes with any failed or cancelled direct prerequisite. Use the affected application credential, select Recovery, filter by reason and inspect the blocking job. Review attempts and the receiver's durable receipt, fix the application first and confirm one retry for a dead job. Check the recorded actor, timestamp, resource and result in Audit. A cancelled prerequisite requires replacement or individual cancellation of unwanted descendants.
* RelayDependencyAging fires after the oldest unresolved wait exceeds an hour for five minutes. Check planned delay, backoff, matching worker routes, active capacity and database health before intervening. Pending children count against admission depth. Refresh after any action. Neither alert authorizes a replay.

Run `sh ops/staging/verify.sh` for local rule fixtures and runtime checks. For a read-only retention preview use the observer console or the local relay-admin binary.

```sh
RELAY_OBSERVER_KEY_FILE="$PWD/.local/observer" RELAY_OBSERVER_PORT=8180 relay-admin retention 30
```

The subcommand contacts only the local loopback API and does not follow redirects or use operator database credentials. In the studio without a host binary use

```sh
docker run --pull never --rm --network container:relay-studio-api-1 --entrypoint /relay-admin -v "$PWD/.local/observer:/observer:ro" -e RELAY_OBSERVER_KEY_FILE=/observer -e RELAY_OBSERVER_PORT=8080 relay-studio-api:latest retention 30
```

Review during quiet periods. Compare candidate payload sizes with database and history sizes. A large estimate warrants an isolated export and restore exercise. It does not authorize deletion. Preserve complete backups, application receipts, request comparison data and successful ancestors. Never rotate a request key simply to bypass a conflict.
