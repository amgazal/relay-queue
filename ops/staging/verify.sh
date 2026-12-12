#!/bin/sh
# Offline release gate after images and module dependencies have been fetched.
set -eu
cd "$(dirname "$0")/../.."
export API_IMAGE=relay-hosted-api:check WORKER_IMAGE=relay-hosted-worker:check
export SECRET_DIR="$PWD/ops/staging" RELAY_QUEUES=notifications
for target in hosted-api hosted-worker operator; do
    image="relay-$target:check"
    docker build --target "$target" -t "$image" .
    test "$(docker image inspect "$image" --format '{{.Config.User}}')" = 65532:65532
    docker image inspect "$image" --format '{{.Id}}'
    if [ "$target" != operator ]; then
        if docker run --rm -e RELAY_ENV=development "$image"; then exit 1; fi
    fi
done
docker compose -f ops/staging/compose.yaml --profile monitor config -q
prom=$(docker compose -f ops/staging/compose.yaml --profile monitor config --images | grep '^prom/prometheus@')
docker run --rm --entrypoint /bin/promtool -v "$PWD/ops/staging:/review:ro" "$prom" check config /review/prometheus.yml
docker run --rm --entrypoint /bin/promtool -v "$PWD/ops/staging:/review:ro" -w /review "$prom" test rules rules.test.yml
python3 benchmarks/runtime.py --release
