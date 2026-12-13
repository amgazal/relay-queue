# Phase 17 · Recovery and historical data

Relay main started clean at 49aa8b6b5f467336669a44fe1e51b73056a2b5cb, five ahead, following 3e90393f65f47373cca19b18477ef0f26ad7beef. Resolve was clean at 588d98bf7c2798a7050c768bbd72c0be04e4014e, two ahead. Six studio services were running. The baseline uses an exported Phase 16 checkout.

## Acceptance criteria set before comparison

Require exact accepted-ID reconciliation, no early starts, no tenant or hard-cap violations, no unexplained held jobs and no duplicate tested receiver effects. Compare two runs per scheduling mode at fixed concurrency and handler duration. Require at least 5% repeatable throughput benefit with no more than 10% higher minority p95 wait for a new scheduling policy. Investigate mean equal-load throughput below 95% of baseline. For an expensive empty-scan mitigation require fewer empty scans under dense load, normal cheap polling unchanged, and a bounded added sleep of at most 250 ms. Keep admission, fencing and the database claim guards unchanged. Report outliers and unfavorable results.

## Architecture and boundaries

Relay retains migration 009. A child waits in queued state until its single immutable, same-application predecessor succeeds. The claim query still filters by due time, priority, queue, owner policy and predecessor, locks only candidates with SKIP LOCKED and records attempts in the claim statement. The database guard locks the application row and rechecks running capacity after serialization. The release guard verifies parent success. Lease fencing, manual retry budgets and audit triggers are unchanged. A missed poll delays discovery without creating a second release path.

**Recovery** starts with queued children whose immediate predecessor has not succeeded. A recursive read walks upward through queued ancestors, decreasing depth at each step. It stops at success, independent work or a running, dead or cancelled blocker. Cancellation in the middle wins over any earlier failure. Group counts represent held descendants attributed to the same blocker. The response includes blocker attempts, direct predecessor, owner and seconds since the child's creation. Scheduled time can overlap waiting. The query computes filtered totals before returning 25 rows in UUID order. New snapshots can change between pages. Exact totals cost work proportional to the held population and path lengths, bounded to 64 links per path. The console issues this query on demand without fetching overview and stats again.

Application credentials can inspect their own held work. Selecting a job opens its existing attempts, history and confirmed single-job actions. No bulk operations, automatic retries of dead work or implicit reopening of cancelled descendants were added. Repair the receiver before retrying. The management event records actor, affected resource, time, old and resulting state transactionally. Retry of the failed stage makes it pending again. Only committed success releases the next stage. The Observer can inspect fleet aggregates and audit but cannot mutate or query application recovery using that credential.

[Recovery screenshot](screenshots/phase17-recovery.png) · [Retention screenshot](screenshots/phase17-retention.png)

## Why keep existing identities?

The job row is already the durable identity. The primary key and immutable owner and predecessor survive state changes. The scoped unique key arbitrates concurrent insertion. A losing insert uses a fresh READ COMMITTED lookup to compare the original submission, including JSONB equality, original attempt budget, delay or absolute time, queue, retry configuration, priority and predecessor. A matching replay returns the existing ID, a valid conflict returns 409. Rollback removes uncommitted inserts and their audit writes. There is no time-based key expiry. Reuse remains prohibited indefinitely while the identity is retained. Submissions without a key have no replay guarantee.

The schedule and occurrence timestamp identify recurring work. A successful parent must remain available for future submissions even after all children drain. Dead jobs still need payload and policy for manual retry, and cancelled ancestors explain held work. Webhook event identity resides in the request. The receiver owns its receipt and must reconcile that identity on redelivery. Attempts preserve delivery outcomes and diagnostics. Audit links back to the original resource. Worker heartbeats are operational observations without request identity.

A parallel registry would duplicate every write and require migration, collision handling and consistency checks. Phase 16's proposed JSON-text digest can disagree with JSONB numeric equality. Keep the full request online. A safe first archive can copy old attempt diagnostics to an access-controlled store while retaining identity, chronology and audit lookup. Before any removal prove equivalence under replay and concurrent links on an isolated restore, verify a signed manifest, rehearse interruption and restart, then reconcile audit and application receipts. A later bounded retention contract would need explicit key expiry and handling of late redelivery. No such change was made.

