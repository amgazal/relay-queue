# Independent staging plan

Phase 12 checkpoints are Relay e4b9014 and Resolve 8b3028b. Both are local.

| Step | Verification | Status |
|---|---|---|
| Preserve Phase 12 | Diff checks, schema, race suite, SDK, runtime TLS, Resolve checks and isolated pilot | Passed |
| Measure local baseline | Thirty minutes of two-tenant traffic with bounded faults and resource sampling | Passed locally, plus two 180-second repetitions |
| Select infrastructure | Compare always-on cost, egress, database identities and recovery | [Compared](HOSTING.md) |
| Prepare release | Pin builds, separate runtime secrets, test security boundaries and private monitoring | [Local gate passed](../ops/staging/README.md) |
| Rehearse paired restores | Compare consistent and skewed archives, measure growth and replay effects | [Local drill passed](RECOVERY.md) |
| Hosted acceptance | Obtain explicit approval before provisioning, credentials, upload or external tests | Pending authorization |

## Scope and evidence

December 11, 2026. Both canonical repositories were on main. Reviewed the Phase 12 changes, existing tests, deployment and retention guidance, migrations and candidate files before making local checkpoints. Diff checks and a targeted check for credentials, private keys, unexpected generated output and dependency changes found no blocker. Saved measurements are intentional. This review does not certify all historical Git objects or prove absence of secrets.

- Relay `e4b9014aa64e55d3b325082bdf20bb9b934bf8f0` passed schema and upgrade checks, Go formatting, vet, build and race tests with PostgreSQL, SDK tests, benchmark unit and saved evidence checks and the TLS runtime pilot.
- Resolve `8b3028b39befe63ae9aa3ecb2022a4a0d8012f73` passed its database configuration tests, npm check and isolated integration pilot. The canonical checkout is ~/Desktop/resolve_it/Resolve. The separate Downloads copy was left alone.
- Phase 13 changes remain local and uncommitted. No external service was provisioned or deployed, no production data was used and no remote workflow was run. The [hosting decision](HOSTING.md) and [release procedure](../ops/staging/README.md) define the authorization boundary.

## Security decisions

| Boundary | Findings and tests |
|---|---|
| Destinations | Consumers already selected an operator alias. Scoped delivery resolves IPv4 and dials a checked numeric address, preventing a second lookup from changing the peer. Private, special-use and metadata addresses are denied. IPv6-only webhook targets are unsupported. Redirects are never followed. Production now rejects unscoped legacy aliases that could select the development transport. Test cases cover loopback, metadata, private ranges, alias ownership, redirect and transport failures. Reconfigure legacy destinations before switching profiles. |
| Resource bounds | Existing request and webhook body limits are 1 MiB. Delivery reads at most 4 KiB of response body, limits response headers to 16 KiB and uses a 10-second client timeout. A slow-server test exercises timeout handling separately from the workload. API request work has a five-second context. The staging API now limits concurrent requests to 24, keeps liveness available, returns 503 with Retry-After under pressure and accepts only webhook jobs and schedules. Add ingress limits for connections, slow clients and individual tenants. |
| Admission | Six concurrent creations were accepted with only one slot remaining under a budget of two. With a tenant row lock, the regression test now admits one. Enabled and recently created schedules each have a ceiling. See [budget semantics](APPLICATIONS.md). The staged global active-job limit is 5,000. Neither ceiling guarantees execution fairness or prevents a client choosing an unserved queue. Monitor oldest eligibility and restrict onboarding. |
| Identity | API keys are checked against live records. Revocation rejected later requests. Operator, API and worker privileges were checked against local PostgreSQL over TLS. Wrong CA and wrong hostname connections failed. Resolve's hosted mode requires the expected DNS name and verified TLS. Secret file conflicts and invalid configuration fail closed. A handler panic no longer stores its value in attempt errors. Credential checks in test logs cover known fixture values only. |
| Replay | Verify HMAC over timestamp, stable event ID and exact body, then validate business identity. The freshness window rejects stale signatures. The durable receipt handles valid later attempts. The [recovery drill](RECOVERY.md) demonstrates why discarding either submission or receipt identity is unsafe. |
| Operations | Health and readiness carry status only. Keep metrics private and scope access within that network. The hosted API image omits the administrator. Verify actual public ingress, egress restrictions and private reachability before onboarding. |

## Reproduction

