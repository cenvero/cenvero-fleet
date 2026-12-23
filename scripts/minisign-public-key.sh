#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Read a minisign public key (the whole key file or only its last line) on stdin
# and print the key line. Anything that is not one is refused: the value is
# compiled into every binary and written into the installers people pipe to a
# shell, so a mis-pasted secret must never get that far.
set -euo pipefail

key="$(awk 'NF{line=$0}END{print line}')"
[ -n "${key}" ] && [ "${key}" != REPLACE_WITH_MINISIGN_PUBLIC_KEY ] || {
  echo "the minisign public key is missing or a placeholder" >&2; exit 1; }
# 42 bytes in base64: "Ed", the 8-byte key id and the 32-byte Ed25519 key.
[[ "${key}" =~ ^RW[QRST][A-Za-z0-9+/]{53}$ ]] || { echo "not a minisign public key" >&2; exit 1; }
printf '%s\n' "${key}"
