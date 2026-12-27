#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT INT TERM

version=9.8.7
x64_url="https://github.com/cenvero/cenvero-fleet/releases/download/v${version}/fleet_${version}_windows_amd64.zip"
arm64_url="https://github.com/cenvero/cenvero-fleet/releases/download/v${version}/fleet_${version}_windows_arm64.zip"
x64_sha="$(printf 'a%.0s' {1..64})"
arm64_sha="$(printf 'b%.0s' {1..64})"

"${ROOT_DIR}/scripts/generate-winget-manifests.sh" \
  "v${version}" "${x64_url}" "${x64_sha}" "${arm64_url}" "${arm64_sha}" \
  "${TMP_DIR}/manifests" 2026-09-05 >/dev/null

version_file="${TMP_DIR}/manifests/Cenvero.Fleet.yaml"
locale_file="${TMP_DIR}/manifests/Cenvero.Fleet.locale.en-US.yaml"
installer_file="${TMP_DIR}/manifests/Cenvero.Fleet.installer.yaml"
for file in "${version_file}" "${locale_file}" "${installer_file}"; do
  [ -s "${file}" ] || { echo "missing generated manifest: ${file}" >&2; exit 1; }
  grep -Fx 'PackageIdentifier: Cenvero.Fleet' "${file}" >/dev/null
  grep -Fx 'PackageVersion: 9.8.7' "${file}" >/dev/null
  grep -Fx 'ManifestVersion: 1.12.0' "${file}" >/dev/null
done

grep -Fx '# yaml-language-server: $schema=https://aka.ms/winget-manifest.version.1.12.0.schema.json' "${version_file}" >/dev/null
grep -Fx '# yaml-language-server: $schema=https://aka.ms/winget-manifest.defaultLocale.1.12.0.schema.json' "${locale_file}" >/dev/null
grep -Fx '# yaml-language-server: $schema=https://aka.ms/winget-manifest.installer.1.12.0.schema.json' "${installer_file}" >/dev/null
grep -Fx 'DefaultLocale: en-US' "${version_file}" >/dev/null
grep -Fx 'License: AGPL-3.0-or-later' "${locale_file}" >/dev/null
grep -Fx '  - Architecture: x64' "${installer_file}" >/dev/null
grep -Fx '  - Architecture: arm64' "${installer_file}" >/dev/null
[ "$(grep -Fc '    InstallerType: zip' "${installer_file}")" -eq 2 ]
[ "$(grep -Fc '    NestedInstallerType: portable' "${installer_file}")" -eq 2 ]
[ "$(grep -Fc '      - RelativeFilePath: fleet.exe' "${installer_file}")" -eq 2 ]
[ "$(grep -Fc '        PortableCommandAlias: fleet' "${installer_file}")" -eq 2 ]
grep -Fx "    InstallerUrl: ${x64_url}" "${installer_file}" >/dev/null
grep -Fx "    InstallerUrl: ${arm64_url}" "${installer_file}" >/dev/null
grep -Fx "    InstallerSha256: $(printf '%s' "${x64_sha}" | tr '[:lower:]' '[:upper:]')" "${installer_file}" >/dev/null
grep -Fx "    InstallerSha256: $(printf '%s' "${arm64_sha}" | tr '[:lower:]' '[:upper:]')" "${installer_file}" >/dev/null
"${ROOT_DIR}/scripts/validate-winget-manifests.sh" "${TMP_DIR}/manifests" >/dev/null

# A release from before the repository was renamed keeps its former name; the
# two are never mixed, and no other repository is accepted.
former() { printf '%s' "${1/cenvero-fleet\/releases/fleet/releases}"; }
"${ROOT_DIR}/scripts/generate-winget-manifests.sh" \
  "${version}" "$(former "${x64_url}")" "${x64_sha}" "$(former "${arm64_url}")" "${arm64_sha}" \
  "${TMP_DIR}/former" 2026-09-05 >/dev/null
