# Relay SDK

Client and worker for [Relay](https://github.com/amgazal/relay-queue). ES modules, Node 22 or later, no dependencies. Keep the key on a server, never in a browser.

```sh
npm install github:amgazal/relay-queue
```

```ts
import { RelayClient, RelayWorker } from "@amgazal/relay-sdk";

const relay = new RelayClient({ baseUrl: process.env.RELAY_URL!, apiKey: process.env.RELAY_API_KEY! });
await relay.submit({ type: "report.build", payload: { ids: [1, 2] }, idempotency_key: "report-1" });

const worker = new RelayWorker(relay, {
  "report.build": async ({ ids }, { signal }) => ({ rows: ids.length })
}, { concurrency: 4 });
process.once("SIGTERM", () => worker.stop());
await worker.run();
```

See the [worker guide](../../docs/WORKERS.md) for retries, leases and results. Set `allowInsecureHttp: true` only to reach Relay by name on a private network, such as another Compose service.

## Calls

`submitMany(jobs)` sends up to 500 jobs in one request. Relay keeps all of them or none, and answers in the same order. Each result has `created`, which is false when its idempotency key already named a job.

submit, get, list, cancel and retry each issue one request. Pass an AbortSignal as the final argument. The default deadline is five seconds, including response reading. RelayError.kind distinguishes cancellation, timeout, network, malformed responses, authentication, rate limiting and other API failures. A timeout or malformed success response leaves a mutation's commit status uncertain. Retry submissions only with the same application, idempotency key and immutable parameters. Manual job retry increases the job's execution budget.

The client also has stats(), attempts(id, before?), createSchedule(input), schedules(filters) and schedule(id, action) for get, pause and resume. Submission accepts retry_initial_seconds and retry_max_seconds. Use list with id, schedule_id and RFC3339 created_from, created_to, scheduled_from and scheduled_to filters. The CLI at the repository root uses the local SDK source. See [API rules](../../docs/API.md).

Typed application reads: `await client.overview("24h")` and `await client.audit({action:"job.cancel", before:cursor})`. Omit before on the first page. Keep pagination filters fixed. HTTP 403 maps to authorization. Resource policy changes require the separate operator CLI. Existing methods and request defaults remain compatible.

### Dependencies

```ts
const next = await relay.submit({type:"demo.noop", payload:{}, predecessor_id:job.id,
  idempotency_key:"example-2"});
let page = await relay.dependencies(job.id);
while (true) {
  console.log(page.children.map(child => [child.id, child.eligibility]));
  if (!page.next_cursor) break;
  page = await relay.dependencies(job.id, page.next_cursor);
}
console.log((await relay.dependencies(next.id)).lineage);
```

Keep the link unchanged on replay. A queued job can wait for an unsuccessful ancestor indefinitely. Inspect the lineage before retry or cancellation.

### Recovery

```ts
let held = await relay.recovery({reason:"dead"});
while (true) {
  for (const job of held.jobs) console.log(job.id, job.blocker, job.affected);
  if (!held.next_cursor) break;
  held = await relay.recovery({reason:"dead", after:held.next_cursor});
}
```

Use reason waiting for ordinary prerequisite waits or cancelled for blocked replacements. Filter by blocker to inspect affected descendants. Recheck the blocker and receiver effects before using retry. Retention inspection uses separate observer credentials outside the application SDK.
