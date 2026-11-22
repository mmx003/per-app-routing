#!/usr/bin/env bash
# Проба поиска выпавших приложений и поля prefixes на временном пользователе и в тестовых netns (patest - "машина", paout - "интернет"): настоящий менеджер systemd пользователя создаёт scope приложения по новой схеме имён, сверку запускает настоящий таймер хука (pa-applyprobe через wrapper), drop-in пишет и снимает pa-applyprobe через apply; запуск от root на стенде, не на рабочей машине; сеть хоста не трогается, хуки apply уходят в /run/systemd/system и снимаются уборкой. Без службы уведомлений рабочего стола доставку уведомления проба не проверяет: она наблюдает вызов Notify на шине пользователя и запуск транзиентной службы в журнале менеджера и печатает их как сведения, а не как проверку.
set -u
[ "$(id -u)" = 0 ] || { echo "запускать через sudo"; exit 1; }
AP=$(realpath "${1:?путь к bin/pa-applyprobe}")
HS() { { ip rule show; ip -6 rule show; nft list tables; } 2>&1; }
HB=$(HS)
HOOKFILES() { { ls /etc/systemd/system/user@*.service.d/90-per-app-routing.conf /etc/systemd/system/per-app-routing-restore.* /etc/NetworkManager/dispatcher.d/90-per-app-routing; } 2>/dev/null; }
[ -z "$(HOOKFILES)" ] && [ "$(systemctl show -p LoadState --value per-app-routing-restore.timer)" = not-found ] && [ "$(systemctl show -p LoadState --value per-app-routing-restore.service)" = not-found ] || { echo "на хосте уже стоят хуки утилиты - стоп"; exit 1; }
TU=pa-probe; H=/var/tmp/pa-probe-home
id "$TU" >/dev/null 2>&1 && { echo "пользователь $TU уже есть - стоп"; exit 1; }
D=$(mktemp -d /run/pa-dropout-probe.XXXXXX) || exit 1; chmod 700 "$D"
WD=$(mktemp -d /usr/local/lib/pa-dropout-probe.XXXXXX) || exit 1; chmod 755 "$WD"
CFG=$D/config.yaml; ST=$D/state; EX=$D/exits; WR=$WD/pa-wrap; SD=/run/systemd/system; MEM=$D/run/dropout-reported
useradd -m -d "$H" -s /usr/sbin/nologin "$TU" || exit 1
TUID=$(id -u "$TU"); UNIT=$H/.config/systemd/user/probe.slice; DROP=$H/.config/systemd/user; CONF=90-per-app-routing.conf
FLAGS=/run/per-app-routing/open/$TUID
MON=$D/notify-monitor.out
asu() { runuser -u "$TU" -- env XDG_RUNTIME_DIR=/run/user/$TUID DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$TUID/bus timeout 10 "$@"; }
T() { nsenter --net=/run/netns/patest "$@"; }
O() { nsenter --net=/run/netns/paout "$@"; }
cleanup() {
  [ -n "${MONPID:-}" ] && kill "$MONPID" 2>/dev/null
  systemctl stop per-app-routing-restore.timer per-app-routing-restore.service 2>/dev/null
  systemctl disable per-app-routing-restore.timer >/dev/null 2>&1
  systemctl stop "user@$TUID.service" 2>/dev/null
  rm -rf "$SD/user@$TUID.service.d" "$SD/per-app-routing-restore.service" "$SD/per-app-routing-restore.timer" /etc/systemd/system/timers.target.wants/per-app-routing-restore.timer
  systemctl daemon-reload
  userdel -r "$TU" 2>/dev/null; rm -rf "$H" "$D" "$WD" "$FLAGS"; rmdir /run/per-app-routing/open /run/per-app-routing 2>/dev/null; ip netns del patest 2>/dev/null; ip netns del paout 2>/dev/null
  if [ "$(HS)" = "$HB" ]; then echo "== сеть хоста: ip rule, ip -6 rule и таблицы nft те же, что до пробы"; else echo "== НЕ ТАК: сеть хоста изменилась"; diff <(echo "$HB") <(HS) | head -20; FAIL=1; fi
  echo "== уборка: пользователь $(id "$TU" >/dev/null 2>&1 && echo ОСТАЛСЯ || echo удалён), netns $(ip netns list | grep -c -E 'patest|paout') осталось, каталог пробы $([ -d "$D" ] && echo ОСТАЛСЯ || echo удалён), хуки на хосте $([ -z "$(HOOKFILES)" ] && [ ! -e "$SD/per-app-routing-restore.timer" ] && echo сняты || echo ОСТАЛИСЬ)"
  [ "$FAIL" = 0 ] && echo "== ИТОГ: все проверки пройдены" || echo "== ИТОГ: есть расхождения"
  exit "$FAIL"
}
FAIL=0
trap cleanup EXIT
ok() { if [ "$2" = "$3" ]; then echo "  ok: $1"; else echo "  НЕ ТАК: $1 (получено '$2', ожидалось '$3')"; FAIL=1; fi; }
wait_for() { local d=$1 lim=$2 t0; shift 2; t0=$(date +%s.%N); until "$@"; do awk -v a="$t0" -v b="$(date +%s.%N)" -v l="$lim" 'BEGIN{exit !(b-a>l)}' && { echo "  НЕ ТАК: $d (не наступило за $lim с)"; FAIL=1; return 1; }; sleep 0.5; done; echo "  ok: $d ($(awk -v a="$t0" -v b="$(date +%s.%N)" 'BEGIN{printf "%.1f", b-a}') с)"; }

