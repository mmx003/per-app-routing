#!/bin/bash
# Замер: через сколько после старта Chrome переносит себя в свой scope.
D=$(mktemp -d)
for i in 1 2 3 4 5; do
  t0=$(date +%s%N)
  google-chrome-stable --headless=new --user-data-dir="$D/chr$i" --no-first-run about:blank >/dev/null 2>&1 & pid=$!
  start=$(cut -d: -f3 /proc/$pid/cgroup 2>/dev/null)
  while :; do
    cur=$(cut -d: -f3 /proc/$pid/cgroup 2>/dev/null) || break
    [ "$cur" != "$start" ] && break
    [ $(( ($(date +%s%N)-t0)/1000000 )) -gt 5000 ] && break
    sleep 0.005
  done
  echo "run $i: $(( ($(date +%s%N)-t0)/1000000 )) ms  -> ${cur##*/}"
  kill $pid; wait $pid 2>/dev/null; rm -rf "$D/chr$i"
done
