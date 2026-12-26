#!/usr/bin/env bash
# build-app.sh [OUTPUT_FOLDER]: builds Fleet.app (release, ad-hoc signed).
set -euo pipefail
cd "$(dirname "$0")/.."
out=${1:-.build/app}; app="$out/Fleet.app"
swift build -c release --product Fleet
bin=$(swift build -c release --show-bin-path)
rm -rf "$app"; mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
cp "$bin/Fleet" "$app/Contents/MacOS/Fleet"
cp Resources/Info.plist "$app/Contents/Info.plist"
# Resources of the packages the app uses.
find "$bin" -maxdepth 1 -name '*.bundle' -exec cp -R {} "$app/Contents/Resources/" \;
xcrun actool Resources/AppIcon.icon Resources/Assets.xcassets --compile "$app/Contents/Resources" --app-icon AppIcon --accent-color AccentColor \
  --output-partial-info-plist "$out/icon.plist" --platform macosx --minimum-deployment-target 26.0 --target-device mac >/dev/null
codesign --force --sign - --options runtime "$app"
codesign --verify --strict "$app"
echo "$app"
