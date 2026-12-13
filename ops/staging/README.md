# Staging release runbook

These files describe a proposed environment. [Decision and cost](../../docs/HOSTING.md) • [Test log](../../docs/PHASE13.md). Run the local gate with `sh ops/staging/verify.sh` from Relay. The external steps below require separate authorization. Keep all staging identities, project references, networks, backups and monitoring separate from production.

## Package once

Use the same release tree, migration files and architecture throughout. Capture the commit, dirty-tree status, go.mod and go.sum, target platform, base digests, build logs and final image digests. Release from a reviewed clean revision. Build for linux/amd64 on the proposed machines. Local arm64 verification alone does not cover that target.

```sh
docker build --platform linux/amd64 --target hosted-api -t relay-api:RELEASE .
docker build --platform linux/amd64 --target hosted-worker -t relay-worker:RELEASE .
docker build --platform linux/amd64 --target operator -t relay-operator:RELEASE .
```

These scratch images run as 65532, include CA roots and contain one executable each. Keep the operator image offline with the database administrator. Never distribute the development API image to consumers. Validate dependency and base image updates via a new digest review, security scan, regression suite and canary. The current pins establish image identity. No external vulnerability scan or provenance attestation has been performed.

## Dedicated database

1. Create an empty dedicated PostgreSQL database, or an isolated Supabase Relay project. Record the exact project ID, region, DB hostname, certificate chain and database name. Confirm the organization and absence of user data. Use direct PostgreSQL for schema management. Disable the Data API on the Relay project or keep relay_data entirely outside exposed schemas. Disable automatic grants on new objects. Never disable the Resolve project's Data API. [Provider guidance](https://supabase.com/docs/guides/api/hardening-data-api)
2. Obtain the host-specific CA certificate from the provider. Use a migration-owner connection with verified hostname and certificate. Export PGHOST, PGPORT, PGDATABASE, PGUSER, PGSSLROOTCERT, PGSSLMODE=verify-full and PGPASSFILE. Use absolute file paths, a private directory and mode 0600 for the password file. Check the server identity, current_user, database, read/write status and expected project independently. Confirm all required privileges before proceeding.
3. From Relay, run `psql -X -w -v ON_ERROR_STOP=1 -f ops/staging/bootstrap.sql` once. This creates a new schema, NOLOGIN groups and login identities without passwords. If managed role creation is restricted, stop and resolve the provisioning issue with the provider. Never substitute a shared owner credential.
4. For the first installation, or after backing up and fencing both writers and consumers for an upgrade, run `sh ops/staging/migrate.sh`. It runs a pinned PostgreSQL client against the exported host. The database and CA must be reachable from Docker. On IPv6-only networks without Docker IPv6 use native psql 17 with the same exported libpq settings and `psql -X -w -v ON_ERROR_STOP=1 -c 'SET search_path = relay_data' -f migrations/apply.psql -f ops/staging/grants.sql`. Check all command exit statuses, the exact versions 1–9 and role tests before service startup. A grant failure can follow a committed migration. Keep processes stopped, correct grants and retry. Do not downgrade across incompatible schemas without restoring the matching backup.
5. Use interactive psql `\password` for each of relay_api_v1, relay_worker_v1 and relay_operator_v1, or an audited secret manager. Each belongs only to its own group and has a role-level search path. Recheck inherited privileges and existing PUBLIC grants on managed deployments. Confirm both the direct and chosen pooled paths resolve the same tables and login. The migration owner alone performs DDL and privileged recovery. The operator manages application identities without job access.
6. Use the operator image with a separately injected RELAY_DATABASE_URL and trusted CA to run `create NAME` and `issue APP_UUID`. Capture the credential UUID and move the returned bearer secret directly to the publisher secret store. Never include CLI stdout in CI logs. Use a fresh application, alias and signing secret per consumer. [Provisioning and rotation](../../docs/APPLICATIONS.md). For a new database login grant only the appropriate group and set its own search_path to relay_data. Prove service operations before retiring the old login. Disable the old login, drain and terminate its sessions, then verify old and new credentials on both the direct endpoint and pooler.

