#!/usr/bin/env bash
# Без root: запускает "snap run --shell" (само приложение не стартует) и смотрит, в какой cgroup оказался процесс.
set -u
[ "$(id -u)" != 0 ] || { echo "запускать от своего пользователя, не через sudo"; exit 1; }
DROPDIR=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
APPS=(discord.discord telegram-desktop.telegram-desktop datagrip.datagrip)
cleanup() {
  rm -rf "$DROPDIR"/snap.*-.scope.d/pacheck.conf
  rmdir "$DROPDIR"/snap.*-.scope.d 2>/dev/null
  systemctl --user daemon-reload
  systemctl --user stop pacheck.slice 2>/dev/null
  echo "== уборка: drop-in $(ls "$DROPDIR"/snap.*-.scope.d/pacheck.conf 2>/dev/null | wc -l) осталось"
}
trap cleanup EXIT
where() { snap run --shell "$1" -c 'cat /proc/self/cgroup' 2>&1 | sed -n 's|.*user@[0-9]*\.service/||p' | head -1; }
verdict() { case "$1" in pacheck.slice/*) echo "В ГРУППЕ  $1";; *) echo "мимо      $1";; esac; }

for A in "${APPS[@]}"; do
  SNAP=${A%%.*}; APP=${A#*.}
  [ "$APP" = "$SNAP" ] && RUN=$SNAP || RUN=$A
  echo "== $A ($(snap list "$SNAP" 2>/dev/null | awk 'NR==2{print $6}'))"
  echo "  0 без обёртки:          $(verdict "$(where "$RUN")")"
  echo "  1 обёртка systemd-run:  $(verdict "$(systemd-run --user --scope --quiet --slice=pacheck.slice bash -c "$(declare -f where); where $RUN")")"
  D="$DROPDIR/snap.$SNAP.$APP-.scope.d"; mkdir -p "$D"
  printf '[Scope]\nSlice=pacheck.slice\n' > "$D/pacheck.conf"; systemctl --user daemon-reload
  echo "  2 drop-in Slice=:       $(verdict "$(where "$RUN")")"
  rm -f "$D/pacheck.conf"; rmdir "$D"; systemctl --user daemon-reload
  echo "  3 scope с именем snap:  $(verdict "$(systemd-run --user --scope --quiet --slice=pacheck.slice --unit="snap.$SNAP.$APP-pacheck$RANDOM" bash -c "$(declare -f where); where $RUN")")"
done
