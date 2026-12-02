GO ?= go
BIN := ismad
BUILD_DIR := build

.PHONY: all build test vet fmt lint clean linux install-help

all: fmt vet test build

fmt:
	$(GO) fmt ./...

vet:
	$(GO) vet ./...

test:
	$(GO) test ./... -race

build:
	mkdir -p $(BUILD_DIR)
	$(GO) build -trimpath -ldflags="-s -w" -o $(BUILD_DIR)/$(BIN) ./cmd/ismad

# Cross-compile the production binary for RHEL x86_64.
linux:
	mkdir -p $(BUILD_DIR)
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o $(BUILD_DIR)/$(BIN)-linux-amd64 ./cmd/ismad

clean:
	rm -rf $(BUILD_DIR)
