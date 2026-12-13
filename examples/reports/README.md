# Ledger • independent report example

From the repository root run `make reports` and visit <http://127.0.0.1:4181>. For a job timeline also run `make studio` and open <http://127.0.0.1:4180> with the reports application key in .local/reports. Run `make studio-down` to stop both and preserve volumes. Reuse the same local directory when restarting.

The local app accepts a request for a CSV of sales by region from four sample orders. Its server creates a private request record before submission, sends a job using only a dedicated application key and queries Relay for progress. It can delay a job five seconds or schedule one per minute. The recurring template uses $occurrence to give successive reports distinct identities. The UI shows the newest twelve requests and reports. Pause a schedule from the request card or console.

The worker resolves a scoped HTTPS destination on an isolated Docker test network, with a generated certificate for reports.test. The fixture subnet 11.250.197.0/29 is a synthetic route inside that network only. Check for local routing conflicts. The example uses the same public-address checks as normal worker code. The private certificate key is mounted only in the example and initializer. The browser and receiver UI ports are separate. The local publisher reaches the API by plain HTTP inside the Compose network. Keep this stack on a trusted development host.

The Node service runs as UID 1000 with a read-only root and a dedicated SQLite volume. It has no PostgreSQL login. The signed handler checks timestamp, HMAC and the request reference. The single INSERT keyed by event ID records the CSV and receipt together. The delivery counter is diagnostic and can differ after interruption. The recovery option sends a 503 **after** the first commit. Subsequent deliveries leave that row unchanged. This protects one local SQL effect. External actions need their own deduplication.

This is a loopback demo, without user accounts or automatic outbox reconciliation. A network interruption between submission and saving the Relay UUID can leave an unconfirmed request. Inspect the application before submitting again, especially for schedules. Do not use sensitive data or expose this demo to a shared network.

## Reporting workflows

Select **Five stages** and **Start workflow**. Follow Snapshot → Aggregate → Report → Export → Notify. Each step has its own stable event ID. Ledger stores the snapshot, regional totals, document, CSV and notification locally. Download the workflow CSV after completion. Inspect a stage in the console with the reports credential. The notification is a local record and sends no message.

* **Retry aggregation** returns 503 once before applying the aggregate.
* **Stop at report** leaves export and notification waiting. Choose **Repair and retry report** to correct the example condition and grant one more attempt.
* **Lose export acknowledgement** commits the CSV and receipt in SQLite then returns 503. The next delivery acknowledges the original receipt without repeating the effect.

Each stage checks the event against the saved plan. Receipts and effects commit together. **Resume publishing** reuses the saved identities and Relay keys after interrupted publication. There is no atomic submission of the whole chain. Keep the SQLite volume and reconcile receipts before replaying any work.

### Recover from Relay

Start **Stop at report**, wait for the failed report, then choose **Repair only**. This saves the application fix without scheduling another attempt. Open the console with the reports application key and select **Recovery → Failed prerequisite**. Both downstream rows point to the failed report. Inspect its attempts and verify the missing report receipt in Ledger. Confirm **Retry job** once. Refresh Recovery and verify both held entries disappear after completion. Check the five receipts, one download and one notification in Ledger. The original combined repair and retry option remains available. Do not use both recovery paths for one incident.
