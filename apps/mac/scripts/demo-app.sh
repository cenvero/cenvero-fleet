#!/usr/bin/env bash
# demo-app.sh FLEET_APP OUTPUT_FOLDER: makes "Fleet Demo.app" from a finished
# Fleet.app: the same app, but only ever with example servers. It has settings of
# its own, never looks for fleet, and cannot install or update anything.
set -euo pipefail
from=$1; mkdir -p "$2"; app="$(cd "$2" && pwd)/Fleet Demo.app"
[ ! -e "$app" ] || { echo "$app is there already" >&2; exit 1; }
ditto "$from" "$app"
info="$app/Contents/Info.plist"
plutil -replace CFBundleIdentifier -string com.cenvero.fleet.app.demo "$info"
plutil -replace CFBundleName -string "Fleet Demo" "$info"
plutil -replace CFBundleDisplayName -string "Fleet Demo" "$info"
plutil -replace FleetDemo -bool YES "$info"
rm "$app/Contents/Helpers/fleet-setup"; rmdir "$app/Contents/Helpers"
codesign --force --options runtime --sign - "$app"
codesign --verify --deep --strict "$app"
(cd "$2" && ditto -c -k --keepParent "Fleet Demo.app" fleet-demo.zip)
echo "$2/fleet-demo.zip"
