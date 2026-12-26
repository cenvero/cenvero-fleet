#!/usr/bin/env bash
# Validate public/manifest.json for FLEET_VERSION against the release in
# dist/: every archive's minisign signature is verified with the committed
# internal/update/signing.pub (not only its plaintext trusted comment) and its
# ML-DSA-87 signature with the keys built into internal/update
# (tools/releasesign), the manifest entries match the archives, the channel
# points at the release, and the manifest itself carries both signatures and
# is inside its validity window. There is no unverified mode.
#
#   validate-release-manifest.sh              release manifest and artifacts
#   validate-release-manifest.sh --app        the same for the desktop app
#                                              FLEET_VERSION in dist/
#   validate-release-manifest.sh --manifest-only
#                                              only the manifest signature and
#                                              validity window (re-sign job)
#
# FLEET_MINISIGN_PUBLIC_KEY, when set, must be the committed key.
# FLEET_RELEASESIGN optionally names a built tools/releasesign (otherwise it is
# built here with go).
# FLEET_MANIFEST_NOW (seconds since the epoch) overrides the clock for tests.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="${FLEET_ROOT_DIR:-$(cd "${SCRIPT_DIR}/.." && pwd)}"
MANIFEST_PATH="${ROOT_DIR}/public/manifest.json"
MINISIG_PATH="${MANIFEST_PATH}.minisig"
PQSIG_PATH="${MANIFEST_PATH}.mldsa87.sig"
PUBLIC_KEY_FILE="${ROOT_DIR}/internal/update/signing.pub"
DIST_DIR="${FLEET_DIST_DIR:-${ROOT_DIR}/dist}"
ARTIFACTS_PATH="${DIST_DIR}/artifacts.json"
EXPECTED_TARGETS=(darwin-amd64 darwin-arm64 linux-amd64 linux-arm64 linux-armv7 windows-amd64 windows-arm64)
MANIFEST_COMMENT="cenvero-fleet manifest"
MAX_LIFETIME_DAYS=90

mode=release
case "${1:-}" in
  "") ;;
  --app) mode=app ;;
  --manifest-only) mode=manifest ;;
  *) echo "usage: $0 [--app|--manifest-only]" >&2; exit 2 ;;
esac

command -v jq >/dev/null 2>&1 || { echo "jq is required" >&2; exit 1; }
command -v minisign >/dev/null 2>&1 || { echo "minisign is required: signatures are always verified" >&2; exit 1; }
[ -f "${MANIFEST_PATH}" ] || { echo "manifest missing: ${MANIFEST_PATH}" >&2; exit 1; }
[ -f "${PUBLIC_KEY_FILE}" ] || { echo "committed minisign public key missing: ${PUBLIC_KEY_FILE}" >&2; exit 1; }
committed_payload="$(awk 'NF{line=$0}END{print line}' "${PUBLIC_KEY_FILE}")"
[ -n "${committed_payload}" ] && [ "${committed_payload}" != REPLACE_WITH_MINISIGN_PUBLIC_KEY ] || {
  echo "the committed minisign public key is missing or a placeholder" >&2; exit 1; }
if [ -n "${FLEET_MINISIGN_PUBLIC_KEY:-}" ]; then
  env_payload="$(printf '%s\n' "${FLEET_MINISIGN_PUBLIC_KEY}" | awk 'NF{line=$0}END{print line}')"
  [ "${env_payload}" = "${committed_payload}" ] || {
    echo "FLEET_MINISIGN_PUBLIC_KEY is not the committed key in ${PUBLIC_KEY_FILE}" >&2; exit 1; }
fi
now="${FLEET_MANIFEST_NOW:-$(date -u +%s)}"
[[ "${now}" =~ ^[0-9]+$ ]] || { echo "FLEET_MANIFEST_NOW must be seconds since the epoch" >&2; exit 1; }

releasesign="${FLEET_RELEASESIGN:-}"
if [ -z "${releasesign}" ]; then
  command -v go >/dev/null 2>&1 || { echo "go is required to build tools/releasesign (or set FLEET_RELEASESIGN)" >&2; exit 1; }
  build_dir="$(mktemp -d)"
  trap 'rm -rf "${build_dir}"' EXIT INT TERM
  (cd "${SCRIPT_DIR}/.." && go build -o "${build_dir}/releasesign" ./tools/releasesign) || { echo "could not build tools/releasesign" >&2; exit 1; }
  releasesign="${build_dir}/releasesign"