## Runtime contract

Inject one URL per process, percent-encoding individual credentials. Example shape with placeholders only:

```text
postgresql://ROLE:PASSWORD@HOST:5432/postgres?sslmode=verify-full&sslrootcert=/db-ca.pem&pool_max_conns=4&connect_timeout=5
```

Start with four connections per Relay process, twelve steady and sixteen during a one-worker overlap, plus headroom for administration, monitoring and platform services. Each Resolve process budgets two connections against its separate database. Verify quotas on the actual project. Keep a single primary endpoint. Do not set the legacy RELAY_API_KEY on Relay. In production all destinations must be UUID-qualified HTTPS aliases. For the pilot use RELAY_QUEUES=notifications and an injected RELAY_WEBHOOK_DESTINATIONS object keyed by APP_UUID/ticket-events. Select the staging receiver's public HTTPS /events/tickets address and a unique random secret of at least 32 bytes. Do not admit work until a valid mapping is installed.

Direct connections suit persistent clients when IPv6 routing works. Test Supavisor session mode for IPv4-only clients, with the restricted login and provider project suffix. For shared transaction mode add default_query_exec_mode=exec to Relay only. Resolve uses prepare=false and accepts no URL parameters. Verify search_path, session identity, statement timeout and role grants after repeated acquisitions under concurrent clients. Never rely on persistent session state in a transaction pool. Validate the actual TLS chain at each endpoint. A successful client connection to a proxy does not prove the upstream leg. See [pooling](https://supabase.com/docs/guides/database/connecting-to-postgres) and [TLS](https://supabase.com/docs/guides/platform/ssl-enforcement).

## Provider-independent Compose alternative

Use a dedicated host and HTTPS reverse proxy. Allow access only to the proxy, use private administration, rate limits and a narrow outbound policy. The compose file publishes the API on host loopback and no worker ports. Bind an HTTPS-only virtual host to that API. Set request size, concurrency and time limits at ingress. Restrict /readyz and /healthz to trusted probes where possible. They return status only. Never proxy metrics. The optional Prometheus UI is loopback-only.

Populate a private absolute directory with api_url, worker_url, destinations and db_ca. Use the corresponding URL above with sslrootcert=/run/secrets/db_ca. Grant UID 65532 read access only to its individual mounts. Test file ownership with the actual runtime. Store the non-secret variables from staging.env.example outside the repository. Use immutable published image references such as registry/name@sha256:DIGEST. Export those variables and run from the repository root:

```sh
docker compose -f ops/staging/compose.yaml --profile monitor config -q
docker compose -f ops/staging/compose.yaml --profile monitor up -d --wait --wait-timeout 90
curl -fsS http://127.0.0.1:8080/readyz
```

Run `sh ops/staging/roll.sh` to update workers sequentially after a compatible release. Verify one worker remains ready throughout. Confirm real deliveries, then update the API behind a drained ingress. The single API can interrupt traffic. Restart policies restart exited containers, not unhealthy ones. Investigate persistent unhealthy probes before replacing processes. On failure stop the rollout and use the previous immutable image only if schema compatible.

## Proposed Fly deployment

Use four separately named apps in a dedicated staging organization or network. Never combine processes with different secrets in one app because [Fly secrets](https://fly.io/docs/apps/secrets/) are app-scoped. The TOML files deliberately have no app IDs. Set the reviewed name explicitly using the CLI. Confirm region, architecture and counts before approving creation. Avoid automatic launch defaults creating extra Machines. Prepare Resolve's receiver and synthetic project before enrolling its publisher.

| App | Template | Machines | Secrets and runtime values |
|---|---|---:|---|
| Relay API | ops/staging/api.toml | 1 | API database URL and base64 CA |
| Relay worker | ops/staging/worker.toml | 2 | Worker database URL, base64 CA, scoped destinations |
| Resolve receiver | Resolve ops/relay/receiver.toml | 1 | Receiver database URL, expected host, base64 CA, signing secret |
| Resolve publisher | Resolve ops/relay/publisher.toml | 1 | Publisher database URL, expected host, base64 CA, Relay origin and application bearer |

Inject DB_CA_BASE64 for each app, base64-encoded from that database's public CA. Fly materializes /db-ca.pem. Use a secure secret import mechanism with no values in arguments. Deploy only after authentication and permission tests. From each owning checkout, the deployment command shape is `fly deploy --app APPROVED_NAME --config TEMPLATE --image REVIEWED_IMAGE_AT_DIGEST --strategy rolling`. Verify counts via `fly status --app APPROVED_NAME` and use `fly scale count COUNT --app APPROVED_NAME` only within approved limits. Confirm no public service on worker or publisher, valid TLS and shared public IPv4 for receiver and API, correct private metric reachability and no idle stops. Confirm rollout checks with [Fly's configuration reference](https://fly.io/docs/reference/configuration/). Provider manifests have been parsed locally, not deployed.

## Verification before admitting external clients

- Verify read-only migrations inventory, current_user, current_schema, transaction isolation and `SELECT ssl,version FROM pg_stat_ssl WHERE pid=pg_backend_pid()` as each role. Use a new connection with the wrong CA and hostname and require rejection. Test grants with actual service logins. Worker must be denied application_keys. API must be denied inserting keys and deleting jobs. Operator must be denied jobs and key digests. Resolve must deny cross-service functions and direct access to tickets, auth.users and private.relay_outbox. Use harmless SELECTs and false-predicate writes inside rolled-back transactions.
- Exercise submit, replay, conflicting replay, cross-app denial, cancellation, retry, schedule creation, disabled schedule, claim renewal, receipt commit, lost acknowledgement, rotation and revocation, including active pooled sessions. Compare direct and pooler behavior. Repeat the browser test from Resolve's RELAY.md. Only inject failures into the specifically approved synthetic service. Stop for unaccounted jobs, incorrect identity, duplicates, growing eligible backlog or resource alarms.
- Never run the destructive local Compose fault harness against a provider. For a bounded hosted trial use an isolated test interval with no outside clients. Provision two synthetic apps, allow demo.sleep in that isolated API by temporarily setting RELAY_WEBHOOKS_ONLY=false and add canary to both worker route lists. Keep the ordinary deployment webhook-only. The generator targets a dedicated hostname ending in -staging.fly.dev. Set STAGING_RELAY_ORIGIN and APPROVED_LOAD_ORIGIN to that exact HTTPS origin and inject STAGING_KEY_A and STAGING_KEY_B separately. Use `umask 077` and `node benchmarks/staging.mjs > accepted.csv` in a private evidence directory using the absolute script path. Record the run UUID from stderr. This issues at most one submission per second for A and one every four seconds for B over 30 minutes, with bounded retries using the original key. Every tenth submission is delayed. The generator refuses an ordinary public hostname, follows no redirects and verifies cross-tenant denial. It performs no infrastructure changes.
- Add a minute schedule via [the API](../../docs/API.md) for each synthetic tenant and disable it afterward. Use a separate controlled HTTPS receiver for timeout and transient webhook injection. Test one approved crash and a separate staggered rollout. Schedule a scoped connection disruption only with provider and owner approval. Monitor per-machine CPU, memory, pool acquisition, database lock samples, outage and recovery timestamps, and receiver event counts throughout. Do not terminate arbitrary provider sessions.
- After draining, connect with a read-capable operator for reconciliation, such as the migration owner with a read-only scope for permanent tables. From the evidence directory run `psql -X -v run=RUN_UUID -f /absolute/path/to/ops/staging/reconcile.sql`. Require zero missing UUIDs, zero unexpected rows, no unresolved client outcomes, and completion of both tenants. Investigate dead or unfinished work before reopening ingress. Restore webhook-only policy, remove the canary route after drain and revoke synthetic credentials. Repeat on a fresh isolated dataset before setting objectives.