# --- сеть: как в menu-binding-check.sh
ip netns add patest; ip netns add paout
ip link add wlp netns patest type veth peer name wlp-peer netns paout
ip link add vpn netns patest type veth peer name vpn-peer netns paout
for n in patest paout; do ip -n $n link set lo up; done
T ip addr add 10.1.0.2/24 dev wlp; T ip addr add 10.2.0.2/24 dev vpn
T ip -6 addr add fd01::2/64 dev wlp nodad; T ip -6 addr add fd02::2/64 dev vpn nodad
O ip addr add 10.1.0.1/24 dev wlp-peer; O ip addr add 10.2.0.1/24 dev vpn-peer
O ip -6 addr add fd01::1/64 dev wlp-peer nodad; O ip -6 addr add fd02::1/64 dev vpn-peer nodad
for i in wlp vpn; do T ip link set $i up; O ip link set $i-peer up; done
T ip route add default via 10.1.0.1 dev wlp metric 600
T ip route add default via 10.2.0.1 dev vpn metric 700
T ip -6 route add default via fd01::1 dev wlp metric 600
T ip -6 route add default via fd02::1 dev vpn metric 700
PA() { T "$AP" -config "$CFG" -state "$ST" -run "$D/run" -system "$SD" -dispatcher "$D/dispatcher.d" -exits "$EX" -exe "$WR" "$@"; }
apply() { PA apply 2>&1; echo "  код apply: $?"; [ -n "${NOTIMER:-}" ] && systemctl stop per-app-routing-restore.timer; }
printf '#!/bin/sh\nexec nsenter --net=/run/netns/patest %s -config %s -state %s -run %s -system %s -dispatcher %s -exits %s -exe %s "$@"\n' "$AP" "$CFG" "$ST" "$D/run" "$SD" "$D/dispatcher.d" "$EX" "$WR" > "$WR"; chmod 755 "$WR"
mkdir -p "$D/dispatcher.d"; chmod 755 "$D/dispatcher.d"
cfg_group() { printf 'groups:\n  probe:\n    user: %s\n    exit: Probe\n%b' "$TU" "$1" > "$CFG"; chmod 600 "$CFG"; }
printf 'Probe=vpn\n' > "$EX"
APPID=padrop; PREFIX=app-newl-$APPID-.scope; PREFIX2=app-newl3-$APPID-.scope
cfg_group "    apps: [$APPID]\n"
systemctl start "user@$TUID.service"; sleep 2

