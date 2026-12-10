# Secure operations and integration contract

Phase 10 checkpoints are Relay 2cad8ab and Resolve a6ba14b. The staff predicate on the technician queue restores the intended visibility; its integration assertion agrees with the SQL and mock workflow for routine replies. The final Phase 10 pilot recorded two worker attempts and one committed message after a lost acknowledgement. [Phase 10 measurements](PHASE10.md)

## Trust and recovery

The publisher and receiver now connect to Resolve PostgreSQL as individually rotatable logins with disjoint group grants. Browser authorization still runs through Supabase Auth and RLS. The publisher signs in to Relay with its application bearer credential; the worker authenticates outbound messages with a separate destination signing key. The receiver validates event and ticket identity inside its receipt transaction. Resolve's RELAY.md contains role creation, migration sequencing, environment variables, rotation and per-process readiness semantics. Administrative recovery remains a database operator action. Local direct connections were tested. Hosted role provisioning, pooler authentication and TLS trust require deployment-specific verification.

Keep Relay's application-scoped keys, original submission parameters, job rows and attempt history for the full life of the recovery contract. A valid direct request may be delayed a year and retried automatically up to its configured budget. With continuous service, the publisher's eleven backoff intervals before the twelfth claim total at most 2,822 seconds; claim expiry and request time add to that. Relay permits up to 1,000 configured attempts, with automatic retry backoff capped at five minutes per interval. Resolve submissions use Relay's default five attempts. Manual retries, recurring schedules and extended outages have no fixed maximum lifetime. The outbox may also be replayed after a lost acknowledgement. A terminal state or elapsed time alone cannot establish deletion eligibility. No automatic or manual age-based purge ships here. The [read-only inventory](../ops/retention.sql) summarizes retained rows, reports zero eligible, and samples up to 100 keys by job identifier without exposing payloads. Keep durable receipts and outbox identity until explicit ticket deletion; a later delivery for a deleted ticket fails closed. Coordinate backup restoration across both systems and reconcile records before enabling publication or delivery. An independent rewind that discards deduplication evidence falls outside this guarantee.

Each successful publication log joins the ticket UUID, event UUID and Relay job UUID. Worker attempts reference the job UUID. Receiver logs reference the ticket and event UUID (the signed delivery ID). Use these identifiers for investigation, never as metric labels. [Monitoring guide](OBSERVABILITY.md) · [Example alerts](../ops/alerts.yml)

## SDK

The package name @amgazal/relay-sdk is a local project name. No registry publication or name reservation is assumed. The package contains dependency-free ESM and TypeScript declarations. Node 22+ clients accept an origin, bearer key, deadline and per-call cancellation. The supported operations are submit, get, list, cancel and retry. A call issues one HTTP request. If submission acknowledgement is ambiguous, the publisher must preserve the original key and immutable request. [Usage and installation](../packages/relay-sdk/README.md)

## Enqueue-only comparison

Two 2,000-job bursts per revision, each with 200 explicit replays and a 200-job warm-up, ran on fresh PostgreSQL 17 Compose stacks with pg_stat_statements enabled. Workers were offline; these latencies exclude queue wait, handler execution and lease recovery. Hardware and base PostgreSQL configuration were the same host as the earlier tests. The current run includes pool metrics instrumentation on the Phase 10 base. SQL execution totals are aggregate server time across concurrent calls, not additional wall time.

| Commit | Admissions/s by trial | Enqueue p99 ms by trial |
|---|---|---|
| f9330b9 | 3,060 / 3,637 | 20.27 / 15.48 |
| 2cad8ab base | 2,848 / 2,481 | 17.08 / 15.05 |

