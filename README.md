# Relay

Relay is a background job queue written in Go. PostgreSQL is the only thing it needs. An application submits a job over HTTP, PostgreSQL stores it, and workers claim it when they have room. Jobs can be delayed, repeated on a schedule, delivered as signed webhooks, or linked into workflows.

![A workflow graph in the Relay console, with the slowest chain highlighted](docs/screenshots/workflow-graph.png)

- **Your code, your language.** Handlers run inside your own application, with a client for JavaScript and one for Python. Four HTTP requests cover anything else. [Guide](docs/WORKERS.md)
- **Survives worker crashes.** In a four-worker crash test, all 10,003 accepted jobs were accounted for: 10,002 succeeded and one ran out of attempts on purpose. A webhook interrupted mid-delivery was sent twice and recorded once. [Evidence](docs/BENCHMARKS.md)
- **Workflows.** Submit up to 100 linked jobs in one request. A failure holds only the jobs that depend on it, and a retry carries on from there. [Guide](docs/WORKFLOWS.md)
- **Starts quickly.** PostgreSQL wakes idle workers, so a job is claimed about 2 ms after submission, down from 119 ms with polling (local medians). Idle workers send 75% fewer queries. [Measurements](docs/WORKFLOWS.md#wake-ups)
- **Limits each application.** Each application has its own keys, limits and history. Capping a large tenant cut a small one's p95 wait from 2,042 to 468 ms in a local test, at the cost of 27% of total throughput. [Trade-offs](docs/PHASE15.md)
- **Ready to look inside.** A web console, a command line tool, Prometheus metrics and an audit log.

```mermaid
flowchart LR
    Client -->|authenticated HTTP| API[API and scheduler]
    API -->|submit or schedule| DB[(PostgreSQL 17)]
    DB -.->|wake up| API
    App[Workers in your app] <-->|claim, renew, finish| API
    DB <--> Built[Webhook worker]
    Built -->|signed HTTPS| Receiver[Your endpoint]
```

Jobs run **at least once**. Short transactions using `FOR UPDATE SKIP LOCKED` let workers claim different rows at the same time. A fresh token and an expiring lease protect each claim, and every attempt is kept in its own table. If a worker dies after sending a webhook, Relay sends it again with the same event ID so the receiver can apply it once.

## Use it in your app

```sh
git clone https://github.com/amgazal/relay-queue.git && cd relay-queue
docker compose -f quickstart.yaml up -d --wait
npm install https://github.com/amgazal/relay-queue/releases/latest/download/relay-sdk.tgz   # in your project
```

```js
import { RelayClient, RelayWorker } from "@amgazal/relay-sdk";

const relay = new RelayClient({ baseUrl: "http://127.0.0.1:8080", apiKey: "local-development-key" });

const worker = new RelayWorker(relay, {
  "invoice.render": async ({ orderId }, { signal }) => ({ url: await renderInvoice(orderId, signal) })
});
worker.run();

await relay.submit({ type: "invoice.render", payload: { orderId: 42 }, idempotency_key: "invoice-42" });
```

The [worker guide](docs/WORKERS.md) has the same in Python, running without Docker, and what to know before relying on it. [Resolve](https://github.com/amgazal/Resolve), an IT help desk, uses Relay this way for its background work.

## Try the console

Install Docker with Compose and a local Unix socket context, Make, Python 3 and Node 22+ with npm. Use the isolated studio stack. No provider account is required.

```sh
make studio            # database, migrations, API, two workers and console
make studio-seed       # optional, 28 synthetic sandbox jobs
make reports           # separate signed HTTPS receiver and example UI
export RELAY_URL=http://127.0.0.1:8180
export RELAY_API_KEY_FILE="$PWD/.local/sandbox"
./relay submit demo.sleep --delay 10 --key sample-1
./relay workflow submit examples/workflow.json
./relay list --status queued
./relay stats --json
```

Open [Relay Console](http://127.0.0.1:4180) using the contents of `.local/sandbox` under Application. Use `.local/reports` for the example's queue or `.local/observer` under Observer for fleet summaries and worker heartbeats. Copy only the intended key locally, e.g. `pbcopy < .local/sandbox` on macOS. Clear the clipboard after use. The UI retains the key in memory until disconnect or reload. Keep .local private and paired with its Docker volumes.

Use Jobs for cursor pages, filtered searches, timelines and confirmed state changes. Retry keeps the original ID and extends a dead job's budget. Submit creates new work unless an identical application key is replayed. Schedules lets you edit UTC cron, pause or resume and follow occurrence jobs. The API reference displays the [OpenAPI contract](docs/openapi.json). [Timeline](docs/screenshots/attempts.png) · [Worker snapshot](docs/screenshots/workers.png) · [Mobile](docs/screenshots/mobile.png).

Open [Ledger](http://127.0.0.1:4181), choose **Fail once after saving** and request a report. The first committed CSV receives a deliberate 503. Relay retries and the UI shows two deliveries for one saved report. Try the five-second delay and one-minute recurring options. Pause recurring work when finished. [Example implementation and limitations](examples/reports/README.md).

![Ledger showing locally generated sales reports](docs/screenshots/reports.png)

Run `make studio-logs` for logs and `make studio-down` to stop the studio and retain its data. `make studio-core` starts the isolated API and worker without the UI. The regular development stack below is separate. Use one stack's URL and credentials together. [Verification commands, capability inventory and limits](docs/PHASE14.md).

## More to try

- **Chain two existing jobs.** `./relay submit TYPE --after JOB_ID` makes one job wait for another that was already submitted. [Details](docs/PHASE16.md)
- **Recover held work.** Choose **Stop at report** in Ledger, then use **Recovery** in the console to find the failed job and retry it. [Operator guide](docs/RUNBOOK.md#recovery-and-retention)

## Sharing execution capacity

Operators can set a fleet-wide running-job cap, priority ceiling, queue allowlist and intake budget with [relay-admin](docs/RUNBOOK.md#execution-policy). Applications start with unrestricted execution. A ceiling can protect another tenant during a burst and leave slots idle afterward. There is no guaranteed share or latency bound.

Use `./relay overview --range 1h --json` and `./relay audit --action job.retry --json` with your application credentials. The console shows current capacity, latency percentiles and searchable management history. An independent observer can inspect worker instances and fleet history. See [measured trade-offs and reproduction](docs/PHASE15.md).

## Demonstrate the failure cases

| Command | What it checks |
| --- | --- |
| `python3 examples/two_apps.py` | Uses the running stack to verify two independent applications and retry exhaustion. |
| `make smoke` | Starts an isolated stack, retries a failing job, dispatches a recurring schedule, sends signed webhooks, scales workers and verifies restart persistence. |
| `make bench-chaos` | Kills workers after a receiver commit, checks stale-attempt recovery, and reconciles all accepted IDs against PostgreSQL. |
| `make bench-verify` | Verifies the 22 saved benchmark trials without launching services. |

For an interactive walkthrough, the [runbook](docs/RUNBOOK.md) covers job inspection, retries and recurring schedules. The [Compose webhook demo](docs/DEPLOYMENT.md#optional-webhook-profile) uses a configured HTTPS destination. Submitting its example twice creates two jobs and one receiver effect.

## Throughput

Measured before workflows and remote workers were added. Local Apple M1, eight Docker CPUs, PostgreSQL 17.12. Each figure below is the median of three 2,000-job bursts; each worker had four execution slots.

| Workload | Workers | Completed jobs/s | Enqueue p99 | End-to-end p99 |
| --- | ---: | ---: | ---: | ---: |
| API burst with no-op handler | 4 | 1,466 | 24.52 ms | 398 ms |
| Signed HTTPS webhook with durable receiver write | 4 | 935 | 28.90 ms | 804 ms |
| No-op worker-scaling burst | 8 | 1,346 | 27.66 ms | 60.85 ms |

Admission rate counts new jobs; completion throughput includes drain time. The eight-worker result belongs to a separate scaling series. Hardware, run order, sustained-load results, and variability are documented with the [methodology](docs/BENCHMARKS.md) and [saved measurements](benchmarks/results.json).

## Development and CI

With Go 1.27.x, Make and the default local database credentials:

```sh
make test-schema
export RELAY_TEST_DATABASE_URL=postgres://relay:relay_local@127.0.0.1:5432/relay
make test-integration
```

CI runs formatting, vet, build, the race-enabled Go suite against PostgreSQL, schema checks and the Compose smoke test. Full benchmarks run separately. [CI workflow](.github/workflows/ci.yml)

## Design and operations

| Guide | Use it for |
| --- | --- |
| [Architecture](docs/ARCHITECTURE.md) · [Design decisions](docs/DESIGN.md) | Claim and lease diagrams, state transitions, scheduling policy and tradeoffs |
| [Writing workers](docs/WORKERS.md) | JavaScript, Python and plain HTTP |
| [Workflows and wake-ups](docs/WORKFLOWS.md) | Linked jobs, failure behavior and pickup latency |
| [HTTP API](docs/API.md) | Authentication, submission, inspection, pagination and schedules |
| [Deployment](docs/DEPLOYMENT.md) · [Runbook](docs/RUNBOOK.md) | Configuration, startup, backups and diagnosing stalled work |
| [Webhooks](docs/WEBHOOKS.md) · [Observability](docs/OBSERVABILITY.md) | Signatures, durable deduplication, metrics and PromQL |

Each application credential manages its own jobs and schedules. See [Application integration](docs/APPLICATIONS.md) for provisioning, queue routing, migration and a two-client demo. Metrics endpoints are unauthenticated and intended for protected networks. PostgreSQL availability and durable storage are operational dependencies. The local benchmark measures short runs on a shared machine. External effects require handler-specific idempotency.

Work was done in phases, and each has a record of what was tried, measured and rejected: [mixed applications](docs/PHASE10.md), [roles and retention](docs/PHASE11.md), [deployment and restore drills](docs/PHASE12.md), [per-application limits](docs/PHASE15.md), [job dependencies](docs/PHASE16.md) and [recovery](docs/PHASE17.md).

## License

[MIT](LICENSE). See [CONTRIBUTING.md](CONTRIBUTING.md) to help and [SECURITY.md](SECURITY.md) to report a problem privately.
