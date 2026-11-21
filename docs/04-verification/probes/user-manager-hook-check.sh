#!/usr/bin/env bash
# Проба ADR-0001 п. 11 б на временном пользователе: ExecStartPost=-+ в drop-in его user@<uid>.service, slice с RefuseManualStop; сеть хоста не трогается.
set -u
[ "$(id -u)" = 0 ] || { echo "запускать через sudo"; exit 1; }
NP=$(realpath "${1:?путь к bin/pa-nftprobe}")
TU=pa-probe; H=/var/tmp/pa-probe-home; LOG=/run/pa-probe.log
id "$TU" >/dev/null 2>&1 && { echo "пользователь $TU уже есть - стоп"; exit 1; }
useradd -m -d "$H" -s /usr/sbin/nologin "$TU" || exit 1
TUID=$(id -u "$TU"); DROP=/etc/systemd/system/user@$TUID.service.d; HOOK=$DROP/pa-probe-hook.sh
CGP="user.slice/user-$TUID.slice/user@$TUID.service/pagrp.slice"; SYS=/sys/fs/cgroup/$CGP
asu() { runuser -u "$TU" -- env XDG_RUNTIME_DIR=/run/user/$TUID timeout 10 "$@"; }
cleanup() {
  systemctl stop "user@$TUID.service" 2>/dev/null; rm -rf "$DROP" "$HOOK"; systemctl daemon-reload
  userdel -r "$TU" 2>/dev/null; rm -rf "$H" "$LOG"; ip netns del pahook 2>/dev/null
  echo "== уборка: пользователь $(id "$TU" >/dev/null 2>&1 && echo ОСТАЛСЯ || echo удалён), drop-in $([ -d "$DROP" ] && echo ОСТАЛСЯ || echo удалён), netns $(ip netns list | grep -c pahook)"
}
trap cleanup EXIT
ip netns add pahook

install -d -o "$TU" -g "$TU" "$H/.config/systemd/user/default.target.wants"
printf '[Unit]\nRefuseManualStop=yes\n[Install]\nWantedBy=default.target\n' > "$H/.config/systemd/user/pagrp.slice"
ln -s ../pagrp.slice "$H/.config/systemd/user/default.target.wants/pagrp.slice"
chown -R "$TU:$TU" "$H/.config"

cat > "$HOOK" <<EOF
#!/bin/sh
{ echo "hook: slice группы к началу ExecStartPost: \$([ -d $SYS ] && echo есть || echo нет)"
  runuser -u $TU -- env XDG_RUNTIME_DIR=/run/user/$TUID timeout 10 systemctl --user start pagrp.slice && echo "hook: slice запущен, inode \$(stat -c %i $SYS)"
  nsenter --net=/run/netns/pahook $NP load pa grp $CGP 0x64 && echo "hook: правило загружено"
} >> $LOG 2>&1
exit 0
EOF
chmod +x "$HOOK"
mkdir -p "$DROP"; printf '[Service]\nExecStartPost=-+%s\n' "$HOOK" > "$DROP/90-pa-probe.conf"
systemctl daemon-reload

echo "== 1. старт менеджера пользователя (как вход в сессию)"
systemctl start "user@$TUID.service"; sleep 2; sed 's/^/  /' "$LOG" 2>/dev/null || echo "  хук не отработал: $(systemctl show -p ExecStartPost --value "user@$TUID.service" | grep -o 'status=[^;]*')"
check() { local out; out=$(nsenter --net=/run/netns/pahook "$NP" check pa grp "$CGP" 0x64); echo "  сверка: $out (код $?)"; }
check
echo "== 2. ручная остановка slice группы"
echo "  $(asu systemctl --user stop pagrp.slice 2>&1 || true) | slice $([ -d "$SYS" ] && echo на месте || echo УДАЛЁН)"
I1=$(stat -c %i "$SYS"); : > "$LOG"
echo "== 3. перезапуск менеджера пользователя (как повторный вход)"
systemctl restart "user@$TUID.service"; sleep 2; sed 's/^/  /' "$LOG"
echo "  inode slice: $I1 -> $(stat -c %i "$SYS")"
check
