#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT_DIR}"

# GOCACHE and GOMODCACHE stay Go's per-user defaults unless the caller sets
# them: a fixed directory in the shared /tmp could be created, and filled, by
# another local user first.

mkdir -p dist

go build -trimpath -ldflags="-s -w -X github.com/cenvero/fleet/internal/version.Version=dev" -o dist/fleet ./cmd/fleet
go build -trimpath -ldflags="-s -w -X github.com/cenvero/fleet/internal/version.Version=dev" -o dist/fleet-agent ./cmd/fleet-agent

echo "Built dist/fleet and dist/fleet-agent"
