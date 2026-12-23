#!/usr/bin/env bash
# Check the release signing inputs before anything is built: the minisign
# secrets, with a test signature that must verify with the committed public
# key, and the post-quantum ML-DSA-87 key. A release is refused while no
# ML-DSA-87 public key is built into internal/update (trustedMLDSA87Keys in
# signing_key.go) or when RELEASE_MLDSA87_SECRET_KEY is not one of those keys.
# FLEET_RELEASESIGN optionally names a built tools/releasesign (otherwise it is
# built here with go).
set -euo pipefail
umask 077

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="${FLEET_ROOT_DIR:-$(cd "${SCRIPT_DIR}/.." && pwd)}"

: "${MINISIGN_SECRET_KEY:?MINISIGN_SECRET_KEY is required}"
: "${MINISIGN_PASSWORD:?MINISIGN_PASSWORD is required}"
: "${MINISIGN_PUBLIC_KEY:?MINISIGN_PUBLIC_KEY is required}"
: "${RELEASE_MLDSA87_SECRET_KEY:?RELEASE_MLDSA87_SECRET_KEY is required (the ML-DSA-87 release signing key)}"
tmp="$(mktemp -d)"
trap 'rm -rf "${tmp}"' EXIT INT TERM HUP

decode_base64() { if printf YQ==|base64 -d >/dev/null 2>&1; then base64 -d; else base64 -D; fi; }
printf '%s' "${MINISIGN_SECRET_KEY}"|decode_base64 >"${tmp}/minisign.key" 2>/dev/null || { echo "MINISIGN_SECRET_KEY must be valid base64" >&2; exit 1; }
[ -s "${tmp}/minisign.key" ] || { echo "MINISIGN_SECRET_KEY decoded to an empty file" >&2; exit 1; }
mode="$(stat -c '%a' "${tmp}/minisign.key" 2>/dev/null || stat -f '%Lp' "${tmp}/minisign.key")"
[ "${mode}" = 600 ] || { echo "temporary signing key must be mode 0600 (got ${mode})" >&2; exit 1; }
key_payload="$(printf '%s\n' "${MINISIGN_PUBLIC_KEY}" | "${SCRIPT_DIR}/minisign-public-key.sh")" || { echo "MINISIGN_PUBLIC_KEY is not usable (see above)" >&2; exit 1; }
[ "${key_payload}" = "$("${SCRIPT_DIR}/minisign-public-key.sh" <"${ROOT_DIR}/internal/update/signing.pub")" ] || {
  echo "MINISIGN_PUBLIC_KEY is not the key committed in internal/update/signing.pub" >&2; exit 1; }

# Prove that the three minisign values work together, the way GoReleaser uses
# them: a wrong password or another key's public half would otherwise show up
# only after the release is public. minisign's own messages are not printed.
command -v minisign >/dev/null 2>&1 || { echo "minisign is required to test the release key" >&2; exit 1; }
printf 'release key check\n' >"${tmp}/probe"
printf '%s' "${MINISIGN_PASSWORD}" | minisign -Sm "${tmp}/probe" -s "${tmp}/minisign.key" -x "${tmp}/probe.minisig" >/dev/null 2>&1 || {
  echo "MINISIGN_SECRET_KEY could not sign: it is not a minisign key, or MINISIGN_PASSWORD does not unlock it" >&2; exit 1; }
minisign -Vm "${tmp}/probe" -P "${key_payload}" -x "${tmp}/probe.minisig" >/dev/null 2>&1 || {
  echo "MINISIGN_PUBLIC_KEY does not match MINISIGN_SECRET_KEY: clients would reject every signature" >&2; exit 1; }

releasesign="${FLEET_RELEASESIGN:-}"
if [ -z "${releasesign}" ]; then
  command -v go >/dev/null 2>&1 || { echo "go is required to build tools/releasesign (or set FLEET_RELEASESIGN)" >&2; exit 1; }
  (cd "${SCRIPT_DIR}/.." && go build -o "${tmp}/releasesign" ./tools/releasesign) || { echo "could not build tools/releasesign" >&2; exit 1; }
  releasesign="${tmp}/releasesign"
fi
# The key is read from the environment by name, never from the command line.
"${releasesign}" check-key -key-env RELEASE_MLDSA87_SECRET_KEY || {
  echo "RELEASE_MLDSA87_SECRET_KEY is not usable for a release (see above)" >&2; exit 1; }
echo "release environment looks valid"
