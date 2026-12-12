# Phase 12 deployment and recovery

**Decision.** Ready for an isolated staging rehearsal. No hosted infrastructure, production credentials or production database were used. GitHub main and both clean local branches agreed before work began. Relay was at 477500f, Resolve at 3290eba in Desktop/resolve_it/Resolve. The Downloads copy was stale and dirty. Neither checkout contained docs/PROJECT_PLAN.md. Only Resolve had AGENTS.md.

The existing [architecture](ARCHITECTURE.md), [application model](APPLICATIONS.md), [outbox integration](PHASE11.md) and [delivery policy](WEBHOOKS.md) still apply. The old runbook described a shared key even though per-application issuance was already supported. The previous readiness ping could succeed on a read-only or unmigrated database. Resolve's deployment summary omitted the service-role migration. This phase corrects these gaps. No queue schema, payload, retry budget, claim or receipt semantics changed.

## Deploy independently

1. Use a dedicated PostgreSQL database and private network. Keep Relay tables out of browser-facing Data API schemas. Do not share the Resolve database or put consumer credentials in Relay. Use a dedicated database owner for migrations. Deny untrusted CREATE on the search path. Run a single release's binaries and migrations together. Record the Git SHA, resolved base image digests, migration versions and deployed image digests. The repository uses mutable patch tags, so pin reviewed digests in release builds.
2. Build the API and worker with `docker build --target api -t relay-api:RELEASE .` and `docker build --target worker -t relay-worker:RELEASE .`. Replace RELEASE with the chosen identifier. Use the existing non-root entrypoints and read-only filesystems. The API image also contains /relay-admin. Local Compose is a development fixture with a shared PostgreSQL owner, fixed local URL and demo profile. Its environment does not wire an external production database.
3. Back up and rehearse restoration first. Drain old processes for incompatible upgrades. Use a direct administrative connection with PGHOST, PGDATABASE, PGUSER, PGSSLMODE=verify-full, PGSSLROOTCERT and a protected PGPASSFILE. Run `psql -X -v ON_ERROR_STOP=1 -f migrations/apply.psql` from the release checkout. Require success and verify `SELECT version FROM schema_migrations ORDER BY version` returns exactly 1 through 6. The transaction lock serializes migrations. A gap or unknown version now aborts. This ledger cannot detect edited migration contents. Never edit applied files. Coordinate future versions with the readiness query, migrator and test fixture. For rollback across an incompatible schema, keep writers stopped and restore matching state and binaries.
4. Create the following groups once in a clean database. Apply `psql -X -v ON_ERROR_STOP=1 -f ops/runtime-grants.sql` as owner, and issue separate logins. The example assumes the public schema on a dedicated instance. Inspect inherited and PUBLIC privileges too. The grants file adds permissions and cannot remove existing broad permissions.

```sql
CREATE ROLE relay_api NOLOGIN;
CREATE ROLE relay_worker NOLOGIN;
CREATE ROLE api_v1 LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS IN ROLE relay_api;
CREATE ROLE worker_v1 LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS IN ROLE relay_worker;
\password api_v1
\password worker_v1
```