Use Docker with Compose and BuildKit, Python 3, Make, Node 24, npm, OpenSSL and a local working copy of both repositories. Use a clean shell without deployment credentials. Keep Python assertions enabled. Use disposable local projects and unique ports. The two repositories' Phase 12 checks used their checkpoint sources before implementing Phase 13. The following commands exercise the current working trees.

```sh
set -e
cd ~/relay-queue
git diff --check
export COMPOSE_PROJECT_NAME=relay-verify13 POSTGRES_PORT=0
make test-schema
docker build --target build -t relay-check:local .
docker run --rm --network relay-verify13_default -v "$PWD:/src" \
  -e RELAY_TEST_DATABASE_URL=postgres://relay:relay_local@db/relay \
  relay-check:local sh -ec 'test -z "$(gofmt -l .)" && go vet ./... && go build ./... && go test -race -count=1 ./...'
docker compose exec -T db psql -U relay -X -v ON_ERROR_STOP=1 < benchmarks/storage.sql
docker compose down --volumes
unset COMPOSE_PROJECT_NAME POSTGRES_PORT
npm --prefix packages/relay-sdk test
python3 -m unittest discover -s benchmarks -p 'test_*.py'
make bench-verify
python3 tests/compose_smoke.py
python3 benchmarks/runtime.py
sh ops/staging/verify.sh
python3 benchmarks/restore.py
python3 benchmarks/review_mixed.py benchmarks/phase13-*.json
```

The Go tests here ran with the pinned Phase 12 builder and mounted working source. The release gate builds current sources. The first gate exposed a fixture inheriting the notifications route while the test submitted to default. The fixture now explicitly selects default and canary. The staging service still consumes notifications. The standalone restore measured a 21,119-byte archive, 0.246 seconds for dump and 0.138 seconds for restore, 53.25 seconds including lease expiry and execution. This small fixture cannot set a recovery time guarantee.

For fresh measurements, use a temporary output directory to preserve the saved reports. The long trial started on the checkpoint binaries with the extended harness. The short repetitions exercised the Phase 13 changes. Rerunning on the current tree measures the current binaries.

```sh
out=$(mktemp -d)
python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --seconds 1800 --output "$out/phase13-local.json"
for n in 1 2; do
  python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --rehearsal --seconds 180 --output "$out/phase13-repeat-$n.json"
done
python3 benchmarks/review_mixed.py "$out"/phase13-*.json
```

Resolve used installed locked dependencies and Playwright Chromium. On a fresh checkout first run `npm ci` and `node_modules/.bin/playwright install chromium`. The local Supabase CLI prints test credentials. Protect terminal output. The pilot reserves the project ID resolve-relay-pilot and can reuse its retained local synthetic volume. Check for collisions first.

```sh
set -e
cd ~/Desktop/resolve_it/Resolve
git diff --check
node --import tsx --test tests/relay/database.test.ts
npm run check
for service in publisher receiver; do
  docker build -f Dockerfile.relay --target "$service" -t "resolve-${service}:check" .
done
python3 tests/relay/images.py
umask 077
backend="$(mktemp -d)/backend"
sh tests/relay/start-local.sh "$backend"
python3 tests/relay/pilot.py ~/relay-queue "$backend" --restore
node_modules/.bin/supabase db lint --local --level warning --workdir "$backend"
node_modules/.bin/supabase test db --workdir "$backend"
node_modules/.bin/supabase stop --workdir "$backend"
```

The original pilot omits --restore. The extended pilot passed 159 authenticated role assertions and one targeted Chromium test. A synthetic requester escalated a diagnostic through Send to IT. A continuous publisher used the SDK and the requester saw one acknowledgement in My requests. A separate lost-response and receiver-restart test recorded two attempts and one notification. Resolve passed three configuration tests, 44 unit tests, type checking, frontend build, local database lint and 61 database tests. The other browser scenarios were outside this run.

The local image probes ran on arm64. All five linux/amd64 targets also built with non-root users. To repeat the architecture check from the corresponding checkout run these commands.

```sh
cd ~/relay-queue
for target in hosted-api hosted-worker operator; do
  docker build --platform linux/amd64 --target "$target" -t "relay-${target}:amd64" .
  docker image inspect "relay-${target}:amd64" --format '{{.Architecture}} {{.Config.User}}'
done
cd ~/Desktop/resolve_it/Resolve
for target in publisher receiver; do
  docker build --platform linux/amd64 -f Dockerfile.relay --target "$target" -t "resolve-${target}:amd64" .
  docker image inspect "resolve-${target}:amd64" --format '{{.Architecture}} {{.Config.User}}'
done
```

