#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# Release channel selection: a pre-release tag must never map to stable.
while read -r tag want; do
  got="$("${ROOT_DIR}/scripts/release-channel.sh" "${tag}" 2>/dev/null || echo refused)"
  if [ "${got}" != "${want}" ]; then
    echo "release-channel.sh ${tag}: got ${got}, want ${want}" >&2
    exit 1
  fi
done <<'TAGS'
v2.6.1 stable
v10.0.0 stable
v3.0.0-rc1 refused
v3.0.0-rc.1 beta
v3.0.0-beta.2 beta
v3.0.0-beta2 refused
v3.0.0-alpha.1 alpha
v3.0.0-alpha1 refused
v3.0.0-preview.1 refused
v3.0.0-rc refused
v3.0.0-RC.1 refused
2.6.1 refused
v2.6 refused
v02.6.1 refused
TAGS
# Every place that picks a channel must use the shared rule.
grep -q 'scripts/release-channel.sh "${GITHUB_REF_NAME}"' "${ROOT_DIR}/.github/workflows/release.yml"
if grep -qE '=~ -(alpha|\(beta)' "${ROOT_DIR}/.github/workflows/release.yml"; then
  echo "release.yml still classifies channels with its own regex" >&2
  exit 1
fi
# Every Pages deploy must publish public/.well-known/ (security.txt).
for wf in ci.yml pages.yml pages-sync.yml; do
  grep -q 'include-hidden-files: true' "${ROOT_DIR}/.github/workflows/${wf}" || {
    echo "${wf}: the Pages upload drops public/.well-known/ (set include-hidden-files: true)" >&2
    exit 1
  }
  grep -q 'run: ./scripts/check-public-site.sh' "${ROOT_DIR}/.github/workflows/${wf}" || {
    echo "${wf}: deploys Pages without scripts/check-public-site.sh" >&2
    exit 1
  }
done
"${ROOT_DIR}/scripts/check-public-site.sh" >/dev/null
# macOS's own bash is 3.2: no associative arrays, mapfile or ${x,,}.
if grep -nE 'declare -A|mapfile|readarray|\$\{[A-Za-z_]+(,,|\^\^)' "${ROOT_DIR}"/scripts/*.sh | grep -v 'test-release-tools.sh'; then
  echo "release scripts must run with bash 3.2" >&2
  exit 1
fi
command -v minisign >/dev/null 2>&1 || { echo "minisign is required: this test signs with real throwaway keys" >&2; exit 1; }

"${ROOT_DIR}/scripts/test-winget-publishing.sh"
"${ROOT_DIR}/scripts/test-winget-manifests.sh"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT INT TERM
unset "${!FLEET_@}" "${!MINISIGN_@}" RELEASE_MLDSA87_SECRET_KEY
mkdir -p "${TMP_DIR}/public" "${TMP_DIR}/internal/update" "${TMP_DIR}/dist" "${TMP_DIR}/bin"
cp "${ROOT_DIR}/public/install" "${ROOT_DIR}/public/install.sh" "${ROOT_DIR}/public/install.ps1" "${TMP_DIR}/public/"

cat >"${TMP_DIR}/public/manifest.json" <<'JSON'
{"generated_at":"2026-04-13T00:00:00Z","channels":{"stable":{"version":"v0.1.0","history":["v0.1.0"]},"beta":{"version":"v0.1.0","history":["v0.1.0"]},"alpha":{"version":"v0.1.0","history":["v0.1.0"]}},"binaries":{},"agent_binaries":{}}
JSON
printf 'untrusted comment: test\nREPLACE_WITH_MINISIGN_PUBLIC_KEY\n' >"${TMP_DIR}/public/signing.pub"
cp "${TMP_DIR}/public/signing.pub" "${TMP_DIR}/internal/update/signing.pub"

# refuse WHAT MESSAGE COMMAND...: the command must fail and say MESSAGE.
refuse() {
  local what="$1" message="$2" output
  shift 2
  if output="$("$@" 2>&1)"; then
    echo "accepted ${what}" >&2; exit 1
  fi
  grep -F -- "${message}" <<<"${output}" >/dev/null || {
    printf 'refused %s for another reason:\n%s\n' "${what}" "${output}" >&2; exit 1; }
}

# Throwaway release keys: a minisign key (and another one), and an ML-DSA-87
# key that only this build of the signing tool trusts.
keys="${TMP_DIR}/keys"
mkdir -m 700 "${keys}"
for key in release other; do minisign -G -W -p "${keys}/${key}.pub" -s "${keys}/${key}.key" >/dev/null 2>&1; done
chmod 0600 "${keys}/"*.key
release_pub="$(tail -1 "${keys}/release.pub")"
other_pub="$(tail -1 "${keys}/other.pub")"
(cd "${ROOT_DIR}" && go build -o "${keys}/keygen" ./tools/releasesign)
pq_pub="$("${keys}/keygen" keygen -out "${keys}/mldsa87.key" | sed -n 's/.*PublicKey: "\([^"]*\)".*/\1/p')"
(cd "${ROOT_DIR}" && go build -ldflags "-X main.extraTrustedMLDSA87=${pq_pub}" -o "${keys}/releasesign" ./tools/releasesign)