5. Inject RELAY_ENV=production and each process's own RELAY_DATABASE_URL at runtime, including on operator invocations. Use a single verified DNS host, a non-default password and a read-only CA mount. An example URL shape is `postgres://api_v1@db.example/relay?sslmode=verify-full&sslrootcert=/trust/ca.pem&pool_max_conns=8&connect_timeout=5` with PGPASSWORD injected separately. Omit RELAY_API_KEY on the API. Production rejects legacy environment access. Unset RELAY_ENV retains development behavior. Enforce the production setting in deployment configuration. Do not put passwords in command arguments, logs, image layers, URLs in telemetry or frontend variables. Suppress sensitive query parameters and authorization headers at ingress. Restrict access to process environments, crash dumps, database logs and container tooling.
6. Budget connections across peak replicas, including old and new replicas during rollout, plus operator, migration and monitoring headroom. Eight per process is a test example. pgx pool limits and durations are URL parameters. Invalid bounds and nonpositive health intervals fail startup. The connection timeout defaults to five seconds. Startup and readiness have a tighter one-second database probe. Supervise exits with backoff. Configure RELAY_API_ADDR, private metrics listeners, queues, destinations, admission limits and deadlines using the [configuration table](DEPLOYMENT.md#configuration). Protect API traffic with HTTPS, request limits and a trusted reverse proxy. Limit worker egress. Only use UUID-qualified HTTPS webhook destinations in hosted settings.
7. Run /relay-admin separately with operator credentials to create an application and issue its key. Never install operator credentials on the running API. See [onboarding and rotation](APPLICATIONS.md) for commands using the local development owner. Give each server-side client only its issued bearer secret. Register its own destination and independent signing secret, then verify a signed canary delivery and a duplicate event produce one durable effect. Use the same event identifier and immutable request across ambiguous responses. Verify a second application cannot inspect, cancel or retry the first application's jobs. Workers and the API are trusted across tenants. Routes are shared and offer no tenant fairness guarantee.
8. Rotate database logins by creating a fresh member of the same group, updating one replica at a time and checking a real operation. Set the old login NOLOGIN, terminate its remaining sessions by exact username after draining, and verify that fresh connections fail through every connection path before dropping it. Recycle external pooler sessions and check provider credential caching. Rotate bearer keys by overlapping issuance, switching clients and revoking the old key. Pause deliveries for a coordinated signing-secret change. Restore the same alias mapping on every eligible worker before resuming.

## Monitoring and incident response

Route traffic only to ready instances. The API exposes /healthz and /readyz. Workers serve these paths on RELAY_WORKER_METRICS_ADDR when enabled. A reachable process can remain live during a database outage. Readiness checks the transaction read-only flag, exact version list and core relation names. It cannot prove DML grants, clock accuracy, queue coverage or receiver availability. Use authenticated canaries and monitor [metrics](OBSERVABILITY.md) for queue age, dead jobs, lock waits, acquisition delays, expired claims and completion gaps. Keep metrics private. A scrape samples instantaneous usage and can itself borrow a connection.

For a dead job, inspect status, route, attempt history and safe error via the [runbook](RUNBOOK.md). Check the application receipt before retrying an ambiguous side effect. Correct configuration first. Retry only the selected job with the owning credential. Keep IDs in logs, never metric labels. For planned maintenance drain a single worker, verify replacement readiness and progress, then proceed. Allow more than the worker grace period plus cleanup and metrics shutdown. The API allows ten seconds to drain requests before forcing connections closed. Continue heartbeats during worker drain. After a crash allow lease expiry, reaping and backoff. Never manually clear a lock token to speed recovery.

## Hosted Supabase verification gate

Prefer a direct connection for migrations and long-lived services where reachable. Evaluate the shared session pooler for IPv4 networks. The [Supabase connection guide](https://supabase.com/docs/guides/database/connecting-to-postgres) describes shared transaction pooling and its prepared statement restriction. Resolve uses prepare=false. Relay can use default_query_exec_mode=exec in its pgx URL, tested here against direct PostgreSQL only. Use provider-issued endpoint details, the restricted login and project suffix where required. Follow the [TLS guide](https://supabase.com/docs/guides/platform/ssl-enforcement) for CA and hostname verification and the [role guide](https://supabase.com/docs/guides/database/postgres/roles) for login provisioning.

On a separately authorized staging project, check role creation, current_user, effective grants and timeouts, concurrent service connections, signed delivery, rejection of an untrusted CA or wrong host, and revoked login behavior through the selected path. Validate both TLS legs where a proxy terminates TLS. Check provider limits, backups and recovery access. Local tests excluded Supavisor. Provider compatibility, failover, ingress and capacity remain open.

## Recovery

Use protected storage outside the repository. Define recovery point and recovery time objectives with the application owners. Schedule encrypted off-host backups and provider point-in-time recovery to meet them. A named volume alone cannot cover host loss. For a logical backup using the direct libpq settings above, set PGDATABASE to the source, create a private directory, then run the following.

```sh
set -eu
umask 077
archive="$(mktemp -d)/relay.dump"
pg_dump -Fc -f "$archive"
pg_restore --list "$archive" >/dev/null
shasum -a 256 "$archive"
```

Record the checksum, timestamp, source version and release in a protected manifest. Transfer the archive and manifest to secured storage and verify the checksum on retrieval. Store login definitions, grants, CA trust, application credentials, signing keys, routing and release configuration separately. A database dump contains job data and key digests. It cannot restore cluster roles or recover plaintext bearer keys.

1. Fence the original database and all producers, API schedulers and workers before cutover. Disable external egress on the isolated restore target. Coordinate the application outbox, receipts and effects at a common recovery point. Preserve later audit evidence.
2. Provision matching owner and grant roles. Connect exclusively to a new isolated server using its operator credentials. Create a fresh database with `createdb -T template0 relay_recovery`, then run `pg_restore --exit-on-error --single-transaction -d relay_recovery "$archive"`. Review owners and grants before service access. Check the ledger, counts, attempts, schedule times, application IDs, budgets, key revocations and the read-only [retention inventory](../ops/retention.sql). Reapply post-snapshot revocations before admitting traffic.
3. Match events to original jobs and receiver receipts. Reconcile any external effect whose receipt may have vanished. Quarantine unresolved work by keeping the affected workers offline. An independent rewind can resurrect revoked credentials, lose newly accepted jobs, or redeliver already committed effects. Do not reset all pending or failed rows. Keep original idempotency keys and request parameters.
4. Check database time. Unexpired claims remain fenced until their deadlines. A reaper records expiry and schedules a retry within budget. Exhausted attempts remain dead. A due schedule emits its oldest outstanding occurrence and skips intermediate ticks. Rehearse with synthetic data first. After reconciliation, restart one worker and the API under controlled egress, verify canaries, then reopen producers and scale gradually. Never permit two writable copies.

The [offline drill](../benchmarks/restore.py) used independent Compose databases and a temporary custom-format dump. It compared six complete table fingerprints before starting the target. The 21,116-byte fixture took 0.250 s to dump and 0.130 s to restore. Verification finished 53.85 s from dump start including lease expiry and execution. Pending and delayed work succeeded, the delayed job waited at least 30 seconds, an overdue schedule fired once, the failed job stayed dead, and both active and expired leases produced expired then successful attempts. A replay returned the original UUID, changed content returned 409 and the retired key returned 401. These are small fixture timings, not recovery objectives. No external service was rewound.

## Reproduce the local checks

Use Docker Desktop with local context, Python 3, Node 22+ and the canonical checkouts. The Go checks used the repository builder because the host lacked Go. The database URL below belongs exclusively to a new disposable project. Choose a fresh project name. The final down removes only that test project's volumes.

```sh
set -e
export COMPOSE_PROJECT_NAME=relay-phase12-73ac POSTGRES_PORT=0
make test-schema
docker build --target build -t relay-check:phase12 .
for suffix in '' '?default_query_exec_mode=exec'; do
  docker run --rm --network "${COMPOSE_PROJECT_NAME}_default" -v "$PWD:/src" \
    -e "RELAY_TEST_DATABASE_URL=postgres://relay:relay_local@db/relay$suffix" \
    relay-check:phase12 sh -ec 'test -z "$(gofmt -l .)" && go vet ./... && go build ./... && go test -count=1 -race ./...'
done
docker compose exec -T db psql -U relay -c 'insert into schema_migrations(version) values (99)'
if docker compose run --rm --no-deps migrate; then exit 1; fi
docker compose down --volumes
unset COMPOSE_PROJECT_NAME POSTGRES_PORT
npm --prefix packages/relay-sdk test
python3 -m unittest discover -s benchmarks -p 'test_*.py'
make bench-verify
python3 tests/compose_smoke.py
python3 benchmarks/runtime.py
python3 benchmarks/restore.py
python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --seconds 90 --output benchmarks/phase12-sustained.json
python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --seconds 90 --output benchmarks/phase12-rolling.json
```

Fresh, populated upgrade and repeat migration checks passed. The injected version 99 was rejected with the expected history error. Both Go runs passed including the read-only session and cross-application tests. The SDK wire suite, two Python tests and 22 previously saved trials passed. The Compose smoke passed with offline liveness 200, readiness 503 and a completed job after database restart before restarting the API. It also covered two applications, worker kill, graceful stop and persistent webhook deduplication.

The [local TLS check](../benchmarks/runtime.py) confirmed encrypted sessions for both logins via pg_stat_ssl, exercised application admission, a scheduled job, worker completion and credential revocation, and checked selected negative permissions. Generated passwords and key were absent from captured API and worker logs. Invalid TLS modes are tested at configuration time. These tests do not audit external logs or prove hosted TLS. All fault and restore scripts own their own disposable databases. Do not run with Python assertions disabled.

From canonical Resolve with the lockfile dependencies and Playwright Chromium already installed, the following checks passed. For a fresh checkout install with npm ci and npx playwright install chromium first. Keep Supabase start output private as it can contain local secrets.

```sh
node --import tsx --test tests/relay/database.test.ts
npm run check
backend="$(mktemp -d)/backend"
sh tests/relay/start-local.sh "$backend"
node_modules/.bin/supabase db lint --local --level warning --workdir "$backend"
node_modules/.bin/supabase test db --workdir "$backend"
python3 tests/relay/pilot.py /Users/amgazal/relay-queue "$backend"
node_modules/.bin/supabase stop --workdir "$backend"
```

Two configuration tests, typecheck, 44 unit tests, production build, database lint and 61 pgTAP assertions passed. SDK package files matched Resolve's installed package and vendored archive, and the archive matched the lockfile SHA-512. The server credential variable names checked were absent from src and dist. The pilot ran 159 role assertions plus restricted login, rotation, revocation, expired claim, replay, lost acknowledgement and receiver restart checks. Ticket 624401b0-daec-4c99-9547-9ae52b0b95eb, event 8d2cb86f-32bf-4cb6-9947-ee8096ad5228 and job 81efaff9-a376-4d0d-8478-429bfa75ad1b produced two attempts and one notification. The separate Chromium test used Send to IT, invoked the SDK publisher, confirmed one system message, reloaded My requests and found the acknowledgement once. Its ticket was 3ef1f9ea-0b36-41cd-af89-a3782375f5b8. The pilot used loopback Supabase and a local TLS proxy. No hosted browser was used.

## Mixed traffic and contention

Two 90-second local trials used PostgreSQL 17.12 on Docker Desktop arm64 with eight CPUs, 7.75 GiB, fsync and synchronous commit enabled. Each used two workers with four slots each, eight-second leases, 20 ms polling, 500 ms reaping, two independent applications with 10,000/min budgets on the same route and concurrent client threads. Direct handlers slept 50 ms. Every tenth job requested one second of delay. Each tenant also dispatched a minute schedule, initially forced due. A separate demo credential exercised a failed handler and an HTTPS receiver that failed the first delivery. Those controls started before the direct traffic and are excluded from its rates.

At about one third of each run, the test interrupted 14 PostgreSQL client sessions on the disposable database. At about halfway, the [crash run](../benchmarks/phase12-sustained.json) killed both workers and started replacements. The [maintenance run](../benchmarks/phase12-rolling.json) restarted each worker with SIGTERM and checked both readiness endpoints between restarts. All 13,500 accepted direct UUIDs matched successful rows across the two runs. Each schedule produced successful work. In both trials the failing control went dead after two failures and the webhook succeeded on the second attempt with one stored event.

| Run and tenant | Accepted | Admissions/s | Completions/s | Enqueue p99 ms | First attempt p99 ms | Eligible wait p99 ms | End-to-end p99 ms | Maximum completion gap s |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| Crash A | 6300 | 70 | 69.31 | 36.1 | 68.5 | 1257.2 | 1441.6 | 1.717 |
| Crash B | 450 | 5 | 5.01 | 22.0 | 72.1 | 1117.8 | 1282.8 | 1.853 |
| Rolling A | 6300 | 70 | 69.30 | 10.4 | 57.7 | 17.1 | 1061.2 | 0.153 |
| Rolling B | 450 | 5 | 5.01 | 9.0 | 56.0 | 17.8 | 1066.2 | 0.425 |

Admissions use nominal generation time. Completion rate uses the database span from first creation to final completion per tenant. Enqueue includes client retries. First attempt measures claim to attempt closure, including database overhead and any time to record expiry. Eligible wait subtracts requested delay from time to first claim. End-to-end includes that delay and recovery. The JSON files include p50, p95 and p99 values and raw samples.

| Observation | Crash | Rolling |
|---|---:|---:|
| HTTP 503 responses retried with the same key | 2 | 1 |
| Disconnect command start to first successful API probe | 184 ms | 345 ms |
| Expired direct attempts | 5 | 1 |
| Peak sampled lock waiters | 0 | 0 |
| Peak sampled API pool use | 2/8 | 2/8 |
| Peak sampled worker pool use by replica | 1/8 and 3/8 | 1/8 and 1/8 |
| Aggregate API empty-pool wait increase | 1.100 s | 0.048 s |
| Peak sampled active handlers | 8/8 | 6/8 |

The disconnect interval includes command overhead and polling. It cannot establish exact downtime. Roughly three-second sampling can miss transient lock and pool pressure. API wait sums simultaneous callers, and worker counters reset on restart. No per-attempt attribution distinguishes interrupted database sessions from shutdown races. One earlier harness trial terminated its own control session and was discarded. A materialized target list now excludes it before termination.

The clearest operational improvement was keeping worker capacity available during maintenance. Avoid simultaneous restarts when possible. These single workstation runs include other local services and some overlapping test setup, including local TLS checks during the crash trial. They cannot establish causal speedup, tenant fairness, maximum capacity or hosted service objectives. There is insufficient evidence to increase pool sizes, relax budget locks or introduce a second broker. Repeat on isolated staging hardware, probe the continuous publisher, test a sustained outage and rehearse a coordinated restore with an independent receiver before production.
