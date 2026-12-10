# Resolve pilot and Phase 10 measurements

Resolve runs a Vite frontend and Supabase PostgreSQL backend. Its existing escalation RPC creates the ticket. A ticket-insert trigger commits a versioned event in that transaction. An independently runnable Node publisher submits a webhook job on the notifications queue using an issued application credential. Relay workers use the application's configured destination and signing key. Resolve verifies the signature and records a unique event receipt and a system message in the same transaction. The message appears in the existing requester conversation. Relay has no Resolve database credentials.

The receiver can commit before the publisher records the Relay job UUID. Both sides consequently use the stable Resolve event ID. Keep the Relay job for at least the maximum outbox recovery period. The pilot exercises expired publisher claims, retries, a lost receiver acknowledgement and receiver restart. A separate live browser check sends a ticket through the UI and reads the acknowledgement. Resolve's RELAY.md includes the two-repository setup, security assumptions and operator procedures.

## Crash comparison

The comparison alternated f9330b9 and f79216b on the same host. Each run started a fresh PostgreSQL 17.12 database, issued 10,000 burst submissions plus three controls, killed workers at the benchmark's original failure boundary, and reconciled accepted UUIDs. Four workers ran four slots each. No smoke tests or second benchmark ran alongside these trials. Local development and pilot preparation also occurred on the host, so these are workstation measurements. Every run accounted for 10,002 successes and one intentional failure.

| Revision and trial | Admissions/s | Completions/s | Enqueue p99 ms | Created-to-completion p99 s | Drain s |
|---|---:|---:|---:|---:|---:|
| Historical 1 | 4,181 | 534 | 9.01 | 7.38 | 11.74 |
| Phase 9 1 | 3,031 | 487 | 19.00 | 12.61 | 12.62 |
| Historical 2 | 4,139 | 530 | 9.94 | 8.16 | 11.84 |
| Phase 9 2 | 2,751 | 451 | 20.52 | 13.85 | 13.87 |

Phase 9 was slower in both pairs. This protocol uses the legacy credential with its application budget disabled. Positive-budget serialization cannot explain that difference. Phase 9 still looks up application status and budget, writes additional indexes and ownership constraints, and uses a queue-qualified claim. Recovery timing and worker scheduling contribute to the end-to-end distribution. These trials do not isolate their individual costs. [Per-run measurements and settings](../benchmarks/phase10-crash-comparison.json)

## Shared workload

Each application used its own database-issued bearer credential, with 10,000 permitted submissions per minute, 16 k6 virtual users, a 1,000-job burst, idempotent replays and a shared default queue. Four workers processed no-op jobs. Enqueue measures client request time. Waiting and completion latency start at the job's database creation timestamp. Resource utilization is one Docker sample.

| Application and load | Admissions/s | Completions/s | Enqueue p99 ms | Wait p99 ms | Completion p99 ms |
|---|---:|---:|---:|---:|---:|
| A alone | 683 | 682 | 80 | 57 | 64 |
| B alone | 584 | 582 | 114 | 76 | 88 |
| A shared | 314 | 315 | 195 | 46 | 79 |
| B shared | 297 | 297 | 240 | 93 | 102 |

Both applications completed all 1,000 shared jobs. Their lower individual admission rates and higher enqueue tails show interference. This short symmetric burst does not establish fairness with unequal load or priority. A separate one-per-minute application received 429 on its second submission. The database sample was 214% CPU and 108 MiB. The API used 41% CPU and 13 MiB. The available-job query used jobs_priority_idx with a queue filter, four shared-buffer hits and 0.026 ms execution time for the sampled default route. Sparse routes require separate measurement. [Detailed mixed results](../benchmarks/phase10-mixed.json)

## Admission profile and optimization

Six further 1,000-job runs on one warm stack alternated the legacy credential, an issued credential with its budget disabled, and the issued credential with a 10,000/minute budget, then reversed the order. Admissions/s were 1,516 and 1,438 for legacy, 1,494 and 1,581 for issued/unlimited, and 750 and 643 for issued/limited. The budget was above actual demand. The budget check serializes a given application's admission decisions and counts recent jobs. A sample count scanned 6,200 rows in 1.23 ms. The small credential-lookup plan used one shared buffer on a digest miss. These measurements implicate the budget path in the issued-key experiment, while leaving the historical crash difference unresolved. Pool-acquisition time and lock-wait distributions were not instrumented. [Initial admission profile](../benchmarks/phase10-admission.json)

