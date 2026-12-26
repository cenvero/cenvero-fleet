#!/usr/bin/env bash
# live-test.sh FLEET_APP OUTPUT_FOLDER: uses the app against a real daemon with
# three real agents on this machine (see LiveTest.swift). Everything is in a
# temporary folder.
set -euo pipefail
app=$1; out=$2; here=$(cd "$(dirname "$0")" && pwd); root=$(cd "$here/../../.." && pwd)
work=$(mktemp -d /tmp/fleet-live.XXXXXX)
export FLEET_PROGRAM="$work/bin/fleet" FLEET_CONFIG_DIR="$work/config" FLEET_LIVE="$out" FLEET_LIVE_PIDS="$work/pids" FLEET_NO_HELPER=1
trap '"$FLEET_PROGRAM" stop >/dev/null 2>&1 || true; [ -f "$work/pids" ] && xargs kill -9 < "$work/pids" 2>/dev/null; rm -rf "$work"' EXIT
mkdir -p "$out" "$work/bin"
(cd "$root" && go build -o "$work/bin/fleet" ./cmd/fleet && go build -o "$work/bin/fleet-agent" ./cmd/fleet-agent)
: > "$work/pids"
"$here/live-servers.sh" "$work" > "$work/servers.log" 2>&1 &
status=0
"$here/watched.sh" 540 "$app/Contents/MacOS/Fleet" || status=$?
if [ "$status" != 0 ]; then
  echo "== adding the servers"; cat "$work/servers.log"
  echo "== daemon"; tail -40 "$FLEET_CONFIG_DIR"/logs/*.log "$FLEET_CONFIG_DIR"/data/*.log 2>/dev/null || true
fi
exit "$status"