export FLEET_ROOT_DIR="${TMP_DIR}" FLEET_RELEASESIGN="${keys}/releasesign"
sync() { env FLEET_MINISIGN_PUBLIC_KEY="$1" "${ROOT_DIR}/scripts/sync-signing-key.sh"; }
check_assets() { env FLEET_MINISIGN_PUBLIC_KEY="$1" "${ROOT_DIR}/scripts/validate-signing-assets.sh"; }

# The public key: only a real one, everywhere the same, never replaced by
# accident.
cp "${TMP_DIR}/public/install.sh" "${TMP_DIR}/install.sh.before"
refuse "a key with shell code in it" "not a minisign public key" sync "X'; touch pwned; '"
refuse "a key with shell code in it" "not a minisign public key" check_assets "X'; touch pwned; '"
refuse "the placeholder key" "missing or a placeholder" sync REPLACE_WITH_MINISIGN_PUBLIC_KEY
cmp "${TMP_DIR}/public/install.sh" "${TMP_DIR}/install.sh.before"
sync "$(cat "${keys}/release.pub")" >/dev/null
check_assets "${release_pub}" >/dev/null
for file in public/signing.pub internal/update/signing.pub public/install.sh public/install.ps1; do
  grep -Fq "${release_pub}" "${TMP_DIR}/${file}"
done
refuse "another release key" "is not the key committed" sync "${other_pub}"
refuse "a key that is not synced" "mismatched minisign payload" check_assets "${other_pub}"
FLEET_ROTATE_MINISIGN_KEY=1 sync "${other_pub}" >/dev/null
check_assets "${other_pub}" >/dev/null
FLEET_ROTATE_MINISIGN_KEY=1 sync "${release_pub}" >/dev/null

# The secrets of a release run must work together. This key has a password.
printf 'test\ntest\n' | minisign -G -p "${keys}/locked.pub" -s "${keys}/locked.key" >/dev/null 2>&1
mkdir -p "${TMP_DIR}/env/internal/update"
cp "${keys}/locked.pub" "${TMP_DIR}/env/internal/update/signing.pub"
release_env() { # PASSWORD PUBLIC_KEY
  env FLEET_ROOT_DIR="${TMP_DIR}/env" MINISIGN_SECRET_KEY="$(base64 <"${keys}/locked.key" | tr -d '\n')" MINISIGN_PASSWORD="$1" \
    MINISIGN_PUBLIC_KEY="$2" RELEASE_MLDSA87_SECRET_KEY="$(cat "${keys}/mldsa87.key")" "${ROOT_DIR}/scripts/validate-release-env.sh"
}
release_env test "$(cat "${keys}/locked.pub")" >/dev/null
refuse "a wrong key password" "MINISIGN_PASSWORD does not unlock it" release_env wrong "$(cat "${keys}/locked.pub")"
refuse "a public key that is not committed" "is not the key committed" release_env test "${other_pub}"
cp "${keys}/other.pub" "${TMP_DIR}/env/internal/update/signing.pub"
refuse "a public key of another secret key" "does not match MINISIGN_SECRET_KEY" release_env test "${other_pub}"

