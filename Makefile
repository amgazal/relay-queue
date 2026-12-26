.PHONY: build test vet db-up db-down migrate test-schema
PSQL = docker compose exec -T db sh -c 'exec psql -X -v ON_ERROR_STOP=1 -U "$$POSTGRES_USER" -d "$$POSTGRES_DB" "$$@"' sh

build:
	go build -o bin/ ./cmd/...

test:
	go test ./...

vet:
	go vet ./...

db-up:
	docker compose up -d --wait db

db-down:
	docker compose down

migrate: db-up
	docker compose run --rm --no-deps migrate

test-schema: migrate
	$(PSQL) < tests/schema.sql
	docker compose run --rm -T --no-deps -v "$(CURDIR)/tests:/tests:ro" migrate psql -X -f /tests/upgrade.sql

.PHONY: up down logs images demo
up:
	docker compose up --build -d --wait

down:
	docker compose --profile demo down

logs:
	docker compose logs -f api worker

images:
	docker compose --profile demo build

demo:
	docker compose --profile demo up --build -d --wait

.PHONY: test-integration smoke
test-integration:
	@test -n "$$RELAY_TEST_DATABASE_URL" || (echo "Set RELAY_TEST_DATABASE_URL for PostgreSQL integration tests" >&2; exit 1)
	go test -count=1 -race ./...

smoke:
	python3 tests/compose_smoke.py

.PHONY: bench-chaos bench-chaos-full bench-api bench-scale bench-e2e bench-verify bench-clean
bench-chaos:
	python3 benchmarks/run.py chaos --chaos-jobs 200
bench-chaos-full:
	python3 benchmarks/run.py chaos --chaos-jobs 10000
bench-api:
	python3 benchmarks/run.py api
bench-scale:
	python3 benchmarks/run.py scale
bench-e2e:
	python3 benchmarks/run.py sustained
bench-verify:
	python3 benchmarks/verify.py benchmarks/results.json
bench-clean:
	python3 benchmarks/cleanup.py "$(PROJECT)"

.PHONY: studio studio-core studio-logs studio-down studio-seed reports dashboard
dashboard:
	npm --prefix dashboard ci --no-audit --no-fund
	npm --prefix dashboard run build
studio: dashboard
	python3 ops/local/studio.py studio
reports:
	python3 ops/local/studio.py reports
studio-core studio-logs studio-down studio-seed:
	python3 ops/local/studio.py $(@:studio-%=%)

.PHONY: studio-test
# Requires "make studio reports studio-seed" and the Playwright Chromium binary.
studio-test:
	python3 tests/contract.py
	npm --prefix packages/relay-sdk test
	npm --prefix dashboard test

.PHONY: test-clients quickstart
test-clients:
	sh tests/clients.sh
quickstart:
	docker build --target api -t relay:local .
	RELAY_IMAGE=relay:local docker compose -f quickstart.yaml up -d --wait
