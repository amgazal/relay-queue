# Workflows and wake-ups

A workflow is a set of jobs submitted together, where some wait for others. Several jobs can wait for one, and one can wait for several.

```sh
./relay workflow submit examples/workflow.json
./relay workflows
./relay workflow get ID
./relay workflow retry ID --yes
```

![A finished workflow with its slowest chain highlighted](screenshots/workflow-graph.png)

## Submitting

```json
{
  "name": "Weekly sales report",
  "idempotency_key": "sales-2026-52",
  "jobs": [
    {"key": "orders", "type": "demo.sleep", "payload": {}},
    {"key": "refunds", "type": "demo.sleep", "payload": {}},
    {"key": "report", "type": "demo.sleep", "payload": {}, "after": ["orders", "refunds"]}
  ]
}
```

The whole graph is checked and stored in one transaction. If it has a cycle, a missing key or a job the application may not submit, nothing is stored. The limits are 100 jobs and 500 links.

## What happens while it runs

- Each job row counts the prerequisites that have not succeeded. Workers only claim jobs whose count is zero.
- When a job succeeds, a trigger lowers the count on each job after it, in the same transaction as the success. If the worker dies before that commit, neither change happens and the job is retried as usual.
- Two parents that finish together lock their shared children in the same order, so they cannot deadlock.
- If a job runs out of attempts, the jobs after it stay held and the rest of the workflow carries on. Retrying the failed job lets the held ones continue. Finished jobs do not run again.
- Cancelling stops jobs that have not started. It does not interrupt a running handler.
- When every job has succeeded, Relay reports the critical path: the chain of jobs that decided when the workflow finished. Speeding up anything outside it would not have helped.

Jobs still run at least once, so handlers with outside effects need to be safe to repeat.

## Wake-ups

Workers used to check for work every 250 ms per slot. Now PostgreSQL tells them when there is some. One slot per worker still polls, because a notification is lost if nobody is connected to hear it. If the listening connection drops, every slot polls until it is back.

A job that becomes due later, including a retry after backoff, is found by polling, so it can start up to one poll interval late.

[`benchmarks/notify`](../benchmarks/notify/main.go) compares the two. These are medians of five runs each, alternating, with four workers of four slots on a two-CPU Linux container and PostgreSQL 17.12. [Raw results](../benchmarks/notify.json)

| | Polling | Wake-ups |
| --- | ---: | ---: |
| Time from submission to claim, median | 119 ms | 2.1 ms |
| Time from submission to claim, p95 | 230 ms | 2.8 ms |
| Five-stage workflow, median | 86 ms | 20 ms |
| Claim queries per second when idle | 64 | 16 |

Throughput on a 4,000-job burst was not lower with wake-ups, but it varied too much between runs to claim an improvement. An early version announced every job and did slow bursts down, because PostgreSQL serializes commits that notify. A route now only announces its first ready job, and each successful claim wakes the next slot.

## How it was tested

The Go tests run against PostgreSQL with the race detector. One builds 40 random graphs of 12 jobs, runs them with eight workers that sometimes crash mid-job, and checks that no job starts before its prerequisites and none is left behind. Others cover cycles, replays, conflicting replays, cross-application access, retry, cancellation and a listener that is cut off and reconnects.

## Upgrading

Apply migration 010, then start the new API and workers. An older worker that is still running cannot start a held job: the database refuses the claim. Older binaries report not ready against the new schema, so plan for a short overlap at most. Workers need one more database connection each.
