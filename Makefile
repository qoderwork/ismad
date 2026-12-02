GO ?= go
BIN := ismad
BUILD_DIR := build
PKG := ./...

# -race needs these flags on this Windows dev box; harmless on Linux.
CGO_CFLAGS ?= -O2 -g
CGO_LDFLAGS ?= -lsynchronization

COVER_FILE := coverage.out
# Current total is ~44%; gate sits below it so real regressions fail while
# small refactors do not. Raise it as coverage improves.
COVER_MIN ?= 40

GOLANGCI_VERSION := v2.15.0

.PHONY: all ci fmt vet lint docs test test-race cover cover-check bench build linux linux-arm64 clean help

all: ci

## ci: full gate — what must pass before a commit/merge
ci: fmt vet lint docs test-race cover-check build
	@echo "== ci passed =="

## docs: zh/en README parity + relative link check
docs:
	@echo "== docs parity =="
	@python3 scripts/check-docs-parity.py

fmt:
	@echo "== gofmt =="
	@test -z "$$(gofmt -l .)" || { echo "gofmt needed on:"; gofmt -l .; exit 1; }

vet:
	@echo "== go vet =="
	$(GO) vet $(PKG)

# Pinned: v2.12.x panics on Go 1.27 stdlib (buildir); keep 2.15.0.
lint:
	@echo "== golangci-lint $(GOLANGCI_VERSION) =="
	$(GO) run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION) run $(PKG)

test:
	@echo "== go test =="
	$(GO) test $(PKG)

test-race:
	@echo "== go test -race =="
	CGO_CFLAGS="$(CGO_CFLAGS)" CGO_LDFLAGS="$(CGO_LDFLAGS)" $(GO) test -race $(PKG)

cover:
	@echo "== coverage =="
	$(GO) test -coverprofile=$(COVER_FILE) $(PKG)
	$(GO) tool cover -func=$(COVER_FILE) | tail -1
	@echo "html report: go tool cover -html=$(COVER_FILE)"

cover-check: cover
	@bash scripts/coverage-gate.sh $(COVER_FILE) $(COVER_MIN)

bench:
	$(GO) test -run '^$$' -bench . -benchmem $(PKG)

build:
	@mkdir -p $(BUILD_DIR)
	$(GO) build -trimpath -ldflags="-s -w" -o $(BUILD_DIR)/$(BIN) ./cmd/ismad

# Cross-compile the production binary for RHEL x86_64.
linux:
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BUILD_DIR)/$(BIN)-linux-amd64 ./cmd/ismad

linux-arm64:
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BUILD_DIR)/$(BIN)-linux-arm64 ./cmd/ismad

clean:
	rm -rf $(BUILD_DIR) $(COVER_FILE)

help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/## //'
