# Connecting an application

A Relay application owns its jobs, schedules, idempotency keys and webhook aliases. Provision a distinct application for each service and environment. Keep database access, the Docker socket, worker configuration and credentials for other applications out of consumer deployments.

```mermaid
flowchart LR
    A[Application A] -->|Bearer A| API
    B[Application B] -->|Bearer B| API
    Admin[Operator CLI] --> PG[(PostgreSQL)]
    API -->|Owner-scoped SQL| PG
    Scheduler -->|Occurrence with schedule owner and queue| PG
    Worker -->|Claim eligible queue and renew lease| PG
    Worker -->|Signed event| Receiver
```

## Provision and rotate

Start Compose with `docker compose up --build -d --wait`. The API accepts database-issued credentials with an empty `RELAY_API_KEY`. All versioned endpoints require authentication. Only health and readiness are public on the API listener. Protect metrics listeners separately.

```sh
admin() { docker compose exec -T api /relay-admin "$@"; }
app=$(admin create "Example integration")
admin issue "$app"
```

Issuance prints two space-separated fields, the credential UUID and its secret. Save the secret directly to the consumer's secret store. The CLI reads the Relay operator database connection. HTTP credentials confer no administrative permissions. Each request resolves the SHA-256 digest of its bearer secret against an active application and an unrevoked credential. During rotation, issue a second key, switch clients, verify a request using the new credential, then run `admin revoke OLD_CREDENTIAL_UUID`. Revocation affects subsequent authentication. Already admitted requests and jobs may finish. To stop all client access, run `admin disable "$app"`. Disable individual recurring schedules first if their execution should stop.

The optional environment key grants legacy-application access. Remove it from every API replica after moving legacy clients to issued credentials. Use TLS between consumers and the API. The Compose loopback HTTP listener is intended for local development.

## Submit and consume

```sh
curl --fail-with-body http://127.0.0.1:8080/v1/jobs \
  -H "Authorization: Bearer $RELAY_CLIENT_KEY" -H 'Content-Type: application/json' \
  -d '{"type":"demo.noop","queue":"emails","payload":{"message_id":"m-42"},"delay_seconds":5,"max_attempts":3,"idempotency_key":"message-m-42"}'
```

Follow the Location response header with the same bearer credential. Another application receives 404 even with the UUID. A job's queue defaults to `default`. Set `RELAY_QUEUES=default,emails` before starting Compose workers to consume both routes. Queue names use a lowercase ASCII letter followed by up to 62 lowercase letters, digits, underscores or hyphens. An unserved queue holds its jobs until a matching worker starts. Use the same field when creating a schedule.

Queue names describe workload classes shared across applications. PostgreSQL ownership controls which application can manage each job. Workers are trusted infrastructure with database access and consume eligible jobs from any application on their configured routes. Never give worker or database access to consumers. Workers carry the claimed job's owner into webhook lookup. The configured registry supports demo.noop, demo.sleep, demo.wait, demo.fail and webhook.deliver. Adding trusted handler types requires updating both the worker registry and API allowlist.

Direct submissions have a PostgreSQL-enforced per-application budget of 1,200 new jobs per rolling minute. Within the admission transaction, Relay locks the application row and checks recently created jobs before commit. Replaying an existing key consumes no admission. Operators can change applications.submissions_per_minute with SQL. Zero disables this check, the default for migrated clients. Scheduled occurrences count toward recent depth but dispatch and manual retries bypass the submission-rate check. Configure RELAY_MAX_ACTIVE_JOBS for a global queued-plus-running bound. HTTP 429 indicates capacity pressure. Retry with backoff and the same idempotency key. Queue selection and priority alone provide no per-application execution fairness. Keep untrusted clients behind gateway request limits as well.

The same positive submissions_per_minute value also sets two separate schedule ceilings per application. Relay checks the number currently enabled and the number created in the previous minute, including subsequently disabled rows. At either ceiling POST /v1/schedules returns 429. Zero leaves both limits disabled. The application row lock serializes concurrent creations. This limits the number of new recurring sources without changing dispatch of existing schedules.

## Webhook destinations

Set RELAY_WEBHOOK_DESTINATIONS on trusted workers to a JSON object. Use an entry such as the following, substituting the issued application UUID and an independently generated secret of at least 32 bytes.

```json
{"APPLICATION_UUID/events":{"url":"https://events.example.org/relay","secret":"REPLACE_WITH_A_RANDOM_SIGNING_SECRET"}}
```

The payload selects only the local alias (`"destination":"events"`). A separately provisioned application cannot address this entry. Scoped destinations require HTTPS. Connections use a validated public IPv4 address with hostname-based TLS verification, no environment proxy and no redirects. Enforce deployment-specific outbound firewall rules for internal services reachable at publicly numbered addresses. IPv6-only targets are unsupported. Unqualified configuration entries belong to the legacy application and retain the original trusted-operator transport behavior, including local demo receivers.

Give each integration its own receiving endpoint or authenticated signing context. Use the existing signature and timestamp verifier over the exact body bytes. Commit the durable event-ID deduplication record and business effect in one transaction. Repeated attempts use the same event ID and fresh signatures. For a shared receiver, scope its inbox uniqueness to the verified integration and event ID. See [Webhook protocol](WEBHOOKS.md) for headers, retry classes, deadlines and the replay window.

## Upgrade and verify

Take a database backup and test restoration. Stop old API replicas, schedule dispatchers and workers before the migration. The old insert conflict target is incompatible with the new unique constraint, and old API binaries have unscoped reads. Run `make migrate`, then deploy matching binaries together. Migration 006 runs in the existing migration transaction and assigns all previous jobs and schedules to the legacy application and default queue. It preserves IDs, execution times, states, attempts, lease tokens and schedule links. Constraint validation and ordinary index creation can block writes on large tables. Budget downtime after measuring on a representative copy. Downgrade requires a coordinated restore. A simple binary rollback is unsafe.

Run `make test-schema` for the schema checks and populated upgrade fixture. On a local stack with a default worker, run `python3 examples/two_apps.py`. It provisions two disposable application records, exercises scoped idempotency, job processing, denial of foreign access and retry exhaustion, then disables both applications.

## Resolve integration and the transaction boundary

If Resolve commits a business change before calling Relay, a crash between the two operations can lose the job. Submitting before commit can process a change that later rolls back. Write an outbox row and the business change in the same Resolve database transaction. A publisher can submit committed rows to Relay with a stable event ID as the application-scoped idempotency key. Keep the original request and retry it unchanged after timeouts. Mark the row published only after a successful response. A crash after Relay accepts the job can replay the submission safely. The consumer still needs idempotent effects because a worker can lose its lease after an external effect succeeds.

Resolve implements this contract in its [Phase 11 integration](PHASE11.md). Repeat the restart, deduplication and load tests for new consumers. The outbox publisher belongs with the application's transaction.

## Execution controls

Ask the operator for the smallest useful queue set and priority ceiling. Check `./relay overview --json` before sending new work. A priority is a position in the eligible ordering and cannot bypass an application cap. Independent worker pools can dedicate physical slots to trusted routes. A cap alone cannot reserve a slot for one named application. See the [operator procedure](RUNBOOK.md#execution-policy) and [audit fields](API.md#execution-and-history).