fi

# The manifest: signed by the committed key, with the manifest trusted
# comment, a positive sequence and a validity window that includes now.
[ -s "${MINISIG_PATH}" ] || { echo "manifest signature missing: ${MINISIG_PATH}" >&2; exit 1; }
minisign -V -p "${PUBLIC_KEY_FILE}" -m "${MANIFEST_PATH}" -x "${MINISIG_PATH}" >/dev/null 2>&1 || {
  echo "manifest signature does not verify with the committed key" >&2; exit 1; }
[ "$(sed -n '3s/^trusted comment: //p' "${MINISIG_PATH}")" = "${MANIFEST_COMMENT}" ] || {
  echo "manifest signature trusted comment is not \"${MANIFEST_COMMENT}\"" >&2; exit 1; }
[ -s "${PQSIG_PATH}" ] || { echo "manifest ML-DSA-87 signature missing: ${PQSIG_PATH}" >&2; exit 1; }
"${releasesign}" verify -purpose release-manifest -name manifest.json -sig "${PQSIG_PATH}" "${MANIFEST_PATH}" >/dev/null || {
  echo "manifest ML-DSA-87 signature does not verify with a built-in key" >&2; exit 1; }
jq -e --argjson now "${now}" --argjson max "$((MAX_LIFETIME_DAYS * 86400))" '
  (.sequence | type == "number" and . >= 1 and . == floor)
  and ((.issued_at | fromdateiso8601) as $i | (.expires_at | fromdateiso8601) as $e
       | $e > $i and $e > $now and ($e - $i) <= $max)
' "${MANIFEST_PATH}" >/dev/null 2>&1 || {
  echo "manifest validity window is missing, expired or longer than ${MAX_LIFETIME_DAYS} days (or sequence is invalid)" >&2; exit 1; }
jq -e '[.channels.stable.version, .app_channels.stable.version] | map(. // "" | test("-")) | any | not' "${MANIFEST_PATH}" >/dev/null || {
  echo "the stable channel points at a pre-release" >&2; exit 1; }

if [ "${mode}" = manifest ]; then
  echo "manifest signatures (minisign and ML-DSA-87) and validity window verified (sequence $(jq -r .sequence "${MANIFEST_PATH}"), expires $(jq -r .expires_at "${MANIFEST_PATH}"))"
  exit 0
fi

: "${FLEET_VERSION:?FLEET_VERSION is required}"
: "${FLEET_REPOSITORY:?FLEET_REPOSITORY is required}"
[ "${mode}" = app ] || [ -f "${ARTIFACTS_PATH}" ] || { echo "artifacts.json missing: ${ARTIFACTS_PATH}" >&2; exit 1; }
channel="$("${SCRIPT_DIR}/release-channel.sh" "${FLEET_VERSION}")" || { echo "${FLEET_VERSION} does not map to a channel" >&2; exit 1; }
channels=channels; [ "${mode}" = app ] && channels=app_channels
jq -e --arg k "${channels}" --arg c "${channel}" --arg v "${FLEET_VERSION}" '.[$k][$c].version == $v' "${MANIFEST_PATH}" >/dev/null || {
  echo "the ${channel} channel does not point at ${FLEET_VERSION}" >&2; exit 1; }

resolve_artifact_path() {
  local raw="$1"
  for candidate in "${raw}" "${ROOT_DIR}/${raw}" "${DIST_DIR}/$(basename "${raw}")"; do
    [ -f "${candidate}" ] && { printf '%s\n' "${candidate}"; return 0; }
  done
  return 1
}
sha256_file() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"|awk '{print $1}'; else shasum -a 256 "$1"|awk '{print $1}'; fi; }

