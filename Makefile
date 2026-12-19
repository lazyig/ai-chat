GO      ?= go
NPM     ?= npm
BIN     ?= bin/ai-chat
DEVDB_PORT ?= 54329

.PHONY: all web build dev devdb vet test test-integration test-live test-web check clean

all: build

web/node_modules: web/package.json
	cd web && $(NPM) install
	@touch $@

## web: build the SPA into web/dist (embedded by the Go binary)
web: web/node_modules
	cd web && $(NPM) run build

## build: build the frontend and a static server binary
build: web
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags='-s -w' -o $(BIN) ./cmd/server

## devdb: run a throwaway embedded PostgreSQL on :$(DEVDB_PORT) (data in .devdb/)
devdb:
	$(GO) run ./cmd/devdb -port $(DEVDB_PORT)

## dev: Go API on :8080 (mock provider, auth off) + Vite on :5173. Needs a DB:
##      run `make devdb` in another terminal or set DATABASE_URL in .env.
dev: web/node_modules
	@trap 'kill 0' INT TERM EXIT; \
	MOCK_PROVIDER=$${MOCK_PROVIDER:-true} AUTH_DISABLED=$${AUTH_DISABLED:-true} \
	DATABASE_URL=$${DATABASE_URL:-postgres://aichat:aichat@localhost:$(DEVDB_PORT)/aichat?sslmode=disable} \
	$(GO) run ./cmd/server & \
	cd web && $(NPM) run dev

## vet: go vet over every file (the integration and live tags only add files)
vet:
	$(GO) vet -tags integration,live ./...

## test: vet + Go unit tests (race detector)
test: vet
	$(GO) test -race ./...

## test-integration: DB tests and share link HTTP tests (^TestShare) against
##                   embedded PostgreSQL (downloads binaries on first run)
test-integration:
	$(GO) test -race -tags integration -count=1 ./internal/db/...
	$(GO) test -race -tags integration -count=1 -run '^TestShare' ./internal/api/...

## test-live: smoke tests against the real provider APIs (costs a few tokens).
##            Each provider is skipped unless its keys are set (env or .env):
##            ANTHROPIC_API_KEY, GEMINI_API_KEY, AGENT_PLATFORM_API_KEY or
##            AGENT_PLATFORM_PROJECT (+ ADC).
test-live:
	$(GO) test -tags live -count=1 -v -run Live ./internal/provider/...

## check: frontend type check
check: web/node_modules
	cd web && $(NPM) run check

## test-web: frontend unit tests (vitest)
test-web: web/node_modules
	cd web && $(NPM) test

clean:
	rm -rf bin
	find web/dist -mindepth 1 ! -name .gitkeep -delete
