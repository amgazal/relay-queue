# Phase 15 • Local execution controls

## Criteria set before the comparison

On two warm two-slot workers, compare identical finite bursts twice. Require exact reconciliation, no observed violation of a steady configured cap and successful recovery of abandoned work. Target at least 50% lower median small-tenant p95 across shared trials, at least 70% aggregate throughput retained there, and at least 85% of baseline single unrestricted throughput. Report idle slots and tails even when unfavorable. These local experiments cannot establish a service level or prove starvation freedom.

Phase 14 baseline 6ca35b272696e9bded5703a64556aa44a242431d, rehearsal project relay-bench-8f888272a0df. Docker image SHA256 values in API, worker, receiver, database order

    11ebe46d6c15b83d891afc75a264e4b9ff9b9735addc4658e454c25eb66fed0c
    711319c0f17a6ef8fbe2dfef61cf422c614cc3c5461d6bcee7b65fed7e891a90
    d30fca1e884fb311663f3ded7d5527e851a631d4f28d277970fa268d61c7b314
    0d938e975177bef9f1f61f3f9dbcf2e0aa0a139568f66d3415ed8892eb97f6ac

## Checkpoint and scope

The canonical Relay main branch started at 9a57eab90552aa3d7c5729ee2964a609411cc7d3, two ahead, with 24 tracked modifications and 30 new files. Resolve main was clean at 588d98bf7c2798a7050c768bbd72c0be04e4014e, two ahead. Five studio services were running. Reviewed the Phase 14 diff, untracked sources, existing architecture, grants, migrations, tests, screenshots and benchmark reports. Scanned for local keys and common credential patterns, including compiled browser assets. The dependency review found no extra service or required new package. The local checkpoint passed the 16-operation contract, SDK tests, dashboard build, four Chromium tests, schema upgrade, formatting, build, vet, PostgreSQL Go race suite and previous benchmark checks. No evidence was replaced.

The committed baseline processed 1,920 and 240 direct jobs in 240 seconds with two four-slot workers. It included ten schedule occurrences, a crash probe, a terminal control and a lost webhook response. All direct jobs reconciled. Eligible p95 was 18.95 and 20.13 ms. Submission p99 was 269.42 and 153.79 ms. This rehearsal included a deliberate two-second API pause. Do not compare it directly with an unpaused steady-state run or the earlier cold-worker trial.

## Why a cap