The observer-only preview groups all states by update age. Candidate means older successful payloads with no direct queued or running child. It excludes pending, retryable and cancelled work. Successful ancestors with active indirect descendants can still appear, so every identity must remain available. The estimate sums pg_column_size(payload). It omits index, page, TOAST and vacuum effects. Actual immediately safe reclamation under today's contract is zero. History relation sizes give context only. The CLI uses the same observer endpoint over loopback without redirects or database credentials. Full fleet aggregation is on demand, with a five-second API deadline.

## Scheduling decision

[Before](../benchmarks/phase17-before.json) and [after](../benchmarks/phase17-after.json) each reconciled 1,888 accepted IDs. Two two-slot workers released delayed cohorts against the PostgreSQL clock in a disposable project. Each cell averages two runs. Wait is minority first-start p95 in ms from release, bulk for single. Claim ms includes empty polls. Restarted counters are omitted.

| Mode | Jobs/s before → after | Wait before → after | Claim ms before → after |
|---|---:|---:|---:|
| Small alone | 54.77 → 57.32 | 82 → 77 | 0.57 → 0.60 |
| 120 bulk, 8 small | 48.37 → 48.92 | 465 → 465 | 0.98 → 0.89 |
| Equal 40 each | 58.94 → 60.18 | 1253 → 1256 | 0.99 → 0.80 |
| 350 ms bulk | 9.62 → 9.57 | 457 → 459 | 0.60 → 0.93 |
| Bulk priority | 48.07 → 48.48 | 477 → 491 | 1.14 → 0.91 |
| Unrestricted single | 61.45 → 60.21 | 1821 → 1864 | 0.97 → 1.38 |
| Live cap reduction | 35.03 → 34.45 | 490 → 479 | 0.70 → 1.11 |
| Worker failure | 4.67 → 4.95 | 449 → 1178 | — |
| Small priority | 36.87 → 46.31 | 85 → 81 | 1.28 → 1.02 |
| Bulk ceiling two | 32.46 → 32.60 | 237 → 231 | 1.08 → 0.92 |

Phase 16's earlier equal-load rate of 53.63 did not recur even on the unmodified checkout. The final rate clears the 95% floor but the 2.1% change cannot establish causation. Single-tenant throughput dipped and worker-failure wait increased substantially. The small-priority baseline varied from 29.44 to 44.29 jobs/s. Shared submission p95 increased from 12.07 to 16.50 ms. Capping bulk at two gave 7.66 unused slot-seconds versus 2.40 shared. The higher priority option improved minority burst wait while lowering total throughput versus shared. No change met the policy adoption test.

Hard caps prohibit filling idle slots with an already capped tenant. Work-conserving selection may still pick another eligible tenant. Weighted service needs cross-worker accounting and a soft-share policy, while aging changes priority ordering and its index plan. Neither design was implemented or measured as a separate algorithm. Keeping the existing selection avoids another database round trip, splitting candidate scans and duplicating policy and dependency checks. There is no starvation guarantee.

## Tail latency

Tail latency describes uncommon slow requests that a median can hide. PostgreSQL contention occurs when operations compete for a resource such as the same policy row, storage bandwidth or an available connection. A transaction waiting on a row can keep a connection occupied. Later requests can queue even before authentication. Pool waiting can therefore be both a symptom and an additional delay.

[Timing evidence](../benchmarks/phase17-timing.json) contains two passes through seven windows. Each reconciled 160 jobs by ID on the same lab with two workers × two slots. Ordinary windows issue 20 posts/s, bursts 160/s, using a 20-thread client. Dashboard adds 80 overview reads. Lock holds the application row for 800 ms at submission 60. Saturation combines that lock with burst publishing to exhaust the eight API connections. Pressure sorts 350,000 synthetic hashes with 1 MiB work memory and a 64 MiB spill limit followed by CHECKPOINT. Schedule makes 12 recurring definitions due together. Ordinary worker execution continues in every window. All 2,240 direct IDs completed.

