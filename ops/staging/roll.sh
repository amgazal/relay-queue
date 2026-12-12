#!/bin/sh
# Invoke with the staging variables exported. Stop on the first unhealthy replacement.
set -eu
cd "$(dirname "$0")"
for replica in worker-a worker-b; do
    docker compose up -d --wait --wait-timeout 90 --no-deps "$replica"
    docker compose exec -T "$replica" /relay-worker ready
done