unit_prop() { asu systemctl --user show -p "$2" --value "$1" 2>&1 | head -1; }
in_group() { case "$(unit_prop "$1" ControlGroup)" in */probe.slice/*) echo да ;; *) echo нет ;; esac; }
# scope_bg <имя юнита> <секунд>: scope приложения по схеме запускателя (systemd-run --scope держит процесс, пока жив sleep)
scope_bg() { runuser -u "$TU" -- env XDG_RUNTIME_DIR=/run/user/$TUID timeout "$2" systemd-run --user --scope --quiet --unit="$1" sleep "$2" >/dev/null 2>&1 & sleep 1.5; }
JR() { journalctl -u per-app-routing-restore.service --no-pager -o cat --since "$T0" 2>/dev/null; }
named_ge1() { [ "$(named "$1")" -ge 1 ]; }
named() { JR | grep -c "приложение $APPID группы probe запущено вне группы: юнит $1;"; }
own_files() { local n=0 d; for d in "$DROP"/*.d; do [ "$(head -c 19 "$d/$CONF" 2>/dev/null)" = "# per-app-routing: " ] && n=$((n+1)); done; echo $n; }

echo "== 0. apply: набор приложения записан, хуки и таймер стоят; пользователь вошёл, группа открыта"
OUT=$(apply); echo "$OUT" | sed 's/^/    /'
ok "код apply" "$(echo "$OUT" | grep -c 'код apply: 0')" 1
ok "файлов утилиты: четыре каталога на приложение" "$(own_files)" 4
ok "таймер сверки идёт" "$(systemctl is-active per-app-routing-restore.timer)" active
T0=$(date '+%F %T')
runuser -u "$TU" -- env XDG_RUNTIME_DIR=/run/user/$TUID busctl --user monitor --match "type='method_call',interface='org.freedesktop.Notifications',member='Notify'" > "$MON" 2>&1 &
MONPID=$!

echo "== 1. юнит по новой схеме имён вне группы: строка в журнале сервиса сверки с готовым префиксом не позже 30 с"
scope_bg "app-newl-$APPID-1.scope" 240
ok "юнит вне группы (в app.slice)" "$(in_group "app-newl-$APPID-1.scope")" нет
wait_for "сервис сверки назвал юнит" 30 named_ge1 "app-newl-$APPID-1.scope"
ok "строка называет готовый префикс" "$(JR | grep -c "prefixes: \['$PREFIX'\]")" 1
ok "строка в журнале с приоритетом warning" "$(journalctl -u per-app-routing-restore.service --no-pager -p warning -o cat --since "$T0" 2>/dev/null | grep -c "запущено вне группы")" 1
ok "память сообщённого записана (0600, юнит в ней)" "$(stat -c %a "$MEM" 2>/dev/null) $(grep -c "app-newl-$APPID-1.scope" "$MEM" 2>/dev/null)" "600 1"
echo "  сведения: уведомление: запусков транзиентной службы в журнале менеджера $(journalctl -u "user@$TUID.service" --no-pager -o cat --since "$T0" 2>/dev/null | grep -c 'уведомление о приложении вне группы'), вызовов Notify на шине $(grep -c Notify "$MON" 2>/dev/null)"

echo "== 2. повторные проходы о том же юните молчат"
sleep 35
ok "строка о юните одна за два и более периода таймера" "$(named "app-newl-$APPID-1.scope")" 1
OUT=$(PA restore 2>&1); echo "  код restore: $?"
ok "ручной restore не повторяет строку" "$(echo "$OUT" | grep -c 'запущено вне группы')" 0

echo "== 3. контроли: не выпавшие не названы (дальше сверку запускает только проба: таймер остановлен, чтобы он не опередил её вывод)"
NOTIMER=1; systemctl stop per-app-routing-restore.timer
OTHER=app-newl-otherapp-7.scope
scope_bg "app-newl-v$APPID-5.scope" 60
scope_bg "$OTHER" 60
ok "контроль жив: юнит чужого приложения запущен вне группы" "$(unit_prop "$OTHER" ActiveState) $(in_group "$OTHER")" "active нет"
OUT=$(PA restore 2>&1)
ok "id не целым компонентом (v$APPID) не назван" "$(echo "$OUT" | grep -c "app-newl-v$APPID-5.scope")" 0
ok "чужое приложение ($OTHER, id не из набора) не названо" "$(echo "$OUT" | grep -c "$OTHER")" 0

echo "== 4. restore --uid поиска не делает"
scope_bg "app-newl4-$APPID-6.scope" 120
OUT=$(PA restore --uid "$TUID" 2>&1)
ok "restore --uid не называет юнит" "$(echo "$OUT" | grep -c "app-newl4-$APPID-6.scope")" 0
OUT=$(PA restore 2>&1)
ok "полный restore называет" "$(echo "$OUT" | grep -c "app-newl4-$APPID-6.scope")" 1

echo "== 5. префикс из строки журнала в prefixes: apply пишет drop-in, новый запуск идёт в группу"
cfg_group "    apps: [$APPID]\n    prefixes: ['$PREFIX']\n"
OUT=$(apply); echo "$OUT" | sed 's/^/    /'
ok "код apply" "$(echo "$OUT" | grep -c 'код apply: 0')" 1
ok "каталог префикса записан, секция Scope и Slice группы" "$(grep -c -x -e '\[Scope\]' -e 'Slice=probe.slice' "$DROP/$PREFIX.d/$CONF" 2>/dev/null)" 2
ok "файлов утилиты: набор и префикс" "$(own_files)" 5
ok "apply больше не называет юнит той же схемы" "$(echo "$OUT" | grep -c "app-newl-$APPID-1.scope;")" 0
scope_bg "app-newl-$APPID-2.scope" 30
ok "новый запуск по схеме префикса идёт в slice группы" "$(in_group "app-newl-$APPID-2.scope")" да

echo "== 6. исчезнувший юнит снят из памяти, вернувшийся - назван заново"
asu systemctl --user stop "app-newl4-$APPID-6.scope" >/dev/null 2>&1
sleep 1
PA restore >/dev/null 2>&1
ok "юнит app-newl4 снят из памяти" "$(grep -c "app-newl4-$APPID-6.scope" "$MEM" 2>/dev/null)" 0
scope_bg "app-newl4-$APPID-6.scope" 60
OUT=$(PA restore 2>&1)
ok "вернувшийся юнит назван заново" "$(echo "$OUT" | grep -c "app-newl4-$APPID-6.scope")" 1

echo "== 7. префикс без id группы отклонён, код 1, каталог не записан"
cfg_group "    apps: [$APPID]\n    prefixes: ['$PREFIX', 'app-other-.scope']\n"
OUT=$(apply); echo "$OUT" | sed 's/^/    /'
ok "код apply 1 и сообщение о префиксе" "$(echo "$OUT" | grep -c 'код apply: 1') $(echo "$OUT" | grep -c 'app-other-.scope.*не содержит целым компонентом')" "1 1"
ok "каталог отклонённого префикса не записан" "$([ -e "$DROP/app-other-.scope.d" ] && echo есть || echo нет)" нет

echo "== 8. префикс убран: каталог снят"
cfg_group "    apps: [$APPID]\n"
OUT=$(apply); echo "$OUT" | sed 's/^/    /'
ok "код apply" "$(echo "$OUT" | grep -c 'код apply: 0')" 1
ok "каталог префикса снят, набор приложения на месте" "$([ -e "$DROP/$PREFIX.d" ] && echo есть || echo нет) $(own_files)" "нет 4"