grep -Fx "    InstallerUrl: https://github.com/cenvero/fleet/releases/download/v${version}/fleet_${version}_windows_amd64.zip" \
  "${TMP_DIR}/former/Cenvero.Fleet.installer.yaml" >/dev/null
"${ROOT_DIR}/scripts/validate-winget-manifests.sh" "${TMP_DIR}/former" >/dev/null
for bad in "$(former "${arm64_url}")" "${arm64_url/cenvero-fleet\/releases/other/releases}"; do
  if "${ROOT_DIR}/scripts/generate-winget-manifests.sh" \
    "${version}" "${x64_url}" "${x64_sha}" "${bad}" "${arm64_sha}" "${TMP_DIR}/bad" 2026-09-05 >/dev/null 2>&1; then
    echo "WinGet manifests accepted an installer URL of another repository: ${bad}" >&2
    exit 1
  fi
done

command -v zip >/dev/null 2>&1 || { echo "zip is required for WinGet manifest tests" >&2; exit 1; }
command -v unzip >/dev/null 2>&1 || { echo "unzip is required for WinGet manifest tests" >&2; exit 1; }
mkdir -p "${TMP_DIR}/x64" "${TMP_DIR}/arm64"
printf 'x64 fleet\n' >"${TMP_DIR}/x64/fleet.exe"
printf 'arm64 fleet\n' >"${TMP_DIR}/arm64/fleet.exe"
(cd "${TMP_DIR}/x64" && zip -q "${TMP_DIR}/fleet_${version}_windows_amd64.zip" fleet.exe)
(cd "${TMP_DIR}/arm64" && zip -q "${TMP_DIR}/fleet_${version}_windows_arm64.zip" fleet.exe)
if command -v sha256sum >/dev/null 2>&1; then
  actual_x64_sha="$(sha256sum "${TMP_DIR}/fleet_${version}_windows_amd64.zip" | awk '{print $1}')"
  actual_arm64_sha="$(sha256sum "${TMP_DIR}/fleet_${version}_windows_arm64.zip" | awk '{print $1}')"
else
  actual_x64_sha="$(shasum -a 256 "${TMP_DIR}/fleet_${version}_windows_amd64.zip" | awk '{print $1}')"
  actual_arm64_sha="$(shasum -a 256 "${TMP_DIR}/fleet_${version}_windows_arm64.zip" | awk '{print $1}')"
fi
"${ROOT_DIR}/scripts/generate-winget-manifests.sh" \
  "${version}" "${x64_url}" "${actual_x64_sha}" "${arm64_url}" "${actual_arm64_sha}" \
  "${TMP_DIR}/bound-manifests" 2026-09-05 >/dev/null
"${ROOT_DIR}/scripts/validate-winget-manifests.sh" "${TMP_DIR}/bound-manifests" \
  "${TMP_DIR}/fleet_${version}_windows_amd64.zip" "${TMP_DIR}/fleet_${version}_windows_arm64.zip" >/dev/null

# The validator refuses anything the generator would not have written.
refuse_manifests() {
  local what="$1" file="$2" program="$3" copy="${TMP_DIR}/edited"
  rm -rf "${copy}"
  cp -R "${TMP_DIR}/manifests" "${copy}"
  awk "${program}" "${TMP_DIR}/manifests/${file}" >"${copy}/${file}"
  if "${ROOT_DIR}/scripts/validate-winget-manifests.sh" "${copy}" >/dev/null 2>&1; then
    echo "WinGet validator accepted ${what}" >&2
    exit 1
  fi
}
installer_name=Cenvero.Fleet.installer.yaml
refuse_manifests "a third installer" "${installer_name}" \
  '/^ManifestType:/ {print "  - Architecture: x86\n    InstallerType: exe\n    InstallerUrl: https://example.invalid/x.exe\n    InstallerSha256: abcd"} {print}'
refuse_manifests "an extra installer key" "${installer_name}" '{print} /^Commands:/ {print "  - other"}'
refuse_manifests "swapped architectures" "${installer_name}" \
  '/Architecture: x64/ {sub("x64", "arm64"); print; next} /Architecture: arm64/ {sub("arm64", "x64")} {print}'
