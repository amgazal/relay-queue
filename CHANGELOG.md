# Changelog

## 1.1.0

- **Ready-made images.** `ghcr.io/amgazal/relay` holds the API and the admin tool for Intel and Arm, so trying Relay no longer needs a checkout or a build.
- Errors in the JavaScript client now carry the server's explanation, such as which field was wrong.
- `RelayWorker` prints handler errors unless you pass your own `onError`. Before, a failing handler was silent.
- The API warns at startup when it runs with the public quick start key.
- Built with Go 1.27.5, which fixes GO-2026-7052 in the HTTP/2 code Relay uses. Every push and a weekly run now check Go, npm and container dependencies for known vulnerabilities. The console moved to a patched Vite.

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