## Release automation

The [CI workflow](../.github/workflows/ci.yml) pins actions to full commits, restricts repository access to read and includes the release gate, SDK tests and evidence checks. The Docker build uses reviewed base digests. Runner software and dependencies still need controlled updates. Local testing covered the commands, not the GitHub runner or provider deployment. Keep deployment separate. After approval, build from a clean revision, scan and attest the artifact, approve its digest in a protected staging environment, serialize deployments and promote the same artifact. Never inject deployment credentials into pull request tests. Check plan support and availability of short-lived credentials first. See [GitHub secure use](https://docs.github.com/en/actions/reference/security/secure-use) and [deployment environments](https://docs.github.com/en/actions/how-tos/secure-your-work/security-harden-deployments/manage-environments).

## Local performance

Docker Desktop reported eight CPUs and 7.75 GiB shared memory on arm64, PostgreSQL 17.12 with fsync and synchronous commit on. Other local builds and tests overlapped. Each trial used two separately authenticated applications, one shared default route, two workers with four slots each, 20 ms polling and eight-second leases. The open-loop target was eight and one direct jobs per second. Handlers sleep for 50 ms and every tenth job is delayed one second. Each tenant also had a minute schedule. These runs measure recovery under a modest workload. The proposed provider has smaller machines, network latency, a one-second poll and a different database connection budget.

The harness compares accepted and stored direct UUID sets, requires every direct job to succeed and requires successful dispatch for both schedules. Additional controls check an expired then successful crash probe, one deliberately dead job after two failed attempts and a transient webhook failure followed by success with one stored event. The worker replacements restart the same image one at a time with readiness checks. They cannot establish mixed-version compatibility. The disconnect terminates lab database sessions and measures API readiness. It does not take the database server offline. Short trials also pause the API for two seconds. Crash timing starts before submitting the four-second probe and includes the lease and second execution.

[Short trial 1](../benchmarks/phase13-repeat-1.json) and [short trial 2](../benchmarks/phase13-repeat-2.json) each accepted and completed 1,440 + 180 direct jobs with zero missing, plus eight scheduled rows and three controls. In the second trial one additional direct attempt expired and the job recovered. Both runs disconnected 13 sessions and restarted both workers sequentially. Observed maxima were 19 database sessions including the observer and two acquired connections per process. No sampled lock waiters. The API's cumulative pool wait increased by 0.278 and 0.583 seconds respectively. Peak sampled CPU and memory across repeats were 4.88% and 15.81 MiB for API, 7.98% and 18.04 MiB per worker and 17.13% and 111.6 MiB for PostgreSQL. Peaks can occur at different times. Docker samples omit brief spikes.

| Trial | Direct jobs/s by tenant | p99 enqueue ms | p99 eligible wait ms | p99 end-to-end ms | Crash probe s | Disconnect to ready s | Pause to ready s |
|---|---|---|---|---|---:|---:|---:|
| 180 s #1 | 8.003 / 1.005 | 252 / 106 | 65 / 72 | 1069 / 1069 | 13.55 | 0.34 | 2.24 |
| 180 s #2 | 8.002 / 1.005 | 360 / 145 | 203 / 226 | 1080 / 1070 | 13.07 | 0.37 | 2.34 |
| 1,800 s baseline | 8.000 / 1.001 | 41 / 45 | 24 / 24 | 1071 / 1071 | 13.28 | 0.74 | No pause |

The [30-minute baseline](../benchmarks/phase13-local.json) completed all 14,400 + 1,800 direct jobs, including two recovered expired attempts. The heavier tenant retried one HTTP 503. No accepted UUID was missing. The database recorded 62 scheduled rows plus three controls, 16,265 jobs total and 16,270 attempts. Across the three trials 19,440 direct jobs completed and none were unaccounted for. Control jobs and occurrences are excluded from the direct-job percentiles. End-to-end includes deliberate delay from creation to completion. Eligible wait subtracts that delay. Completion rates use the first creation through the last completion for each tenant.

Fourteen database sessions were interrupted in the long trial. Across 103 samples the maximum was 17 connections, two acquired per process and zero observed lock waiters. Aggregate API pool wait grew by 0.289 seconds. Peak sampled CPU and memory were 4.09% and 16.35 MiB for API, 7.97% and 15.93 MiB per worker, 31.51% and 87.54 MiB for PostgreSQL. Sampling pauses while injecting faults. For exact percentiles, resource samples and control histories consult the raw reports. The saved summary checker cannot independently reconstruct the live UUID comparisons.

### Preliminary objectives and next decision

Require zero unexplained admissions, zero cross-tenant access and one committed receipt-backed effect per valid synthetic event. For comparable local runs at 8 + 1 jobs/s, investigate p99 eligible wait over 250 ms, p99 end-to-end over 1.2 seconds, a crash probe exceeding 15 seconds or readiness taking over one second after the scoped disconnect. These rounded regression thresholds leave modest headroom over the three observations. They apply only to this fixture. Repeat the full duration on the exact release candidate and establish separate hosted baselines before making service commitments.

Obtain scoped authorization for the [proposed environment](HOSTING.md). Start with direct database acceptance, negative privileges, rotation and session-pool fallback tests. Verify private monitoring and alert delivery, then the synthetic browser path and lost-response recovery. Use the [bounded staging workload and reconciliation procedure](../ops/staging/README.md) last. Rehearse full managed restores before considering real consumers. No hosted compatibility, recovery, latency or availability result is claimed.

## Phase 13A correction, December 12

The earlier checkpoint-binary run remains available. [This separate 1,800-second run](../benchmarks/phase13-final.json) used the final Phase 13A code. The source fingerprint is Git tree `a4d998a8bdadc2350a0bdb9a59ce74572f66bc5c`, produced with git write-tree from a temporary index before adding these notes and the two new reports. Reproduce the tree from the 13A commit by removing those reports from a temporary index and restoring this file from the tree. The fingerprint covers the entire pre-report checkout. Compose built from those sources with BuildKit caching and started two worker replicas. Docker inspect returned the following image IDs for the running containers.

    /relay-bench-905c8161dcb8-worker-1 sha256:77f3e1137e58088b5c35940d0d3070f5d4d5ceed8654ea25f6c4d2ccc32dc56b
    /relay-bench-905c8161dcb8-api-1 sha256:2a74491b15cb3cc6728deeb3d93d9af9e8a2650599eefe66227492d108d66c50
    /relay-bench-905c8161dcb8-receiver-1 sha256:5ed7e854f6a6c697f465aa1a89459ae5f11cb5c44a0ef85f900a5ee5a12ffa34
    /relay-bench-905c8161dcb8-worker-2 sha256:77f3e1137e58088b5c35940d0d3070f5d4d5ceed8654ea25f6c4d2ccc32dc56b
    /relay-bench-905c8161dcb8-db-1 sha256:0d938e975177bef9f1f61f3f9dbcf2e0aa0a139568f66d3415ed8892eb97f6ac

```sh
python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --seconds 1800 --output benchmarks/phase13-final.json
python3 benchmarks/sustained_mixed.py --scenario asymmetric --faults --rolling --rehearsal --seconds 240 --output benchmarks/phase13-isolated.json
python3 benchmarks/review_mixed.py benchmarks/phase13-{final,isolated}.json
```

Use new output paths to retain the originals. All 14,400 and 1,800 direct submissions completed with no unaccounted IDs, one retried 503 and zero expired direct attempts. There were 62 recurring rows and three separate controls. The deliberate crash expired and recovered in 13.01 s. Both rolling restarts passed, 19 terminated sessions recovered to API readiness in 0.49 s, exhaustion went dead and two webhook attempts produced one effect. Completion rates were 8.000 and 1.001/s. Tenant p99 enqueue was 63.89 / 68.02 ms, eligible wait 29.81 / 30.95 ms and end-to-end 1070.02 / 1070.79 ms.

Compared with the older 41 / 45 ms enqueue and 24 / 24 ms eligible waits, tail latency rose. End-to-end p99 stayed within 1 ms of baseline. Peak sampled sessions rose from 17 to 20 with no observed lock waiters. The pgx cumulative API pool wait rose from 0.289 to 27.535 seconds, including 26.33 seconds across 59 acquisitions between elapsed 177.00 and 194.82 s. This is summed time across concurrent requests. That interval overlapped other local tests and was separate from the deliberate disconnect around 600 s. The samples cannot attribute causality.

The [isolated 240 s follow-up](../benchmarks/phase13-isolated.json) completed 2,160/2,160 direct jobs with 0.323 s summed API pool wait, zero observed lock waiters, 57.97 / 54.37 ms eligible p99 and 1069.60 / 1070.13 ms end-to-end p99. The spike did not recur. The shorter trial includes a two-second API pause, so it cannot rule out intermittent contention. Retest on a quiet machine before drawing capacity conclusions. Hosting is deferred indefinitely.
