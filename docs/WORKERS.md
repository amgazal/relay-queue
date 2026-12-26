# Write your own workers

Your application submits jobs over HTTP and runs the handlers in its own code. Relay stores the jobs, decides who gets each one, retries failures and recovers work from a worker that dies. You don't need to write Go or change Relay.

## Start Relay

```sh
curl -O https://raw.githubusercontent.com/amgazal/relay-queue/main/quickstart.yaml
docker compose -f quickstart.yaml up -d --wait
```

That starts PostgreSQL and Relay on `http://127.0.0.1:8080` with the key `local-development-key`. Without Docker, build it with Go 1.27 and point it at any PostgreSQL 17 database:

```sh
go install github.com/amgazal/relay-queue/cmd/relay-api@main
export RELAY_DATABASE_URL=postgres://user:password@localhost:5432/relay
export RELAY_AUTO_MIGRATE=true RELAY_API_KEY=local-development-key
relay-api
```

## JavaScript

```sh
npm install github:amgazal/relay-queue
```

```js
import { RelayClient, RelayWorker } from "@amgazal/relay-sdk";

const relay = new RelayClient({ baseUrl: process.env.RELAY_URL, apiKey: process.env.RELAY_API_KEY });

const worker = new RelayWorker(relay, {
  async "email.send"({ to, subject }, { id, attempt, signal }) {
    await mailer.send({ to, subject, messageId: id }, { signal });
  }
}, { concurrency: 8 });

process.once("SIGTERM", () => worker.stop());
await worker.run();
```

Anywhere else in your application:

```js
await relay.submit({ type: "email.send", payload: { to, subject }, idempotency_key: `welcome-${user.id}` });
```

## Python

```sh
pip install "git+https://github.com/amgazal/relay-queue#subdirectory=packages/relay-python"
```

```python
from relay_queue import Relay, Worker

relay = Relay(os.environ["RELAY_URL"], os.environ["RELAY_API_KEY"])
worker = Worker(relay, concurrency=8)

@worker.handler("email.send")
def send(payload, job):
    mailer.send(payload["to"], payload["subject"], message_id=job.id)

worker.run()
```

Runnable versions are in [examples/worker-node](../examples/worker-node/worker.js) and [examples/worker-python](../examples/worker-python/worker.py).

## What to know

**A job can run more than once.** A worker can finish the work and lose its connection before saying so. Use the job ID to make the effect safe to repeat, for example as the message ID of an email or a unique key in your own table.

**Seeing failures.** Both clients print a handler's error by default. In JavaScript, pass `onError(error, job)` to send it to your own logs.

**Failing and giving up.** Throw any error and Relay waits, then tries again, up to `max_attempts`. The wait starts at `retry_initial_seconds` and doubles up to `retry_max_seconds`. Throw `PermanentError` when another try can't help, such as for a malformed file. The error message is stored with the attempt, so leave secrets out of it.

**Long jobs.** The worker renews its claim every third of the lease, so a handler can run for hours on a 30-second lease. If the worker can't reach Relay for the whole lease, the job goes to someone else. `signal` in JavaScript and `job.lost` in Python tell your handler to stop.

**Results.** Whatever a handler returns, up to 64 KB of JSON, is saved and shows up as `result` in `GET /v1/jobs/{id}`. Store larger output yourself and return a reference.

**Deploying.** On `stop()` a worker takes nothing new and waits for what it is doing. Send SIGTERM and allow 20 seconds or more.

**Separate workloads.** Give slow work its own `queue` and its own worker, so it can't hold up quick work.

**Several applications.** `relay-admin setup NAME` creates an application and prints its key. An application only ever sees its own jobs, and a worker can only claim jobs from the application its key belongs to.

## Any other language

The clients are thin wrappers around four requests. All use `Authorization: Bearer KEY`.

| Request | Body | Answer |
| --- | --- | --- |
| `POST /v1/claims` | `worker`, `types`, and optionally `queues`, `limit` (1–32), `lease_seconds` (5–900), `wait_seconds` (0–20) | `jobs`, each with `id`, `payload`, `attempt` and `lease_token`. Empty if nothing was ready in time. |
| `POST /v1/jobs/{id}/heartbeat` | `lease_token`, `lease_seconds` | The new `lease_expires_at` |
| `POST /v1/jobs/{id}/complete` | `lease_token`, optional `result` | 204 |
| `POST /v1/jobs/{id}/fail` | `lease_token`, `error`, `retry` | 204 |

Send a heartbeat at least every third of the lease. A 409 `LEASE_LOST` means the claim is over, so drop the job without reporting. A request that waits is answered as soon as a job of that type is ready. The full contract is in [openapi.json](openapi.json).

## Built-in worker

`relay-worker` handles signed webhooks (`webhook.deliver`) and the `demo.*` jobs. You only need it for those. It leaves every other type for your workers.