The new path executed 2,200 extra application status reads and 2,000 extra budget-policy lookups per trial with budgeting disabled. Together these used 35–41 ms of aggregate SQL execution, before client round trips or pool waits. Replay comparison queries also changed from 3–4 ms total to 47–124 ms; insert totals ranged from 424–504 ms historically and 500–598 ms on the newer path. Enqueue throughput fell with no workers or crashes. Enqueue p99 did not consistently worsen in this experiment. The additional queries are measurable; their individual causal contribution to historical recovery p99 remains uncertain. A repeat profiled parameterized lookups before and after analyzing the jobs table. Both revisions used their respective idempotency indexes, each with three buffer hits and 0.035–0.037 ms execution. This small-table plan does not explain the higher concurrent replay totals. The repeat measured 3,574 and 3,667 admissions/s historically versus 2,777 and 3,047 on the Phase 10 base. Trace per-request pool acquisition, insert/index work and network latency under concurrency next. [Repeated trials and plans](../benchmarks/phase11-roundtrips-repeat.json) The existing indexable quota cutoff was retained; no authentication cache or admission/fencing shortcut was introduced. [Normalized statement evidence](../benchmarks/phase11-roundtrips.json)

## Local verification

From Relay, with Docker Compose, Python, Node 22+ and Go 1.27 available:

```sh
make test-schema
export RELAY_TEST_DATABASE_URL=postgres://relay:relay_local@127.0.0.1:5432/relay
test -z "$(gofmt -l .)" && go vet ./... && go build ./... && go test -count=1 -race ./...
python3 tests/compose_smoke.py
python3 -m unittest discover -s benchmarks -p 'test_*.py'
make bench-verify
npm --prefix packages/relay-sdk test
git worktree add --detach /tmp/relay-historical f9330b9
python3 benchmarks/roundtrips.py /tmp/relay-historical --output /tmp/relay-roundtrips.json
python3 benchmarks/sustained_mixed.py --seconds 90 --output /tmp/relay-sustained.json
```

Run the benchmarks without competing tests. Both scripts own their disposable Compose databases. To reproduce the browser and recovery tests, run the following from Resolve:

```sh
npm ci
npm run check
npx playwright install chromium
backend="$(mktemp -d)/backend"
sh tests/relay/start-local.sh "$backend"
export PILOT_BACKEND_DIR="$backend"
node_modules/.bin/supabase db lint --local --level warning --workdir "$backend"
node_modules/.bin/supabase test db --workdir "$backend"
python3 tests/relay/pilot.py /absolute/path/to/relay-queue "$backend"
npm run test:browser
npm run test:browser:live
npm run test:paths
node_modules/.bin/supabase stop --workdir "$backend"
```

The pilot provisions temporary password-authenticated logins, rotates credentials and checks the old passwords through the host TCP connection. Actual publisher/receiver logins must receive permission errors on unrelated ticket and account operations and on the other service's function. A catalog assertion also checks that they cannot invoke unrelated security-definer routines in the public, private or auth schemas. At teardown the pilot disables each login, terminates its sessions and verifies rejection of a fresh connection. Supabase administrative access is used only by test infrastructure to create identities and fixtures.

The receipt test ages a committed receipt by ten years, restarts the receiver and verifies that a freshly signed duplicate produces one system message. An explicit ticket deletion inside a rolled-back transaction verifies rejection of the old event after its business record is gone. The Relay suite separately exercises replay of a ten-year-old retained submission. The ten years are a test input, not a retention deadline.

## Sustained mixed load

The final run used 90 seconds of open-loop direct traffic per scenario, two trusted workers with four slots each, an eight-second lease, 20 ms polling, two separately issued credentials and PostgreSQL 17.12. Docker Desktop reported eight CPUs, 7.75 GiB memory and aarch64. Database settings included fsync and synchronous_commit enabled, 100 maximum connections and 128 MiB shared_buffers. Each tenth direct job requested a one-second delay, handlers slept 50 ms, and each application dispatched a recurring schedule. Samples were taken roughly every three seconds. The kill scenario restarted two workers. Both workers subscribed to all three routes; splitting route names alone does not reserve capacity.

Direct accepted IDs were reconciled individually with successful job rows. Direct completions/s uses the database span from first creation to last completion; admissions/s uses nominal generator duration. Latencies below are p99 in milliseconds. Eligible wait subtracts the requested delay from first-claim latency. End-to-end starts at database creation, while enqueue latency is measured by the client.