| Window | Client p95 ms, rounds 1 / 2 | Max ms | Eligible queue p95 ms | API pool wait total ms | Policy time total ms |
|---|---:|---:|---:|---:|---:|
| Quiet | 5.75 / 6.30 | 7.70 / 23.08 | 12 / 11 | 0 / 0 | 22 / 23 |
| Overview | 6.45 / 5.90 | 11.62 / 13.16 | 11 / 12 | 14 / 0 | 26 / 23 |
| Row lock | 389 / 385 | 774 / 769 | 201 / 203 | 1915 / 2234 | 4801 / 4780 |
| Burst | 8.80 / 32.29 | 12.33 / 58.90 | 1176 / 1251 | 0 / 0 | 58 / 481 |
| Saturation | 834 / 793 | 895 / 846 | 1885 / 1651 | 8253 / 8932 | 7747 / 7970 |
| Sort + checkpoint | 6.04 / 439 | 33.19 / 755 | 13 / 373 | 0 / 948 | 21 / 1307 |
| Scheduler | 6.00 / 46.31 | 11.26 / 271 | 13 / 91 | 0 / 0 | 22 / 285 |

Saturation reached eight acquired API connections and 12 database lock waiters in each pass. The lock holder and tuple and transaction waits were visible. Authentication acquisition and lookup consumed 7.34 / 7.26 cumulative seconds, while worker claims took 4.06 / 4.11 seconds combined. A burst alone queued execution even with zero measured API pool wait. The pressure windows each wrote 18,949,280 temporary bytes and completed a checkpoint. Only the second showed CheckpointDone alongside nine lock waiters. Autovacuum counters increased by two in each row-lock window. The scheduler window had an outlier without pool wait.

Metrics use fixed histograms for auth lookup and total submission alongside begin, write, policy query, handler, route and scheduler durations. Samples include pool counts, PostgreSQL wait classes, checkpoints and autovacuum deltas, host load averages and Docker CPU, memory and block I/O. Timers overlap, so totals are not additive. Application policy time includes both lock acquisition and query. No SQL text, keys or payloads are recorded. Sampling every eight submissions and one container snapshot per short window cannot reconstruct an individual slow request. The datasets warm over time. A spill plus checkpoint is a combined local stressor, not independent proof of disk or CPU saturation. Neither the Phase 15 245 ms nor Phase 16 1.77 s event can be assigned a root cause from these observations.

## Scale, workflow safety and storage

The [baseline dashboard](../benchmarks/phase17-dashboard-before.json) and [new dashboard](../benchmarks/phase17-dashboard.json) used the same disposable fixture. Median of five reads per endpoint in ms.

| Retained jobs | Hour before → after | Week before → after | Dependencies before → after | Loaded submission p95 before → after |
|---|---:|---:|---:|---:|
| 10k | 2.76 → 2.86 | 7.48 → 8.69 | 3.07 → 2.02 | 4.19 → 5.47 |
| 100k | 4.98 → 20.28 | 98.28 → 75.98 | 3.50 → 2.18 | 6.88 → 5.65 |
| 1M | 31.43 → 26.04 | 316.28 → 176.34 | 7.31 → 2.95 | 30.74 → 19.66 |

At 1M, loaded queue p95 went from 19.37 to 19.73 ms. Each size reconciled 50 loaded posts. Hour reads at 100k regressed. No overview SQL change explains the variability. Cache state, host activity and sample order limit attribution. Keep full-fleet and recovery reads off the normal polling path.

The [before](../benchmarks/phase17-workflows-before.json) and [after](../benchmarks/phase17-workflows.json) workflow labs used four slots. Independent throughput went from 66.83 to 71.30 jobs/s. Five-stage completion took 275.01 → 273.29 ms, 33 stages 1794.90 → 1796.82 ms, 64 siblings 955.28 → 964.06 ms and eight concurrent chains across two applications 564.44 → 560.21 ms. Parent finish to start p95 was 1.18, 2.07, 822.38 and 106.10 ms respectively after changes. Siblings contend for finite slots. A parent completion writes only that job and attempt. The worker never rewrites the descendant set. The Go test races insertion against completion and drains with eight concurrent claimers.

