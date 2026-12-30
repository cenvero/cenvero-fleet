#!/usr/bin/env bash
# The app for everyone, in two steps that .github/workflows/release-apps.yml runs on
# two machines: code of other projects takes part in building the app, and that must
# not happen where the certificate is.
#
# release-app.sh --build VERSION ARCHIVE: builds the app for both kinds of Mac and puts
# it into the zip file ARCHIVE. Needs no secrets, and refuses to run with them.
#
# release-app.sh VERSION CHANNEL ARCHIVE OUTPUT_FOLDER: signs the app in ARCHIVE and
# makes fleet-app_X.Y.Z_darwin_universal.zip (what the app updates itself with) and
# Fleet-X.Y.Z.dmg (what people download). Runs nothing but this script, sign-app.sh and
# tools of the system, and never the app.
#
# Signs with the Developer ID certificate in APPLE_CERTIFICATE (a .p12, base64)
# and APPLE_CERTIFICATE_PASSWORD, and has Apple notarize the result with the
# App Store Connect key APPLE_NOTARY_KEY (.p8 text), APPLE_NOTARY_KEY_ID and
# APPLE_NOTARY_ISSUER. Only a beta or alpha can be built without them.
#
# release-app.sh --check builds nothing: it tries the certificate and the
# notary key, so that a wrong one is found before a release.
set -euo pipefail
cd "$(dirname "$0")/.."
secrets=(APPLE_CERTIFICATE APPLE_CERTIFICATE_PASSWORD APPLE_NOTARY_KEY APPLE_NOTARY_KEY_ID APPLE_NOTARY_ISSUER)
if [ "${1:-}" = --build ]; then
  version=${2#v}; archive=$3
  for name in "${secrets[@]}"; do [ -z "${!name:-}" ] || { echo "::error::$name must not be where the app is built" >&2; exit 1; }; done
  work="$(mktemp -d)"; trap 'rm -rf "$work"' EXIT
  APP_VERSION="$version" APP_UNIVERSAL=1 scripts/build-app.sh "$work/app"
  ditto -c -k --keepParent "$work/app/Fleet.app" "$archive"
  exit 0
fi
check=
if [ "${1:-}" = --check ]; then check=1; channel=check; else version=${1#v}; channel=$2; archive=$3; mkdir -p "$4"; out="$(cd "$4" && pwd)"; fi
work="$(mktemp -d)"; keychain="$work/release.keychain-db"
cleanup() { security delete-keychain "$keychain" >/dev/null 2>&1 || true; rm -rf "$work"; }
trap cleanup EXIT

signed=1; given=
for name in "${secrets[@]}"; do
  if [ -n "${!name:-}" ]; then given=1; else signed=; missing="${missing:-} $name"; fi
done
if [ -z "$signed" ] && [ -n "$check" ]; then
  [ -z "$given" ] || { echo "::error::some Apple secrets are missing:$missing" >&2; exit 1; }
  echo "::notice::no Apple secrets yet: the app can only be released as a beta that macOS blocks on other computers"
  exit 0
elif [ -z "$signed" ]; then
  [ "$channel" != stable ] || { echo "::error::a stable app must be signed and notarized; missing:$missing" >&2; exit 1; }
  echo "::warning::not signed for other Macs; missing:$missing"
else
  password="$(openssl rand -hex 24)"
  (umask 077; printf '%s' "$APPLE_CERTIFICATE" | base64 -D >"$work/certificate.p12"; printf '%s\n' "$APPLE_NOTARY_KEY" >"$work/notary.p8")
  security create-keychain -p "$password" "$keychain"
  security set-keychain-settings -lut 3600 "$keychain"
  security unlock-keychain -p "$password" "$keychain"
  security import "$work/certificate.p12" -k "$keychain" -P "$APPLE_CERTIFICATE_PASSWORD" -T /usr/bin/codesign >/dev/null
  security set-key-partition-list -S apple-tool:,apple: -s -k "$password" "$keychain" >/dev/null
  # codesign looks in the listed keychains only.
  security list-keychains -d user -s "$keychain" login.keychain-db
  APP_IDENTITY="$(security find-identity -v -p codesigning "$keychain" | sed -n 's/.*"\(Developer ID Application: .*\)"/\1/p' | head -1)"
  [ -n "$APP_IDENTITY" ] || { echo "::error::APPLE_CERTIFICATE holds no Developer ID Application certificate" >&2; exit 1; }
fi
notarize() { # FILE
  xcrun notarytool submit "$1" --key "$work/notary.p8" --key-id "$APPLE_NOTARY_KEY_ID" --issuer "$APPLE_NOTARY_ISSUER" --wait --timeout 30m
}

if [ -n "$check" ]; then
  cp /usr/bin/true "$work/probe"
  codesign --force --timestamp --options runtime --sign "$APP_IDENTITY" "$work/probe" 2>/dev/null || { echo "::error::the certificate does not sign" >&2; exit 1; }
  # What was notarized before is nobody's business in a public log.
  xcrun notarytool history --key "$work/notary.p8" --key-id "$APPLE_NOTARY_KEY_ID" --issuer "$APPLE_NOTARY_ISSUER" >/dev/null 2>&1 \
    || { echo "::error::Apple does not accept APPLE_NOTARY_KEY with its key ID and issuer" >&2; exit 1; }
  echo "the certificate signs, and the notary service accepts the key"
  exit 0
fi

ditto -x -k "$archive" "$work/app"
app="$work/app/Fleet.app"
# Only this app, whole and unchanged since it was built, gets the signature.
[ "$(ls -A "$work/app")" = Fleet.app ] || { echo "::error::$archive holds something else than Fleet.app" >&2; exit 1; }
codesign --verify --deep --strict "$app"
plist() { plutil -extract "$1" raw -o - "$app/Contents/Info.plist"; }
[ "$(plist CFBundleIdentifier)" = com.cenvero.fleet.app ] && [ "$(plist CFBundleShortVersionString)" = "$version" ] || { echo "::error::$archive is not version $version of the app" >&2; exit 1; }
[ "$(lipo -archs "$app/Contents/MacOS/Fleet" | tr ' ' '\n' | sort | xargs)" = "arm64 x86_64" ]
if [ -n "$signed" ]; then
  scripts/sign-app.sh "$app" "$APP_IDENTITY"
  ditto -c -k --keepParent "$app" "$work/notarize.zip"
  notarize "$work/notarize.zip"
  xcrun stapler staple "$app"
  spctl --assess --type execute "$app"
fi
ditto -c -k --keepParent "$app" "$out/fleet-app_${version}_darwin_universal.zip"

# The window people drag the app from.
mkdir "$work/disk"; ditto "$app" "$work/disk/Fleet.app"; ln -s /Applications "$work/disk/Applications"
dmg="$out/Fleet-${version}.dmg"
hdiutil create -quiet -volname "Fleet" -srcfolder "$work/disk" -fs APFS -format ULFO "$dmg"
if [ -n "$signed" ]; then
  codesign --force --timestamp --sign "$APP_IDENTITY" "$dmg"
  notarize "$dmg"
  xcrun stapler staple "$dmg"
fi
ls -l "$out"
