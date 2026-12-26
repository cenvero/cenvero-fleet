#!/usr/bin/env bash
# Generate and sign public/manifest.json.
#
#   update-manifest.sh            publish FLEET_VERSION on FLEET_CHANNEL (release job)
#   update-manifest.sh --app      publish the desktop app FLEET_VERSION (vX.Y.Z of
#                                 the tag app-vX.Y.Z) on FLEET_CHANNEL; nothing
#                                 about fleet itself changes
#   update-manifest.sh --resign   re-sign the current manifest with a new validity
#                                 window and nothing else changed (scheduled job)
#
# Every run stamps issued_at/expires_at (FLEET_MANIFEST_LIFETIME_DAYS, default
# 30) and increments sequence, then signs the manifest twice (hybrid):
#   public/manifest.json.minisig      minisign release key, trusted comment
#                                     "cenvero-fleet manifest"
#   public/manifest.json.mldsa87.sig  ML-DSA-87 release key (tools/releasesign,
#                                     purpose release-manifest)
# Clients refuse an unsigned or expired manifest and one older than a manifest
# they already accepted. Every release archive must carry both signatures too;
# both are verified here and the manifest entry records both URLs.
#
# Signing inputs (required):
#   FLEET_MANIFEST_MINISIGN_KEY_FILE  minisign secret key file, mode 0600 or 0400
#   MINISIGN_PASSWORD                 its password (passed on stdin; may be empty
#                                     for an unencrypted key)
#   FLEET_MANIFEST_MLDSA87_KEY_FILE   ML-DSA-87 private key file, mode 0600 or 0400
#   FLEET_RELEASESIGN                 optional: a built tools/releasesign
#                                     (otherwise built here with go)
# Signatures are checked against the committed internal/update/signing.pub and
# the ML-DSA-87 keys built into internal/update before anything is replaced.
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
APP_TARGETS=(darwin-universal windows-amd64 windows-arm64)
MANIFEST_COMMENT="cenvero-fleet manifest"

mode=release
case "${1:-}" in
  "") ;;
  --app) mode=app ;;
  --resign) mode=resign ;;
  *) echo "usage: $0 [--app|--resign]" >&2; exit 2 ;;
esac

command -v jq >/dev/null 2>&1 || { echo "jq is required" >&2; exit 1; }
command -v minisign >/dev/null 2>&1 || { echo "minisign is required to sign the manifest" >&2; exit 1; }
[ -f "${MANIFEST_PATH}" ] || { echo "manifest not found: ${MANIFEST_PATH}" >&2; exit 1; }
[ -f "${PUBLIC_KEY_FILE}" ] || { echo "committed minisign public key not found: ${PUBLIC_KEY_FILE}" >&2; exit 1; }

lifetime_days="${FLEET_MANIFEST_LIFETIME_DAYS:-30}"
[[ "${lifetime_days}" =~ ^[0-9]+$ ]] && [ "${lifetime_days}" -ge 1 ] && [ "${lifetime_days}" -le 90 ] || {
  echo "FLEET_MANIFEST_LIFETIME_DAYS must be a whole number of days from 1 to 90" >&2; exit 1; }
now="${FLEET_MANIFEST_NOW:-$(date -u +%s)}"
[[ "${now}" =~ ^[0-9]+$ ]] || { echo "FLEET_MANIFEST_NOW must be seconds since the epoch" >&2; exit 1; }

key_file="${FLEET_MANIFEST_MINISIGN_KEY_FILE:-}"
[ -n "${key_file}" ] || { echo "FLEET_MANIFEST_MINISIGN_KEY_FILE is required: the manifest is always signed" >&2; exit 1; }
[ -f "${key_file}" ] || { echo "manifest signing key not found" >&2; exit 1; }
key_mode="$(stat -c '%a' "${key_file}" 2>/dev/null || stat -f '%Lp' "${key_file}")"
[[ "${key_mode}" == 600 || "${key_mode}" == 400 ]] || { echo "refusing manifest signing key with mode ${key_mode}; require 0600 or 0400" >&2; exit 1; }
pq_key_file="${FLEET_MANIFEST_MLDSA87_KEY_FILE:-}"
[ -n "${pq_key_file}" ] || { echo "FLEET_MANIFEST_MLDSA87_KEY_FILE is required: the manifest is always signed with ML-DSA-87 too" >&2; exit 1; }
[ -f "${pq_key_file}" ] || { echo "ML-DSA-87 manifest signing key not found" >&2; exit 1; }
pq_key_mode="$(stat -c '%a' "${pq_key_file}" 2>/dev/null || stat -f '%Lp' "${pq_key_file}")"
[[ "${pq_key_mode}" == 600 || "${pq_key_mode}" == 400 ]] || { echo "refusing ML-DSA-87 signing key with mode ${pq_key_mode}; require 0600 or 0400" >&2; exit 1; }

