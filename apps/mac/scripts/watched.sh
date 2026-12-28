#!/usr/bin/env bash
# watched.sh SECONDS COMMAND...: runs a program with a window, ends it when it
# takes too long, and exits with its status.
limit=$1; shift
log=$(mktemp)
"$@" > "$log" 2>&1 < /dev/null &
pid=$!
for _ in $(seq "$limit"); do kill -0 "$pid" 2>/dev/null || break; sleep 1; done
# What it is busy with, when it takes too long.
if kill -0 "$pid" 2>/dev/null; then sample "$pid" 2 -file /dev/stdout 2>/dev/null | sed -n '/Call graph/,/Total number/p' | awk '/Total number/ { exit } /Thread_/ { n++ } n == 1' | sed -E 's/^[ +|:!]*//; s/load address [^ ]+ \+ [^ ]+ *//' | cut -c1-200 | uniq > "$log.where"; { echo "busy with:"; head -5 "$log.where"; echo "..."; tail -60 "$log.where"; } >> "$log"; rm -f "$log.where"; fi
if kill -9 "$pid" 2>/dev/null; then echo "took longer than $limit seconds" >> "$log"; code=124; wait "$pid" 2>/dev/null; else wait "$pid"; code=$?; fi
cat "$log"
exit "$code"
