BINARY  := reddit-mcp-go
PKG     := ./cmd/reddit-mcp-go
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -ldflags "-X main.Version=$(VERSION)"

# golangci-lint version — kept in sync with .github/workflows/ci.yml
GOLANGCI_VERSION := v2.12.2

.PHONY: all build test vet fmt fmt-check lint clean

all: build

build:
	go build $(LDFLAGS) -o bin/$(BINARY) $(PKG)

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

fmt-check:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "gofmt needed on:"; echo "$$out"; exit 1; fi

lint:
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run ./...; \
	else \
		echo "golangci-lint not installed (CI pins $(GOLANGCI_VERSION)); running go vet instead"; \
		go vet ./...; \
	fi

clean:
	rm -rf bin