# A complete release, signed the way GoReleaser signs it. Only the Linux
# controller is a real archive: the installer test below unpacks it.
sha256() { if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | awk '{print $1}'; }
sign() { "${ROOT_DIR}/scripts/sign-release-artifact.sh" "$1" "$1.minisig" "${keys}/release.key" >/dev/null; }
sign_pq() { "${keys}/releasesign" sign -key-file "${keys}/mldsa87.key" -purpose release-archive -out "$1.mldsa87.sig" "$1" >/dev/null; }
artifacts='[]'
for binary in fleet fleet-agent; do
  for spec in darwin:amd64: darwin:arm64: linux:amd64: linux:arm64: linux:arm:7 windows:amd64: windows:arm64:; do
    IFS=: read -r goos goarch goarm <<<"${spec}"
    target_arch="${goarch}"; [ "${goarch}" = arm ] && target_arch=armv7
    ext=tar.gz; type=Archive; [ "${goos}" = windows ] && { ext=zip; type=Zip; }
    name="${binary}_1.2.3_${goos}_${target_arch}.${ext}"
    path="${TMP_DIR}/dist/${name}"
    printf '%s\n' "${binary}-${goos}-${target_arch}" >"${path}"
    if [ "${name}" = fleet_1.2.3_linux_amd64.tar.gz ]; then
      mkdir -p "${TMP_DIR}/payload"
      printf '#!/bin/sh\necho "Cenvero Fleet 1.2.3"\n' >"${TMP_DIR}/payload/fleet"
      COPYFILE_DISABLE=1 tar -czf "${path}" -C "${TMP_DIR}/payload" fleet
    fi
    sign "${path}"; sign_pq "${path}"
    artifacts="$(jq -cn --argjson a "${artifacts}" --arg name "${name}" --arg path "${path}" --arg os "${goos}" --arg arch "${goarch}" --arg arm "${goarm}" --arg type "${type}" --arg sum "sha256:$(sha256 "${path}")" '$a+[{name:$name,path:$path,goos:$os,goarch:$arch,goarm:$arm,type:$type,extra:{Binary:(if $name|startswith("fleet-agent_") then "fleet-agent" else "fleet" end),Checksum:$sum}}]')"
  done
done
printf '%s\n' "${artifacts}" >"${TMP_DIR}/dist/artifacts.json"
archive="${TMP_DIR}/dist/fleet_1.2.3_linux_amd64.tar.gz"
[ "$(sed -n '3s/^trusted comment: //p' "${archive}.minisig")" = 'cenvero-fleet fleet v1.2.3 linux-amd64' ]

# The signer derives the release binding from the name and checks its result.
cp "${archive}" "${TMP_DIR}/dist/not-a-release.tar.gz"
refuse "an unbound artifact name" "unrecognized release name" sign "${TMP_DIR}/dist/not-a-release.tar.gz"
refuse "a signing key that is not the committed one" "does not verify with the committed release key" \
  "${ROOT_DIR}/scripts/sign-release-artifact.sh" "${archive}" "${TMP_DIR}/wrong.minisig" "${keys}/other.key"
[ ! -e "${TMP_DIR}/wrong.minisig" ]

export FLEET_DIST_DIR="${TMP_DIR}/dist" FLEET_REPOSITORY=cenvero/cenvero-fleet
export FLEET_MANIFEST_MINISIGN_KEY_FILE="${keys}/release.key" FLEET_MANIFEST_MLDSA87_KEY_FILE="${keys}/mldsa87.key"
publish() { # VERSION CHANNEL
  env FLEET_VERSION="$1" FLEET_CHANNEL="$2" FLEET_RELEASE_DATE=2026-04-13T12:00:00Z \
    FLEET_RELEASE_NOTES_URL="https://github.com/cenvero/cenvero-fleet/releases/tag/$1" "${ROOT_DIR}/scripts/update-manifest.sh"
}
validate() { env FLEET_VERSION=v1.2.3 "${ROOT_DIR}/scripts/validate-release-manifest.sh" "$@"; }

# Missing or wrong signatures, incomplete matrices and wrong channels fail
# closed, and leave the manifest as it was.
manifest="${TMP_DIR}/public/manifest.json"
cp "${manifest}" "${TMP_DIR}/manifest.before"
for kind in minisig mldsa87.sig; do
  mv "${archive}.${kind}" "${TMP_DIR}/kept.sig"
  refuse "an artifact without its .${kind}" "signature missing" publish v1.2.3 stable
  mv "${TMP_DIR}/kept.sig" "${archive}.${kind}"
