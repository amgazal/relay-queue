# Changelog

## 1.3.0

- **Batches.** `POST /v1/jobs/batch` takes up to 500 jobs and saves all of them or none. Sending it again returns the original jobs. In the clients it's `submitMany` and `submit_many`.
- **A backlog no longer slows the queue down.** If PostgreSQL had gathered its statistics while the queue was empty, every claim read the whole backlog. With 5,000 jobs waiting, one job read 4,974 rows, and now reads 5. (Migration 013) [How it was found](docs/BENCHMARKS.md#version-13-a-backlog-that-got-slower-as-it-grew)

**Upgrading:** migration 013 replaces one function and doesn't touch your data. Replace the API and workers together, as before.

## 1.2.0

- **Much shorter waits in a burst.** Every claim and submission used to lock its application's row until the change was on disk, so one application's jobs started in single file. They now share the row unless there's a limit to count against. With 5,000 jobs sent as fast as possible, the median job went from waiting 2.2 seconds to under 20 ms. Limits are still exact. (Migration 012)
- A [benchmark](.github/workflows/benchmark.yml) now runs the first version and the current one on the same machine whenever the queue changes. It's how this was found. Completed jobs per second are still about a third lower than in the first version. [Results](docs/BENCHMARKS.md#version-12-against-the-first-version)

**Upgrading:** migration 012 replaces one function and doesn't touch your data. As with any new migration, processes from an older version report that they aren't ready once it has run, so replace them together.

## 1.1.0

- **Ready-made images.** `ghcr.io/amgazal/relay` holds the API and the admin tool for Intel and Arm, so trying Relay no longer needs a checkout or a build.
- Errors in the JavaScript client now carry the server's explanation, such as which field was wrong.
- `RelayWorker` prints handler errors unless you pass your own `onError`. Before, a failing handler was silent.
- The API warns at startup when it runs with the public quick start key.
- Built with Go 1.27.5, which fixes GO-2026-7052 in the HTTP/2 code Relay uses. Every push and a weekly run now check Go and npm dependencies for known vulnerabilities. The console moved to a patched Vite.

## 1.0.0

- **Remote workers.** Applications can claim, renew, complete and fail their own jobs over HTTP, so handlers live in their own code. [Guide](docs/WORKERS.md)
- `RelayWorker` in the JavaScript SDK, and a Python client with no dependencies.
- Jobs can store a result of up to 64 KB (migration 011).
- `relay-admin migrate` and `RELAY_AUTO_MIGRATE` apply the schema without `psql`. `relay-admin setup` creates an application and its key in one step.
- `quickstart.yaml` runs Relay with one command.
- The API now recovers expired claims itself, so a deployment without the Go worker is complete.
- The console and the sample report app pass automated WCAG 2.2 checks at desktop and phone widths, up to AAA contrast, with 44-pixel controls, visible focus everywhere and no motion.
- Released under the MIT license.

**Changed:** applications can submit any job type, where only built-in types were accepted before. The Go worker now leaves types it doesn't know in the queue instead of failing them.

## Before 1.0

Workflows, wake-ups, job dependencies, per-application limits, recovery, the console and signed webhooks. The records in `docs/PHASE10.md` to `docs/PHASE17.md` cover how each was built and measured.
