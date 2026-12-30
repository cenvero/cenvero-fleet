#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright (C) 2026 Cenvero / Shubhdeep Singh
# sign-app.sh APP [IDENTITY]: signs a finished Fleet.app, from the inside out: the
# app's signature covers the helper's. IDENTITY is a code signing identity
# ("Developer ID Application: ..."); without one the app is signed for this Mac only.
set -euo pipefail
app=$1; identity=${2:--}
sign=(--force --options runtime --sign "$identity")
[ "$identity" = - ] || sign+=(--timestamp)
codesign "${sign[@]}" "$app/Contents/Helpers/fleet-setup"
codesign "${sign[@]}" "$app"
codesign --verify --deep --strict "$app"