done
cp "${archive}.minisig" "${TMP_DIR}/kept.sig"
minisign -Sm "${archive}" -s "${keys}/other.key" -x "${archive}.minisig" -t 'cenvero-fleet fleet v1.2.3 linux-amd64' >/dev/null
refuse "an artifact signed by another key" "does not verify with the committed key" publish v1.2.3 stable
minisign -Sm "${archive}" -s "${keys}/release.key" -x "${archive}.minisig" -t 'cenvero-fleet fleet v1.2.3 linux-arm64' >/dev/null
refuse "a signature for another target" "trusted comment mismatch" publish v1.2.3 stable
mv "${TMP_DIR}/kept.sig" "${archive}.minisig"
cp "${TMP_DIR}/dist/artifacts.json" "${TMP_DIR}/artifacts.complete.json"
jq '.[0:-1]' "${TMP_DIR}/artifacts.complete.json" >"${TMP_DIR}/dist/artifacts.json"
refuse "an incomplete matrix" "incomplete release matrix" publish v1.2.3 stable
jq '. + [.[0]]' "${TMP_DIR}/artifacts.complete.json" >"${TMP_DIR}/dist/artifacts.json"
refuse "a repeated artifact" "duplicate release artifact" publish v1.2.3 stable
cp "${TMP_DIR}/artifacts.complete.json" "${TMP_DIR}/dist/artifacts.json"
refuse "a stable release on the beta channel" "it belongs on stable" publish v1.2.3 beta
cmp "${manifest}" "${TMP_DIR}/manifest.before"

publish v1.2.3 stable >/dev/null
validate >/dev/null
[ "$(jq '.binaries["v1.2.3"]|length' "${manifest}")" -eq 7 ]
[ "$(jq '.agent_binaries["v1.2.3"]|length' "${manifest}")" -eq 7 ]
jq -e '.binaries["v1.2.3"]["linux-armv7"] | (.signature_url|endswith(".minisig")) and (.mldsa87_signature_url|endswith(".mldsa87.sig"))' "${manifest}" >/dev/null
refuse "an older release than the channel has" "refusing to move stable back" publish v1.2.2 stable

# Signing again renews the window and changes nothing else; a changed manifest
# is refused by both scripts.
cp "${manifest}" "${TMP_DIR}/manifest.signed"
"${ROOT_DIR}/scripts/update-manifest.sh" --resign >/dev/null
validate --manifest-only >/dev/null
[ "$(jq .sequence "${manifest}")" -eq 2 ]
[ "$(jq -S 'del(.issued_at,.expires_at,.sequence)' "${manifest}")" = "$(jq -S 'del(.issued_at,.expires_at,.sequence)' "${TMP_DIR}/manifest.signed")" ]
refuse "an expired manifest" "validity window" env FLEET_MANIFEST_NOW="$(($(date +%s) + 31 * 86400))" "${ROOT_DIR}/scripts/validate-release-manifest.sh" --manifest-only
cp "${manifest}" "${TMP_DIR}/manifest.signed"
jq '.channels.stable.version="v9.9.9"' "${TMP_DIR}/manifest.signed" >"${manifest}"
refuse "a changed manifest" "does not verify with the committed key" validate --manifest-only
refuse "re-signing a changed manifest" "refusing to re-sign" "${ROOT_DIR}/scripts/update-manifest.sh" --resign
cp "${TMP_DIR}/manifest.signed" "${manifest}"
cp "${ROOT_DIR}/public/uninstall.sh" "${TMP_DIR}/public/"
"${ROOT_DIR}/scripts/check-public-site.sh" >/dev/null
mv "${manifest}.mldsa87.sig" "${TMP_DIR}/kept.sig"
refuse "a site with half a manifest signature" "only one of its two signatures" "${ROOT_DIR}/scripts/check-public-site.sh"
mv "${TMP_DIR}/kept.sig" "${manifest}.mldsa87.sig"

# The desktop app: versions of its own in the same manifest, which leave fleet's
# entries as they are. Everything below, the installer too, reads the result.
app_dist="${TMP_DIR}/app-dist"; mkdir "${app_dist}"
for target in darwin_universal windows_amd64 windows_arm64; do
  printf 'app %s\n' "${target}" >"${app_dist}/fleet-app_1.0.0_${target}.zip"
  sign "${app_dist}/fleet-app_1.0.0_${target}.zip"; sign_pq "${app_dist}/fleet-app_1.0.0_${target}.zip"
