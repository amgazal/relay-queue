# The console and the failure demos

For the short version, see the [README](../README.md). This page needs a checkout of the repository.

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

Use Jobs for cursor pages, filtered searches, timelines and confirmed state changes. Retry keeps the original ID and extends a dead job's budget. Submit creates new work unless an identical application key is replayed. Schedules lets you edit UTC cron, pause or resume and follow occurrence jobs. The API reference displays the [OpenAPI contract](openapi.json). [Timeline](screenshots/attempts.png) · [Worker snapshot](screenshots/workers.png) · [Mobile](screenshots/mobile.png).

Open [Ledger](http://127.0.0.1:4181), choose **Fail once after saving** and request a report. The first committed CSV receives a deliberate 503. Relay retries and the UI shows two deliveries for one saved report. Try the five-second delay and one-minute recurring options. Pause recurring work when finished. [Example implementation and limitations](../examples/reports/README.md).

![Ledger showing locally generated sales reports](screenshots/reports.png)

Run `make studio-logs` for logs and `make studio-down` to stop the studio and retain its data. `make studio-core` starts the isolated API and worker without the UI. The regular development stack below is separate. Use one stack's URL and credentials together. [Verification commands, capability inventory and limits](PHASE14.md).

## More to try

- **Chain two existing jobs.** `./relay submit TYPE --after JOB_ID` makes one job wait for another that was already submitted. [Details](PHASE16.md)
- **Recover held work.** Choose **Stop at report** in Ledger, then use **Recovery** in the console to find the failed job and retry it. [Operator guide](RUNBOOK.md#recovery-and-retention)

## Sharing execution capacity

Operators can set a fleet-wide running-job cap, priority ceiling, queue allowlist and intake budget with [relay-admin](RUNBOOK.md#execution-policy). Applications start with unrestricted execution. A ceiling can protect another tenant during a burst and leave slots idle afterward. There is no guaranteed share or latency bound.

Use `./relay overview --range 1h --json` and `./relay audit --action job.retry --json` with your application credentials. The console shows current capacity, latency percentiles and searchable management history. An independent observer can inspect worker instances and fleet history. See [measured trade-offs and reproduction](PHASE15.md).

## Demonstrate the failure cases

| Command | What it checks |
| --- | --- |
| `python3 examples/two_apps.py` | Uses the running stack to verify two independent applications and retry exhaustion. |
| `make smoke` | Starts an isolated stack, retries a failing job, dispatches a recurring schedule, sends signed webhooks, scales workers and verifies restart persistence. |
| `make bench-chaos` | Kills workers after a receiver commit, checks stale-attempt recovery, and reconciles all accepted IDs against PostgreSQL. |
| `make bench-verify` | Verifies the 22 saved benchmark trials without launching services. |

For an interactive walkthrough, the [runbook](RUNBOOK.md) covers job inspection, retries and recurring schedules. The [Compose webhook demo](DEPLOYMENT.md#optional-webhook-profile) uses a configured HTTPS destination. Submitting its example twice creates two jobs and one receiver effect.
