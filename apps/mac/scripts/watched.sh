#!/usr/bin/env bash
# watched.sh SECONDS COMMAND...: runs a program with a window, ends it when it
# takes too long, and exits with its status.
limit=$1; shift
log=$(mktemp)
"$@" > "$log" 2>&1 < /dev/null &
pid=$!
for _ in $(seq "$limit"); do kill -0 "$pid" 2>/dev/null || break; sleep 1; done
if kill -9 "$pid" 2>/dev/null; then echo "took longer than $limit seconds" >> "$log"; code=124; wait "$pid" 2>/dev/null; else wait "$pid"; code=$?; fi
cat "$log"
exit "$code"