refuse_manifests "a lowercase hash" "${installer_name}" '/InstallerSha256/ {print "    InstallerSha256: " tolower($2); next} {print}'
refuse_manifests "an extra locale key" Cenvero.Fleet.locale.en-US.yaml '{print} /^License:/ {print "InstallationNotes: hello"}'
refuse_manifests "a repeated locale key" Cenvero.Fleet.locale.en-US.yaml '{print} /^License:/ {print}'
cp -R "${TMP_DIR}/manifests" "${TMP_DIR}/extra-file"
printf 'x: y\n' >"${TMP_DIR}/extra-file/more.yaml"
if "${ROOT_DIR}/scripts/validate-winget-manifests.sh" "${TMP_DIR}/extra-file" >/dev/null 2>&1; then
  echo "WinGet validator accepted a fourth manifest" >&2
  exit 1
fi

if "${ROOT_DIR}/scripts/generate-winget-manifests.sh" \
  "${version}" "http://example.invalid/fleet.zip" "${x64_sha}" \
  "${arm64_url}" "${arm64_sha}" "${TMP_DIR}/bad-url" >/dev/null 2>&1; then
  echo "WinGet generator accepted a non-release x64 URL" >&2
  exit 1
fi

if "${ROOT_DIR}/scripts/generate-winget-manifests.sh" \
  "${version}" "${x64_url}" deadbeef \
  "${arm64_url}" "${arm64_sha}" "${TMP_DIR}/bad-hash" >/dev/null 2>&1; then
  echo "WinGet generator accepted a malformed SHA-256" >&2
  exit 1
fi

# The Windows app is a package of its own, made from its installers.
mkdir -p "${TMP_DIR}/setup"
printf 'x64\n' >"${TMP_DIR}/setup/Fleet-1.2.3-setup-x64.exe"
printf 'arm64\n' >"${TMP_DIR}/setup/Fleet-1.2.3-setup-arm64.exe"
app_manifests() { "${ROOT_DIR}/scripts/generate-winget-app-manifests.sh" "$1" "${TMP_DIR}/setup/$2" "${TMP_DIR}/setup/$3" "${TMP_DIR}/app" 2026-09-05 >/dev/null 2>&1; }
app_manifests v1.2.3 Fleet-1.2.3-setup-x64.exe Fleet-1.2.3-setup-arm64.exe
app_installer="${TMP_DIR}/app/Cenvero.FleetApp.installer.yaml"
[ "$(grep -c '^PackageVersion: 1\.2\.3$' "${TMP_DIR}"/app/*.yaml | grep -c ':1$')" -eq 3 ]
for architecture in x64 arm64; do
  grep -Fx "    InstallerUrl: https://github.com/cenvero/cenvero-fleet/releases/download/app-v1.2.3/Fleet-1.2.3-setup-${architecture}.exe" "${app_installer}" >/dev/null
done
[ "$(grep -Ec '^    InstallerSha256: [0-9A-F]{64}$' "${app_installer}")" -eq 2 ]
# The installer and the updater of the app know its entry under installed apps by the same name.
app_id="$(sed -n "s/^ProductCode: '\(.*\)_is1'\$/\1/p" "${app_installer}")"
grep -F "AppId={${app_id}" "${ROOT_DIR}/apps/windows/installer/Fleet.iss" >/dev/null
grep -F "${app_id}_is1" "${ROOT_DIR}/internal/appswap/installed_windows.go" >/dev/null
if app_manifests v1.2.3-beta.1 Fleet-1.2.3-setup-x64.exe Fleet-1.2.3-setup-arm64.exe || app_manifests v1.2.3 Fleet-1.2.3-setup-arm64.exe Fleet-1.2.3-setup-x64.exe; then
  echo "WinGet manifests of the app were made from the wrong files" >&2
  exit 1
fi

echo "WinGet manifest generation checks passed"
