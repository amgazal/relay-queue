# Phase 14 • local developer experience

Hosting is deferred. Both canonical repositories started on main, one commit ahead of origin/main, at e4b9014 and 8b3028b respectively. Relay had 28 tracked edits and 23 new files. Resolve had eight of each. Both indexes were empty. The reviewed 13A changes included intentional measurements, two image recipes and local recovery fixtures. No dependency or lockfile change or common secret pattern required removal. Two trailing blank lines in Resolve fixtures were trimmed. [Corrected long trial](PHASE13.md#phase-13a-correction-december-12). Local checkpoints are 9a57eab and 588d98b. No push.

## Capability inventory before implementation

| Area | Existing | Gap or decision |
|---|---|---|
| Jobs | Complete submit, delayed eligibility, priority, application key replay, newest-first status/type cursor, get, guarded cancel and manual retry | No date or schedule filtering, attempt API, payload preview or timeline |
| Execution | PostgreSQL claims with SKIP LOCKED, fencing, heartbeat, expiry, graceful drain, operator routing | No live worker directory. Sample active processes directly rather than infer availability from attempts |
| Recovery | Configurable attempts, worker timeout, permanent errors, capped exponential equal jitter, expired-lease recovery | Fixed 1 s base and 300 s ceiling. Persist bounds per job and compare them during replay |
| Schedules | Five-field UTC cron, durable occurrences, missed-tick coalescing, create/list/get/disable and admission limits | No resume, edits or occurrence explorer. A fixed webhook event ID would collapse distinct ticks |
| Applications | Issued digest-backed keys, scoped queries, revocation, route selection, rate and active limits | No authenticated operator summary. Keep provisioning exclusively in relay-admin create/issue/revoke/disable |
| Visibility | Application stats and private Prometheus counters, gauges and alerts | No historical window or interactive interface. Derive activity from durable rows |
| Clients | HTTP documentation, dependency-free TypeScript SDK for submit/get/list/cancel/retry, examples/two_apps.py, demo receiver and Resolve | Missing OpenAPI, ordinary CLI, dashboard and independent user-facing example |
| Advanced | Priority order exists. Admission restricts intake. Retention inventory is read only | No fairness guarantee, dependency graph or proven compaction protocol |

## Product decisions

- React, TypeScript and Vite compile a static console. A separate Node service serves only the build and local contract, forwards fixed same-origin API paths and drops raw schedule payloads and last_error. A non-simple header, Origin checks for mutations, exact Host, restrictive CSP, no redirects and loopback mappings limit browser access. No credentials are built into the client or stored in local/session storage. Bearers remain accessible in the current tab's memory. Protect the host, browser and Docker socket. There is no remote login service.
- Authentication precedes all /v1 handlers. An application can search only its own jobs. Change credentials to switch applications. The independent random observer token is checked in constant time. It permits summaries and private live worker sampling through the console only. It cannot submit work, issue keys or read job payloads. Operator provisioning remains behind the database administrator command.
- No heartbeat table was needed. The observer queries the studio's single worker via private metrics and readiness every five seconds while the Workers view is open. Graceful shutdown fails readiness, a failed scrape reports unreachable and last scrape time uses the console clock. A scrape measures a process and its database connectivity, not future capacity. Recovered expirations count reaper work by that process, not necessarily that worker's lost leases. Scaling requires per-replica discovery before offering a fleet view.
- The history endpoint exposes a bounded projection. Arbitrary JSON strings, exception text, tokens and credential digests do not belong in a timeline. Creation, cancellation, claim, finish, expiry and success come from stored records. A manual retry is a guarded state change, with no durable retry-request timestamp. A successful HTTP attempt cannot prove an independent business effect.
- Migration 007 changes no claim order. Bounds are read inside the same fenced transaction only on requeue. Existing rows keep equal jitter, one-second initial ceiling and five-minute cap. Deploy matching binaries after migrating and verify ledger 1–7. Pause old processes during the change because readiness pins the schema. [Contract and policy](API.md#console-and-cli-extensions).
- Ledger uses its own SQLite volume, local sample sales and a dedicated Relay application key. Relay's durable store remains PostgreSQL. The occurrence marker is general-purpose. No report calculation is part of the queue.

## Measured latency and contention

Both Phase 14 trials ran on locally rebuilt images with two four-slot workers using the same 8 + 1 jobs/s harness as the 240 s [Phase 13A follow-up](../benchmarks/phase13-isolated.json). Every run included the crash, sequential replacement, disconnect, transient delivery, exhausted retries and two-second API pause. Each accepted and completed 1,920 + 240 direct jobs with zero unaccounted IDs. Controls and scheduled occurrences are additional. Times are milliseconds except for recovery.

| Trial | Enqueue p99 A / B | Eligible p99 A / B | End-to-end p99 A / B | Crash / reconnect seconds |
|---|---|---|---|---|
| 13A isolated | 80 / 44 | 58 / 54 | 1070 / 1070 | 12.99 / 0.39 |
| [14 with concurrent development](../benchmarks/phase14-mixed.json) | 230 / 163 | 100 / 530 | 1073 / 1081 | 13.05 / 0.32 |
| [14 quiet repeat](../benchmarks/phase14-quiet.json) | 200 / 343 | 73 / 92 | 1072 / 1070 | 13.16 / 0.35 |

The first Phase 14 B p99 exceeded the 250 ms investigation threshold. The repeat records actual claim offsets. A kill at 61.32 s was followed by waits of 1,301 and 361 ms for B and up to 1,610 ms for A. At one job per second the p99 is sensitive to a handful of requests. The deliberate API pause also delays submission. The initial trial lacks per-job offsets, so attribution remains uncertain. Higher enqueue tails persisted in the repeat despite comparable medians and end-to-end times. Collect more runs with synchronized fault timestamps, a quiet no-fault control and per-request enqueue spans before inferring a code regression. These are regression probes on a shared host, with no capacity or SLA claim.

### Advanced feature selection

[Contention trial](../benchmarks/phase14-contention.json) ran three repetitions with eight low-volume demo.sleep jobs queued behind either zero or 120 bulk jobs. Two workers with two slots each start after admission. Values include container startup and measure creation to first start. The bulk route starts first in split mode. All 1,176 job IDs matched successful rows. Small-tenant p95 wait in seconds was as follows.

| Mode | Trial 1 | Trial 2 | Trial 3 |
|---|---:|---:|---:|
| Alone | 0.689 | 0.567 | 0.594 |
| Shared equal priority | 2.578 | 2.244 | 2.339 |
| Small jobs at priority 1 | 0.599 | 0.598 | 0.722 |
| Two dedicated slots each | 0.942 | 1.077 | 0.954 |

1. **Fairness first.** The queue already orders eligible rows by priority descending, available time and UUID with a partial ready index and SKIP LOCKED. Priority defaults to 0 within −1000…1000. Unlimited higher-priority arrivals can starve older work. Either tenant can pick a priority or queue. Dedicated routes help cooperating applications, but bulk p95 rose to 3.46–3.56 s from 2.10–2.40 s. No algorithm change was justified by a small cold-start trial alone.
2. Next test continuously running workers and long handlers under saturated asymmetric arrivals. Compare a trusted queue allowlist and reserved capacity against an optional per-application execution ceiling. For a ceiling, use an explicit permit row per available slot, claim it with the job in one transaction, fence by claim token and release it on every terminal or requeue path including expiry. Use a consistent lock order and skip blocked tenants. Compare query plans, lock pressure, wasted capacity, throughput and both tenants' tails. Avoid a race-prone unlocked count of running jobs.
3. **Dependencies** remain a proposal. Begin with one immutable same-application predecessor that already exists, forbidding rewrites and cycles. Keep children blocked outside the ready index. Release on success transactionally and record explicit blocked outcomes for cancelled or dead parents. Decide what manual retries mean before enabling this. Reconcile missing transitions after restoration.
4. **Archival** remains non-destructive. Keep a live tenant/key tombstone with canonical request comparison including both retry bounds, UUID, original attempt budget, terminal outcome and effect identity. Migrate in the same transaction as admission checks. Verify encrypted archives, concurrent replays and coordinated restores. Retain receiver evidence independently. The [recovery drill](RECOVERY.md) demonstrated that losing a receipt permits a second effect.

## Local verification

Run from the Relay root on a local Docker context. Use synthetic data only. The Go test command requires the disposable database. The builder used for the original checks was tagged relay-check:13final with current sources mounted for tests. For a fresh checkout build the equivalent environment as follows.

```sh
set -e
git diff --check
export COMPOSE_PROJECT_NAME=relay-phase14check POSTGRES_PORT=0
make test-schema
docker build --target build -t relay-check:local .
docker run --rm --network relay-phase14check_default -v "$PWD:/src" \
  -e RELAY_TEST_DATABASE_URL=postgres://relay:relay_local@db/relay relay-check:local \
  sh -ec 'test -z "$(gofmt -l .)" && go vet ./... && go build ./... && go test -race -count=1 ./...'
docker compose down --volumes
unset COMPOSE_PROJECT_NAME POSTGRES_PORT
python3 -m unittest discover -s benchmarks -p 'test_*.py'
make bench-verify
python3 tests/compose_smoke.py
sh ops/staging/verify.sh
python3 benchmarks/restore.py
python3 benchmarks/review_mixed.py benchmarks/phase13-*.json benchmarks/phase14-{mixed,quiet}.json
```

The staging-named shell check builds and verifies private local containers. To take new measurements without overwriting evidence use these commands. The original 13A trials used the matching checkpoint code. The slowest-claim instrumentation was added for the Phase 14 quiet repeat.

```sh
out=$(mktemp -d)
python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --seconds 1800 --output "$out/long.json"
python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --rehearsal --seconds 240 --output "$out/short.json"
python3 benchmarks/contention.py --output "$out/contention.json"
```

### Studio

Use Node 22+ on the host and the pinned Node 24 container for Ledger. An existing local npm cache supported the offline build here. A fresh checkout needs the dependencies and browser binary installed. Studio uses a fixed Docker project, ports 8180, 4180 and 4181 and a dynamically allocated loopback PostgreSQL port. Keep its credentials in .local private. Reusing volumes with missing credentials requires operator recovery. Do not remove .local to reset an existing database.

```sh
make studio
make reports
make studio-seed
export RELAY_URL=http://127.0.0.1:8180
export RELAY_API_KEY_FILE="$PWD/.local/sandbox"
./relay help
./relay submit demo.sleep --delay 15 --key onboarding-1
./relay list --limit 10 --json
./relay stats
./relay schedules
# Chromium installation is only needed if absent
dashboard/node_modules/.bin/playwright install chromium
make studio-test
python3 tests/studio_recovery.py --local-studio
make studio-logs
make studio-down
```

The browser suite creates synthetic jobs, retries a dead demo and pauses its own schedules. Run it only on this sandbox. Set CAPTURE=1 when intentionally replacing the five screenshots. The separate recovery check stops and restarts the studio worker and console. Read-only inspection works with `./relay get UUID` and `./relay attempts UUID`. State changes include `./relay cancel UUID --yes`, `./relay retry UUID --yes`, `./relay schedule Daily '0 9 * * *' demo.sleep`, `./relay pause UUID --yes` and `./relay resume UUID --yes`. JSON output may contain authorized data. Redirect it only to private files. Exit 1 indicates an SDK error and 2 indicates a command or input error.

For a separate original Compose installation use `make db-up`, `make migrate`, `make up`, `docker compose up -d --scale worker=2` and `make down`. The [operator CLI](APPLICATIONS.md) issues additional development credentials. The studio provisions sandbox and reports automatically. Additional studio applications can be created from a private terminal with `docker exec relay-studio-api-1 /relay-admin create NAME` and `docker exec relay-studio-api-1 /relay-admin issue APP_UUID`. Save only the second output field as the bearer in a mode 0600 file and keep the credential UUID for revocation.

### Resolve

The full local test sequence below includes the pilot, which runs the designated acknowledgement case separately. No production browser tests or external calls are part of this procedure. Use a private terminal for local Supabase startup output.

```sh
cd ~/Desktop/resolve_it/Resolve
node --import tsx --test tests/relay/database.test.ts
npm run check
npm run test:browser -- --workers=2
npm run test:paths
backend="$(mktemp -d)/backend"
sh tests/relay/start-local.sh "$backend"
node_modules/.bin/supabase db lint --workdir "$backend" --local --level warning
node_modules/.bin/supabase test db --workdir "$backend"
python3 tests/relay/pilot.py ~/relay-queue "$backend" --restore
PILOT_BACKEND_DIR="$backend" npm run test:browser:live -- --grep-invert 'Relay ticket acknowledgement'
node_modules/.bin/supabase stop --workdir "$backend"
```

For the non-root service image checks use the two-target build and tests/relay/images.py procedure in Resolve's RELAY.md. Resolve continues to use its original vendored SDK. Its unchanged full browser suites ran for the Phase 13A checkpoint. The integration and recovery pilot ran again against Phase 14.

## Results and limitations

- Relay passed schema and upgrade checks, formatting, vet, build, PostgreSQL-backed Go race tests, SDK wire tests, two benchmark unit tests and verification of 22 existing runs. The smoke test initially expected six migrations. It now verifies the complete ordered set through 007 and passed with scheduling, scaling, crash recovery, persistence and graceful shutdown. Private container checks passed wrong-CA and hostname rejection, role tests, credential revocation, mounted secrets, two worker probes and local SDK reconciliation. Standalone restore passed in 53.00 s including lease expiry, with a 21,429-byte archive.
- The dashboard production build and all four Playwright cases passed. The contract check matches 16 public method/path pairs and checks live response fields, primitive types and enums. It is a focused compatibility test, not a complete OpenAPI validator. An early browser run exposed a proxy bug iterating a numeric active-schedule count as a list. The corrected proxy distinguishes both shapes. Tests now select the precise test schedule, wait for the paused state and use the visible report reference. The example’s first fixed IP collided with the worker on the private fixture network. Docker now assigns addresses and the webhook uses the DNS alias.
- Authenticated browser checks covered pagination, state filtering, exact ID lookup, confirmed submission, cancellation, attempt inspection, retry, create/pause/edit/resume, mobile width, read-only observer, foreign job and attempt denial, cross-origin denial, API reference and CSV download. The CLI exercised delayed execution, schedule controls and job actions. The standalone outage test showed an unreachable worker while stopped and readiness after restart. A new job completed with the console stopped and was visible on restart. The observer uses the active private scrape, not job history. A process crash can interrupt work between samples.
- An additional local axe-core scan found no violations under the selected WCAG 2.0/2.1 A and AA tags on login, overview, jobs, schedules, queues, API reference and reports. The scan injected the local checker with browser CSP bypass for that test only. Ordinary browser tests used the actual CSP. Manual screen-reader, browser-engine and full accessibility certification remain open.
- Ledger verified immediate and delayed reports, distinct minute occurrences and a successful second delivery after a deliberate 503. The recovery case recorded two attempts, two deliveries and one CSV row. The fixture stored nine distinct recurring event IDs among the twelve most recent reports at inspection. Synthetic schedules were paused afterward. The example uses trusted local fixtures and has no external account system or reconciliation daemon.
- Resolve passed three service configuration tests, 44 unit tests, frontend type checking and build, 17 demo browser cases, two path cases, seven other live browser cases and the dedicated acknowledgement case. Local schema lint reported no errors, 61 database tests passed and both service images reached readiness with restricted TLS logins. The Phase 14 pilot repeated 159 role assertions and the paired restore checks. The lost-response probe recorded two attempts and one notification.
- No hosted checks, production tests, publication, provisioning, destructive retention, dependency graph or automatic fairness algorithm were attempted. The corrected 30 minutes tested 13A. Only the two shorter comparable trials and the contention tests measured Phase 14. Large retained datasets may need aggregate indexes or time-series rollups. Profile before introducing them. The developer console is optional and local, with a single worker target, manual application refresh and the next scheduled occurrence only. Schedule edits cover cron only. Ledger screenshots use synthetic records. No git push was performed.

### Phase 15 priorities

Measure steady-state fairness and enqueue tails first. Add operator-controlled route permissions before allowing untrusted tenants to rely on reserved capacity. Next add durable management audit events, application-level rate and worker discovery controls, and bounded aggregate query plans. Rehearse compact replay evidence before introducing archival. Keep dependencies deferred until there is a real consumer and a failure propagation contract.

## File inventory

<details><summary>Relay Phase 14 working changes</summary>

```text
.gitignore
Makefile
README.md
benchmarks/sustained_mixed.py
cmd/relay-api/main.go
cmd/relay-worker/main.go
docs/API.md
internal/api/api.go
internal/api/api_test.go
internal/database/database.go
internal/database/database_test.go
internal/queue/manage.go
internal/queue/queue.go
internal/queue/queue_test.go
internal/scheduler/scheduler.go
internal/scheduler/scheduler_test.go
migrations/apply.psql
packages/relay-sdk/README.md
packages/relay-sdk/index.d.ts
packages/relay-sdk/index.js
packages/relay-sdk/package.json
packages/relay-sdk/test.js
tests/compose_smoke.py
tests/upgrade.sql
benchmarks/contention.py
benchmarks/phase14-contention.json
benchmarks/phase14-mixed.json
benchmarks/phase14-quiet.json
dashboard/index.html
dashboard/package-lock.json
dashboard/package.json
dashboard/server.mjs
dashboard/src/main.tsx
dashboard/src/style.css
dashboard/studio.spec.js
dashboard/tsconfig.json
docs/PHASE14.md
docs/openapi.json
docs/screenshots/attempts.png
docs/screenshots/mobile.png
docs/screenshots/overview.png
docs/screenshots/reports.png
docs/screenshots/workers.png
examples/reports/README.md
examples/reports/index.html
examples/reports/server.mjs
examples/reports/ui.js
internal/api/inspect.go
migrations/007_retry_policy.sql
ops/local/compose.yaml
ops/local/studio.py
relay
tests/contract.py
tests/studio_recovery.py
```

</details>

<details><summary>Relay 13A checkpoint</summary>

```text
.env.example
.github/workflows/ci.yml
Dockerfile
README.md
benchmarks/phase13-final.json
benchmarks/phase13-isolated.json
benchmarks/phase13-local.json
benchmarks/phase13-repeat-1.json
benchmarks/phase13-repeat-2.json
benchmarks/review_mixed.py
benchmarks/runtime.py
benchmarks/staging.mjs
benchmarks/storage.sql
benchmarks/sustained_mixed.py
cmd/relay-api/main.go
cmd/relay-api/main_test.go
cmd/relay-worker/main.go
docs/API.md
docs/APPLICATIONS.md
docs/DEPLOYMENT.md
docs/HOSTING.md
docs/OBSERVABILITY.md
docs/PHASE13.md
docs/RECOVERY.md
internal/api/api.go
internal/api/api_test.go
internal/database/database.go
internal/database/database_test.go
internal/metrics/integration_test.go
internal/metrics/metrics.go
internal/queue/queue.go
internal/queue/queue_test.go
internal/scheduler/scheduler.go
internal/scheduler/scheduler_test.go
internal/webhook/delivery.go
internal/webhook/delivery_test.go
internal/worker/worker.go
internal/worker/worker_test.go
ops/runtime-grants.sql
ops/staging/README.md
ops/staging/api.toml
ops/staging/bootstrap.sql
ops/staging/compose.yaml
ops/staging/grants.sql
ops/staging/migrate.sh
ops/staging/prometheus.yml
ops/staging/reconcile.sql
ops/staging/roll.sh
ops/staging/rules.test.yml
ops/staging/rules.yml
ops/staging/staging.env.example
ops/staging/verify.sh
ops/staging/worker.toml
```

</details>

<details><summary>Resolve 13A checkpoint</summary>

```text
DEPLOYMENT.md
Dockerfile.relay
Dockerfile.relay.dockerignore
RELAY.md
ops/relay/publisher.toml
ops/relay/receiver.toml
scripts/relay/database.ts
scripts/relay/monitor.ts
tests/live/recovery.spec.ts
tests/relay/database.test.ts
tests/relay/images.py
tests/relay/pilot.py
tests/relay/recovery.py
tests/relay/requester.ts
tests/relay/staging.ts
tests/relay/workflow.ts
```

</details>
