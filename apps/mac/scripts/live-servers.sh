#!/usr/bin/env bash
# live-servers.sh WORK_FOLDER: waits until somebody has set fleet up in
# $FLEET_CONFIG_DIR, stops its daemon (whoever uses it has to start it again),
# and adds three servers whose agents run on this machine. Used by live-test.sh.
set -euo pipefail
work=$1
until ls "$FLEET_CONFIG_DIR"/keys/*.pub >/dev/null 2>&1; do sleep 0.2; done
sleep "${FLEET_LIVE_PAUSE:-4}" # the app shows that it has no servers yet
cat "$FLEET_CONFIG_DIR"/keys/*.pub > "$work/authorized"; chmod 600 "$work/authorized"
sed -i.bak 's/^\( *metrics_poll_interval *= *\).*/\1"5s"/' "$FLEET_CONFIG_DIR/config.toml"
"$FLEET_PROGRAM" stop
port=22320
for name in db-01 web-01 stage-01; do
  port=$((port + 1))
  "$work/bin/fleet-agent" serve --mode direct --listen "127.0.0.1:$port" --host-key "$work/host-$name" --authorized-keys "$work/authorized" > "$work/$name.log" 2>&1 &
  echo $! >> "$work/pids"
  for _ in $(seq 50); do (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null && break; sleep 0.1; done
  "$FLEET_PROGRAM" server add "$name" 127.0.0.1 --mode direct --port "$port" --no-agent
  case $name in stage-*) env=staging;; *) env=prod;; esac
  "$FLEET_PROGRAM" tag "$name" "env=$env" "role=${name%-*}"
done