In a separate retained-history experiment, both predicates counted 100 recent jobs alongside 100,000 older ones. PostgreSQL scanned the table with the volatile clock_timestamp cutoff (18.377 ms, 2,043 buffer hits). Using statement_timestamp allowed the existing application/time index to restrict the scan (0.056 ms, 64 hits). The quota query now measures its window at the start of the count statement, after acquiring the application row lock. Authentication, transaction boundaries, the limit and claim fencing are unchanged. This comparison measures the count statement, not whole-service throughput. [Execution plans](../benchmarks/phase10-window-plan.txt)

With the changed cutoff, the two enabled-budget bursts measured 836 and 780 admissions/s, versus 750 and 643 before. Their enqueue p99 values were 53 and 59 ms, versus 58 and 69 ms. The average measured admission rate increased 16%; changes in the unlimited control timings show host variability. The warm 6,200-row dataset still favored a sequential scan. The clearest benefit is avoiding old retained history when recent rows are selective. No change was made to the claim query or authentication path. [Post-change measurement](../benchmarks/phase10-admission-after.json)

## Reproduce

Run on an otherwise idle Docker Desktop host from the Relay checkout. These scripts use disposable local Compose projects. The admission-window SQL runs inside a rolled-back transaction.

```sh
python3 benchmarks/mixed.py --output /tmp/relay-mixed.json
python3 benchmarks/admission.py --output /tmp/relay-admission.json
python3 benchmarks/run.py chaos --chaos-jobs 10000 --output /tmp/relay-chaos.json
COMPOSE_PROJECT_NAME=relay-window POSTGRES_PORT=0 make migrate
docker compose -p relay-window exec -T db psql -XqAt -U relay -v ON_ERROR_STOP=1 < benchmarks/admission-window.sql
docker compose -p relay-window down
```

For the matched historical comparison, create independent local checkouts at f9330b9 and f79216b. Alternate the chaos command above between the two, saving each report under a different filename.

## Verification on the pilot host

Go checks ran inside the repository's Go 1.27 builder with RELAY_TEST_DATABASE_URL pointing at an isolated PostgreSQL 17 Compose database. The canonical Resolve checkout was cdcef57 with Phase 10 changes applied. Local browser and database suites ran against the same source in a temporary checkout with a separate Supabase project ID and ports. The pilot-only browser test requires both services.

| Where | Command | Result |
|---|---|---|
| Relay | `make test-schema` | Fresh migration, schema assertions and populated upgrade passed |
| Relay | `test -z "$(gofmt -l .)" && go vet ./... && go build ./... && go test -count=1 -race ./...` | Passed with database integration enabled |
| Relay | `python3 tests/compose_smoke.py` | Docker build, signed delivery, worker crash recovery and two-application smoke passed |
| Relay | `python3 -m unittest discover -s benchmarks -p 'test_*.py'` and `make bench-verify` | Two tests and 22 saved runs passed |
| Resolve | `npm run check` | Typecheck, 44 unit tests and production build passed |
| Resolve | `npm run test:integration` in the pilot | 159 existing role-boundary assertions plus outbox, publisher and receiver checks passed |
| Resolve | `npm run test:browser`, `npm run test:browser:live`, `npm run test:paths` | 17, 7 and 2 passed respectively. The gated pilot test skipped in the standalone live suite and passed inside the two-service pilot |
| Resolve | `node_modules/.bin/supabase db lint --local --level warning` and `node_modules/.bin/supabase test db` | No schema errors and 58 pgTAP checks passed |

The running role suite also identified a pre-existing missing staff predicate on the technician queue and an outdated assertion about routine technician replies. A separate Resolve migration restores the predicate. The test now checks the Assigned status already implemented by both the SQL workflow and the mock adapter. The public deployment was outside the test scope.
