#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# GOCACHE and GOMODCACHE stay Go's per-user defaults unless the caller sets
# them: a fixed directory in the shared /tmp could be created, and filled, by
# another local user first.

cd "${ROOT_DIR}"

pass() {
  printf '  [pass] %s\n' "$1"
}

todo() {
  printf '  [todo] %s\n' "$1"
}

echo "==> Checking release helper script syntax"
# One file per run: bash -n reads only its first argument.
for script in scripts/test-winget-publishing.sh scripts/prepare-winget-submission.sh scripts/submit-winget-release.sh scripts/winget-pr-title.sh scripts/test-winget-manifests.sh scripts/generate-winget-manifests.sh scripts/generate-winget-app-manifests.sh scripts/validate-winget-manifests.sh scripts/test-release-tools.sh scripts/run-scale-validation.sh scripts/sign-release-artifact.sh scripts/sync-signing-key.sh \
  scripts/update-manifest.sh scripts/validate-release-env.sh scripts/validate-release-manifest.sh \
  scripts/validate-signing-assets.sh scripts/release-channel.sh scripts/check-release-environment.sh scripts/minisign-public-key.sh scripts/check-public-site.sh public/install public/install.sh public/uninstall.sh; do
  bash -n "${script}"
done

echo
echo "==> Running full Go test suite"
go test ./...

echo
echo "==> Building controller and agent binaries"
go build ./cmd/fleet ./cmd/fleet-agent

echo
echo "==> Running release tooling smoke test"
./scripts/test-release-tools.sh

echo
echo "==> Running scale validation"
./scripts/run-scale-validation.sh

echo
echo "==> Local validation summary"
pass "release helper syntax checks passed"
pass "Go test suite passed"
pass "controller and agent builds passed"
pass "release tooling smoke test passed"
pass "scale validation passed"

echo
echo "==> Live release setup status"
# The placeholder text also appears in the guards that refuse it, so compare
# the keys themselves.
if FLEET_MINISIGN_PUBLIC_KEY="$(cat internal/update/signing.pub)" ./scripts/validate-signing-assets.sh >/dev/null; then
  pass "minisign public key is synced into installer and updater assets"
else
  todo "sync the real minisign public key into installer and updater assets (scripts/sync-signing-key.sh)"
fi

# A release needs a post-quantum (ML-DSA-87) public key built into the
# updater; without one validate-release-env.sh refuses the release build, so
# readiness fails too.
pq_ready=1
if go run ./tools/releasesign trusted-keys -require >/dev/null 2>&1; then
  pass "an ML-DSA-87 release public key is built into internal/update"
else
  printf '  [fail] %s\n' "no ML-DSA-87 release public key is built in: run 'go run ./tools/releasesign keygen -out <file outside the repo>' and paste the printed line into trustedMLDSA87Keys in internal/update/signing_key.go"
  pq_ready=0
fi

if [[ -z "${MINISIGN_SECRET_KEY:-}" || -z "${MINISIGN_PASSWORD:-}" || -z "${MINISIGN_PUBLIC_KEY:-}" ]]; then
  todo "load the MINISIGN_* values for a live release shell and configure them in GitHub"
else
  pass "MINISIGN_* values are loaded in this shell"
fi

if [[ -z "$(git remote -v)" ]]; then
  todo "configure the real GitHub remote before push or tag validation"
else
  pass "Git remote is configured"
fi

cat <<'EOF'

Next live release steps:
  1. Sync the real minisign public key into the repo assets if placeholders remain.
  2. Embed the ML-DSA-87 release public key (tools/releasesign keygen) if none is built in.
  3. Configure the MINISIGN_* values and RELEASE_MLDSA87_SECRET_KEY in the GitHub release environment.
  4. Configure the real GitHub remote if it is not set.
  5. Push a real version tag and verify Releases, manifest, Pages, installer, and updater end to end.
EOF

if [[ "${pq_ready}" -ne 1 ]]; then
  echo
  echo "NOT READY: no ML-DSA-87 release public key is built in" >&2
  exit 1
fi
