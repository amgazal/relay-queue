# Coordinated recovery and retention

## What was restored

The two-service pilot captured full custom-format Relay archives and selected Resolve tables in an isolated local Supabase project. It took snapshots while the outbox claim was live before submission, after Relay accepted the job without the publisher recording its UUID, and after successful completion. The last two captures across databases are sequential. There is no distributed snapshot guarantee. A local TLS proxy dropped the first committed delivery acknowledgement. A second attempt and a receiver restart preserved one message.

The drill restored each archive into a newly named database in the disposable Relay test cluster, with no enabled consumers. Resolve's outbox, receipts, message table, uniqueness constraints, supporting indexes and actual receipt function were restored for effect checks. The drill deliberately excludes the rest of Supabase, Auth, Storage, application foreign keys and RLS policy restoration. Its SQL replay calls test the business transaction after signature verification. The live pilot separately exercises authentication, roles, signature validation and HTTP delivery. These checks are complementary. They do not establish whole-project recovery.

| Recovery cut | Evidence | Action |
|---|---|---|
| Compatible early points | Publisher claim, no job, no receipt, no message | Allow lease expiry and ordinary publication only after proving no external effect survives. |
| Acceptance without publisher acknowledgement | Matching job UUID and event key in the accepted archive. Live publisher replay returned that UUID. | Allow idempotent replay when the original immutable envelope is retained. An ambiguous fingerprint needs investigation. |
| Compatible completed points | Two or more attempts, succeeded job, published event, one receipt and one message. Reapplying the event returned false. | Resume after identity and revocation checks. No manual delivery required. |
| Earlier Relay | Missing job in the earlier archive, published Resolve event and retained effect. Reapplying the receipt did nothing. | Hold publication. Reconcile from later evidence. Preserve the receipt and recorded UUID. Do not blanket-reset published rows. |
| Earlier Resolve | Succeeded job persisted, but the older business database lacked both receipt and message. | Relay has no outstanding work to retry. Confirm that restoring the local message is safe. The drill deliberately invoked the validated transaction twice, observing true then false and one message. Reconcile the publication link separately. |
| Receipt lost while effect survives | In a rolled-back negative control, deleting only the restored receipt and calling the operation produced two messages. | Quarantine the event. Repair evidence from authoritative records before any replay. Never infer non-delivery from an absent receipt alone. |

If the business record no longer exists, an unrelated event or mismatched ticket must be rejected. Never recreate a deleted business record just to satisfy a queue entry.

## Incident sequence

1. Stop inbound mutation traffic, all publishers, API schedulers and workers. Fence old writers and revoke outgoing access on restore targets. Preserve audit logs, still-live receipts and both database timelines.
2. Pick compatible points using event and job IDs, accounting for replication and clock skew. Restore in isolation using the [database runbook](PHASE12.md#recovery). A [Supabase backup](https://supabase.com/docs/guides/platform/backups) omits Storage object contents and custom-role passwords. Restore those separately. Reapply later revocations, signing-key changes and disabled schedules.
3. Compare Relay application ID, original idempotency key, immutable parameters, job UUID and attempts with each Resolve outbox row, ticket, receipt and message. Treat unknown external outcomes as unresolved. Confirm the authoritative provider's delivery record for irreversible effects. Record the disposition of every mismatch before resuming.
4. Allow normal lease recovery only for confirmed safe work. Reconcile terminal jobs missing effects explicitly with the business owner. Resolve's receipt transaction can repair its database-local message when the ticket and original event are valid and no message survives. A payment or email needs its own external reconciliation. Do not use a global retry or a global receipt deletion.
5. Verify canaries, then resume one route and worker, the API and scheduler, and finally publication. Compare new attempts to effects and clear quarantines individually. Retain the sealed old state until recovery is accepted. Never run both database copies as writable primaries.

## Growth measurements and projections

[Storage fixture](../benchmarks/storage.sql) on local PostgreSQL 17.12 inserted 10,000 records per class into temporary copies including indexes. These are incremental page allocations for compact synthetic events. Table order, page splits and payloads affect them. Terminal rows were inserted directly. Real transitions generate additional dead tuples, WAL and index churn.

| Class | Job bytes | Attempt bytes | Combined bytes per job |
|---|---:|---:|---:|
| Unkeyed success | 5,267,456 | 2,113,536 | 738 |
| Success with UUID key | 6,627,328 | 2,113,536 | 874 |
| Dead with UUID key and five failed attempts | 6,307,840 | 10,764,288 | 1,707 |
| Scheduled occurrence | 6,381,568 | 2,334,720 | 872 |

The observed keyed difference was about 136 bytes per submission including index effects. It is not an isolated key size. Ten thousand small schedule definitions occupied 4,317,184 bytes. Their occurrences accumulate as normal jobs. A schedule firing every minute produces up to 525,600 occurrences per ordinary year, about 458 MB at the measured occurrence size.

In the final paired drill a separate 10,000-event batch grew the restored Resolve outbox by 2,842,624 bytes, receipts by 925,696 and system messages by 2,973,696. A prior repetition measured 2,859,008, 950,272 and 2,965,504 respectively. The final combined estimate is 674 bytes per ticket event, excluding tickets, images and the rest of Resolve.

Assume 90% keyed successes, 9% scheduled occurrences and 1% dead with five attempts. The weighted estimate is 882 bytes per Relay job. The last column independently assumes the same daily number of Resolve ticket events. Units are decimal MB. Real applications can differ substantially.

| Daily volume | Relay 30 days | Relay 365 days | Resolve integration 365 days |
|---:|---:|---:|---:|
| 100 | 2.65 | 32.2 | 24.6 |
| 1,000 | 26.5 | 322 | 246 |
| 10,000 | 265 | 3,220 | 2,461 |
| 100,000 | 2,647 | 32,200 | 24,608 |

Measure pg_total_relation_size by relation weekly and watch provider free disk, WAL, backups and database size separately. Compare against actual job and attempt counts. Expand storage before the forecast exhausts headroom.

## Retention policy

No cleanup was enabled. Retain nonterminal jobs, occurrences, retry history, application identity and every original replay key and request fingerprint. Retain outbox and receipt evidence for the ticket's lifetime. The negative queue test removes a single key in an isolated schema and confirms the same immutable submission then creates a second UUID. Age, a signature timestamp window and terminal state do not define a safe deletion horizon.

For future archival, first define a contractual replay horizon per consumer, including outages, manual retries and backup rewinds. Export encrypted immutable history with row counts and checksums. Verify restoration before considering removal of bulky payloads. A compact live tombstone would need tenant, original key, exact replay comparison semantics, job UUID, final state and durable effect identity. Make migration atomic with submission and receipt checks. Until concurrency, legal deletion, replay and coordinated restore behavior are proven, retain the live rows. See the [read-only inventory](../ops/retention.sql).
