#!/usr/bin/env bash
# Только счётчики в отдельной таблице nft: пакеты и маршруты не меняются, всё убирается при выходе.
set -u
[ "$(id -u)" = 0 ] || { echo "запускать через sudo"; exit 1; }
U=${SUDO_USER:?запускать через sudo от своего пользователя}; UI=$(id -u "$U"); HOMEU=$(getent passwd "$U" | cut -d: -f6)
CG="user.slice/user-$UI.slice/user@$UI.service/pacheck.slice"
SYS=/sys/fs/cgroup/$CG
UNITF=$HOMEU/.config/systemd/user/pacheck.slice
asuser() { sudo -u "$U" XDG_RUNTIME_DIR=/run/user/$UI DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$UI/bus "$@"; }
cleanup() {
  nft delete table inet pacheck 2>/dev/null
  asuser systemctl --user stop pacheck-hold.service pacheck.slice 2>/dev/null
  rm -f "$UNITF"; asuser systemctl --user daemon-reload
  echo "== уборка: таблица pacheck $(nft list table inet pacheck >/dev/null 2>&1 && echo ОСТАЛАСЬ || echo удалена), slice $([ -d "$SYS" ] && echo ОСТАЛСЯ || echo удалён)"
}
trap cleanup EXIT
slice_state() { [ -d "$SYS" ] && echo "есть (inode $(stat -c %i "$SYS"))" || echo "нет"; }
ping_in_slice() { asuser systemd-run --user --scope --quiet --slice=pacheck.slice ping -c3 -i0.2 -q 127.0.0.1 >/dev/null; }
new_table() { nft delete table inet pacheck 2>/dev/null; nft add table inet pacheck && nft add chain inet pacheck out '{ type filter hook output priority 0; policy accept; }'; }
add_rules() { for L in 4 5; do echo -n "  правило level $L: "; nft add rule inet pacheck out socket cgroupv2 level $L "\"$CG\"" counter 2>&1 && echo загружено; done; }
counters() { nft list chain inet pacheck out 2>&1 | grep -E 'counter|Error' | sed 's/^\s*/  /'; }

echo "== 1. slice ещё нет: загрузится ли правило?"
echo "  slice: $(slice_state)"
new_table; add_rules

echo "== 2. slice есть: совпадает ли трафик из него (и какой level верный)?"
asuser systemd-run --user --quiet --unit=pacheck-hold --slice=pacheck.slice sleep 600
sleep 1; echo "  slice: $(slice_state)"
new_table; add_rules
ping_in_slice; ping -c3 -i0.2 -q 127.0.0.1 >/dev/null   # ping вне slice не должен попасть в счётчик
counters

echo "== 3. slice опустел и создан заново: совпадает ли старое правило?"
asuser systemctl --user stop pacheck-hold.service; sleep 2
echo "  slice после опустения: $(slice_state)"
ping_in_slice
echo "  slice после нового запуска: $(slice_state)"
counters

echo "== 4. постоянный slice-юнит: переживает ли опустение?"
asuser mkdir -p "$(dirname "$UNITF")"
printf '[Unit]\nDescription=pacheck test slice\n' | asuser tee "$UNITF" >/dev/null
asuser systemctl --user daemon-reload; asuser systemctl --user start pacheck.slice; sleep 1
echo "  slice после start (пустой): $(slice_state)"
new_table; add_rules
ping_in_slice; sleep 2
echo "  slice после завершения процесса: $(slice_state)"
ping_in_slice
counters