Each lab accounted for 216 jobs including 214 successes, one intentionally dead parent and its held child. No early execution. Killing workers before success and terminating a database session during the success update both caused expiry and retry. Killing after recorded success preserved it. No second delivery was needed to release the child.

The [dense baseline](../benchmarks/phase17-dense-before.json) and [first candidate](../benchmarks/phase17-dense.json) use one million retained rows plus 5,000 children of a dead parent, a depth-64 path and 1,000 children of a different application's cancelled parent. All 6,064 links remained unattempted. Recovery returned exactly 5,064 failed-prerequisite holds for the first owner and 1,000 cancelled-prerequisite holds for the second. Median failed inventory read was 18.46 ms. Median wide and deep graph reads went from 2.71 / 2.19 to 2.05 / 2.18 ms. The claim plan still took 9.03 → 9.62 ms, including repeated primary-key checks. Initial baseline and candidate job relation bytes were 672,202,752 and 672,792,576, including indexes of 341,737,472 and 342,327,296. Child indexes were 548,864 and 565,248 bytes. No new index. Endpoint samples saw zero lock waiters.

A further 100 successes per synthetic payload size gave the following stored JSONB byte totals.

| Data characters | Stored payload bytes for 100 |
|---|---:|
| 128 | 14,800 |
| 4,096 | 411,200 |
| 65,536 | 6,555,200 |

The 30-day preview took 227.07 ms. Across that fixture it reported 877,361 candidate successes and 135,031,922 estimated payload bytes in a 953,407,155-byte database. No other state was a candidate. Attempt history occupied 260,546,560 bytes. No rows were deleted. The studio screenshot correctly shows zero older candidates in its much younger data.

## Empty claims and overload

With the held prefix, 771 baseline claims completed over 6.38 s versus 382 over 6.43 s. Admission p95 for the 40 independent probes moved from 5.16 to 4.99 ms, but queue wait p95 rose from 508 to 797 ms. To check the unfavorable result, [baseline](../benchmarks/phase17-repeat-before.json) and [candidate](../benchmarks/phase17-repeat.json) repeated five 40-job bursts each after idle periods. The claim rate during idle fell from 779 / 6.35 s to 363 / 6.51 s, about 55%. Median of the five p95 waits rose 501 → 532 ms, median throughput fell 57.04 → 51.61 jobs/s, and median lease occupancy fell 77.2% → 69.5%. Every probe completed and no held child started. The dense fixture has one large unreleased fan-out. Actual release timing was exercised at 64 siblings.

Retain the targeted polling change for lower idle database work. If a slot gets no claim or a database error after at least 5 ms, it sleeps for the longer of the configured interval or four times elapsed time capped at 100 ms. A configured poll above 100 ms stays unchanged. Successful claims run immediately, with no shared cache or accumulated backoff. This reduces scan frequency, not individual scan cost. The increased dense wait and lower burst utilization are real costs. At a 20 ms poll a slot may wait up to 80 ms extra before its next attempt. This is not an end-to-end bound.

The [equal priority](../benchmarks/phase17-equal.json) and [minority priority](../benchmarks/phase17-favor.json) overload trials offered 165 + 20 jobs/s for 30 seconds to eight slots with a bulk hard limit of six. Each reconciled 4,950 + 600 direct IDs, 2,220 edges with no early or missing first start, four scheduled rows and a measured peak of six bulk attempts. Both included delayed roots and independent jobs. Bulk throughput including drain was 104.40 → 103.78/s and small throughput 19.48 → 19.51/s. Small eligible wait p95 was 3728 → 14 ms and longest completion gap 431 → 306 ms. Bulk wait p95 remained high at 15.38 → 15.23 s. Chain completion p95 was 17.43 → 17.31 s. A priority advantage is useful for this particular minority. A sustained high-priority majority could starve other jobs. Keep operator-controlled limits and explicit priority.

## Regression and application verification