# check_entry BINARY TARGET NAME PATH MANIFEST_KEY TAG: both signatures of the
# archive are good and the manifest says of it what is true.
check_entry() {
  local binary="$1" target="$2" name="$3" artifact_path="$4" manifest_key="$5" tag="$6"
  local signature_path pq_signature_path sha256 size url trusted
  signature_path="${artifact_path}.minisig"; [ -s "${signature_path}" ] || { echo "signature missing for ${name}" >&2; exit 1; }
  minisign -V -p "${PUBLIC_KEY_FILE}" -m "${artifact_path}" -x "${signature_path}" >/dev/null 2>&1 || {
    echo "signature verification failed for ${name}" >&2; exit 1; }
  pq_signature_path="${artifact_path}.mldsa87.sig"; [ -s "${pq_signature_path}" ] || { echo "ML-DSA-87 signature missing for ${name}" >&2; exit 1; }
  "${releasesign}" verify -purpose release-archive -name "${name}" -sig "${pq_signature_path}" "${artifact_path}" >/dev/null || {
    echo "ML-DSA-87 signature verification failed for ${name}" >&2; exit 1; }
  sha256="$(sha256_file "${artifact_path}")"; size="$(wc -c <"${artifact_path}"|tr -d '[:space:]')"
  url="https://github.com/${FLEET_REPOSITORY}/releases/download/${tag}/${name}"
  trusted="$(sed -n '3s/^trusted comment: //p' "${signature_path}")"
  [ "${trusted}" = "cenvero-fleet ${binary} ${FLEET_VERSION} ${target}" ] || { echo "trusted comment mismatch for ${name}" >&2; exit 1; }
  jq -e --arg k "${manifest_key}" --arg v "${FLEET_VERSION}" --arg t "${target}" --arg u "${url}" --arg h "${sha256}" --arg s "${url}.minisig" --arg q "${url}.mldsa87.sig" --argjson z "${size}" '
    .[$k][$v][$t].url==$u and .[$k][$v][$t].sha256==$h and .[$k][$v][$t].signature_url==$s and .[$k][$v][$t].mldsa87_signature_url==$q and .[$k][$v][$t].size==$z
  ' "${MANIFEST_PATH}" >/dev/null || { echo "manifest entry mismatch for ${name}" >&2; exit 1; }
}

if [ "${mode}" = app ]; then
  for target in darwin-universal windows-amd64 windows-arm64; do
    name="fleet-app_${FLEET_VERSION#v}_${target/-/_}.zip"
    [ -f "${DIST_DIR}/${name}" ] || { echo "incomplete app release: missing ${name}" >&2; exit 1; }
    check_entry fleet-app "${target}" "${name}" "${DIST_DIR}/${name}" apps "app-${FLEET_VERSION}"
  done
  echo "the manifest is signed (minisign and ML-DSA-87), current, and matches the three verified archives of the app"
  exit 0
fi

# A list, not an associative array: macOS's own bash is 3.2.
seen=" "
validated=0
while IFS= read -r artifact; do
  binary="$(jq -r '.binary' <<<"${artifact}")"; name="$(jq -r '.name' <<<"${artifact}")"; path="$(jq -r '.path' <<<"${artifact}")"
  goos="$(jq -r '.goos' <<<"${artifact}")"; goarch="$(jq -r '.goarch' <<<"${artifact}")"; goarm="$(jq -r '.goarm' <<<"${artifact}")"
  [[ "${binary}" == fleet || "${binary}" == fleet-agent ]] || continue
  manifest_key=binaries; [ "${binary}" = fleet-agent ] && manifest_key=agent_binaries
  if [ "${goarch}" = arm ]; then [ "${goarm}" = 7 ] || exit 1; target="${goos}-armv7"; else target="${goos}-${goarch}"; fi
  key="${binary}:${target}"; [[ "${seen}" != *" ${key} "* ]] || { echo "duplicate ${key}" >&2; exit 1; }; seen="${seen}${key} "
  artifact_path="$(resolve_artifact_path "${path}")" || { echo "artifact path missing: ${path}" >&2; exit 1; }
  check_entry "${binary}" "${target}" "${name}" "${artifact_path}" "${manifest_key}" "${FLEET_VERSION}"
  validated=$((validated+1))
done < <(jq -c '.[] | select(.type=="Archive" or .type=="Zip") | ((.extra.Binary // (.extra.Binaries[0] // ""))|sub("\\.exe$";"")) as $bin | select($bin=="fleet" or $bin=="fleet-agent") | {binary:$bin,name:.name,path:.path,goos:.goos,goarch:.goarch,goarm:(.goarm // "")}' "${ARTIFACTS_PATH}")

for binary in fleet fleet-agent; do for target in "${EXPECTED_TARGETS[@]}"; do
  [[ "${seen}" == *" ${binary}:${target} "* ]] || { echo "incomplete release matrix: missing ${binary} ${target}" >&2; exit 1; }
done; done
[ "${validated}" -eq 14 ] || { echo "expected 14 release artifacts, validated ${validated}" >&2; exit 1; }

echo "release manifest is signed (minisign and ML-DSA-87), current, and matches the verified 14-artifact matrix"
