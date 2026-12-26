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
servers() {
  until ls "$FLEET_CONFIG_DIR"/keys/*.pub >/dev/null 2>&1; do sleep 0.2; done
  sleep 4 # the app shows that it has no servers yet
  cat "$FLEET_CONFIG_DIR"/keys/*.pub > "$work/authorized"; chmod 600 "$work/authorized"
  sed -i.bak 's/^\( *metrics_poll_interval *= *\).*/\1"5s"/' "$FLEET_CONFIG_DIR/config.toml"; grep metrics_poll_interval "$FLEET_CONFIG_DIR/config.toml"
  "$FLEET_PROGRAM" restart
  port=22320
  for name in db-01 web-01 stage-01; do
    port=$((port + 1))
    "$work/bin/fleet-agent" serve --mode direct --listen "127.0.0.1:$port" --host-key "$work/host-$name" --authorized-keys "$work/authorized" > "$work/$name.log" 2>&1 &
    echo $! >> "$work/pids"
    for _ in $(seq 50); do nc -z 127.0.0.1 "$port" && break; sleep 0.1; done
    "$FLEET_PROGRAM" server add "$name" 127.0.0.1 --mode direct --port "$port" --no-agent
    case $name in stage-*) env=staging;; *) env=prod;; esac
    "$FLEET_PROGRAM" tag "$name" "env=$env" "role=${name%-*}"
  done
}
servers > "$work/servers.log" 2>&1 &
status=0
"$here/watched.sh" 330 "$app/Contents/MacOS/Fleet" || status=$?
if [ "$status" != 0 ]; then
  echo "== adding the servers"; cat "$work/servers.log"
  echo "== daemon"; tail -40 "$FLEET_CONFIG_DIR"/logs/*.log "$FLEET_CONFIG_DIR"/data/*.log 2>/dev/null || true
fi
exit "$status"