| Local check | Outcome |
|---|---|
| Schema and backend | Passed migration, rerun and upgrade fixtures through 009, formatting, vet, build and race-enabled Go tests with PostgreSQL. No migration added. Packages without tests were build-only. Includes concurrent claims and links, ownership, replay conflict, limits, cancellation, retry, lease fencing and audit rollback. |
| Recovery and alerts | Passed normal waits, nested cancellation, failed blocker, 25 + 2 pagination, invalid filters, owner override rejection, known foreign UUID returning no matches, foreign cancellation denial, gauge counts and clearing. Promtool passed 13 rules and alert fixtures. |
| Observer | Passed valid fleet preview, application key denial, invalid age rejection, observer denied application recovery, read-only UI and local admin CLI. The first Docker invocation could not resolve the container image ID as a local tag. Repeating with the studio tag and pulls disabled returned the preview. |
| Runtime and smoke | Passed local simulated deployment including CA and hostname rejection, mounted secrets, restricted database roles, admissions, revocation, log checks, two worker probes, migrations, graceful shutdown, scheduling, webhooks, crash recovery and persistence. |
| Restore | Passed complete table fingerprints across isolated dump and restore. 39,929 bytes, 0.211 s dump, 0.413 s restore, 53.07 s total including lease expiry and execution. Pending replay returned its identity and a changed payload conflicted. The restored root and four successors drained in order. Replaying the last child after success returned its original ID and changing its predecessor returned 409. Revoked credentials stayed invalid. |
| Console and developer tools | Production TypeScript build and SDK tests passed. 22 OpenAPI operations matched registered routes, with live response and CLI tests. Eight Playwright tests passed. Automated axe checks passed 17 views including 390px Recovery and Retention. Dashboard outage and worker replacement passed with independent and chained work. |
| Ledger | Passed normal, transient failure, dead report, manual repair and lost export acknowledgement. Five distinct stage events had five receipts. Repeated export delivery preserved the original effect. In a separate browser flow the two held rows identified the same failed report. Repair only left it dead until the confirmed retry from Relay. Both descendants then completed. |
| Resolve and Ledger | [Combined evidence](../benchmarks/phase17-combined.json) used a temporary export of the pinned Resolve revision, with browser pilot hooks and the pinned SDK. Authenticated browser flow and 159 role assertions passed. The Ledger run recovered five receipts and verified one document, export and notice alongside 240 ordinary CSVs. Peak Ledger concurrency three. The busy Resolve attempt and retry started 180.956 and 970.227 ms after creation, both with three Ledger jobs running. First delivery failed and the redelivery succeeded. Canonical Resolve unchanged. |

Unverified areas include independent CPU throttling, multi-host failure, human screen-reader testing, indefinite saturation, simultaneous release of thousands of siblings, concurrent destructive archival and external provider behavior. No external deployment, cleanup, package publication or push occurred.

## Reproduction

Run from the Phase 17 checkout with local Docker Compose, Python 3, npm cache and Node 22+, installed Playwright Chromium, the pinned Resolve checkout and its local dependencies. Use disposable exports for benchmark files, leaving the tracked evidence intact. The studio checks add synthetic data and briefly interrupt services. Keep local credentials and volumes together. Use a free dedicated Compose project name. Copy the dense harness into the old tree to compare identical workloads. The first dense trial used one burst without the extra idle gap. The final script runs five.

