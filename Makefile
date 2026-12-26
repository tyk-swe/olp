SHELL := bash
.SHELLFLAGS := -euo pipefail -c
.DEFAULT_GOAL := help
VERSION := $(shell node -p "require('./package.json').version")
LDFLAGS = -X main.Version=$(VERSION)

AIR_VERSION := v1.68.0
SIGNED_DOCUMENTS = internal/providers/catalog/catalog.json internal/plugins/index/index.json
GOFMT_PATHS = \
	cmd guardrails inference internal management plugin \
	tests/e2e tests/fidelity tests/fixtures/*.go tests/fixtures/fidelity tests/harness tests/integration tests/qualification

.PHONY: \
	help setup hooks dev dev-stop dev-reset check check-go check-console check-contracts check-scripts check-dockerfiles lint fmt-check mod-tidy-check vet \
	test test-unit test-unit-go test-unit-console test-unit-scripts test-integration test-e2e test-e2e-api test-e2e-browser \
	test-fuzz qualify-code \
	api build build-go build-runner catalog catalog-sign fmt trim-go-cache

setup api check-go check-contracts mod-tidy-check vet lint build-go build-runner catalog \
	test-unit-go test-integration test-e2e test-e2e-api test-e2e-browser \
	test-fuzz qualify-code: | trim-go-cache

help:
	@awk 'BEGIN {FS = ":.*## "} /^##@ / {printf "\n%s\n", substr($$0, 5)} /^[a-z0-9-]+:.*## / {printf "  %-18s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

##@ Everyday commands
setup: ## Install dependencies, local watcher, and Git hooks, then generate contracts
	@for tool in go node pnpm; do command -v "$$tool" >/dev/null || { printf 'Install %s, then rerun make setup\n' "$$tool" >&2; exit 1; }; done
	go mod download
	pnpm install --frozen-lockfile
	GOBIN="$(CURDIR)/.local/bin" go install github.com/air-verse/air@$(AIR_VERSION)
	pnpm --dir console exec playwright install chromium
	$(MAKE) hooks
	$(MAKE) api

dev: ## Start services, automatically reloaded Go, and Vite
	./scripts/dev.sh

check: ## Check contracts, Go, console, scripts, and unit tests without rewriting source
	$(MAKE) check-contracts
	$(MAKE) check-go
	$(MAKE) check-console
	$(MAKE) check-scripts
	$(MAKE) test-unit

api: ## Regenerate tracked contracts and ignored console types
	./scripts/api.sh
	pnpm --dir console api:generate

fmt: ## Format Go, console, and root script source
	@command -v go >/dev/null 2>&1 || { printf 'Install go, then rerun make fmt\n' >&2; exit 1; }
	@goroot="$$(go env GOROOT)" && test -n "$$goroot" || { printf 'Failed to resolve GOROOT from go env GOROOT\n' >&2; exit 1; }; \
		gofmt="$$goroot/bin/gofmt"; \
		test -x "$$gofmt" || { printf 'Could not find executable gofmt at %s\n' "$$gofmt" >&2; exit 1; }; \
		"$$gofmt" -w $(GOFMT_PATHS)
	pnpm --dir console format
	@test -x ./console/node_modules/.bin/prettier || { printf 'Install workspace dependencies with make setup (or pnpm install --frozen-lockfile), then rerun make fmt\n' >&2; exit 1; }
	find scripts -type f -name '*.mjs' -exec ./console/node_modules/.bin/prettier --config console/prettier.config.js --write -- {} +

build: ## Build the native Go binary, provider runner and static console from prepared contracts
	$(MAKE) build-go build-runner
	pnpm --dir console api:generate
	pnpm --dir console build

##@ Focused checks
check-go: ## Check indexed plugins, Go module tidiness, formatting, vet, and static analysis
	@modules=$$(mktemp -d); trap 'rm -rf -- "$$modules"' EXIT; go run ./cmd/pluginindex check "$$modules"
	$(MAKE) mod-tidy-check fmt-check vet lint

check-console: ## Prepare console types and check formatting, types, and lint
	pnpm --dir console api:generate
	pnpm --dir console format:check
	pnpm --dir console check

check-contracts: ## Check all tracked generated contracts without rewriting them
	./scripts/check-contracts.sh

check-scripts: ## Check shell and Node.js scripts under scripts/ and .githooks/
	@command -v shellcheck >/dev/null || { printf 'Install shellcheck, then rerun make check-scripts\n' >&2; exit 1; }
	@test -x ./console/node_modules/.bin/prettier && test -x ./console/node_modules/.bin/eslint || { printf 'Install workspace dependencies with make setup (or pnpm install --frozen-lockfile), then rerun make check-scripts\n' >&2; exit 1; }
	find scripts .githooks -type f \( -path 'scripts/*.sh' -o -path '.githooks/*' \) -exec shellcheck -x -- {} +
	find scripts -type f -name '*.mjs' -exec ./console/node_modules/.bin/prettier --config console/prettier.config.js --check -- {} +
	find scripts -type f -name '*.mjs' -exec ./console/node_modules/.bin/eslint --config console/eslint.config.mjs --max-warnings=0 -- {} +

check-dockerfiles: ## Lint Dockerfiles with hadolint and verify BuildKit syntax
	./scripts/check-dockerfiles.sh

mod-tidy-check: ## Check go.mod and go.sum tidiness without modifying files
	go mod tidy -diff

fmt-check: ## Check Go formatting without modifying files
	@command -v go >/dev/null 2>&1 || { printf 'Install go, then rerun make fmt-check\n' >&2; exit 1; }
	@goroot="$$(go env GOROOT)" && test -n "$$goroot" || { printf 'Failed to resolve GOROOT from go env GOROOT\n' >&2; exit 1; }; \
		gofmt="$$goroot/bin/gofmt"; \
		test -x "$$gofmt" || { printf 'Could not find executable gofmt at %s\n' "$$gofmt" >&2; exit 1; }; \
		bad="$$("$$gofmt" -l $(GOFMT_PATHS))"; \
		test -z "$$bad" || { printf '%s\n' "$$bad"; exit 1; }

vet: ## Run go vet across all Go packages and build tags
	go vet -tags integration,e2e,qualification ./...

lint: ## Run golangci-lint
	./scripts/check-lint.sh

##@ Tests
test: ## Run every tier, cheapest first
	$(MAKE) test-unit
	./scripts/test-all.sh

test-unit: ## Run all unit suites at once
	$(MAKE) -j3 --output-sync=target test-unit-go test-unit-console test-unit-scripts

test-unit-go: ## Run Go tests in the default build
	go test -mod=readonly -count=1 -shuffle=on -vet=off -timeout=10m ./...

test-unit-console: ## Run the console unit tests
	pnpm --dir console api:generate
	pnpm --dir console test --project unit --project svelte

test-unit-scripts: ## Run Node.js unit tests for repository scripts
	node --test scripts/*.test.mjs

test-integration: ## Run Go code against real PostgreSQL and Valkey
	./scripts/test-integration.sh

test-e2e: ## Run both end to end suites
	./scripts/test-e2e.sh all

test-e2e-api: ## Drive the olp binary over HTTP
	./scripts/test-e2e.sh api

test-e2e-browser: ## Drive the built console in Chromium
	./scripts/test-e2e.sh browser

test-fuzz: ## Fuzz each Go target for FUZZTIME (default 10s)
	./scripts/test-fuzz.sh

qualify-code: ## Run the code mode fixture qualification lanes in disposable containers
	./scripts/qualification.sh

##@ Services and maintenance
hooks: ## Configure Git to use the repository's versioned hooks
	@if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then git config core.hooksPath .githooks; fi

trim-go-cache: ## Trim old local Go build outputs toward 20 GiB at most once an hour
	@./scripts/trim-go-cache.sh "$$(go env GOCACHE)" 20GiB || echo 'Warning, could not trim the Go build cache' >&2

dev-stop: ## Stop this checkout's development containers and preserve data
	source scripts/dev-env.sh && docker compose -f deploy/compose.dev.yaml stop

dev-reset: ## Delete this checkout's development containers and data after stopping make dev
	source scripts/dev-env.sh && docker compose -f deploy/compose.dev.yaml down --volumes

build-go: ## Build the native Go binary from generated contracts
	mkdir -p .local/bin
	CGO_ENABLED=1 go build -mod=readonly -trimpath -ldflags='$(LDFLAGS)' -o .local/bin/olp ./cmd/olp

build-runner: ## Build the optional Linux provider runner
	mkdir -p .local/bin
	CGO_ENABLED=0 go build -mod=readonly -trimpath -o .local/bin/olp-runner ./cmd/olp-runner

catalog: ## Rewrite the reference catalog and plugin index in canonical form
	go run ./cmd/olpsign fmt $(SIGNED_DOCUMENTS)

catalog-sign: catalog ## Sign the reference catalog and plugin index with the development key
	go run ./cmd/olpsign sign -key-id dev-2026a -seed-file internal/platform/signing/devkey/dev-2026a.seed $(SIGNED_DOCUMENTS)
