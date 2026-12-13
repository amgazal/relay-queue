# Relay server SDK

Local, unpublished ESM package for Node 22+. Use a dedicated server credential. Generate a distributable with `npm pack` here and install the resulting tarball in the consumer. Resolve pins a copy under vendor with npm lockfile integrity. Update both the source version and the tarball when changing the public API.

```ts
import { RelayClient } from "@amgazal/relay-sdk";
const relay = new RelayClient({baseUrl: process.env.RELAY_URL!, apiKey: process.env.RELAY_API_KEY!});
const job = await relay.submit({type:"demo.noop", queue:"default", payload:{}, idempotency_key:"example-1"});
const current = await relay.get(job.id);
```

submit, get, list, cancel and retry each issue one request. Pass an AbortSignal as the final argument. The default deadline is five seconds, including response reading. RelayError.kind distinguishes cancellation, timeout, network, malformed responses, authentication, rate limiting and other API failures. A timeout or malformed success response leaves a mutation's commit status uncertain. Retry submissions only with the same application, idempotency key and immutable parameters. Manual job retry increases the job's execution budget.

The local 0.2.0 source adds stats(), attempts(id, before?), createSchedule(input), schedules(filters) and schedule(id, action) for get, pause and resume. Submission accepts retry_initial_seconds and retry_max_seconds. Use list with id, schedule_id and RFC3339 created_from, created_to, scheduled_from and scheduled_to filters. Existing deployments may still pin the 0.1.0 tarball. The CLI at the repository root uses the local SDK source. See [API rules](../../docs/API.md).

Version 0.3.0 adds typed application reads `await client.overview("24h")` and `await client.audit({action:"job.cancel", before:cursor})`. Omit before on the first page. Keep pagination filters fixed. HTTP 403 maps to authorization. Resource policy changes require the separate operator CLI. Existing methods and request defaults remain compatible.

### Local 0.4.0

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

Keep the link unchanged on replay. A queued job can wait for an unsuccessful ancestor indefinitely. Inspect the lineage before retry or cancellation. This version remains in the checkout. Existing independent clients can keep their pinned SDK.

### Local 0.5.0

```ts
let held = await relay.recovery({reason:"dead"});
while (true) {
  for (const job of held.jobs) console.log(job.id, job.blocker, job.affected);
  if (!held.next_cursor) break;
  held = await relay.recovery({reason:"dead", after:held.next_cursor});
}
```

Use reason waiting for ordinary prerequisite waits or cancelled for blocked replacements. Filter by blocker to inspect affected descendants. Recheck the blocker and receiver effects before using retry. Retention inspection uses separate observer credentials outside the application SDK.