done
app() { # SCRIPT VERSION CHANNEL
  env FLEET_DIST_DIR="${app_dist}" FLEET_VERSION="$2" FLEET_CHANNEL="$3" FLEET_RELEASE_DATE=2026-04-14T12:00:00Z \
    FLEET_RELEASE_NOTES_URL="https://github.com/cenvero/cenvero-fleet/releases/tag/app-$2" "${ROOT_DIR}/scripts/$1" --app
}
cp "${manifest}" "${TMP_DIR}/manifest.before"
app_archive="${app_dist}/fleet-app_1.0.0_darwin_universal.zip"
[ "$(sed -n '3s/^trusted comment: //p' "${app_archive}.minisig")" = 'cenvero-fleet fleet-app v1.0.0 darwin-universal' ]
cp "${archive}" "${TMP_DIR}/dist/fleet-app_1.0.0_linux_amd64.zip"
refuse "an app for a system there is none for" "unrecognized release name" sign "${TMP_DIR}/dist/fleet-app_1.0.0_linux_amd64.zip"
rm "${TMP_DIR}/dist/fleet-app_1.0.0_linux_amd64.zip"
for part in "" .minisig .mldsa87.sig; do
  mv "${app_archive}${part}" "${TMP_DIR}/kept"
  refuse "an app release without fleet-app_1.0.0_darwin_universal.zip${part}" "missing" app update-manifest.sh v1.0.0 stable
  mv "${TMP_DIR}/kept" "${app_archive}${part}"
done
refuse "a beta of the app on stable" "it belongs on beta" app update-manifest.sh v1.0.0-beta.1 stable
cmp "${manifest}" "${TMP_DIR}/manifest.before"
app update-manifest.sh v1.0.0 stable >/dev/null
app validate-release-manifest.sh v1.0.0 stable >/dev/null
[ "$(jq -S 'del(.issued_at,.expires_at,.sequence,.app_channels,.apps)' "${manifest}")" = "$(jq -S 'del(.issued_at,.expires_at,.sequence)' "${TMP_DIR}/manifest.before")" ]
jq -e '.app_channels.stable.version == "v1.0.0" and (.apps["v1.0.0"] | keys == ["darwin-universal","windows-amd64","windows-arm64"])
  and (.apps["v1.0.0"]["windows-arm64"].url | endswith("/releases/download/app-v1.0.0/fleet-app_1.0.0_windows_arm64.zip"))' "${manifest}" >/dev/null
refuse "an older app than the channel has" "refusing to move stable back from v1.0.0" app update-manifest.sh v0.9.0 stable
# And a release of fleet leaves the app alone.
publish v1.2.3 stable >/dev/null
validate >/dev/null
app validate-release-manifest.sh v1.0.0 stable >/dev/null

# CodeQL markers count only as comments: above the flagged line, or after it.
mkdir "${TMP_DIR}/codeql"
cat >"${TMP_DIR}/codeql/x.go" <<'GO'
// codeql[go/a] reviewed
flagged()
flagged() // codeql[go/a] reviewed
s := "// codeql[go/a] not a comment"
codeql[go/a](flagged())
other() // codeql[go/a] covers this line only
flagged()
GO
sarif() { jq -n --argjson line "$1" '{runs:[{results:[{ruleId:"go/a",locations:[{physicalLocation:{artifactLocation:{uri:"x.go"},region:{startLine:$line}}}]}]}]}' >"${TMP_DIR}/codeql/r.sarif"
  (cd "${TMP_DIR}/codeql" && python3 "${ROOT_DIR}/.github/scripts/codeql_dismiss_marked.py" --sarif r.sarif); }
for line in 2 3; do sarif "${line}" >/dev/null || { echo "a CodeQL marker comment is ignored (line ${line})" >&2; exit 1; }; done
for line in 4 5 7; do refuse "CodeQL marker text that is no comment (line ${line})" "1 result(s) would stay open" sarif "${line}"; done

