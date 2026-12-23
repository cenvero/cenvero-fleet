#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Check public/ before it is published. Every workflow that deploys Pages runs
# this first: the site serves the installers people pipe to a shell and the
# manifest that controllers and agents follow.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="${FLEET_ROOT_DIR:-$(cd "${SCRIPT_DIR}/.." && pwd)}"
public="${ROOT_DIR}/public"

jq -e '
  (.channels | has("stable") and has("beta") and has("alpha"))
  and (.binaries | type == "object") and (.agent_binaries | type == "object")
  and ((.channels.stable.version // "") | test("^v[0-9]+\\.[0-9]+\\.[0-9]+$"))
  and (.channels.stable.version as $v | .binaries | has($v))
' "${public}/manifest.json" >/dev/null || { echo "public/manifest.json is not a valid release manifest" >&2; exit 1; }
# A signed manifest has both signatures.
if [ -e "${public}/manifest.json.minisig" ] || [ -e "${public}/manifest.json.mldsa87.sig" ]; then
  [ -s "${public}/manifest.json.minisig" ] && [ -s "${public}/manifest.json.mldsa87.sig" ] || {
    echo "public/manifest.json has only one of its two signatures" >&2; exit 1; }
fi
for script in install install.sh uninstall.sh; do sh -n "${public}/${script}"; done
# The installers trust the key that is compiled into the binaries.
FLEET_ROOT_DIR="${ROOT_DIR}" FLEET_MINISIGN_PUBLIC_KEY="$(cat "${ROOT_DIR}/internal/update/signing.pub")" \
  "${SCRIPT_DIR}/validate-signing-assets.sh" >/dev/null
echo "public/ is ready to publish"