work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT INT TERM

# The ML-DSA-87 signer and verifier (tools/releasesign, never shipped).
releasesign="${FLEET_RELEASESIGN:-}"
if [ -z "${releasesign}" ]; then
  command -v go >/dev/null 2>&1 || { echo "go is required to build tools/releasesign (or set FLEET_RELEASESIGN)" >&2; exit 1; }
  (cd "${SCRIPT_DIR}/.." && go build -o "${work}/releasesign" ./tools/releasesign) || { echo "could not build tools/releasesign" >&2; exit 1; }
  releasesign="${work}/releasesign"
fi
[ -x "${releasesign}" ] || { echo "releasesign is not executable: ${releasesign}" >&2; exit 1; }

# semver_cmp A B prints -1, 0 or 1 (SemVer 2.0 precedence, build metadata ignored).
semver_cmp() {
  jq -rn --arg a "$1" --arg b "$2" '
    def parts: ltrimstr("v") | split("+")[0] | (index("-")) as $i
      | (if $i == null then [., null] else [.[:$i], .[$i+1:]] end)
      | {core: (.[0] | split(".") | map(tonumber)), pre: (if .[1] == null then null else .[1] | split(".") end)};
    def ident($x; $y): ($x | test("^[0-9]+$")) as $xn | ($y | test("^[0-9]+$")) as $yn
      | if $xn and $yn then (($x | tonumber) - ($y | tonumber)) | (if . < 0 then -1 elif . > 0 then 1 else 0 end)
        elif $xn then -1 elif $yn then 1
        elif $x < $y then -1 elif $x > $y then 1 else 0 end;
    ($a | parts) as $p | ($b | parts) as $q
    | if $p.core != $q.core then (if $p.core < $q.core then -1 else 1 end)
      elif $p.pre == null and $q.pre == null then 0
      elif $p.pre == null then 1
      elif $q.pre == null then -1
      else reduce range(0; ([($p.pre | length), ($q.pre | length)] | max)) as $i (0;
        if . != 0 then .
        elif $i >= ($p.pre | length) then -1
        elif $i >= ($q.pre | length) then 1
        else ident($p.pre[$i]; $q.pre[$i]) end)
      end'
}

# verify_manifest_signature MANIFEST SIGNATURE: minisign signature by the
# committed key with the manifest trusted comment.
verify_manifest_signature() {
  minisign -V -p "${PUBLIC_KEY_FILE}" -m "$1" -x "$2" >/dev/null 2>&1 || return 1
  [ "$(sed -n '3s/^trusted comment: //p' "$2")" = "${MANIFEST_COMMENT}" ]
}

# verify_manifest_pq MANIFEST SIGNATURE: ML-DSA-87 signature by a built-in key.
verify_manifest_pq() {
  "${releasesign}" verify -purpose release-manifest -name manifest.json -sig "$2" "$1" >/dev/null
}

if [ "${mode}" = resign ]; then
  # Re-signing must never launder a manifest nobody signed: the current one
  # must carry a valid signature by the committed key (its expiry may have
  # passed), and only the validity window and sequence change.
  [ -s "${MINISIG_PATH}" ] || { echo "no signed manifest to re-sign: ${MINISIG_PATH} is missing (publish a release first)" >&2; exit 1; }
  verify_manifest_signature "${MANIFEST_PATH}" "${MINISIG_PATH}" || {
    echo "refusing to re-sign: the current manifest's signature does not verify with the committed key" >&2; exit 1; }
  [ -s "${PQSIG_PATH}" ] || { echo "no ML-DSA-87 manifest signature to check: ${PQSIG_PATH} is missing" >&2; exit 1; }
  verify_manifest_pq "${MANIFEST_PATH}" "${PQSIG_PATH}" || {
    echo "refusing to re-sign: the current manifest's ML-DSA-87 signature does not verify with a built-in key" >&2; exit 1; }
  cp "${MANIFEST_PATH}" "${work}/base.json"
  summary="re-signed ${MANIFEST_PATH}"