```sh
set -e
work=$(mktemp -d)
mkdir "$work/base" "$work/new"
git archive 49aa8b6b5f467336669a44fe1e51b73056a2b5cb | tar -x -C "$work/base"
git archive HEAD | tar -x -C "$work/new"
cp benchmarks/dense.py "$work/base/benchmarks/"
(
  cd "$work/base"
  python3 benchmarks/fairness.py --controls --candidates --output "$work/before.json"
  python3 benchmarks/dashboard.py
  python3 benchmarks/workflows.py
  python3 benchmarks/dense.py "$work/repeat-before.json"
)
(
  export COMPOSE_PROJECT_NAME=relay-phase17check POSTGRES_PORT=0
  docker build --target build -t relay-check:17 .
  make test-schema
  docker run --rm --network relay-phase17check_default -v "$PWD:/src" \
    -e RELAY_TEST_DATABASE_URL=postgres://relay:relay_local@db/relay relay-check:17 \
    sh -ec 'test -z "$(gofmt -l .)" && go vet ./... && go build ./... && go test -count=1 -race ./...'
  docker compose down --volumes
)
sh ops/staging/verify.sh
make smoke
python3 benchmarks/restore.py
python3 benchmarks/recovery_check.py
export npm_config_offline=true
make studio reports
make studio-seed
make studio-test
python3 tests/studio_recovery.py --local-studio
resolve="$HOME/Desktop/resolve_it/Resolve"
(cd dashboard && node accessibility.mjs "$resolve/node_modules/axe-core/axe.min.js")
(cd "$resolve" && sh tests/relay/start-local.sh "$work/backend")
(cd "$work/new" && python3 tests/combined.py "$resolve" "$work/backend")
(cd "$resolve" && node_modules/.bin/supabase stop --workdir "$work/backend")
(
  cd "$work/new"
  python3 benchmarks/fairness.py --controls --candidates --output "$work/after.json"
  python3 benchmarks/dense.py "$work/repeat.json"
  python3 benchmarks/dashboard.py
  python3 benchmarks/workflows.py
  python3 benchmarks/latency.py
  for mode in equal favor; do
    python3 benchmarks/sustained_mixed.py --scenario asymmetric --chains --bulk-cap 6 --seconds 30 --pressure "$mode" --output "$work/$mode.json"
  done
  python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --bulk-cap 6 --chains --seconds 1800 --output "$work/final.json"
  python3 benchmarks/review_mixed.py "$work/final.json"
)
```

Use `CAPTURE=1 make studio-test` for the two new screenshots. The local Go checks used the cached relay-check:14final builder with live source mounted over /src. The final workload invokes Compose up with build and records image IDs, Docker resources and PostgreSQL settings. Focused fairness, workflow, dense, timing and pressure files include local image identifiers. The dashboard and combined files do not independently record them.

Pre-trial Git tree `5c7dced27f4a2662936f18b8666620d36c168c15`. Trial source SHA-256 `33092912db79e5fe96c223c93b38415d89b80a6c544a57b3d75619e0af277d99`. From the checkpoint index run

```sh
git ls-files -s -- Dockerfile .dockerignore go.mod go.sum cmd internal compose.yaml migrations benchmarks/compose.yaml benchmarks/sustained_mixed.py benchmarks/run.py benchmarks/mixed.py | shasum -a 256
git diff --name-status 49aa8b6b5f467336669a44fe1e51b73056a2b5cb HEAD
```

## Final sustained run

[Full evidence](../benchmarks/phase17-final.json) and [Phase 16 reference](../benchmarks/phase16-final.json). The fresh lab ran 1,800 seconds on aarch64 Docker with eight CPUs, 8,319,770,624 bytes of memory, fsync and synchronous commit enabled, 100 maximum PostgreSQL connections and 4 MiB work memory. Two workers had four slots each. Bulk admission was 8/s, small 1/s. Each group of ten contained one delayed five-job chain and five independent jobs.

All 14,400 bulk and 1,800 small direct IDs returned 201 after one transient bulk 503 retry. Both sets matched successful database IDs exactly. No direct attempt expired. All 6,480 dependent edges had an ordered first start, with zero early or missing. Bulk peaked at six concurrent attempts under its hard limit of six. The 1,620 chains had p50 / p95 / p99 completion of 1284 / 4065 / 4076 ms including client pacing. There were 16,265 jobs and 16,268 attempts including 62 scheduled occurrences and three controls. Both recurring schedules produced successes. The harness does not reconcile every occurrence by ID.

| Application | Phase 16 → 17 submission p95 ms | Phase 16 → 17 eligible wait p95 ms | Phase 17 submission p99 ms | Phase 17 eligible wait p99 ms |
|---|---:|---:|---:|---:|
| Bulk | 10.46 → 10.59 | 17.76 → 17.70 | 15.56 | 21.85 |
| Small | 10.60 → 10.88 | 19.54 → 20.18 | 13.68 | 23.95 |

