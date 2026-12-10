GO ?= go
BIN := ismad
BUILD_DIR := build
PKG := ./...

# -race needs libsynchronization on the Windows dev box (MinGW runtime); on
# Linux that flag is FATAL — gcc fails with "cannot find -lsynchronization".
# Detect the host OS instead of hardcoding the Windows workaround.
ifeq ($(OS),Windows_NT)
CGO_CFLAGS ?= -O2 -g
CGO_LDFLAGS ?= -lsynchronization
else
CGO_CFLAGS ?=
CGO_LDFLAGS ?=
endif

COVER_FILE := coverage.out
# Current total is ~51%; gate sits below it so real regressions fail while
# small refactors do not. Raise it as coverage improves.
COVER_MIN ?= 45

GOLANGCI_VERSION := v2.15.0
GOVULNCHECK_VERSION := v1.10.0
GO_LINUX_VERSION := 1.27.4

# Build provenance injected via -ldflags. Falls back to dev/none/unknown
# outside a git checkout so `go build` alone still works.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w \
	-X main.version=$(VERSION) \
	-X main.commit=$(COMMIT) \
	-X main.buildDate=$(BUILD_DATE)

.PHONY: all ci fmt vet lint docs deps vuln licenses sbom test test-race cover cover-check bench build linux linux-arm64 package release deploy verify-build verify-linux clean help

all: ci

## ci: full gate — what must pass before a commit/merge
ci: fmt vet lint docs deps vuln licenses test-race cover-check build
	@echo "== ci passed =="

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

## docs: zh/en README parity + relative link check
docs:
	@echo "== docs parity =="
	@python3 scripts/check-docs-parity.py

## deps: go.mod/go.sum must already be tidy (tidy must not change anything)
deps:
	@echo "== go mod tidy check =="
	@before=$$(cat go.mod go.sum | md5sum 2>/dev/null || cat go.mod go.sum | md5); \
	$(GO) mod tidy; \
	after=$$(cat go.mod go.sum | md5sum 2>/dev/null || cat go.mod go.sum | md5); \
	if [ "$$before" != "$$after" ]; then \
		echo "go.mod/go.sum were not tidy; 'go mod tidy' changed them. Commit the result."; \
		git --no-pager diff --stat go.mod go.sum 2>/dev/null || true; \
		exit 1; \
	fi

## vuln: call-chain-aware vulnerability scan (skips below Go 1.27.4)
vuln:
	@bash scripts/vuln-check.sh

## licenses: dependency license compliance (blocks copyleft) + CSV inventory
licenses:
	@bash scripts/license-check.sh $(BUILD_DIR)/third-party-licenses.csv

## sbom: CycloneDX SBOM of module dependencies (delivery artifact)
sbom:
	@mkdir -p $(BUILD_DIR)
	$(GO) run github.com/CycloneDX/cyclonedx-gomod/cmd/cyclonedx-gomod@latest mod -json -output $(BUILD_DIR)/sbom.json .
	@echo "sbom: $(BUILD_DIR)/sbom.json"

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
	$(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BIN) ./cmd/ismad

## verify-linux: run the whole suite in a Linux container as a NON-ROOT user.
##
## Two things only reproduce here, never on a Windows dev box:
##   - Unix-only behaviour (signal handling, goroutine teardown timing)
##   - permission errors on system paths (/var/log, /var/lib): the container
##     runs as uid 1000 like a CI runner, so a test that writes outside its
##     temp dir fails here instead of silently passing as root.
verify-linux:
	@echo "== full suite in golang:$(GO_LINUX_VERSION) as uid 1000 =="
	docker run --rm --user 1000:1000 --cpus=2 \
		-e HOME=/tmp -e GOCACHE=/tmp/gocache -e GOMODCACHE=/tmp/gomod -e GOPATH=/tmp/gopath \
		-e GOPROXY=$${GOPROXY:-https://proxy.golang.org,direct} \
		-v "$(CURDIR):/src" -w /src \
		golang:$(GO_LINUX_VERSION) go test -race -v -timeout 10m ./...

## verify-build: binary must be static, stripped, and carry build metadata
verify-build: build
	@bash scripts/verify-build.sh $(BUILD_DIR)/$(BIN) "$(VERSION)"

# Cross-compile the production binary for RHEL x86_64.
linux:
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BIN)-linux-amd64 ./cmd/ismad

linux-arm64:
	@mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(BUILD_DIR)/$(BIN)-linux-arm64 ./cmd/ismad

## package: GoReleaser snapshot — full artifact set + checksums, no publish
package:
	goreleaser release --snapshot --clean

## release: GoReleaser publish — creates/updates the GitHub Release for the current tag
release:
	goreleaser release --clean

## deploy: HOST=root@192.168.1.110  or  HOSTS_FILE=scripts/hosts.txt
##   optional: CONFIG=configs/ismad.yaml CHECKSUM=dist/checksums.txt
##   Idempotent rollout with checksum verification, config pre-flight, cycle
##   check and provenance record. See `python3 scripts/deploy.py --help`.
deploy:
	@test -n "$(HOST)$(HOSTS_FILE)" || { echo "usage: make deploy HOST=root@host | HOSTS_FILE=file"; exit 1; }
	python3 scripts/deploy.py \
		$(if $(HOST),--host "$(HOST)",) \
		$(if $(HOSTS_FILE),--hosts-file "$(HOSTS_FILE)",) \
		$(if $(CONFIG),--config "$(CONFIG)",) \
		$(if $(CHECKSUM),--checksum "$(CHECKSUM)",) \
		$(if $(ALLOW_PUSH_FAILURE),--allow-push-failure,)

clean:
	rm -rf $(BUILD_DIR) $(COVER_FILE)

help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/## //'
