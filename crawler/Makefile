# Energy crawler — build, test and end-to-end targets.
#
# CGO_ENABLED=0 everywhere is not incidental: the state store uses
# modernc.org/sqlite precisely so the whole tree cross-compiles to Lambda arm64
# without a build container, and a cgo dependency creeping in would break the
# deploy long before it broke anything else.

SHELL := /usr/bin/env bash
export CGO_ENABLED := 0

GO      ?= go
BIN_DIR ?= bin
E2E_DIR ?= .e2e

.DEFAULT_GOAL := check

.PHONY: help
help: ## List the available targets
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) \
		| awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-14s\033[0m %s\n", $$1, $$2}'

.PHONY: build
build: ## Build every binary into $(BIN_DIR)
	$(GO) build -o $(BIN_DIR)/crawlctl ./cmd/crawlctl
	$(GO) build -o $(BIN_DIR)/lambda-worker ./cmd/lambda-worker

.PHONY: vet
vet: ## Run go vet over the whole module
	$(GO) build ./...
	$(GO) vet ./...

.PHONY: test
test: ## Run the unit tests
	$(GO) test ./...

.PHONY: race
race: ## Run the tests under the race detector
	$(GO) test -race ./...

.PHONY: check
check: vet test ## Build, vet and test — the pre-commit gate

.PHONY: lambda
lambda: ## Cross-compile the Lambda deployment artifact (arm64, provided.al2023)
	GOOS=linux GOARCH=arm64 $(GO) build -o $(BIN_DIR)/bootstrap ./cmd/lambda-worker
	@file $(BIN_DIR)/bootstrap || true

.PHONY: e2e
e2e: ## Offline end-to-end run: seed, drain, assert records on disk, print a summary
	@E2E_DIR=$(abspath $(E2E_DIR)) ./scripts/e2e.sh

.PHONY: e2e-test
e2e-test: ## The same proof as a Go test, for CI
	$(GO) test -race -run TestEndToEnd -v ./cmd/crawlctl/

.PHONY: clean
clean: ## Remove build output and the e2e workspace
	rm -rf $(BIN_DIR) $(E2E_DIR)
