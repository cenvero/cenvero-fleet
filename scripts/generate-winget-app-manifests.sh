#!/usr/bin/env bash
# generate-winget-app-manifests.sh VERSION SETUP_X64 SETUP_ARM64 OUTPUT_FOLDER [DATE]
# writes the three WinGet manifests of the Windows app (Cenvero.FleetApp), from
# the two installers of the release app-vVERSION. Fleet itself is another
# package, see generate-winget-manifests.sh. It submits nothing.
set -euo pipefail
[ "$#" -ge 4 ] && [ "$#" -le 5 ] || { echo "usage: generate-winget-app-manifests.sh <version> <x64-setup.exe> <arm64-setup.exe> <output-dir> [release-date]" >&2; exit 2; }
version="${1#v}"; x64="$2"; arm64="$3"; output_dir="$4"
release_date="${5:-$(date -u +%Y-%m-%d)}"
[[ "${version}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "only a stable version goes to WinGet: ${version}" >&2; exit 1; }
[[ "${release_date}" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]] || { echo "invalid release date: ${release_date}" >&2; exit 1; }
sha256() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1"; else shasum -a 256 "$1"; fi | awk '{print toupper($1)}'
}
for architecture in x64 arm64; do
  file="${!architecture}"
  [ -s "${file}" ] || { echo "missing installer: ${file}" >&2; exit 1; }
  [ "${file##*/}" = "Fleet-${version}-setup-${architecture}.exe" ] || { echo "unexpected name: ${file##*/}" >&2; exit 1; }
done
release="https://github.com/cenvero/cenvero-fleet/releases"
mkdir -p "${output_dir}"

header() { # KIND
  cat <<END
# yaml-language-server: \$schema=https://aka.ms/winget-manifest.$1.1.12.0.schema.json
PackageIdentifier: Cenvero.FleetApp
PackageVersion: ${version}
END
}
{
  header version
  cat <<EOF2
DefaultLocale: en-US
ManifestType: version
ManifestVersion: 1.12.0
EOF2
} >"${output_dir}/Cenvero.FleetApp.yaml"

{
  header defaultLocale
  cat <<EOF2
PackageLocale: en-US
Publisher: Cenvero
PublisherUrl: https://cenvero.org
PublisherSupportUrl: https://github.com/cenvero/cenvero-fleet/issues
PackageName: Fleet
PackageUrl: https://fleet.cenvero.org
License: AGPL-3.0-or-later
LicenseUrl: https://github.com/cenvero/cenvero-fleet/blob/app-v${version}/LICENSE
ShortDescription: The window to your servers, for the self-hosted fleet manager Cenvero Fleet
Description: |-
  Shows your servers and lets you look after them with buttons instead of commands:
  what needs you first, updates, services, files, logs, playbooks and a terminal.
  The work is done by Cenvero Fleet on the same computer (package Cenvero.Fleet).
  When that is not there yet, the app offers to install it.
Tags:
  - devops
  - fleet-management
  - monitoring
  - self-hosted
  - server-management
  - ssh
ReleaseNotesUrl: ${release}/tag/app-v${version}
ManifestType: defaultLocale
ManifestVersion: 1.12.0
EOF2
} >"${output_dir}/Cenvero.FleetApp.locale.en-US.yaml"

{
  header installer
  cat <<EOF2
MinimumOSVersion: 10.0.19041.0
InstallerType: inno
Scope: user
UpgradeBehavior: install
ProductCode: '{242A1CF2-1AE2-4E7F-B56A-18FFFD8FF3A3}_is1'
ReleaseDate: ${release_date}
Installers:
EOF2
  for architecture in x64 arm64; do
    cat <<EOF2
  - Architecture: ${architecture}
    InstallerUrl: ${release}/download/app-v${version}/Fleet-${version}-setup-${architecture}.exe
    InstallerSha256: $(sha256 "${!architecture}")
EOF2
  done
  cat <<EOF2
ManifestType: installer
ManifestVersion: 1.12.0
EOF2
} >"${output_dir}/Cenvero.FleetApp.installer.yaml"
echo "wrote the WinGet manifests of the app ${version} to ${output_dir}"
