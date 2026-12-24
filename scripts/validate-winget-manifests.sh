#!/usr/bin/env bash
set -euo pipefail

usage() {
  echo "usage: validate-winget-manifests.sh <manifest-dir> [<x64-zip> <arm64-zip>]" >&2
  exit 2
}

[ "$#" -eq 1 ] || [ "$#" -eq 3 ] || usage
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
manifest_dir="$1"
version_file="${manifest_dir}/Cenvero.Fleet.yaml"
locale_file="${manifest_dir}/Cenvero.Fleet.locale.en-US.yaml"
installer_file="${manifest_dir}/Cenvero.Fleet.installer.yaml"

[ "$(find "${manifest_dir}" -mindepth 1 | wc -l | tr -d ' ')" -eq 3 ] || {
  echo "${manifest_dir} must hold the three WinGet manifests and nothing else" >&2
  exit 1
}
for file in "${version_file}" "${locale_file}" "${installer_file}"; do
  [ -s "${file}" ] || { echo "missing WinGet manifest: ${file}" >&2; exit 1; }
  grep -Fx 'PackageIdentifier: Cenvero.Fleet' "${file}" >/dev/null
  grep -Fx 'ManifestVersion: 1.12.0' "${file}" >/dev/null
  if grep -Eq '[[:space:]]+$' "${file}"; then
    echo "trailing whitespace in ${file}" >&2
    exit 1
  fi
done

grep -Fx '# yaml-language-server: $schema=https://aka.ms/winget-manifest.version.1.12.0.schema.json' "${version_file}" >/dev/null
grep -Fx '# yaml-language-server: $schema=https://aka.ms/winget-manifest.defaultLocale.1.12.0.schema.json' "${locale_file}" >/dev/null
grep -Fx '# yaml-language-server: $schema=https://aka.ms/winget-manifest.installer.1.12.0.schema.json' "${installer_file}" >/dev/null

version="$(awk '/^PackageVersion: / {print $2; exit}' "${version_file}")"
[[ "${version}" =~ ^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$ ]] || { echo "invalid generated package version: ${version}" >&2; exit 1; }
for file in "${locale_file}" "${installer_file}"; do
  [ "$(awk '/^PackageVersion: / {print $2; exit}' "${file}")" = "${version}" ] || {
    echo "PackageVersion mismatch in ${file}" >&2
    exit 1
  }
done

# The version and installer manifests must be, byte for byte, what
# generate-winget-manifests.sh writes for this version, release date and pair of
# hashes: no extra installer or key, and each URL and hash under its own
# architecture (x64 first).
installer_value() { awk -v key="$1:" -v n="$2" '$1 == key && ++seen == n {print $2}' "${installer_file}"; }
x64_declared="$(installer_value InstallerSha256 1)"
arm64_declared="$(installer_value InstallerSha256 2)"
expected_dir="$(mktemp -d)"
trap 'rm -rf "${expected_dir}"' EXIT INT TERM
repository="cenvero/cenvero-fleet"
if grep -Fq 'https://github.com/cenvero/fleet/releases/' "${installer_file}"; then
  repository="cenvero/fleet" # the name before the repository was renamed
fi
release_base="https://github.com/${repository}/releases/download/v${version}/fleet_${version}_windows"
"${ROOT_DIR}/scripts/generate-winget-manifests.sh" "${version}" \
  "${release_base}_amd64.zip" "${x64_declared}" "${release_base}_arm64.zip" "${arm64_declared}" \
  "${expected_dir}" "$(installer_value ReleaseDate 1)" >/dev/null
for file in "${version_file}" "${installer_file}"; do
  diff -u "${expected_dir}/${file##*/}" "${file}" >&2 || { echo "unexpected content in ${file}" >&2; exit 1; }
done

# The texts in the locale manifest change between releases, so only its keys are
# compared: each at most once, and none the generator does not write.
top_level_keys() { grep -Eo '^[^[:space:]#][^:]*(:|$)' "$1" | sort; }
repeated="$(top_level_keys "${locale_file}" | uniq -d)"
unknown="$(comm -13 <(top_level_keys "${expected_dir}/${locale_file##*/}" | uniq) <(top_level_keys "${locale_file}" | uniq))"
if [ -n "${repeated}${unknown}" ]; then
  printf 'repeated or unexpected keys in %s:\n%s\n%s\n' "${locale_file}" "${repeated}" "${unknown}" >&2
  exit 1
fi

if command -v ruby >/dev/null 2>&1; then
  ruby -e 'require "yaml"; ARGV.each { |f| Psych.parse_file(f) or raise "empty YAML document: #{f}" }' "${version_file}" "${locale_file}" "${installer_file}"
else
  echo "note: ruby is not installed, so the YAML syntax of ${locale_file##*/} was not checked" >&2
fi

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print toupper($1)}'
  else shasum -a 256 "$1" | awk '{print toupper($1)}'
  fi
}

if [ "$#" -eq 3 ]; then
  x64_zip="$2"
  arm64_zip="$3"
  command -v unzip >/dev/null 2>&1 || { echo "unzip is required" >&2; exit 1; }
  for archive in "${x64_zip}" "${arm64_zip}"; do
    [ -s "${archive}" ] || { echo "missing release archive: ${archive}" >&2; exit 1; }
    members="$(unzip -Z1 "${archive}" | sed '/\/$/d')"
    [ "$(printf '%s\n' "${members}" | grep -Fxc 'fleet.exe')" -eq 1 ] || {
      echo "WinGet archive must contain one root fleet.exe: ${archive}" >&2
      printf '%s\n' "${members}" >&2
      exit 1
    }
    executables="$(printf '%s\n' "${members}" | grep -Ei '(^|/)[^/]+\.exe$' || true)"
    [ "${executables}" = "fleet.exe" ] || {
      echo "WinGet archive contains an unexpected executable: ${archive}" >&2
      printf '%s\n' "${executables}" >&2
      exit 1
    }
    if printf '%s\n' "${members}" | grep -Eq '(^/|(^|/)\.\.(/|$)|\\)'; then
      echo "WinGet archive contains an unsafe member path: ${archive}" >&2
      exit 1
    fi
  done
  [ "${x64_declared}" = "$(sha256_file "${x64_zip}")" ] || { echo "x64 manifest hash mismatch" >&2; exit 1; }
  [ "${arm64_declared}" = "$(sha256_file "${arm64_zip}")" ] || { echo "arm64 manifest hash mismatch" >&2; exit 1; }
fi

echo "WinGet manifest bundle validation passed: Cenvero.Fleet ${version}"