Both workers were killed at 452.61 s. The leased probe expired and retried in 13.20 s including handling. At 605.24 s the lab terminated 16 database sessions and regained readiness in 274 ms. Two rolling restarts took 1.24 s at 902.66 s. The exhaustion control failed twice. The webhook failed then succeeded with one receiver record. Across 103 samples there were zero recorded deadlocks, zero sampled lock waiters and at most 22 database connections.

**The long-tail symptom recurred outside fault injection.** At 1618.126 s bulk submission took 1839.18 ms, including only 0.04 ms waiting for the preceding submission and no retry. Small peaked at 1269.21 ms. Maximum eligible waits were 1949 and 1581 ms. The 1604.63–1622.29 s interval contained 17 API pool waits totaling 3.889 of 3.931 s for the run. Cumulative auth lookup took 4.137 s, total submission transactions 8.904 s, policy 3.891 s, write 2.623 s and scheduler 0.771 s. Worker claims rose from 3.36 s across 6,305 calls in the preceding window to 15.63 s across 4,922. One-minute host load rose from 2.66 to 10.41 and remained high in the following window even as claims recovered. Checkpoint, autovacuum and database block-read counters did not increase in that interval. These observations narrow the investigation toward a shared stall. They cannot establish causation, exclude brief lock waits or prove the incidents across phases have a common origin. Sampled host load is not container CPU utilization.

The final read-only Ledger check covered normal, retry, lost acknowledgement and both repair paths. Each had five distinct event IDs, five receipts and exactly one document, export and notification. Normal had five deliveries and the others had six. Six studio services remained running with HTTP 200 from the dashboard, Ledger and API readiness. No studio history was pruned.

## Phase 18 priorities

1. Use a small in-memory ring buffer of redacted phase timings and host scheduling pauses triggered by slow requests. Include actual connection checkout separately from auth SQL and correlate PostgreSQL lock and I/O waits at finer resolution.
2. Test a single rotating idle poller or bounded ready-set strategy against the dense prefix, especially first-arrival delay and drain utilization. Preserve the existing transactional guard. Exercise release of thousands of siblings and exact inventory costs across many deep paths.
3. Verify isolated diagnostic export with restore, integrity checks and concurrent replay. Maintain indefinite identity retention until a separate contract and migration have been proven. Keep receipt retention with the application.

## Changed files

Relay-relative paths follow. Resolve remained unchanged.

```text
README.md
benchmarks/compose.yaml
benchmarks/dashboard.py
benchmarks/dense.py
benchmarks/latency.py
benchmarks/phase17-after.json
benchmarks/phase17-before.json
benchmarks/phase17-combined.json
benchmarks/phase17-dashboard-before.json
benchmarks/phase17-dashboard.json
benchmarks/phase17-dense-before.json
benchmarks/phase17-dense.json
benchmarks/phase17-equal.json
benchmarks/phase17-favor.json
benchmarks/phase17-final.json
benchmarks/phase17-repeat-before.json
benchmarks/phase17-repeat.json
benchmarks/phase17-timing.json
benchmarks/phase17-workflows-before.json
benchmarks/phase17-workflows.json
benchmarks/recovery_check.py
benchmarks/restore.py
benchmarks/sustained_mixed.py
benchmarks/workflows.py
cmd/relay-admin/main.go
cmd/relay-admin/preview.go
cmd/relay-worker/monitor.go
dashboard/accessibility.mjs
dashboard/server.mjs
dashboard/src/Recovery.tsx
dashboard/src/main.tsx
dashboard/src/style.css
dashboard/studio.spec.js
docs/API.md
docs/PHASE17.md
docs/RUNBOOK.md
docs/openapi.json
docs/screenshots/phase17-recovery.png
docs/screenshots/phase17-retention.png
examples/reports/README.md
examples/reports/ui.js
examples/reports/workflow.mjs
internal/api/api.go
internal/api/api_test.go
internal/api/recovery.go
internal/metrics/metrics.go
internal/queue/queue.go
internal/worker/worker.go
internal/worker/worker_test.go
ops/staging/rules.test.yml
ops/staging/rules.yml
packages/relay-sdk/README.md
packages/relay-sdk/index.d.ts
packages/relay-sdk/index.js
packages/relay-sdk/package.json
relay
tests/combined.py
tests/contract.py
```