[Claim details](ARCHITECTURE.md#execution-policy-and-ownership) and [operator commands](RUNBOOK.md#execution-policy) describe enforcement. A ceiling of three on four shared slots leaves room for competing work. Any other eligible tenant can take the fourth slot. If no competitor is ready it may sit empty. A work-conserving scheduler would lend that slot whenever useful work exists. Lending it to a long non-preemptible job would delay the next arrival and violate a hard maximum. Dedicated worker pools plus queue permissions offer physical isolation at the price of more stranded capacity. Equal turns would require tracking selection across workers. Weighted turns would also require a definition of cost and handling of idle tenants. Counting starts alone rewards expensive jobs. Neither is implemented here.

Defaults retain the original ordering and unrestricted application concurrency. Configured limits can improve coexistence but do not guarantee a minimum share, bound waiting or prevent starvation from other unrestricted tenants. Unrestricted claims also acquire a short application lock to order concurrent policy changes. This trades additional coordination for predictable semantics. A large blocked backlog or many active leases can still raise scan costs.

## Authorization, audit and discovery

Application bearers read their own overview and events. Observer credentials can inspect fleet metadata and cross-application events but cannot manage jobs. The administrative binary uses a separate database login. Local Compose development fixtures use an owner account, so the separate local TLS runtime test is important. It checks narrow grants with actual logins. Trigger functions execute under the trusted schema owner with a fixed search path and no public execute grant. Keep untrusted roles out of schema creation. Direct SQL access remains a trust boundary.

After-trigger inserts are in the same transaction as manual retry, cancellation, schedule changes, key issue/revocation and application policy changes. Changing nothing emits no event. The key UUID is bound transaction-locally, avoiding leakage on pooled sessions. Database operations use the session role. Projections explicitly select fields and exclude digests, signing keys, bodies and unrestricted errors. The audit log starts at migration. Ordinary credentials have no mutation endpoint. An owner could alter the database. No cryptographic integrity guarantee exists. Rejections use existing bounded route/status metrics and operational request logs subject to operator rotation, avoiding a permanent database write on arbitrary invalid input.

[Discovery semantics](OBSERVABILITY.md#fleet-snapshots) separate monitoring from lease recovery. Two workers imply about one periodic upsert per second in total. Registration reuses the existing pool, with no extra listener or discovery service. Payload sizes and network bytes were not independently profiled. A shared pool can still incur acquisition pressure. Observations do not gate claiming. Stopped and stale rows have different meanings. There is no automatic deletion.

The console retains application and observer modes, adds audit filtering and navigation, places manual changes in attempt timelines and distinguishes scheduled eligibility, policy holds and unknown worker availability. The newest 25 management events appear in a job timeline with a link for older history. Percentiles, denominator and window definitions are in the [API guide](API.md#execution-and-history). JavaScript and TypeScript clients gain overview and audit in private SDK 0.3.0. OpenAPI 1.2.0 covers 19 operations including the optional observer routes.

[Overview](screenshots/phase15-overview.png) · [Mobile](screenshots/phase15-mobile.png) · [Timeline](screenshots/phase15-attempts.png) · [Audit](screenshots/phase15-audit.png) · [Workers](screenshots/phase15-workers.png) · [Ledger](screenshots/phase15-reports.png)

## Fairness experiment

See the raw [Phase 14](../benchmarks/phase15-fair-before.json), [first implementation](../benchmarks/phase15-fair-initial.json), [optimized](../benchmarks/phase15-fair-after.json) and [optimized repeat](../benchmarks/phase15-fair-repeat.json) reports. Each file has two complete passes, exact container image IDs, submission timings, lock snapshots, per-process pool wait, claim duration counters, and per-application throughput and wait/end distributions. These are local Docker Desktop results on a shared machine. Project-specific images may have distinct identifiers even with identical source.

Two warm workers each have two slots, a 20 ms poll and an eight-second lease. Synthetic jobs enter through HTTP with a future delay. One lab-only SQL update releases the bulk cohort and sets the smaller cohort due 1 ms later. Reported wait and end-to-end times start at the common release, including that 1 ms offset and excluding fixture setup. Per-tenant throughput uses the whole burst span. The worker clock is irrelevant to recorded durations. Phase 14 dates starts at transaction start. Phase 15 records the database clock at attempt insertion after policy locking. The finite-burst waits are not directly comparable with Phase 14's historical cold starts.

Default jobs wait 60 ms in a handler. Shared is 120 bulk plus eight small. Equal is 40 each. Long and crash have 40 bulk at 350 ms plus eight small. Priority gives bulk priority 1 against 0. Single is 120 unrestricted. Change starts unrestricted and reduces bulk to two from four running. Phase 14 has no change. Other competing scenarios cap bulk at three on Phase 15. Crash kills one worker and restores the two-worker count. Each run waits for success and reconciles the exact accepted ID set. Baseline reconciled 1,376, optimized and repeat together 2,752. Each optimized crash recovered two expired attempts. No observed steady capped peak exceeded three.

Medians across two baseline runs and all four optimized runs follow. Wait is the smaller tenant's p95 in milliseconds except single, where it is the only tenant's. Throughput is aggregate successful jobs per second. Occupancy is summed persisted attempt time divided by four times the burst span. Idle is unused slot-seconds. Crash occupancy includes abandoned leases until expiry, so it cannot represent physical utilization during outages.

| Case | Wait before | Wait after | Jobs/s before | Jobs/s after | Occupied after | Idle after |
|---|---:|---:|---:|---:|---:|---:|
| Alone | 81 | 82 | 55.2 | 53.1 | 85% | 0.09 |
| Shared | 2,042 | 468 | 60.7 | 44.1 | 74% | 3.10 |
| Equal | 1,255 | 1,248 | 60.6 | 59.7 | 94% | 0.32 |
| Long | 3,668 | 481 | 12.9 | 9.6 | 73% | 5.33 |
| Bulk priority | 2,069 | 469 | 60.0 | 47.5 | 77% | 2.53 |
| Single | 1,832 | 1,853 | 60.8 | 60.4 | 95% | 0.36 |
| Reduction | 2,069 | 498 | 60.0 | 35.1 | 55% | 6.52 |
| Crash | 4,411 | 465 | 5.1 | 4.6 | 75% | 10.48 |

Shared p95 fell 77%. Shared throughput retained 72.6% pooled and single retained 99.3%. **The first optimized pair failed the shared throughput criterion** at 33.6 jobs/s. The complete repeat after other suites stopped reached 49.0. Both are included. The largest shared sample gap was 2.71 s. Both workers accumulated more claim time during it. Observed shared pool wait deltas were zero across API and workers and no snapshot caught a lock waiter. Sparse sampling cannot rule out short locks, scheduling delays or host contention. The longest optimized submission measured 129 ms. The four small-cohort shared maxima ranged from 485 to 528 ms. Eight jobs give very weak tail estimates. No accepted job remained stranded in these bounded runs. Prolonged starvation under continuous higher-priority intake remains possible.

## Retained data and query plans

[First measurement](../benchmarks/phase15-dashboard-initial.json) · [Slow candidate plan](../benchmarks/phase15-slow-plan.txt) · [Intermediate](../benchmarks/phase15-dashboard-intermediate.json) · [Final plans and samples](../benchmarks/phase15-dashboard.json)

The disposable fixture has four synthetic tenants, 100 recurring schedules, a dominant completed population, retries, dead jobs, cancellations, queued work and synthetic running leases. Historical work uses a separate unserved route and starts 30 seconds apart per growth step. This models retained volume with sparse recent activity. It does not simulate one million new jobs per hour. Each step adds 100 live probes. At the largest measurement there were 1,080,200 attempts and 5,108 events. The studio was never used for these datasets.

Median HTTP milliseconds from five sequential reads including the first, with total PostgreSQL and index storage in decimal MB. CPU and memory are single container samples during the read workload. Docker can count multiple cores.

| Jobs | 1h | 7d | Stats | List 10 | Attempts | Audit | DB / indexes MB | CPU / MiB |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| 10k | 5.1 | 9.7 | 4.2 | 2.5 | 2.4 | 3.0 | 18 / 5 | 27% / 71 |
| 100k | 5.1 | 26.9 | 6.7 | 1.5 | 1.2 | 2.0 | 103 / 50 | 31% / 164 |
| 1M | 49.3 | 187.8 | 63.7 | 5.1 | 4.5 | 6.9 | 940 / 485 | 254% / 268 |

With 50 immediate probes alone and 50 alongside 18 concurrent overview/stat reads, submission p95 and first-start wait p95 in ms were 4.5/17.6 → 7.6/17.4, 6.3/19.2 → 4.0/18.9 and 38.0/21.7 → 38.8/25.0 respectively. The 1M overview ranged from 17.8 to 250 ms and seven-day reads reached 553 ms. Other local checks overlapped parts of the fixture runs. Treat these as diagnostics.

At 1M the initial overview hashed 250,200 tenant rows for 518 recent attempts. The initial claim plan estimated a correlated running count for each application. PostgreSQL spent 360 of 428 ms compiling it. A single grouped saturation scan and single-route equality enabled a 0.191 ms candidate plan in the final fixture. The trigger still enforces the limit independently. A forced lateral attempt lookup improved the join but left high compilation costs. Allowing PostgreSQL to inline window bounds let the planner estimate the timestamp filter and choose indexed lookups. Median 1h HTTP fell from 1,864 to 473 to 49 ms across the three stages. EXPLAIN covers the actual overview, the candidate portion of claims and representative page queries. It excludes network time. Listing, audit and attempt plans simplify projections and filters.

Active route, state count, completion-time, attempt-time and audit indexes trade writes and storage for read performance. Full retained counts still scale with history. Broad time ranges and the observer's per-application totals deserve separate profiling. No incremental summaries, external cache or destructive cleanup were added.

## Workflows and verification

- PostgreSQL migrations and populated upgrade, build, gofmt, vet, fresh race suite and Compose smoke passed. The new tests include concurrent batch claims, cap reduction, expiry fencing, overlapping operator patches, queue/priority denial, cross-tenant scope, cursor/date input and rollback when an audit insert fails. The local release verification exercised TLS, CA and hostname rejection, grants, operator policies, restricted logins, revocation, Prometheus rules, independent SDK reconciliation and two container readiness probes. No hosted infrastructure was used.
- The local studio passed all 19 contract operations, SDK wire tests and five browser tests. Two earlier test selectors timed out or selected a hidden option. The corrected test scopes its expectation to the actual article. The recovery test observed two instances, stopped, stale after forced termination, replacements with new IDs and continued execution during console outage. Automated axe WCAG 2.0/2.1 A/AA checks reported no violations on access, overview, jobs, schedules, queues, audit, API reference, observer applications, workers, observer audit and Ledger. This does not certify accessibility or cover every interaction.
- Ledger exercised immediate, five-second delayed and recurring reports, then paused the schedule. Immediate requests include retry bounds of 1 and 3 seconds. The lost-response case returned 503 after committing a receipt, then accepted a repeat. The test downloaded the CSV and checked two deliveries and one stored report.
- The [combined fixture](../tests/combined.py) uses a temporary Git archive of the exact Resolve revision, the installed dependencies and separate loopback Supabase project. It adds test hooks only. No Resolve product source or dependency was changed. The initial overlay required unused studio secrets and was replaced by a self-contained overlay. In the first browser run cleanup deleted the ticket after the first acknowledgement, before redelivery. The retry consequently failed with 422. The final fixture waits for the receiver duplicate metric before refreshing My requests and asserting one message in both UI and database. It passed the existing integration checks including 159 role assertions, the receipt and restore drill, and the authenticated Send to IT path.
- [Combined result](../benchmarks/phase15-combined.json) shows two tickets including a separate integration control. A four-slot worker served both routes. Ledger ran 240 real CSV requests with 400 ms simulated report cost, peaking at its cap of three. Resolve had a one-slot cap. The browser job started at 71.701 ms and retried at 969.489 ms after the proxy dropped the first successful response. Three Ledger attempts were in progress at both starts. All 240 CSVs persisted. This shows observed overlap and duplicate handling with Resolve's existing SDK.
- The standalone backup drill compared every column across eight tables including management events and worker records. A 33,698-byte archive restored and recovered expired work, replay identity, credential revocation, delayed and scheduled work in 54.53 seconds including lease wait. That run preceded the final query and index tuning. The final rerun passed with a 33,983-byte archive in 52.85 seconds, including a 0.165 s dump and 0.145 s restore. Restore does not make recent worker records authoritative. Isolate the restored fleet until old observations expire.

## Reproduction

Use a local Unix socket Docker context, cached Docker images and modules, Compose, Python 3, Make, Node 22+, installed Chromium and the canonical Resolve checkout with its existing local dependencies. Run from the Relay root. Leave Python assertions enabled. The studio and pilot tests require loopback ports described in Phase 14. Protect .local, retained volumes and all disposable credentials. Use a fresh pilot directory and run no other pilot with the same project name. The recovery test intentionally stops studio processes. Smoke retains its test volume. The benchmark labs remove only their own disposable projects.

The pre-trial Git tree was `b97597f9ec0e57b1bd3a3a70d3ed8368695cb606`. The SHA-256 of the following Git index listing was `332d674fbaab25def874daec9e86813b1f3fae6d3c9aa36f5e422b432b8f3a06`. It covers input sources, container and Compose files and the sustained harness independent of later evidence and documentation. The benchmark JSON includes Docker image IDs.

```sh
git ls-files -s -- Dockerfile .dockerignore go.mod go.sum cmd internal compose.yaml migrations benchmarks/compose.yaml benchmarks/sustained_mixed.py benchmarks/run.py benchmarks/mixed.py | shasum -a 256

# Recreate Phase 14 separately. Copy the driver only.
work=$(mktemp -d)
git archive 6ca35b272696e9bded5703a64556aa44a242431d | tar -x -C "$work"
cp benchmarks/fairness.py "$work/benchmarks/"
(
  cd "$work"
  python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --rehearsal --seconds 240 --output before.json
  python3 benchmarks/review_mixed.py before.json
  python3 benchmarks/fairness.py --output fairness.json
)

# Dedicated schema test project, never the studio
(
  set -e
  export COMPOSE_PROJECT_NAME=relay-phase15check POSTGRES_PORT=0
  docker build --target build -t relay-check:15 .
  make test-schema
  docker run --rm --network relay-phase15check_default -v "$PWD:/src" \
    -e RELAY_TEST_DATABASE_URL=postgres://relay:relay_local@db/relay relay-check:15 \
    sh -ec 'test -z "$(gofmt -l .)" && go vet ./... && go build ./... && go test -count=1 -race ./...'
  docker compose down --volumes
)
make smoke
sh ops/staging/verify.sh
python3 benchmarks/restore.py
make bench-verify
npm_config_offline=true make studio reports
make studio-seed
make studio-test
python3 tests/studio_recovery.py --local-studio
resolve="$HOME/Desktop/resolve_it/Resolve"
(cd dashboard && node accessibility.mjs "$resolve/node_modules/axe-core/axe.min.js")
(cd "$resolve" && sh tests/relay/start-local.sh "$work/backend")
python3 tests/combined.py "$resolve" "$work/backend"
(cd "$resolve" && node_modules/.bin/supabase stop --workdir "$work/backend")

python3 benchmarks/fairness.py --controls --output "$work/after.json"
python3 benchmarks/fairness.py --controls --output "$work/repeat.json"
# Use a disposable copy so the fixed dataset output never replaces evidence.
mkdir "$work/scale"
git archive HEAD | tar -x -C "$work/scale"
(cd "$work/scale" && python3 benchmarks/dashboard.py)
python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --seconds 1800 --bulk-cap 6 --output "$work/final.json"
python3 benchmarks/review_mixed.py "$work/final.json"
```

Use `CAPTURE=1 make studio-test` in a separate checkout to regenerate screenshots. The scan passed both inline and via accessibility.mjs. Browser CSP bypass was enabled solely to inject axe. Regular browser checks used normal CSP. No credential is passed to axe on the command line. The offline verification script uses local release images, local TLS and a disposable database. It performs no remote deployment.

## Phase 16 scope

1. Investigate slow claims first. Record bounded per-process histograms and sample slow operations with database wait events, transaction duration, handler occupation and monotonic timestamps. Avoid per-job Prometheus labels. Repeat steady saturated tests with more tenants, explicit CPU limits and randomized order before adopting weighted scheduling. Measure older full-count and observer scans separately. Establish an explicit heartbeat retention policy.
2. Prototype read-only archival on a copy. Keep a permanent scoped idempotency key, job UUID, versioned canonical request fingerprint, original retry configuration, terminal metadata, schedule and UTC tick, dependency status, event ID and receipt linkage in the live store. Preserve existing uniqueness constraints or atomically move those identities to a permanent registry before any payload moves. Verify canonicalization against existing JSONB equality and replay semantics. Reject mismatches and fail closed if comparison is unavailable. Copy only terminal bodies to encrypted, access-controlled storage, verify hashes and restore drill results, then atomically mark the pointer. Inspection must distinguish archived, missing and unavailable. Preserve audit metadata and receiver receipts independently. Do not automatically resurrect, delete or re-execute historical work. Manual retry of archived work requires verified restoration or explicit rejection.
3. Limit dependencies to one immutable, already-existing same-owner parent at child creation. Include the parent in request identity, forbid self-links and rewrites and use a composite foreign key. Existing-only edges prevent cycles. Lock the parent to close the completion race. A successful parent permits the child at the later of release and requested time. Otherwise use a blocked state outside runnable indexes. Count blocked work against admission. Bound fan-out, release children transactionally and reconcile stalled transitions with an idempotent recovery pass. Cancellation of a child leaves the parent unchanged. Dead or cancelled parents produce explicit blocked-failure metadata. Retrying the parent never silently revives a terminal child. Require an explicit child release after parent success. Retry a previously executed child under ordinary policy. Preserve terminal evidence across archive and restore. Test cancellation, concurrent completion, replay, crash and unauthorized references before adding any branching or workflow engine.

No hosted or production validation, external package publication, remote push, automatic archival, dependency engine, exhaustive security audit, screen-reader certification or strict fairness proof was attempted.

## Final 30-minute trial

[Full report with images](../benchmarks/phase15-final.json) · [Phase 14 rehearsal](../benchmarks/phase15-before.json)

The final 1,800-second asymmetric run passed the harness and independent aggregate review. The high-rate tenant had a six-job cap, the other had none, and two workers provided eight slots. This light sustained workload tested recovery and accounting. Use the backlog experiment for saturation behavior.

| Tenant | Direct accepted and completed | Submit ms p50 / p95 / p99 | Eligible wait ms p50 / p95 / p99 | End-to-end ms p50 / p95 / p99 |
|---|---:|---:|---:|---:|
| 8/s | 14,400 | 6.15 / 10.61 / 19.31 | 6.53 / 18.66 / 22.66 | 61.82 / 1059.74 / 1068.52 |
| 1/s | 1,800 | 5.88 / 10.79 / 16.00 | 6.82 / 18.98 / 23.39 | 62.00 / 1060.56 / 1068.84 |

All 16,200 direct identities matched. One 503 was retried and one direct attempt expired. Every tenth submission requested one second of delay. The database held 16,265 jobs including 62 scheduled occurrences and three controls, and 16,269 attempts. Both schedules had successful occurrences. The deliberate failure exhausted two attempts. The webhook failed then succeeded with one receiver receipt. The abrupt worker-stop probe expired then succeeded in 13.31 s including the four-second handler. After terminating 16 database sessions, API readiness returned in 0.48 s. Both rolling restarts completed.

The largest first-start waits, 1,548 and 1,105 ms, were for submissions around 454.5 and 455.0 s, during the worker crash exercise starting at 454.0 s. Both applications also saw elevated submission times around 827 s, reaching 245 and 234 ms outside the injected faults. The snapshots at 817 and 834 s show unchanged API pool wait and database block-read counters and no waiting locks. Across 103 samples the API pool wait delta was 46 ms, peak connections 17 and observed deadlocks zero. No cause is established for the 827 s spike. Sampling intervals miss transient activity. Peak sampled database CPU was 59.82% and memory 103.6 MiB. These results do not define a capacity ceiling or production SLO.

## Change inventory

Run `git diff --name-status 6ca35b272696e9bded5703a64556aa44a242431d HEAD` at the Phase 15 checkpoint for the complete manifest. The 70 changes include 41 modified and 29 added files. The main implementation paths are grouped below.

| Area | Paths |
|---|---|
| Enforcement and audit | migrations/008_operations.sql, migrations/apply.psql, internal/application, internal/queue, internal/scheduler, internal/database |
| Privileges and runtime | cmd/relay-admin, cmd/relay-worker, ops/runtime-grants.sql, ops/staging, ops/local/studio.py, go.mod |
| Developer surface | internal/api, docs/openapi.json, packages/relay-sdk, relay, dashboard/server.mjs, dashboard/src/main.tsx |
| Verification | Go tests, dashboard/studio.spec.js, dashboard/accessibility.mjs, tests/combined.py and combined.yaml, tests/contract.py, tests/studio_recovery.py, tests/compose_smoke.py, tests/upgrade.sql, examples/reports/server.mjs |
| Measurements | benchmarks/fairness.py, dashboard.py, restore.py, runtime.py, sustained_mixed.py and phase15 evidence files |
| Documentation | README.md, API, application, architecture, observability and runbook guides, this report and six new screenshots |
