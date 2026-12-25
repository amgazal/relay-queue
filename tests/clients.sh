#!/bin/sh
# Run the JavaScript and Python workers against a real API on a fresh schema.
set -eu
cd "$(dirname "$0")/.."
base=${RELAY_TEST_DATABASE_URL:?set RELAY_TEST_DATABASE_URL}
schema="relay_clients_$$"
case $base in *\?*) join='&' ;; *) join='?' ;; esac
export RELAY_DATABASE_URL="$base${join}search_path=$schema"
port=${CLIENT_TEST_PORT:-18087}
work=$(mktemp -d)
psql -X -q -v ON_ERROR_STOP=1 "$base" -c "CREATE SCHEMA $schema"
api=
finish() {
  status=$?
  [ -z "$api" ] || { kill "$api" 2>/dev/null || true; wait "$api" 2>/dev/null || true; }
  psql -X -q "$base" -c "SET client_min_messages=warning; DROP SCHEMA $schema CASCADE" || true
  [ "$status" = 0 ] || cat "$work/api.log" || true
  rm -rf "$work"
  exit "$status"
}
trap finish EXIT INT TERM
go build -o "$work/" ./cmd/relay-api ./cmd/relay-admin
RELAY_AUTO_MIGRATE=true RELAY_API_ADDR="127.0.0.1:$port" RELAY_API_METRICS_ADDR='' "$work/relay-api" >"$work/api.log" 2>&1 &
api=$!
for _ in $(seq 50); do
  if curl -fsS "http://127.0.0.1:$port/readyz" >/dev/null 2>&1; then break; fi
  sleep 0.2
done
"$work/relay-admin" migrate
export RELAY_URL="http://127.0.0.1:$port" RELAY_API_KEY="$("$work/relay-admin" setup clients)"
node --test packages/relay-sdk/integration.js
(cd packages/relay-python && python3 -m unittest tests/test_integration.py)