sh -n "${TMP_DIR}/public/install" "${TMP_DIR}/public/install.sh"
grep -q 'signature URL is required' "${TMP_DIR}/public/install.sh"
grep -q 'verification cannot be skipped' "${TMP_DIR}/public/install.sh"
grep -q 'EXPECTED_COMMENT="cenvero-fleet fleet' "${TMP_DIR}/public/install.sh"
grep -q 'Release signature URL is required' "${TMP_DIR}/public/install.ps1"
grep -q 'Signature is not bound' "${TMP_DIR}/public/install.ps1"
grep -Fq 'Add-Type -AssemblyName System.Net.Http' "${TMP_DIR}/public/install.ps1"
grep -Fq 'minisign-0.12-win64.zip' "${TMP_DIR}/public/install.ps1"
grep -Fq '37b600344e20c19314b2e82813db2bfdcc408b77b876f7727889dbd46d539479' "${TMP_DIR}/public/install.ps1"
if grep -Fq 'minisign is required' "${TMP_DIR}/public/install.ps1"; then
  echo "Windows installer still requires a preinstalled minisign executable" >&2; exit 1
fi
# PATH is written back as the kind of value it was, not expanded.
grep -Fq '$Key.SetValue("Path", $updated, $kind)' "${TMP_DIR}/public/install.ps1"
grep -Fq 'Added $installDir to your user PATH.' "${TMP_DIR}/public/install.ps1"
grep -Fq 'Add this directory to your user PATH manually:' "${TMP_DIR}/public/install.ps1"
if grep -q 'Read-Host\|FLEET_SKIP_PATH_UPDATE\|Skipped PATH update' "${TMP_DIR}/public/install.ps1"; then
  echo "Windows installer contains interactive or skip-based PATH behavior" >&2; exit 1
fi
grep -q -- '--max-redirs 0' "${TMP_DIR}/public/install" "${TMP_DIR}/public/install.sh"
grep -Fq "AllowAutoRedirect = \$false" "${TMP_DIR}/public/install.ps1"
grep -q 'GetHostAddresses' "${TMP_DIR}/public/install.ps1"
if grep -q 'Invoke-WebRequest\|-fsSL' "${TMP_DIR}/public/install" "${TMP_DIR}/public/install.sh" "${TMP_DIR}/public/install.ps1"; then
  echo "installer contains an automatically redirecting downloader" >&2; exit 1
fi
if grep -q 'continuing without signature\|signature verification skipped' "${TMP_DIR}/public/install.sh" "${TMP_DIR}/public/install.ps1"; then
  echo "installer contains a signature-verification bypass" >&2; exit 1
fi

# Run the installer against a local copy of the release above. Nothing reaches
# the network or the system: curl serves files, and sudo only copies the binary
# into the test folder. The signatures are checked by the real minisign.
stubs="${TMP_DIR}/installer-bin"; serve="${TMP_DIR}/serve"; installed="${TMP_DIR}/installed-fleet"
mkdir -p "${stubs}" "${serve}"
cat >"${stubs}/uname" <<'SH'
#!/bin/sh
[ "${1:-}" = -s ] && { echo Linux; exit; }
[ "${1:-}" = -m ] && { echo x86_64; exit; }
exec /usr/bin/uname "$@"
SH
printf '#!/bin/sh\necho 1000\n' >"${stubs}/id"
cat >"${stubs}/sudo" <<'SH'
#!/bin/sh
case "$1" in
  mkdir) exit 0 ;;
  install) [ "$2 $3 $5" = "-m 0755 /usr/bin/fleet" ] && exec cp "$4" "${FLEET_TEST_INSTALLED}" ;;
esac
echo "unexpected sudo $*" >&2; exit 90
SH
cat >"${stubs}/getent" <<'SH'
#!/bin/sh
[ "${1:-}" = ahosts ] || exit 1
printf '93.184.216.34 STREAM %s\n' "${2:-fleet.cenvero.org}"
SH
cat >"${stubs}/curl" <<'SH'
#!/bin/sh
out=
headers=
url=
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    -D) headers="$2"; shift 2 ;;
    http*) url="$1"; shift ;;
    *) shift ;;
  esac
done
: >"$headers"
case "$url" in
  https://fleet.cenvero.org/manifest.json | https://github.com/cenvero/cenvero-fleet/releases/download/v1.2.3/*)
    cp "${FLEET_TEST_SERVE}/${url##*/}" "$out" || exit 90
    printf '200' ;;
  *) echo "unexpected download: $url" >&2; exit 90 ;;
