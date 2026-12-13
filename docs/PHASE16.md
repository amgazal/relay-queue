# Phase 16 · Durable job dependencies

## Contract chosen before implementation

Relay main began at 3e90393f65f47373cca19b18477ef0f26ad7beef, four ahead, following 6ca35b272696e9bded5703a64556aa44a242431d. Resolve main began at 588d98bf7c2798a7050c768bbd72c0be04e4014e, two ahead. Both were clean. The local studio had six services including two workers.

The Phase 15 proposal considered a separate blocked state with explicit release. We choose derived eligibility instead. A dependent remains queued until claimed or explicitly cancelled. It counts against intake and active depth while waiting, consumes no execution slot and has no running attempt. There is no terminal child failure inferred from a parent.

| Condition | Effect |
|---|---|
| No predecessor | Existing behavior |
| Existing same-owner parent queued, running or in automatic backoff | Wait without executing |
| Parent committed success before or after submission | Eligible at the later of success and the child's own due time, subject to route, policy, claim order and free worker |
| Parent dead | Hold descendants. Fix the underlying issue and explicitly retry the dead parent to continue pending descendants, or cancel the pending work |
| Parent cancelled | Permanent hold. Cancel unwanted descendants and create a new chain with fresh keys if required |
| Child cancelled | Terminal. A parent retry or success cannot undo cancellation. Its own descendants see a cancelled ancestor |
| Parent manually retried | Pending children still wait for committed success. No terminal child is reopened |
| Multiple children | Independent sibling claims, each subject to the same gate, no sibling ordering guarantee |
| Child fails after release | Ordinary retries and manual retry policy apply. Success is absorbing |

Only existing parents, immutable links and up to 64 edges per path. No recursive completion writes or business data passing. A cancellation racing a claim wins only if the child is still queued under its row lock. Idempotency includes predecessor identity. Missing and foreign parents receive the same response. A schedule template cannot declare a dependency. An existing occurrence can be a parent.

## Why this works

A dependency is a condition on starting work. Its durable record is the child's nullable self-reference in migration 009. Independent and pre-existing rows have depth zero. An insert trigger looks up a visible parent in the same application and sets depth to parent depth plus one. The foreign key prevents dangling references. Updates cannot reassign the ID, application, parent or depth. Following any link strictly decreases depth, so returning to the starting point is impossible. Even a multi-row forward reference fails the visibility check. The partial index on owner, predecessor and child ID supports bounded branch reads. There are no joins across multiple prerequisites, workflow-wide transactions or output bindings.

**The success row is the release signal.** Completion still checks lease ownership and expiry and commits attempt history and job state together. A claim statement sees committed rows. It filters by parent success, time, route and policy before locking candidate children with `FOR UPDATE OF j SKIP LOCKED`. A second guard on the queued-to-running transition refuses an unsatisfied link. The existing limit guard still serializes hard capacity decisions. Only updated rows produce attempts, in the same statement. Other workers skip locked candidates. A crash before commit leaves no visible success, and a crash after commit leaves a durable fact that later polls rediscover. A child inserted during completion either sees success on its first poll or waits for a new snapshot. There is no separate release message to lose.

Completion never locks the sibling set or updates descendants. The foreign key may take a key-share lock at submission. The claim reads an absorbing success without taking an exclusive parent lock. This avoids a parent-to-child lock cycle and a write burst on large fan-out. It trades extra reads for predictable completion cost. A long prefix of held jobs may still cause repeated candidate scans. A due, permitted child needs a polling worker and free capacity. No strict upper latency or starvation guarantee follows from durability.

**Isolation and replay.** The database checks the owner even on direct insertion. Graph reads constrain root, ancestors and children to the authenticated owner. Foreign and absent parents are indistinguishable (404), including when validation precedes a key conflict. Valid links are compared with null-safe UUID equality on replay. Reuse returns the current job with 200, a different valid parent gives 409. Submission keeps admission locks, active depth, rate and operator restrictions. One `job.link` audit record with actor, child and predecessor commits with the insert. A rejected transaction rolls back both. Attempts remain the execution ledger. Graph responses omit payloads, request keys, worker tokens and error text. Use non-sensitive type names and sanitized handler errors.

