# QueryBridge developer commands. All targets are local; nothing is published.
.DEFAULT_GOAL := help
SHELL := /usr/bin/env bash

.PHONY: help check check-fast integration bench eval fmt test build run migrate dev-keys up down reset-db seed sdk-check playground playground-setup playground-e2e demo-domains rehearsal

help: ## List targets
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-16s %s\n", $$1, $$2}'

check: ## Static analysis, unit tests, builds, compose validation, vuln scans
	scripts/check.sh

check-fast: ## Same as check without network vulnerability scans
	scripts/check.sh --skip-vuln

integration: ## Disposable Compose env: seed, DB, gateway and SDK integration tests
	scripts/integration.sh

bench: ## Benchmarks and failure tests on a disposable database (about 50 minutes)
	scripts/bench.sh

eval: ## Disposable database: evaluation without a model (docs/evaluation.md)
	scripts/eval.sh

fmt: ## Format Go and SDK sources
	gofmt -w cmd examples internal pkg test
	cd sdk/typescript && npm run format
	cd playground && npm run format

test: ## Go unit tests with race detector
	go test -race -count=1 ./...

build: ## Build the gateway and the MCP server into bin/
	go build -trimpath -o bin/ ./cmd/querybridge ./cmd/querybridge-mcp

LOCAL_META_DSN = postgres://qb_meta:$${QB_DEV_META_PASSWORD:-qb_dev_only_meta}@127.0.0.1:$${QB_FIXTURE_DB_PORT:-55432}/querybridge_meta?sslmode=disable

run: dev-keys migrate ## Run gateway on the host (fake engine) against the local fixture DB (make up first)
	QB_METADATA_DATABASE_URL="$(LOCAL_META_DSN)" QB_API_KEYS_FILE=.local/api-keys.json QB_ENGINE=fake \
	  go run ./cmd/querybridge

migrate: ## Apply metadata migrations to the local fixture DB
	QB_METADATA_DATABASE_URL="$(LOCAL_META_DSN)" go run ./cmd/querybridge migrate

dev-keys: ## Create the local dev API key once (.local/dev-api-key)
	scripts/dev-keys.sh

up: dev-keys ## Start local fixture DB, run migrations, start gateway (fake engine)
	docker compose up -d --build --wait

down: ## Stop local containers (keeps data volume)
	docker compose down

reset-db: ## Destroy local data volume and re-initialise from fixtures
	docker compose down -v
	docker compose up -d --wait fixture-db

seed: ## Re-seed shop_fixture in the running local env and verify
	scripts/seed.sh

sdk-check: ## SDK lint, typecheck, tests
	cd sdk/typescript && npm ci --ignore-scripts && npm run check

playground/node_modules: playground/package-lock.json sdk/typescript/package-lock.json
	cd sdk/typescript && npm ci --ignore-scripts && npm run build
	cd playground && npm ci --ignore-scripts
	touch $@

playground-setup: playground/node_modules ## Register the playground's demo datasource (make up first)
	cd playground && npm run setup

playground: playground-setup ## Start the playground on http://127.0.0.1:3000 (make up first)
	cd playground && npm run build && npm start

demo-domains: dev-keys build ## PostgreSQL, EFL and Kubernetes (stand-in) through the MCP server (make up first)
	QB_API_KEY="$$(cat .local/dev-api-key)" QB_API_KEYS_FILE=.local/api-keys.json QB_METADATA_DATABASE_URL="$(LOCAL_META_DSN)" \
	QB_DSN_ALPHA_OUTFITTERS__SHOP="postgres://qb_readonly:$${QB_DEV_READONLY_PASSWORD:-qb_dev_only_readonly}@127.0.0.1:$${QB_FIXTURE_DB_PORT:-55432}/shop_fixture?sslmode=disable" \
	  go run ./examples/domains

rehearsal: ## Release rehearsal: image, install, backup, restore, upgrade, rollback
	scripts/rehearsal.sh

playground-e2e: ## Browser tests of the playground against a stub and a disposable gateway
	scripts/playground-e2e.sh