else
  : "${FLEET_VERSION:?FLEET_VERSION is required}"
  : "${FLEET_CHANNEL:?FLEET_CHANNEL is required}"
  : "${FLEET_RELEASE_DATE:?FLEET_RELEASE_DATE is required}"
  : "${FLEET_RELEASE_NOTES_URL:?FLEET_RELEASE_NOTES_URL is required}"
  FLEET_REPOSITORY="${FLEET_REPOSITORY:-${GITHUB_REPOSITORY:-}}"
  : "${FLEET_REPOSITORY:?FLEET_REPOSITORY is required}"
  [[ "${FLEET_REPOSITORY}" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || { echo "invalid FLEET_REPOSITORY" >&2; exit 1; }
  [ "${mode}" = app ] || [ -f "${ARTIFACTS_PATH}" ] || { echo "artifacts.json not found: ${ARTIFACTS_PATH}" >&2; exit 1; }

  # The channel is the one the shared rule gives this tag (a pre-release can
  # never land on stable), and a channel never moves to an older release.
  expected_channel="$("${SCRIPT_DIR}/release-channel.sh" "${FLEET_VERSION}")" || {
    echo "refusing ${FLEET_VERSION}: not a release tag that maps to a channel" >&2; exit 1; }
  [ "${expected_channel}" = "${FLEET_CHANNEL}" ] || {
    echo "refusing to publish ${FLEET_VERSION} on ${FLEET_CHANNEL}: it belongs on ${expected_channel}" >&2; exit 1; }
  channels=channels; [ "${mode}" = app ] && channels=app_channels
  current="$(jq -r --arg k "${channels}" --arg c "${FLEET_CHANNEL}" '.[$k][$c].version // empty' "${MANIFEST_PATH}")"
  if [ -n "${current}" ]; then
    order="$(semver_cmp "${FLEET_VERSION}" "${current}")" || { echo "cannot compare ${FLEET_VERSION} with ${current}" >&2; exit 1; }
    [ "${order}" -ge 0 ] || {
      echo "refusing to move ${FLEET_CHANNEL} back from ${current} to ${FLEET_VERSION}" >&2; exit 1; }
  fi

  resolve_artifact_path() {
    local raw="$1"
    for candidate in "${raw}" "${ROOT_DIR}/${raw}" "${DIST_DIR}/$(basename "${raw}")"; do
      [ -f "${candidate}" ] && { printf '%s\n' "${candidate}"; return 0; }
    done
    return 1
  }

  sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'
    else shasum -a 256 "$1" | awk '{print $1}'
    fi
  }

  # signed_entry BINARY TARGET NAME PATH DECLARED_CHECKSUM TAG checks the archive's
  # two signatures and prints its manifest entry.
  signed_entry() {
    local binary="$1" target="$2" name="$3" artifact_path="$4" declared="$5" tag="$6"
    local sha256 signature_path trusted pq_signature_path size url
    sha256="$(sha256_file "${artifact_path}")"
    [ "${declared}" = "sha256:${sha256}" ] || { echo "artifact checksum metadata mismatch for ${name}" >&2; return 1; }
    signature_path="${artifact_path}.minisig"
    [ -s "${signature_path}" ] || { echo "mandatory minisign signature missing for ${name}" >&2; return 1; }
    minisign -V -p "${PUBLIC_KEY_FILE}" -m "${artifact_path}" -x "${signature_path}" >/dev/null 2>&1 || {
      echo "minisign signature of ${name} does not verify with the committed key" >&2; return 1; }
    trusted="$(sed -n '3s/^trusted comment: //p' "${signature_path}")"
    [ "${trusted}" = "cenvero-fleet ${binary} ${FLEET_VERSION} ${target}" ] || { echo "signature trusted comment mismatch for ${name}" >&2; return 1; }
    pq_signature_path="${artifact_path}.mldsa87.sig"
    [ -s "${pq_signature_path}" ] || { echo "mandatory ML-DSA-87 signature missing for ${name}" >&2; return 1; }
    "${releasesign}" verify -purpose release-archive -name "${name}" -sig "${pq_signature_path}" "${artifact_path}" >/dev/null || {
      echo "ML-DSA-87 signature of ${name} does not verify with a built-in key" >&2; return 1; }
    size="$(wc -c <"${artifact_path}" | tr -d '[:space:]')"
    url="https://github.com/${FLEET_REPOSITORY}/releases/download/${tag}/${name}"
    jq -cn --arg url "${url}" --arg sha256 "${sha256}" --arg signature_url "${url}.minisig" --arg pq_signature_url "${url}.mldsa87.sig" --argjson size "${size}" \
      '{url:$url,sha256:$sha256,signature_url:$signature_url,mldsa87_signature_url:$pq_signature_url,size:$size}'
  }

  version_no_v="${FLEET_VERSION#v}"
fi

if [ "${mode}" = app ]; then
  # Versions of their own under a tag of their own: app-vX.Y.Z.
  app_entries='{}'
  for target in "${APP_TARGETS[@]}"; do
    name="fleet-app_${version_no_v}_${target/-/_}.zip"
    artifact_path="${DIST_DIR}/${name}"
    [ -f "${artifact_path}" ] || { echo "incomplete app release: missing ${name}" >&2; exit 1; }
    info="$(signed_entry fleet-app "${target}" "${name}" "${artifact_path}" "sha256:$(sha256_file "${artifact_path}")" "app-${FLEET_VERSION}")"
    app_entries="$(jq -cn --argjson c "${app_entries}" --arg t "${target}" --argjson i "${info}" '$c+{($t):$i}')"
  done
  # An app only ever goes to the newest version, so older ones are dropped.
  jq --arg channel "${FLEET_CHANNEL}" --arg version "${FLEET_VERSION}" --arg release_date "${FLEET_RELEASE_DATE}" \
    --arg release_notes "${FLEET_RELEASE_NOTES_URL}" --argjson apps "${app_entries}" '
    .app_channels[$channel]={version:$version,release_date:$release_date,release_notes_url:$release_notes}
    | .apps[$version]=$apps
    | ([.app_channels[].version]|unique) as $active
    | .apps=(.apps|with_entries(select(.key as $k|any($active[];.==$k))))
  ' "${MANIFEST_PATH}" >"${work}/base.json"
  summary="Updated ${MANIFEST_PATH} for the app, ${FLEET_CHANNEL} ${FLEET_VERSION} (${#APP_TARGETS[@]} signed archives)"
elif [ "${mode}" = release ]; then
  fleet_entries='{}'; agent_entries='{}'
  # A list, not an associative array: macOS's own bash is 3.2.
  seen=" "; seen_count=0

  while IFS= read -r artifact; do
    binary="$(jq -r '.binary' <<<"${artifact}")"
    name="$(jq -r '.name' <<<"${artifact}")"
    path="$(jq -r '.path' <<<"${artifact}")"
    goos="$(jq -r '.goos' <<<"${artifact}")"
    goarch="$(jq -r '.goarch' <<<"${artifact}")"
    goarm="$(jq -r '.goarm' <<<"${artifact}")"
    declared_checksum="$(jq -r '.checksum' <<<"${artifact}")"
    [[ "${binary}" == fleet || "${binary}" == fleet-agent ]] || continue

    if [[ "${goarch}" == arm ]]; then
      [ "${goarm}" = 7 ] || { echo "unsupported arm release for ${name}" >&2; exit 1; }
      target="${goos}-armv7"
    else target="${goos}-${goarch}"
    fi
    expected_ext=tar.gz; [ "${goos}" = windows ] && expected_ext=zip
    expected_name="${binary}_${version_no_v}_${goos}_${target#*-}.${expected_ext}"
    [ "${name}" = "${expected_name}" ] || { echo "artifact name is not bound to release metadata: ${name} (expected ${expected_name})" >&2; exit 1; }
    key="${binary}:${target}"
    [[ "${seen}" != *" ${key} "* ]] || { echo "duplicate release artifact for ${key}" >&2; exit 1; }
    seen="${seen}${key} "; seen_count=$((seen_count + 1))

    artifact_path="$(resolve_artifact_path "${path}")" || { echo "artifact path not found: ${path}" >&2; exit 1; }
    info="$(signed_entry "${binary}" "${target}" "${name}" "${artifact_path}" "${declared_checksum}" "${FLEET_VERSION}")"
    if [ "${binary}" = fleet ]; then
      fleet_entries="$(jq -cn --argjson c "${fleet_entries}" --arg t "${target}" --argjson i "${info}" '$c+{($t):$i}')"
    else
      agent_entries="$(jq -cn --argjson c "${agent_entries}" --arg t "${target}" --argjson i "${info}" '$c+{($t):$i}')"
    fi
  done < <(jq -c '.[] | select(.type == "Archive" or .type == "Zip") | ((.extra.Binary // (.extra.Binaries[0] // "")) | sub("\\.exe$"; "")) as $bin | select($bin == "fleet" or $bin == "fleet-agent") | {binary:$bin,name:.name,path:.path,goos:.goos,goarch:.goarch,goarm:(.goarm // ""),checksum:(.extra.Checksum // "")}' "${ARTIFACTS_PATH}")

  for binary in fleet fleet-agent; do
    for target in "${EXPECTED_TARGETS[@]}"; do
      [[ "${seen}" == *" ${binary}:${target} "* ]] || { echo "incomplete release matrix: missing ${binary} ${target}" >&2; exit 1; }
    done
  done
  [ "${seen_count}" -eq 14 ] || { echo "unexpected release matrix size: ${seen_count}" >&2; exit 1; }

  jq --arg channel "${FLEET_CHANNEL}" --arg version "${FLEET_VERSION}" --arg release_date "${FLEET_RELEASE_DATE}" \
    --arg release_notes "${FLEET_RELEASE_NOTES_URL}" --argjson binaries "${fleet_entries}" --argjson agent_binaries "${agent_entries}" '
    .generated_at=$release_date
    | .channels[$channel].version=$version
    | .channels[$channel].release_date=$release_date
    | .channels[$channel].release_notes_url=$release_notes
    | .channels[$channel].history=([(.channels[$channel].history // [])[] | select(. != $version)]+[$version] | .[-10:])
    | .channels[$channel].min_supported=.channels[$channel].history[0]
    | .binaries[$version]=$binaries | .agent_binaries[$version]=$agent_binaries
    | ([.channels|to_entries[].value.history[]?]|unique) as $active
    | .binaries=(.binaries|with_entries(select(.key as $k|any($active[];.==$k))))
    | .agent_binaries=(.agent_binaries|with_entries(select(.key as $k|any($active[];.==$k))))
  ' "${MANIFEST_PATH}" >"${work}/base.json"
  summary="Updated ${MANIFEST_PATH} for ${FLEET_CHANNEL} ${FLEET_VERSION} (14 signed artifacts)"
fi

# Validity window and sequence. Nothing else changes from base.json.
jq --argjson now "${now}" --argjson days "${lifetime_days}" '
  .issued_at = ($now | todate)
  | .expires_at = (($now + $days * 86400) | todate)
  | .sequence = ((.sequence // 0) + 1)
' "${work}/base.json" >"${work}/manifest.json"
[ "$(jq -S 'del(.issued_at, .expires_at, .sequence)' "${work}/base.json")" = "$(jq -S 'del(.issued_at, .expires_at, .sequence)' "${work}/manifest.json")" ] || {
  echo "internal error: stamping the validity window changed other manifest fields" >&2; exit 1; }

printf '%s' "${MINISIGN_PASSWORD:-}" | minisign -S -s "${key_file}" -m "${work}/manifest.json" -x "${work}/manifest.json.minisig" \
  -t "${MANIFEST_COMMENT}" >/dev/null 2>"${work}/sign.err" || {
  echo "minisign could not sign the manifest (wrong key or password?)" >&2; exit 1; }
verify_manifest_signature "${work}/manifest.json" "${work}/manifest.json.minisig" || {
  echo "the new manifest signature does not verify with the committed key ${PUBLIC_KEY_FILE}" >&2; exit 1; }
"${releasesign}" sign -key-file "${pq_key_file}" -purpose release-manifest -name manifest.json \
  -out "${work}/manifest.json.mldsa87.sig" "${work}/manifest.json" >/dev/null || {
  echo "releasesign could not sign the manifest with ML-DSA-87" >&2; exit 1; }
verify_manifest_pq "${work}/manifest.json" "${work}/manifest.json.mldsa87.sig" || {
  echo "the new ML-DSA-87 manifest signature does not verify with a built-in key" >&2; exit 1; }

# The release job commits the three files together; all are public.
chmod 0644 "${work}/manifest.json" "${work}/manifest.json.minisig" "${work}/manifest.json.mldsa87.sig"
mv "${work}/manifest.json.minisig" "${MINISIG_PATH}"
mv "${work}/manifest.json.mldsa87.sig" "${PQSIG_PATH}"
mv "${work}/manifest.json" "${MANIFEST_PATH}"
echo "${summary}; sequence $(jq -r .sequence "${MANIFEST_PATH}"), expires $(jq -r .expires_at "${MANIFEST_PATH}")"
