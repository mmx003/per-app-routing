#!/bin/bash
# Без root: как Electron, запущенный из терминала, называет свой scope; $1 - бинарник Electron.
EL="${1:?путь к бинарнику Electron}"; D=$(mktemp -d); trap 'rm -rf "$D"' EXIT
mkdir "$D/app"
echo '{"name":"patest-app","version":"0.0.1","desktopName":"patest-desk.desktop","main":"main.js"}' > "$D/app/package.json"
echo "const {app}=require('electron');app.setPath('userData', process.argv[2]);app.disableHardwareAcceleration();app.whenReady().then(()=>setTimeout(()=>app.quit(),4000));" > "$D/app/main.js"
for envd in "" "CHROME_DESKTOP=other.desktop"; do
  t0=$(date +%s%N)
  env $envd "$EL" "$D/app" "$D/ud" >/dev/null 2>&1 & pid=$!
  start=$(cut -d: -f3 /proc/$pid/cgroup); cur=$start
  while kill -0 $pid 2>/dev/null; do cur=$(cut -d: -f3 /proc/$pid/cgroup 2>/dev/null); [ "$cur" != "$start" ] && break; [ $(( ($(date +%s%N)-t0)/1000000 )) -gt 3000 ] && break; sleep 0.005; done
  echo "electron [${envd:-без CHROME_DESKTOP}] $(( ($(date +%s%N)-t0)/1000000 )) ms: ${start##*/} -> ${cur##*/}"
  wait $pid 2>/dev/null
done
