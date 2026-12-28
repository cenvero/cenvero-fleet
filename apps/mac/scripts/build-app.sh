#!/usr/bin/env bash
# build-app.sh [OUTPUT_FOLDER]: builds Fleet.app (release).
#
#   APP_VERSION     version of the app (default: the one in Info.plist)
#   APP_UNIVERSAL=1 for Apple silicon and Intel; otherwise for this Mac only
#   APP_IDENTITY    code signing identity ("Developer ID Application: ...");
#                   without it the app is signed for this Mac only (ad hoc)
set -euo pipefail
cd "$(dirname "$0")/.."
out=${1:-.build/app}; mkdir -p "$out"; app="$(cd "$out" && pwd)/Fleet.app"
arches=(); goarches=("$(go env GOARCH)")
if [ "${APP_UNIVERSAL:-}" = 1 ]; then arches=(--arch arm64 --arch x86_64); goarches=(arm64 amd64); fi
swift build -c release --product Fleet ${arches[@]+"${arches[@]}"} 2>&1 | tee "$out/build.log" ||
  { python3 scripts/who-crashed.py < "$out/build.log" || true; exit 1; }
bin=$(swift build -c release --show-bin-path ${arches[@]+"${arches[@]}"})

rm -rf "$app"; mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources" "$app/Contents/Helpers"
cp "$bin/Fleet" "$app/Contents/MacOS/Fleet"
cp Resources/Info.plist "$app/Contents/Info.plist"
if [ -n "${APP_VERSION:-}" ]; then
  version=${APP_VERSION#v}
  [[ "$version" =~ ^([0-9]+\.[0-9]+\.[0-9]+)(-[0-9A-Za-z.]+)?$ ]] || { echo "APP_VERSION must be like 1.2.3 or 1.2.3-beta.1" >&2; exit 1; }
  plutil -replace CFBundleShortVersionString -string "$version" "$app/Contents/Info.plist"
  plutil -replace CFBundleVersion -string "${BASH_REMATCH[1]}" "$app/Contents/Info.plist"
fi

# Installs fleet where it is missing and updates this app; the same Go code
# that updates fleet.
helpers=()
for arch in "${goarches[@]}"; do
  (cd ../.. && CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -trimpath -ldflags "-s -w" -o "$app/Contents/Helpers/fleet-setup-$arch" ./cmd/fleet-setup)
  helpers+=("$app/Contents/Helpers/fleet-setup-$arch")
done
lipo -create -output "$app/Contents/Helpers/fleet-setup" "${helpers[@]}"; rm "${helpers[@]}"

# Resources of the packages the app uses.
find "$bin" -maxdepth 1 -name '*.bundle' -exec cp -R {} "$app/Contents/Resources/" \;
# The icon is a picture with drawings of its own for the small sizes. The system gives it its shape and its light.
cp Resources/AppIcon.icns "$app/Contents/Resources/AppIcon.icns"
xcrun actool Resources/Assets.xcassets --compile "$app/Contents/Resources" --accent-color AccentColor \
  --output-partial-info-plist "$out/icon.plist" --platform macosx --minimum-deployment-target 26.0 --target-device mac >/dev/null
# Without it the side bar and what is selected are blue: colour is for problems only.
xcrun assetutil --info "$app/Contents/Resources/Assets.car" | grep '"AccentColor"' >/dev/null || { echo "the app has no accent colour" >&2; exit 1; }

# From the inside out: the app's signature covers the helper's.
sign=(--force --options runtime --sign "${APP_IDENTITY:--}")
[ -z "${APP_IDENTITY:-}" ] || sign+=(--timestamp)
codesign "${sign[@]}" "$app/Contents/Helpers/fleet-setup"
codesign "${sign[@]}" "$app"
codesign --verify --deep --strict "$app"
echo "$app"
