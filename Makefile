SHELL := /bin/bash
PY := agent-runtime/.venv/bin/python
PIP := agent-runtime/.venv/bin/pip
TEST_DB_URL ?= postgres://aegis:aegis@localhost:55432/aegis?sslmode=disable

.PHONY: help build run tidy fmt vet lint test test-unit test-python test-ui ui-install ui-build ui-demo test-docker e2e sandbox-image venv clean

help: ## Show available targets
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-16s %s\n", $$1, $$2}'

build: ## Build the control-plane binary into bin/
	go build -o bin/aegisforge ./cmd/aegisforge

run: build ## Run the control plane in dev mode (expects Postgres + agent runtime)
	./bin/aegisforge serve

tidy: ## Tidy Go modules
	go mod tidy

fmt: ## Format Go and Python sources
	gofmt -w $$(find cmd internal migrations -name '*.go')
	$(PY) -m compileall -q agent-runtime/aegis_agent >/dev/null || true

vet: ## Run go vet
	go vet ./...

lint: ## Format check + vet
	test -z "$$(gofmt -l cmd internal migrations)" || (gofmt -l cmd internal migrations; exit 1)
	go vet ./...

venv: ## Create the Python virtualenv with dev dependencies
	python3 -m venv agent-runtime/.venv
	$(PIP) install -q -e 'agent-runtime[dev]'

test-python: ## Run the Python agent runtime tests
	$(PY) -m pytest agent-runtime/tests -q

ui-install: ## Install admin console (web/) dependencies
	cd web && npm ci

ui-build: ## Build the admin console bundle into the Go embed directory
	cd web && npm run build

test-ui: ## Run admin console tests (Vitest + Testing Library)
	cd web && npm test

ui-demo: ## Start a seeded local stack to explore the admin console (Ctrl-C to stop)
	./scripts/ui-demo.sh

test-unit: ## Run Go tests that need neither Postgres nor Docker
	go test ./... -count=1

test: ## Run Go tests (Postgres integration tests run when TEST_DB_URL is reachable)
	@pg_ready=$$(docker exec aegis-pg-test pg_isready -U aegis -d aegis >/dev/null 2>&1 && echo yes || echo no); \
	if [ "$$pg_ready" = yes ]; then \
	  AEGIS_TEST_DATABASE_URL="$(TEST_DB_URL)" go test ./... -count=1; \
	else \
	  echo "Postgres test container 'aegis-pg-test' not running; running unit tests only."; \
	  echo "Start one with: docker run -d --name aegis-pg-test -e POSTGRES_USER=aegis -e POSTGRES_PASSWORD=aegis -e POSTGRES_DB=aegis -p 55432:5432 postgres:16-alpine"; \
	  go test ./... -count=1; \
	fi

test-docker: sandbox-image ## Run the real Docker sandbox integration test
	AEGIS_TEST_DOCKER=1 go test ./internal/sandbox -run TestDockerSandboxLifecycle -count=1 -v

sandbox-image: ## Build the sandbox workspace image
	docker build -t aegisforge/sandbox:local sandbox/

e2e: ## Full local demo: Postgres + Go + Python runtime + Docker sandbox + fake GitHub/model
	./scripts/e2e-local.sh

clean: ## Remove build output and local logs
	rm -rf bin .e2e-logs