esac
SH
chmod +x "${stubs}/"*
run_installer() {
  rm -f "${installed}"
  env PATH="${stubs}:${PATH}" FLEET_TEST_SERVE="${serve}" FLEET_TEST_INSTALLED="${installed}" FLEET_CHANNEL=stable sh "${TMP_DIR}/public/install.sh"
}
reset_release() { cp "${manifest}" "${archive}" "${archive}.minisig" "${serve}/"; }
served="${serve}/$(basename "${archive}")"
edit_entry() { jq ".binaries[\"v1.2.3\"][\"linux-amd64\"] |= ($1)" "${manifest}" >"${serve}/manifest.json"; }
refuse_install() { # WHAT MESSAGE
  refuse "$1 (installer)" "$2" run_installer
  [ ! -e "${installed}" ] || { echo "installer installed $1" >&2; exit 1; }
}

reset_release
run_installer >"${TMP_DIR}/installer.out" 2>&1 || { cat "${TMP_DIR}/installer.out" >&2; exit 1; }
cmp "${installed}" "${TMP_DIR}/payload/fleet"
# A changed archive of the same size, with the manifest changed to match it.
printf 'X' | dd of="${served}" bs=1 seek=20 conv=notrunc 2>/dev/null
edit_entry ".sha256=\"$(sha256 "${served}")\""
refuse_install "a changed archive" "signature verification failed"
reset_release
minisign -Sm "${served}" -s "${keys}/other.key" -x "${served}.minisig" -t 'cenvero-fleet fleet v1.2.3 linux-amd64' >/dev/null
refuse_install "an archive signed by another key" "signature verification failed"
for comment in 'cenvero-fleet fleet v1.2.3 linux-arm64' 'cenvero-fleet fleet v1.2.2 linux-amd64' 'cenvero-fleet fleet-agent v1.2.3 linux-amd64'; do
  minisign -Sm "${served}" -s "${keys}/release.key" -x "${served}.minisig" -t "${comment}" >/dev/null
  refuse_install "a signature for \"${comment}\"" "signature is not bound to v1.2.3 linux-amd64"
done
reset_release
edit_entry ".sha256=\"$(printf '1%.0s' {1..64})\""
refuse_install "an archive with another checksum" "checksum mismatch"
edit_entry '.size=1'
refuse_install "an archive of another size" "artifact size mismatch"
edit_entry '.signature_url=""'
rm "${served}" "${served}.minisig" # it must stop before any download
refuse_install "a manifest without a signature URL" "release signature URL is required"

# An approved redirect hostname resolving private must be rejected before curl is
# invoked for it (the forbidden endpoint receives zero requests).
cat >"${stubs}/getent" <<'SH'
#!/bin/sh
[ "${1:-}" = ahosts ] || exit 1
case "${2:-}" in
  fleet.cenvero.org) printf '93.184.216.34 STREAM fleet.cenvero.org\n' ;;
  release-assets.githubusercontent.com) printf '127.0.0.1 STREAM release-assets.githubusercontent.com\n' ;;
  *) exit 1 ;;
esac
SH
cat >"${stubs}/curl" <<'SH'
#!/bin/sh
out=
headers=
url=
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    -D) headers="$2"; shift 2 ;;
    http*) url="$1"; shift ;;
    *) shift ;;
  esac
done
printf '%s\n' "$url" >>"${FLEET_CURL_LOG}"
: >"$out"
printf 'Location: https://release-assets.githubusercontent.com/metadata\r\n' >"$headers"
printf '302'
SH
chmod +x "${stubs}/curl"
: >"${TMP_DIR}/curl.log"
if FLEET_CURL_LOG="${TMP_DIR}/curl.log" PATH="${stubs}:${PATH}" FLEET_CHANNEL=stable sh "${TMP_DIR}/public/install.sh" >"${TMP_DIR}/redirect.out" 2>&1; then
  echo "installer followed a forbidden redirect" >&2; exit 1
fi
[ "$(wc -l <"${TMP_DIR}/curl.log" | tr -d '[:space:]')" -eq 1 ] || { echo "forbidden redirect endpoint received a request" >&2; exit 1; }
if grep -q 'release-assets.githubusercontent.com' "${TMP_DIR}/curl.log"; then
  echo "forbidden redirect endpoint received a curl request" >&2; exit 1
fi
grep -q 'forbidden address' "${TMP_DIR}/redirect.out"

echo "release tooling smoke test passed"
