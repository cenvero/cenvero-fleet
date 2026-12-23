#!/usr/bin/env bash
# Write the minisign public key in FLEET_MINISIGN_PUBLIC_KEY into every place
# that trusts it: public/signing.pub, the copy built into the binaries
# (internal/update/signing.pub) and both installers.
#
# Replacing a real key that is already committed changes what every client
# trusts, so it needs FLEET_ROTATE_MINISIGN_KEY=1. The release workflow never
# sets that: there, a different key is a wrong secret.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="${FLEET_ROOT_DIR:-$(cd "${SCRIPT_DIR}/.." && pwd)}"
PUBLIC_KEY_FILE="${ROOT_DIR}/public/signing.pub"
EMBEDDED_KEY_FILE="${ROOT_DIR}/internal/update/signing.pub"
INSTALL_SH="${ROOT_DIR}/public/install.sh"
INSTALL_PS1="${ROOT_DIR}/public/install.ps1"
: "${FLEET_MINISIGN_PUBLIC_KEY:?FLEET_MINISIGN_PUBLIC_KEY is required}"

read_key() { "${SCRIPT_DIR}/minisign-public-key.sh"; }
key_payload="$(printf '%s\n' "${FLEET_MINISIGN_PUBLIC_KEY}" | read_key)"

for file in "${PUBLIC_KEY_FILE}" "${EMBEDDED_KEY_FILE}"; do
  committed="$(read_key <"${file}" 2>/dev/null || true)"
  [ "${committed}" != "${key_payload}" ] || continue
  if [ -n "${committed}" ] && [ "${FLEET_ROTATE_MINISIGN_KEY:-}" != 1 ]; then
    echo "FLEET_MINISIGN_PUBLIC_KEY is not the key committed in ${file}; set FLEET_ROTATE_MINISIGN_KEY=1 only to replace the release key on purpose" >&2
    exit 1
  fi
done
for file in "${PUBLIC_KEY_FILE}" "${EMBEDDED_KEY_FILE}"; do
  [ "$(read_key <"${file}" 2>/dev/null || true)" != "${key_payload}" ] || continue
  printf 'untrusted comment: minisign public key\n%s\n' "${key_payload}" >"${file}"
  chmod 0644 "${file}"
done

# The key is base64 (checked above), so it needs no quoting in either script.
tmp="$(mktemp)"; trap 'rm -f "${tmp}"' EXIT INT TERM
awk -v payload="${key_payload}" '/^MINISIGN_PUBKEY=/{print "MINISIGN_PUBKEY='\''" payload "'\''";next}{print}' "${INSTALL_SH}" >"${tmp}"
cat "${tmp}" >"${INSTALL_SH}"; chmod 0755 "${INSTALL_SH}"
awk -v payload="${key_payload}" '/^\$MinisignPublicKey = /{print "$MinisignPublicKey = \"" payload "\"";next}{print}' "${INSTALL_PS1}" >"${tmp}"
cat "${tmp}" >"${INSTALL_PS1}"; chmod 0644 "${INSTALL_PS1}"
rm -f "${tmp}"; trap - EXIT INT TERM
echo "Synced minisign public key into release assets"
