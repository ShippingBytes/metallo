SHELL := bash

MODULE      := github.com/gianarb/prospect
BIN_DIR     := bin
CMD         := ./cmd/prospectd
BINARY      := $(BIN_DIR)/prospectd

VERSION     := $(shell git describe --tags --dirty --always 2>/dev/null || echo dev)
COMMIT      := $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE        := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS := -X '$(MODULE)/internal/version.Version=$(VERSION)' \
           -X '$(MODULE)/internal/version.Commit=$(COMMIT)' \
           -X '$(MODULE)/internal/version.Date=$(DATE)'

.PHONY: all
all: verify

.PHONY: build
build:
	@mkdir -p $(BIN_DIR)
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) $(CMD)

.PHONY: test
test:
	CGO_ENABLED=1 go test -race ./...

.PHONY: lint
lint:
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run ./...; \
	else \
		echo "golangci-lint not found on PATH; skipping lint (install: https://golangci-lint.run/usage/install/)"; \
	fi

# licenses enforces the allowlist in docs/04-build-vs-reuse.md §2: only
# permissive licenses may be linked in-process. GPL programs invoked as
# separate processes (e.g. iPXE) are out of scope for this check since
# they're not linked into the Go binary.
.PHONY: licenses
licenses:
	go run github.com/google/go-licenses@latest check ./... \
		--allowed_licenses=Apache-2.0,MIT,BSD-2-Clause,BSD-3-Clause,ISC,0BSD \
		--ignore $(MODULE)

.PHONY: verify
verify: build test licenses

# e2e runs the full discovery -> inventory -> API/UI loop against the virtual
# rack (hack/e2e/e2e.sh). It self-provisions the lab + Postgres and tears
# everything down on exit, so it must run inside the nix devShell for qemu,
# sushy-emulator, and postgresql_16.
.PHONY: e2e
e2e:
	nix develop --command hack/e2e/e2e.sh

.PHONY: clean
clean:
	rm -rf $(BIN_DIR)