## Exploring a workflow

The [API](API.md#job-dependencies-migration-009), [local SDK 0.4.0](../packages/relay-sdk/README.md) and CLI expose the same link. The dashboard accepts a predecessor, shows a root-to-selection path plus 25 direct children per page and links each related job to its own details. This is causal order. Parallel branches have no implied chronology. The as-of timestamp indicates a snapshot, and capacity means observed running rows fill the configured limit. An eligible job may still lack a matching worker. Attempts and management history remain separate. Observers retain their original read boundaries.

[Branch navigation](screenshots/phase16-workflow-branches.png) · [Held work](screenshots/phase16-workflow-held.png) · [Ledger workflow](screenshots/phase16-workflow-ledger.png)

Ledger saves the five event identities before publishing, then submits jobs in order using the prior UUID. Resume publishing uses the same keys. Each signed stage checks the plan and previous receipt. Snapshot data, regional totals, report, CSV and local notification live in Ledger SQLite. The stage effect and receipt share a transaction. If the receiver commits an export then answers 503, Relay retries the same event and Ledger acknowledges the recorded receipt. This is at-least-once delivery with a deduplicated local effect. External side effects would need their own protocol. There is no distributed commit between Ledger and Relay.

The four [browser scenarios](../examples/reports/README.md#reporting-workflows) completed with five unique events and five receipts each. A read-only check found one document, one export and one notification per run. Normal had five deliveries. Transient aggregate failure, report repair and lost export acknowledgement each had six. The dead report kept later stages waiting until explicit repair and retry. CSV download succeeded.

## Controlled comparisons

All figures are local. [Before](../benchmarks/phase16-before.json) used Phase 15 HEAD before queue edits. [After](../benchmarks/phase16-after.json) repeated the same eight scenarios and added two candidates. Both used disposable PostgreSQL, two workers with two slots each and two repetitions. All 1,376 before and 1,888 after submissions reconciled by ID and succeeded, including crash recovery. Means below average run rates and run p95s separately. Wait is the small tenant's first-start delay from the common release, except single uses bulk. Claims include empty polls and round trips. Counters reset on worker restart so crash deltas are excluded.

| Scenario | Jobs/s before → after | Wait p95 ms before → after | Submit p95 ms before → after | Mean claim ms before → after |
|---|---:|---:|---:|---:|
| Small alone | 55.38 → 53.81 | 82 → 86 | 37.38 → 33.40 | 0.44 → 0.35 |
| Shared | 45.70 → 48.61 | 465 → 470 | 11.99 → 14.34 | 1.62 → 0.95 |
| Equal | 60.02 → 53.63 | 1255 → 1387 | 12.87 → 12.80 | 0.80 → 1.73 |
| Long bulk | 9.63 → 9.58 | 499 → 461 | 11.69 → 13.94 | 0.65 → 0.71 |
| Bulk priority | 49.18 → 48.57 | 464 → 470 | 51.66 → 17.75 | 0.76 → 0.89 |
| Bulk alone uncapped | 60.35 → 61.49 | 1859 → 1821 | 17.64 → 17.63 | 1.30 → 0.97 |
| Reduce live limit | 35.08 → 35.19 | 470 → 489 | 23.04 → 12.37 | 0.68 → 0.71 |
| Kill worker | 4.92 → 4.62 | 1196 → 475 | 18.21 → 17.53 | — |
| Small priority, bulk cap 3 | 46.51 | 82 | 24.48 | 1.10 |
| Bulk cap 2 | 31.95 | 226 | 32.98 | 1.02 |

Shared releases 120 bulk and eight small 60 ms jobs, with small due 1 ms later. After small drains, the fourth slot cannot be used by bulk under its hard cap of three. Unoccupied slot-seconds averaged 2.44 shared, 2.95 favoring small, 7.91 with cap two. Increasing small priority helped its latency but risks starving lower priorities under sustained arrivals. A tighter ceiling sacrifices throughput. Equal-load throughput regressed about 11% and claim time increased. Two runs cannot attribute the change to a query or establish a durable shared gain. No new default.

A work-conserving scheduler could select another eligible application up to its hard maximum. Borrowing would require separate soft shares beneath hard maxima. A weighted rotation would also need coordinated credits across workers and a starvation policy. Neither can fill a fourth slot with bulk under this limit. Those designs were evaluated analytically only. A future experiment should compare age-aware per-application selection and bounded weighted service at equal hard maxima, including a continuously backlogged minority and a dense blocked prefix.

## Submission latency

[Four windows](../benchmarks/phase16-timing.json) each issued 160 independent posts at 20/s. Every ID completed. The dashboard window adds 80 overview reads. The injected window holds the application row for 800 ms at about second four in the disposable database. Times below are milliseconds. The last columns are cumulative across concurrent operations and cannot be added as one request's duration.

| Window | Client median / p95 / p99 / max | Queue p95 | API POST total | Pool wait | Acquire + BEGIN | Write | Policy lock + query | Worker claims | Scheduler |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|
| Quiet | 3.51 / 8.29 / 22.11 / 54.74 | 14.03 | 332 | 49 | 21 | 78 | 40 | 596 | 7 |
| Dashboard | 3.60 / 5.25 / 5.49 / 8.08 | 11.75 | 269 | 0 | 19 | 69 | 21 | 527 | 3 |
| Lock | 3.70 / 380.81 / 709.77 / 794.59 | 215.65 | 6790 | 2044 | 69 | 77 | 4865 | 571 | 90 |
| Repeat | 3.58 / 5.65 / 8.64 / 15.91 | 12.46 | 283 | 0 | 19 | 67 | 22 | 522 | 6 |

At 4.15 s the slowest lock-window POST began. At 4.34 s four sessions waited on locks. Sampled active handlers peaked at four during that window versus two, one and two elsewhere. Overview took 175 ms combined. API pool counters cover other operations too, including authentication. Metrics use fixed names and route templates. Sampling about every 400 ms can miss spikes. The write histogram includes admission and replay checks, and policy time includes query execution. These are aggregate signals without SQL text, payloads or per-job labels. We reproduced lock-induced delay. The Phase 15 245 ms outlier remains unexplained. Host scheduling, cold pools, query plans and dashboard effects at other sizes remain possible contributors.

## Dependency experiments

[Workflow lab](../benchmarks/phase16-workflows.json) used two workers, four slots and a four-second lease. Each burst runs once. Wall time runs from first insertion to last completion. Occupancy uses attempt intervals over available slot time, not CPU. Release delay includes submission after parent success, polling and contention. Eligible wait starts at the later of parent completion and child due time and includes roots. PostgreSQL completion timestamps are set inside the transaction. They approximate commit time. The visibility guarantee comes from transaction isolation and the failure tests.

| Shape | Completed | Wall ms | Jobs/s | Occupancy | Parent finish to start p95 ms | Eligible wait p95 ms |
|---|---:|---:|---:|---:|---:|---:|
| Independent | 65 | 925.91 | 70.20 | 92.26% | — | 673.98 |
| Five stages | 5 | 280.80 | 17.81 | 23.38% | 3.28 | 9.11 |
| Long chain | 33 | 1774.97 | 18.59 | 24.38% | 1.50 | 1.63 |
| One parent, 64 children | 65 | 926.41 | 70.16 | 92.05% | 805.90 | 764.67 |
| Two tenants, eight five-stage chains | 40 | 618.86 | 64.63 | 86.97% | 107.00 | 112.00 |

One chain can use only one of four slots. Multiple workflows overlap. Sibling release does not reserve simultaneous execution. Endpoint samples saw zero lock waiters at burst end. Pool wait deltas were zero except 104.84 ms combined during concurrent chains. Endpoint snapshots cannot rule out short waits.

Three additional parent-child pairs completed. Killing workers during the parent handler before finalization and terminating the PostgreSQL session during a suspended success update each produced expired → succeeded. Killing both workers after recorded success, with the child delayed, left exactly one parent attempt. These bracket the commit boundary without claiming instruction-level timing. A separate parent failed twice and died. Its queued child had no attempts. In all, 216 accepted, 214 successful, one dead and one intentionally held. No premature starts or unexplained stranded children. The Go fan-out test separately races 32 submissions with parent completion then uses eight claimers.

## Retention and query cost

The [scale test](../benchmarks/phase16-dashboard.json) seeded 10k, 100k and one million fixture jobs plus probes and a sparse branch with 32 children. At one million, measured storage was 941,651,635 bytes versus 940,308,147 in Phase 15. Indexes accounted for 486,334,464 bytes, including 16 KiB for the sparse child index. Fixture differences and physical layout prevent attributing that entire increase to dependencies. The default-route candidate plan took 0.092 ms. The held branch was on a different queue. Dense dependencies and worst-case blocked scans remain unmeasured.

At one million, five-read medians in ms were 19.42 (hour overview), 188.20 (week), 38.05 (stats), 1.74 (list), 1.24 (attempts), 1.58 (audit) and 2.30 (dependencies). Loaded p95 submission and queue times were 9.34 and 20.81 ms. Previous hour and week medians were 49.31 and 187.82 ms. At 100k the week regressed from 26.87 to 84.23 ms. Repeat cold and warm plans before attributing that to the extra lookup.

The workflow lab projected 214 successful jobs into a temporary table and rolled back. Projected row bytes were 37,158 versus 39,980 original, with zero changed links. This compares row values on small payloads, excluding indexes, attempts and audit. It establishes little space benefit here. The SHA-256 candidate uses PostgreSQL JSON text. Equivalent numeric spellings or time settings can yield different bytes. Never substitute this prototype for live replay comparison.

For Phase 17, first design a permanent application-scoped identity registry. Retain job UUID, request key, immutable predecessor and depth, original request parameters or a versioned canonical digest, schedule and occurrence identity, outcome and completion time. Keep successful parents queryable for existing and future links. Leave retryable dead work live. Store attempt and audit history in a verified, access-controlled archive with references back to the registry. On a restored copy test concurrent link insertion and replay against a locked batch, verify manifests and restore reads, and compare digest equality to actual submission semantics. Retain full source rows until all checks pass and deletion is separately authorized. No studio pruning or automated retention was enabled. Receivers own their own receipt horizons.

## Verification record

| Check | Outcome |
|---|---|
| Migration and Go | Passed clean schema and upgrade checks, formatting, vet, build and race suite with PostgreSQL. Includes ownership, self-link and rewire rejection, depth 64/65, cancellation versus completion, dead-parent retry, delayed child of completed parent, concurrent fan-out, capacity changes, admission, lease fencing, recurring jobs, pagination, replay and audit. Packages without tests were build-only. |
| Local staging simulation and smoke | Passed local CA and hostname rejection, runtime and operator grants, restricted dependent submission and graph access, mounted credentials, readiness, worker probes, revocation, persistence and recovery. No external deployment. |
| Backup | Passed 39,919-byte dump, 0.156 s dump and 0.144 s restore. Total 55.92 s including lease expiry and execution. Restored an abandoned root and four waiting descendants, checked ordered recovery and replay. |
| Front end and developer tools | Production build, 20 OpenAPI operations against live routes, SDK tests and seven Playwright tests passed. CLI checks include dependency submission, graph and replay. Automated axe checks passed 13 views including narrow screens. Manual assistive technology testing remains open. Console outage and worker replacement passed, including five stages with console offline. |
| Resolve | [Combined trial](../benchmarks/phase16-combined.json) passed authenticated browser flow, 159 role assertions and receipt replay using the pinned Resolve checkout exported to a temporary tree. 240 Ledger CSVs, peak three active. During concurrent load the Resolve first attempt started at 5.194 ms and successful retry at 1052.224 ms from creation, each with three Ledger jobs running. Resolve and its vendored SDK stayed unchanged. |
| Initial failures corrected | Contract checks needed nullable percentile entries for empty periods and SDK fixtures needed the current page shape. Local release verification encountered an invalid Compose port address. It now checks the engine's loopback mapping before sending credentials. Reruns passed. |
| Scope | No remote service, publication, multi-host failure, regional failover, large dense graph or destructive archive test. No guarantee of exactly-once network delivery. |

## Reproduction

Use a local checkout with Docker Compose, Python 3, Node 22+, cached dependencies and browser binaries, and the existing Resolve dependencies. Run from the Phase 16 root. The lab commands use disposable projects. Exported copies protect tracked evidence. Studio tests add synthetic records and briefly interrupt local services. Keep any existing studio keys and volumes together.

```sh
set -e
work=$(mktemp -d)
mkdir "$work/before" "$work/after"
git archive 3e90393f65f47373cca19b18477ef0f26ad7beef | tar -x -C "$work/before"
git archive HEAD | tar -x -C "$work/after"
(cd "$work/before" && python3 benchmarks/fairness.py --controls --output "$work/before.json")
(
  export COMPOSE_PROJECT_NAME=relay-phase16check POSTGRES_PORT=0
  docker build --target build -t relay-check:16 .
  make test-schema
  docker run --rm --network relay-phase16check_default -v "$PWD:/src" \
    -e RELAY_TEST_DATABASE_URL=postgres://relay:relay_local@db/relay relay-check:16 \
    sh -ec 'test -z "$(gofmt -l .)" && go vet ./... && go build ./... && go test -count=1 -race ./...'
  docker compose down --volumes
)
sh ops/staging/verify.sh
make smoke
python3 benchmarks/restore.py
export npm_config_offline=true
make studio reports
make studio-seed
make studio-test
python3 tests/studio_recovery.py --local-studio
resolve="$HOME/Desktop/resolve_it/Resolve"
(cd dashboard && node accessibility.mjs "$resolve/node_modules/axe-core/axe.min.js")
(cd "$resolve" && sh tests/relay/start-local.sh "$work/backend")
(cd "$work/after" && python3 tests/combined.py "$resolve" "$work/backend")
(cd "$resolve" && node_modules/.bin/supabase stop --workdir "$work/backend")
(
  cd "$work/after"
  python3 benchmarks/fairness.py --controls --candidates --output "$work/after.json"
  python3 benchmarks/workflows.py
  python3 benchmarks/latency.py
  python3 benchmarks/dashboard.py
  python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --bulk-cap 6 --chains --seconds 120 --rehearsal --output "$work/short.json"
  python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --bulk-cap 6 --chains --seconds 1800 --output "$work/final.json"
  python3 benchmarks/review_mixed.py "$work/final.json"
)
```

Use `CAPTURE=1 make studio-test` to refresh screenshots. The checked-in measurements used the cached Go builder tagged relay-check:14final with live source mounted at /src. The focused runs preceded the worker heartbeat version label correction. Their queue logic is unchanged. Image IDs are in the before, after, workflows, timing and mixed JSON files. The scale and combined summaries lack independent image IDs.

Pre-trial Git tree `1007cfc34d77537eac17e81518a1211f6ab01439`. Sustained input fingerprint `f9166415bfb0075213fc50070efd78a7ca94071a7de27c664bfd31ab4fefceb1`. Reproduce from the checkpoint index and inspect the full file list with

```sh
git ls-files -s -- Dockerfile .dockerignore go.mod go.sum cmd internal compose.yaml migrations benchmarks/compose.yaml benchmarks/sustained_mixed.py benchmarks/run.py benchmarks/mixed.py | shasum -a 256
git diff --name-status 3e90393f65f47373cca19b18477ef0f26ad7beef HEAD
```

## Sustained validation and next steps

The [120-second rehearsal](../benchmarks/phase16-short.json) included an API pause, 1,080 direct jobs and 432 edges. The [final 1,800-second run](../benchmarks/phase16-final.json) omitted that pause. Two four-slot workers served 8+1 jobs/s, with a hard bulk limit of six. In each ten submissions five formed a chain including a one-second delayed root and five were independent. This tests endurance below saturation.

All 14,400 bulk and 1,800 small direct submissions returned 201 after one transient 503 retry in bulk. Both ID sets matched PostgreSQL and all succeeded. All 6,480 edges had a first start at or after parent completion. None of the direct attempts expired. The 1,620 five-stage chains took 1.285 / 4.064 / 4.075 s at median / p95 / p99. Small jobs were submitted one second apart, so those chains include about four seconds of client pacing. Database totals were 16,265 jobs and 16,268 attempts including 62 scheduled instances and three control jobs. Both schedules produced successes. The harness does not individually reconcile all occurrence outcomes.

| Direct traffic | Client submission ms p50 / p95 / p99 | Eligible wait ms p50 / p95 / p99 | Creation through success ms p50 / p95 / p99 |
|---|---|---|---|
| Bulk | 5.79 / 10.46 / 15.58 | 3.46 / 17.76 / 21.59 | 761.57 / 1060.03 / 1069.77 |
| Small | 5.62 / 10.60 / 15.29 | 6.54 / 19.54 / 23.57 | 63.47 / 1062.09 / 1073.07 |

At 453.44 s both workers were killed during a control job. That probe expired and retried successfully in 13.15 s including its handler. Maximum eligible waits reached 1044 and 1415 ms around this outage. At 605.86 s terminating 21 database clients led to readiness in 0.52 s. Two rolling restarts at 902.49 s completed in 1.26 s. Failure control exhausted two attempts. Webhook control failed then succeeded with one receiver entry. Across 103 samples peak connections were 22, sampled lock waiters zero and recorded deadlocks zero.

**Unexplained tail.** Near second 108, before any injected failure, bulk peaked at 1766.79 ms and small at 550.93 ms without retries. Client time includes waiting for a predecessor's submission response when applicable. The 103.93–121.47 s interval contained 16 API pool waits totaling 6.766 of 6.790 seconds for the run. Concurrent operations overlap. Scheduler time rose by 1.138 s and aggregate begin, write and policy time by 0.157, 0.461 and 0.585 s respectively. Worker claims took 15.868 s across 5,498 calls combined versus 5.516 s across 6,281 in the next window. This is consistent with a shared slowdown and temporary pool pressure. The ~17 s sampling interval cannot identify which operation stalled first or separate host contention from a database or code issue. No evidence ties this to the earlier Phase 15 outlier.

Phase 17 priorities in order

1. Capture bounded, redacted slow-request stage timings, pool acquisition including authentication, PostgreSQL waits and host scheduling together. Repeat equal-load and week-view regressions under controlled warm and cold conditions.
2. Stress dense held prefixes, large fan-out and continuous competing arrivals. Compare weighted choices only within hard ceilings. Add a scoped held-work inventory and age alerts before expanding workflow semantics.
3. Prove the identity registry, canonical digest, backup and restore design on a copy. Exercise Ledger publisher restart and receipt retention across longer replay windows before considering any cleanup.

## Changed files

Paths below are relative to Relay. Resolve had no changes.

```text
README.md
benchmarks/dashboard.py
benchmarks/fairness.py
benchmarks/latency.py
benchmarks/phase16-after.json
benchmarks/phase16-before.json
benchmarks/phase16-combined.json
benchmarks/phase16-dashboard.json
benchmarks/phase16-final.json
benchmarks/phase16-short.json
benchmarks/phase16-timing.json
benchmarks/phase16-workflows.json
benchmarks/restore.py
benchmarks/runtime.py
benchmarks/sustained_mixed.py
benchmarks/workflows.py
cmd/relay-worker/monitor.go
dashboard/accessibility.mjs
dashboard/src/Dependencies.tsx
dashboard/src/main.tsx
dashboard/src/style.css
dashboard/studio.spec.js
docs/API.md
docs/PHASE16.md
docs/RUNBOOK.md
docs/openapi.json
docs/screenshots/phase16-workflow-branches.png
docs/screenshots/phase16-workflow-held.png
docs/screenshots/phase16-workflow-ledger.png
examples/reports/README.md
examples/reports/index.html
examples/reports/server.mjs
examples/reports/ui.js
examples/reports/workflow.mjs
internal/api/api.go
internal/api/api_test.go
internal/api/dependencies.go
internal/api/inspect.go
internal/database/database.go
internal/database/database_test.go
internal/metrics/metrics.go
internal/queue/dependencies_test.go
internal/queue/manage.go
internal/queue/queue.go
migrations/009_dependencies.sql
migrations/apply.psql
ops/staging/README.md
packages/relay-sdk/README.md
packages/relay-sdk/index.d.ts
packages/relay-sdk/index.js
packages/relay-sdk/package.json
packages/relay-sdk/test.js
relay
tests/combined.py
tests/compose_smoke.py
tests/contract.py
tests/studio_recovery.py
tests/upgrade.sql
```
