#!/usr/bin/env bash
# Без root: KWrite запускается штатным запускателем KDE (KIO, как из меню), проверяем, в какой cgroup он попал.
set -u
DROP=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/app-org.kde.kwrite-.scope.d
cleanup() { pkill -x kwrite 2>/dev/null; rm -rf "$DROP"; systemctl --user daemon-reload; systemctl --user stop pacheck.slice 2>/dev/null; echo "== уборка: drop-in $([ -d "$DROP" ] && echo ОСТАЛСЯ || echo удалён)"; }
trap cleanup EXIT
pgrep -x kwrite >/dev/null && { echo "KWrite уже запущен - закройте его"; exit 1; }
launch() {
  kioclient5 exec /usr/share/applications/org.kde.kwrite.desktop >/dev/null 2>&1 &
  for i in $(seq 1 30); do P=$(pgrep -x kwrite | head -1); [ -n "$P" ] && break; sleep 0.5; done
  [ -z "${P:-}" ] && { echo "не запустился"; return; }
  sleep 1; sed -n 's|.*user@[0-9]*\.service/||p' /proc/$P/cgroup
  pkill -x kwrite; sleep 1
}
echo "1 без настройки:   $(launch)"
mkdir -p "$DROP"; printf '[Scope]\nSlice=pacheck.slice\n' > "$DROP/pacheck.conf"; systemctl --user daemon-reload
echo "2 с drop-in Slice=: $(launch)"
