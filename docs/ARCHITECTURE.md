# Architecture

PostgreSQL owns the state of every job. The API accepts submissions, supports inspection and guarded management transitions, and runs one scheduler loop per process. A cron occurrence enters the same jobs table as an immediate submission. Independent workers claim jobs only when a local execution slot is free. See the [system diagram](../README.md) and [deployment topology](DEPLOYMENT.md).

```mermaid
flowchart LR
    Client -->|bearer-authenticated jobs and schedules| API[API process]
    API -->|submissions and management| DB[(PostgreSQL)]
    API --> S[Scheduler loop]
    S -->|dispatch due occurrence| DB
    DB <-->|claim and finalize| W[Worker process]
    W --> H[Registered handler]
    H -->|webhook.deliver| R[Demo receiver]
    R -->|deduplicate and record effect| DB
    Prom[Prometheus] -->|scrape| API
    Prom -->|optional scrape| W
```

Application ownership is resolved on each API request and used in job, schedule and stats queries. Trusted workers claim by queue across applications. See [Application integration](APPLICATIONS.md) for the ownership model and upgrade procedure.

## Job lifecycle

```mermaid
stateDiagram-v2
    [*] --> queued: submit or dispatch occurrence
    queued --> running: claim and open attempt
    queued --> cancelled: cancel
    running --> running: heartbeat
    running --> succeeded: complete
    running --> queued: retryable failure or expiration with budget
    running --> dead: permanent failure or exhausted budget
    dead --> queued: manual retry
```

Delayed jobs stay queued until available_at. The job row shows current state; each claim inserts a numbered attempt with its own worker and token. Completion, failure and recovery finalize the open attempt in the same transaction as the state change. Manual retry increases the maximum budget by one and preserves attempt numbers.

## Claim and renew

```mermaid
sequenceDiagram
    participant W as Free worker slot
    participant DB as PostgreSQL
    participant H as Handler
    W->>DB: Select eligible row FOR UPDATE SKIP LOCKED
    DB-->>W: Commit claim, increment attempt, store token and deadline
    W->>DB: Confirm ownership by heartbeat
    W->>H: Invoke with timeout and cancellation context
    loop While handler is active
        W->>DB: Renew with job ID, worker ID and claim token
    end
    H-->>W: Return result
    W->>DB: Lock job, check live lease, finalize attempt and job
```

The handler runs outside a database transaction. A lost or uncertain renewal cancels its context. A handler that ignores cancellation may continue performing external work. The database still fences stale finalization.

## Waking idle workers

```mermaid
sequenceDiagram
    participant C as Client
    participant DB as PostgreSQL
    participant W as Worker
    W->>DB: LISTEN relay_ready
    Note over W: One slot polls, the others sleep
    C->>DB: Submit job
    DB-->>W: Notify after commit
    W->>DB: Claim
    Note over W: A full claim wakes the next slot
```

See [Workflows](WORKFLOWS.md) for how a finished job releases the ones after it.

## Recovery after a crash

```mermaid
sequenceDiagram
    participant A as Original worker
    participant DB as PostgreSQL
    participant B as Surviving worker
    A->>DB: Claim job and open attempt 1
    Note over A: Process stops before finalization
    Note over DB: Lease expires on database clock
    B->>DB: Lock expired row, close attempt as expired
    alt Budget remains
        B->>DB: Requeue with backoff
        B->>DB: Claim when eligible with fresh token
    else Budget exhausted
        B->>DB: Mark job dead
    end
```

Each worker also runs a periodic reaper. Multiple reapers can skip one another's locks. Graceful shutdown stops claiming, lets handlers drain with heartbeats, and cancels remaining work after the configured grace period.

## Webhook redelivery

```mermaid
sequenceDiagram
    participant W as Worker webhook handler
    participant R as Demo receiver
    participant DB as PostgreSQL
    W->>R: POST signed bytes with event ID
    R->>DB: Insert inbox row with unique event ID
    Note over W: Worker loses ownership before queue completion
    W->>R: Replacement attempt sends same event ID
    R->>DB: Insert encounters existing event ID
    R-->>W: HTTP 204
    W->>DB: Complete under current lease
```

The sender resolves an operator-configured destination. The receiver verifies the timestamp and signature before inserting its business effect. The queue and receiver use distinct tables; the HTTP acknowledgment and job completion are separate commits.

## Monitoring

The API and each worker own separate Prometheus registries. The API also reads current job counts from PostgreSQL during a scrape. Aggregate process counter rates across instances. Use one database-wide depth measurement per queue. Scraping frequency affects database load. [Metrics and queries](OBSERVABILITY.md)

## Execution policy and ownership

Admission decides whether to store work. The global active depth limit covers queued and running rows. The application budget serializes direct creation decisions against recent jobs and separately bounds schedule creation and enabled schedules. Automatic and manual retries reuse existing identities. Schedule dispatch uses the global depth check and the route rule. A budget is not a per-attempt rate limiter.

Execution is a second decision. Each free worker slot requests one job. The candidate query skips locked rows and excludes saturated applications using a grouped running count. Eligible routes and priorities are checked against application policy. PostgreSQL orders the remaining work by descending priority, eligibility time and UUID. That scan can be stale as soon as another worker commits.

Migration 008 therefore guards the actual queued-to-running transition. A volatile trigger locks the application row in the same transaction as the job update and attempt insert. A separate read under READ COMMITTED counts running rows after lock acquisition. This is also safe within a batch. If the cap or permissions would be violated, PostgreSQL omits that update and its history insert. The caller may receive fewer claims and poll again. An aborted connection releases locks on transaction rollback. An unknown commit must be reconciled from persisted state.

The application lock also orders policy updates against claims. Finish and expiry transitions can only reduce the count. No separate permit counter needs repair. A crashed worker's job consumes capacity until reaped. A cap decrease blocks starts until active falls below the new ceiling. Work already running may finish. Different queues, priorities and retries share one cap per application. Long transactions can delay claims and consume lease time. Batch claimers touching multiple owners may deadlock and must retry aborted transactions. The standard worker claims one row per slot.

This limits database-owned running jobs. A disconnected handler may still be performing an external side effect after losing its lease. Only current tokens may update queue state. Receivers remain responsible for idempotency. Heartbeats never confer ownership. See [policy evidence](PHASE15.md).
