# Relay

**Work that has to finish, even when a server doesn't.** Relay is a background job queue written in Go. Your app hands it work, such as sending an email or building a report. Relay remembers the job, gives it to a worker, tries again if something goes wrong, and hands it to someone else if the worker dies partway through. PostgreSQL is the only thing it needs.

![A workflow in the Relay console, with the slowest chain highlighted](docs/screenshots/workflow-graph.png)

[![CI](https://github.com/amgazal/relay-queue/actions/workflows/ci.yml/badge.svg)](https://github.com/amgazal/relay-queue/actions/workflows/ci.yml) [![Security](https://github.com/amgazal/relay-queue/actions/workflows/security.yml/badge.svg)](https://github.com/amgazal/relay-queue/actions/workflows/security.yml)

## Try it

You need Docker. This downloads one file and starts Relay and PostgreSQL:

```sh
curl -O https://raw.githubusercontent.com/amgazal/relay-queue/main/quickstart.yaml
docker compose -f quickstart.yaml up -d --wait
npm install github:amgazal/relay-queue
```

Save this as `worker.mjs` and run `node worker.mjs`:

```js
import { RelayClient, RelayWorker } from "@amgazal/relay-sdk";

const relay = new RelayClient({ baseUrl: "http://127.0.0.1:8080", apiKey: "local-development-key" });

const worker = new RelayWorker(relay, {
  greet: async ({ name }, { attempt }) => {
    if (attempt === 1) throw new Error("something went wrong"); // Relay will try again
    console.log(`Hello, ${name}. That took ${attempt} tries.`);
  }
});
worker.run();

await relay.submit({ type: "greet", payload: { name: "Ada" } });
```

The first try fails on purpose. A moment later the second one works. The [worker guide](docs/WORKERS.md) has the same in Python, plain HTTP for any other language, and what to know before you rely on it.

## Does it hold up?

| What I tested | What happened |
| --- | --- |
| Killed workers partway through 10,003 jobs | 10,002 finished. The last was a job set up to fail. [Method](docs/BENCHMARKS.md) |
| Killed a worker in the middle of a webhook | It was sent twice and recorded once, as designed |
| Time from submitting a job to a worker starting it | About 2 ms, down from 119 ms before workers were woken by the database (local medians). [Measurements](docs/WORKFLOWS.md#wake-ups) |
| Capped one busy application to protect a quiet one | The quiet one's p95 wait fell from 2,042 to 468 ms, and total throughput fell 27%. [Trade-offs](docs/PHASE15.md) |

These ran on small test machines, so compare them with each other and not with another system's numbers.

## What it does

- **Delays, schedules and retries**, with growing waits between tries.
- **Workflows.** Link up to 100 jobs. A failure holds back only the jobs that depend on it, and a retry carries on from there. [Guide](docs/WORKFLOWS.md)
- **Batches.** Send up to 500 jobs in one request. Either all of them are saved or none are.
- **Signed webhooks**, which can't be pointed at your private network.
- **Separate applications**, each with its own keys, limits and history.
- **A console**, a command line tool, Prometheus metrics and an audit log. [Tour](docs/CONSOLE.md)

## How it works

```mermaid
flowchart LR
    Client[Your app] -->|submit| API[Relay]
    API --> DB[(PostgreSQL)]
    DB -.->|wake up| API
    Worker[Your workers] <-->|claim, renew, finish| API
```

A worker claims a job for 30 seconds and keeps renewing the claim while it works. If it stops, the claim runs out and Relay gives the job to someone else. Each claim has its own token, so a worker that comes back from the dead can't overwrite the new one's result.

That means a job runs **at least once**, and now and then twice. Use the job's ID to make repeats harmless, for example as the message ID of an email. [Design decisions](docs/DESIGN.md) explains why, and [Architecture](docs/ARCHITECTURE.md) has the details.

## Before others can reach it

The quick start key is public and works only from your own machine. For anything shared:

1. Create a key for each application with `relay-admin setup NAME`. Relay stores only a hash of it.
2. Put HTTPS in front, and keep the metrics port and PostgreSQL private.
3. Run the API with the restricted database role, and back up the database.

[Running Relay](docs/DEPLOYMENT.md) walks through each step, and the [runbook](docs/RUNBOOK.md) covers what to do when something is stuck. Every push and a weekly run check for known vulnerabilities. Relay hasn't had an outside security audit. [Report a problem privately](SECURITY.md).

## Throughput

| Test | Result |
| --- | ---: |
| 200 jobs a second for ten minutes, each taking 50 ms | All 120,000 finished. 99% were done within 54 ms |
| 5,000 jobs as fast as possible, one per request | 947 a second, median wait 12 ms |
| 5,000 jobs as fast as possible, 100 per request | Accepted at 3,692 a second, finished at 1,241 |
| One per request on the first version, same machine | 1,414 a second, median wait 12 ms |

Version 1.3, four workers with four slots each, on a shared GitHub machine that also ran PostgreSQL and the load generator. For single requests the current version does more for every job, such as checking keys, limits and dependencies, and it costs about a third of the burst rate. [Methods and every run](docs/BENCHMARKS.md)

## Why I built it

I first thought about building a service that delivers webhooks. I chose the job queue underneath one because it would teach me more about how systems fail, and kept webhooks as one of the jobs it runs. I left out Kafka, Kubernetes and microservices on purpose. I wanted depth, not a list of names.

## Work on it

You need Go 1.27, Docker and Make.

```sh
make test-schema
export RELAY_TEST_DATABASE_URL=postgres://relay:relay_local@127.0.0.1:5432/relay
make test-integration
```

CI also runs the JavaScript and Python clients against a real server and kills containers to check recovery. See [CONTRIBUTING.md](CONTRIBUTING.md).

## More

[HTTP API](docs/API.md) · [Webhooks](docs/WEBHOOKS.md) · [Applications and keys](docs/APPLICATIONS.md) · [Metrics](docs/OBSERVABILITY.md) · [Changelog](CHANGELOG.md)

I built Relay in phases and wrote down what I tried, measured and threw out in each one: [mixed applications](docs/PHASE10.md), [roles and retention](docs/PHASE11.md), [deployment and restore drills](docs/PHASE12.md), [per-application limits](docs/PHASE15.md), [job dependencies](docs/PHASE16.md) and [recovery](docs/PHASE17.md).

[Resolve](https://github.com/amgazal/Resolve), an IT help desk, runs on Relay. Made by [Abdallah Gazal](https://amgazal.com/projects/relay/) with help from Claude, an AI assistant. [MIT license](LICENSE).
