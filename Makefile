GO ?= go
GOFLAGS ?=
# GOCACHE and GOMODCACHE are left to Go: its per-user defaults (see `go env`)
# or whatever the environment or the make command line sets. A fixed shared
# directory such as one under /tmp could be created first, and filled, by
# another local user.

.PHONY: fmt test build tidy scale release-ready

fmt:
	gofmt -w $$(find . -name '*.go' -print)

test:
	$(GO) test ./...

build:
	$(GO) build ./cmd/fleet ./cmd/fleet-agent

tidy:
	$(GO) mod tidy

scale:
	./scripts/run-scale-validation.sh

release-ready:
	./scripts/run-release-readiness.sh