| Scenario and target jobs/s | Budget/min | Accepted / 429 | Admissions/s | Completions/s | Enqueue | Eligible wait | End-to-end |
|---|---:|---:|---:|---:|---:|---:|---:|
| Shared, A at 20 | 10,000 | 1,800 / 0 | 20 | 19.88 | 11 | 15 | 1,063 |
| Shared, B at 20 | 10,000 | 1,800 / 0 | 20 | 19.88 | 10 | 15 | 1,062 |
| Worker kill, A at 70 | 10,000 | 6,300 / 0 | 70 | 69.30 | 249 | 1,289 | 1,695 |
| Worker kill, B at 5 | 10,000 | 450 / 0 | 5 | 5.01 | 1,515 | 1,354 | 1,668 |
| Separate routes, A at 50 | 600 | 1,797 / 2,703 | 19.97 | 9.30 | 17 | 20 | 1,066 |
| Separate routes, B at 5 | 10,000 | 450 / 0 | 5 | 2.29 | 8 | 18 | 1,063 |

Every accepted direct job completed, including those affected by four expired attempts in the kill scenario. The low-rate application continued making progress, with a 1.78-second maximum direct-completion gap during that scenario. The worst sampled outstanding age reached 8.92 s; peak active handlers reached all eight slots. Up to six lock waiters were sampled and aggregate API pool-wait time increased by 59.8 s across concurrent callers. Under equal load the corresponding figures were 1.05 s oldest, three peak active handlers, zero sampled lock waiters and 0.020 s aggregate pool wait. Time proximity to recovery does not identify which requests held or waited for individual locks.

The routed trial has a timing anomaly. Both applications recorded roughly 107-second gaps between database completion timestamps despite 90 monotonic seconds of generated traffic. One attempt expired without an injected kill. The achieved completion rates in those two rows use that extended database span. Neither a 107-second starvation claim nor strict fairness follows from these observations. The high-rate application's 429s were intentional budget enforcement; the other application had none. Raw samples, percentiles, first-attempt durations and gaps are in the [sustained report](../benchmarks/phase11-sustained.json).

## Recorded verification

The Go toolchain ran in the repository's Docker builder against the isolated PostgreSQL service. Formatting, vet, build, race-enabled unit/integration tests, migration and populated upgrade tests, and the Docker smoke test passed. Both Python benchmark-verifier unit tests and all 22 saved trials passed verification. The SDK HTTP suite passed on Node, including explicit replay, typed HTTP failures, malformed responses, timeout and cancellation. Every packaged source file matched the Relay SDK source and the tarball matched the Resolve lockfile's SHA-512 integrity field.

Canonical Resolve installed with npm ci. Type-checking, 44 unit tests, the Vite production build, database lint and 61 pgTAP checks passed. The SDK pilot passed the role suite (159 existing assertions plus integration checks) and the live Send to IT browser test. Ticket c227d847-f31b-44b8-bfb7-ca4e678da2fc, event d57109dc-df9b-4497-8eab-23bf9f306e73 and Relay job 7e71d3ba-1890-47b4-b997-88caac581e63 produced two attempts and one durable notification in the injected recovery run. The ordinary browser, live and path suites passed 17, 7 and 2 tests. The gated pilot case skipped in the ordinary live suite and passed when both services ran. Hosted deployment and production database tests were outside this local run.

A 75-second routed-only repeat sampled PostgreSQL wall time alongside the generator's monotonic clock. The sampled spans agreed (73.554 and 73.550 seconds). The low-rate application completed all 375 submissions, had zero rejections and a maximum completion gap of 0.418 seconds. The capped application accepted 1,198, rejected 2,552 and had a 47.219-second maximum completion gap across quota exhaustion and replenishment. No lease expired. This repeat did not reproduce the prior cross-clock anomaly; its cause remains unverified. Reproduce with `python3 benchmarks/sustained_mixed.py --scenario routed --seconds 75 --output /tmp/routed.json`. [Clock-sampled repeat](../benchmarks/phase11-routed-repeat.json)
