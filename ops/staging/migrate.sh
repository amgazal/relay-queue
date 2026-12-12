#!/bin/sh
# Supply explicit operator variables for a dedicated, fenced staging database.
set -eu
: "${PGHOST:?}" "${PGUSER:?}" "${PGDATABASE:?}" "${PGPORT:?}" "${PGPASSFILE:?}" "${PGSSLROOTCERT:?}"
root=$(cd "$(dirname "$0")/../.." && pwd)
test -s "$PGPASSFILE" && test -s "$PGSSLROOTCERT" || exit 1
docker run --rm --read-only --user "$(id -u):$(id -g)" \
    -e PGHOST -e PGUSER -e PGDATABASE -e PGPORT -e PGSSLMODE=verify-full \
    -e PGCONNECT_TIMEOUT=10 -e PGPASSFILE=/pass -e PGSSLROOTCERT=/ca \
    -v "$PGPASSFILE:/pass:ro" -v "$PGSSLROOTCERT:/ca:ro" -v "$root/migrations:/migrations:ro" \
    -v "$root/ops:/ops:ro" \
    postgres:17@sha256:97fb53376be3e4fb1a8a61421daa69dcc3bf2fa39bda3259f5245f9a455af1a9 \
    psql -X -w -v ON_ERROR_STOP=1 -c 'SET search_path = relay_data' \
        -f /migrations/apply.psql -f /ops/staging/grants.sql
