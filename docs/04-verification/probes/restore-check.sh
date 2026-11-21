#!/usr/bin/env bash
# Проба pa restore с настоящими хуками на временном пользователе и в тестовых netns (patest - "машина", paout - "интернет"): drop-in user@, сервис, таймер и скрипт NM пишет сама утилита (apply), systemd и dispatcher вызывают её сами; сеть хоста не трогается (запуск от root на стенде, не на рабочей машине); юниты пишутся в /run/systemd/system, pa-applyprobe идёт через wrapper внутри netns patest.
set -u
[ "$(id -u)" = 0 ] || { echo "запускать через sudo"; exit 1; }
AP=$(realpath "${1:?путь к bin/pa-applyprobe}")
HS() { { ip rule show; ip -6 rule show; nft list tables; } 2>&1; }
HB=$(HS)
HOOKFILES() { { ls /etc/systemd/system/user@*.service.d/90-per-app-routing.conf /etc/systemd/system/per-app-routing-restore.* /etc/NetworkManager/dispatcher.d/90-per-app-routing; } 2>/dev/null; }
[ -z "$(HOOKFILES)" ] && [ "$(systemctl show -p LoadState --value per-app-routing-restore.timer)" = not-found ] && [ "$(systemctl show -p LoadState --value per-app-routing-restore.service)" = not-found ] || { echo "на хосте уже стоят хуки утилиты - стоп"; exit 1; }
TU=pa-probe; H=/var/tmp/pa-probe-home
id "$TU" >/dev/null 2>&1 && { echo "пользователь $TU уже есть - стоп"; exit 1; }
D=$(mktemp -d /run/pa-restore-probe.XXXXXX) || exit 1; chmod 700 "$D"
WD=$(mktemp -d /usr/local/lib/pa-restore-probe.XXXXXX) || exit 1; chmod 755 "$WD"
CFG=$D/config.yaml; ST=$D/state; EX=$D/exits; WR=$WD/pa-wrap; SD=/run/systemd/system
useradd -m -d "$H" -s /usr/sbin/nologin "$TU" || exit 1
TUID=$(id -u "$TU"); SYS=/sys/fs/cgroup/user.slice/user-$TUID.slice/user@$TUID.service/probe.slice; UNIT=$H/.config/systemd/user/probe.slice
FLAGS=/run/per-app-routing/open/$TUID
asu() { runuser -u "$TU" -- env XDG_RUNTIME_DIR=/run/user/$TUID timeout 10 "$@"; }
T() { nsenter --net=/run/netns/patest "$@"; }
O() { nsenter --net=/run/netns/paout "$@"; }
cleanup() {
  rmdir "$SYS/probe-test" 2>/dev/null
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
positive() { if [ "$2" -gt 0 ] 2>/dev/null; then echo "  ok: $1 ($2)"; else echo "  НЕ ТАК: $1 (получено '$2', ожидалось больше 0)"; FAIL=1; fi; }
# wait_for <описание> <предел, с> <команда...>: опрос раз в полсекунды
wait_for() { local d=$1 lim=$2 t0; shift 2; t0=$(date +%s.%N); until "$@"; do awk -v a="$t0" -v b="$(date +%s.%N)" -v l="$lim" 'BEGIN{exit !(b-a>l)}' && { echo "  НЕ ТАК: $d (не наступило за $lim с)"; FAIL=1; return 1; }; sleep 0.5; done; echo "  ok: $d ($(awk -v a="$t0" -v b="$(date +%s.%N)" 'BEGIN{printf "%.1f", b-a}') с)"; }

# --- сеть: patest (wlp - "домашний шлюз", vpn - "выход группы") и paout с адресом "интернета"
ip netns add patest; ip netns add paout
ip link add wlp netns patest type veth peer name wlp-peer netns paout
ip link add vpn netns patest type veth peer name vpn-peer netns paout
for n in patest paout; do ip -n $n link set lo up; done
T ip addr add 10.1.0.2/24 dev wlp; T ip addr add 10.2.0.2/24 dev vpn
T ip -6 addr add fd01::2/64 dev wlp nodad; T ip -6 addr add fd02::2/64 dev vpn nodad
O ip addr add 10.1.0.1/24 dev wlp-peer; O ip addr add 10.2.0.1/24 dev vpn-peer
O ip -6 addr add fd01::1/64 dev wlp-peer nodad; O ip -6 addr add fd02::1/64 dev vpn-peer nodad
O ip addr add 203.0.113.1/32 dev lo; O ip -6 addr add 2001:db8::1/128 dev lo nodad
for i in wlp vpn; do T ip link set $i up; O ip link set $i-peer up; done
O sysctl -qw net.ipv4.conf.all.rp_filter=0 net.ipv4.conf.wlp-peer.rp_filter=0 net.ipv4.conf.vpn-peer.rp_filter=0
T sysctl -qw net.ipv4.conf.all.rp_filter=2
T ip route add default via 10.1.0.1 dev wlp metric 600
T ip route add default via 10.2.0.1 dev vpn metric 700
T ip -6 route add default via fd01::1 dev wlp metric 600
T ip -6 route add default via fd02::1 dev vpn metric 700
O nft -f - <<'EOF'
table inet obs {
  counter c_wlp {}; counter c_vpn_ok {}; counter c_vpn_badsrc {}
  chain in { type filter hook input priority 0;
    iifname "wlp-peer" ip daddr 203.0.113.1 counter name c_wlp
    iifname "vpn-peer" ip daddr 203.0.113.1 ip saddr 10.2.0.2 counter name c_vpn_ok
    iifname "vpn-peer" ip daddr 203.0.113.1 ip saddr != 10.2.0.2 counter name c_vpn_badsrc
  }
}
EOF
C=""
cnt() { C=$(O nft list counters table inet obs | awk '/counter/{n=$2} /packets/{printf "%s=%s ", n, $2}'); O nft reset counters table inet obs >/dev/null; echo "  счётчики: $C"; }
val() { echo "$C" | tr ' ' '\n' | grep "^$1=" | cut -d= -f2; }
png() { local out; out=$("$@" 2>&1); [ $? = 0 ] && echo "ответ есть" || echo "нет ответа: $(echo "$out" | grep -m1 -i -E 'unreach|prohibit|filtered|denied|loss' | sed 's/^ *//')"; }
grp() { mkdir -p "$SYS/probe-test" && sh -c 'echo $$ > "$0/cgroup.procs"; shift; exec "$@"' "$SYS/probe-test" x nsenter --net=/run/netns/patest "$@"; }
PA() { T "$AP" -config "$CFG" -state "$ST" -run "$D/run" -system "$SD" -dispatcher "$D/dispatcher.d" -exits "$EX" -exe "$WR" "$@"; }
apply() { PA apply; local c=$?; echo "  код apply: $c"; return $c; }
hooks_state() { for f in "$SD/user@$TUID.service.d/90-per-app-routing.conf" "$SD/per-app-routing-restore.service" "$SD/per-app-routing-restore.timer" "$D/dispatcher.d/90-per-app-routing"; do [ -e "$f" ] && echo -n 1 || echo -n 0; done; echo " $(systemctl is-active per-app-routing-restore.timer) $(systemctl is-enabled per-app-routing-restore.timer 2>&1 | head -1)"; }
slice_active() { [ "$(asu systemctl --user is-active probe.slice 2>&1 | head -1)" = active ]; }
table_id() { T ip rule show | awk '/fwmark/{for(i=1;i<=NF;i++) if($i=="lookup"){print $(i+1); exit}}'; }
via_vpn() { grp ping -c1 -W1 203.0.113.1 >/dev/null 2>&1; }
route_rows() { T ip route show table "$1" | wc -l; }

# wrapper лежит на файловой системе без noexec (в /run Trust его отклонит): внутри netns patest, с путями пробы; его путь - "бинарник" хуков
printf '#!/bin/sh\nexec nsenter --net=/run/netns/patest %s -config %s -state %s -run %s -system %s -dispatcher %s -exits %s -exe %s "$@"\n' "$AP" "$CFG" "$ST" "$D/run" "$SD" "$D/dispatcher.d" "$EX" "$WR" > "$WR"; chmod 755 "$WR"
mkdir -p "$D/dispatcher.d"; chmod 755 "$D/dispatcher.d"
printf 'groups:\n  probe:\n    user: %s\n    exit: Probe\n' "$TU" > "$CFG"; chmod 600 "$CFG"
printf 'Probe=vpn\n' > "$EX"
systemctl start "user@$TUID.service"; sleep 2

echo "== 1. apply: хуки пишет утилита, менеджер systemd их видит, трафик группы - в выход"
apply; ok "код apply" "$?" 0
ok "хуки: drop-in, сервис, таймер, скрипт NM; таймер активен и включён" "$(hooks_state)" "1111 active enabled"
ok "systemd видит drop-in user@ (ExecStartPre снимает флаги, ExecStartPost зовёт утилиту)" "$(systemctl show -p ExecStartPre -p ExecStartPost "user@$TUID.service" | grep -c -E "rm -rf|restore --uid $TUID")" 2
ok "в /etc хоста drop-in и сервис не тронуты" "$(HOOKFILES | wc -l)" 0
mkdir -p "$SYS/probe-test" || { echo "slice группы не запущен - стоп"; FAIL=1; exit 1; }
echo "  в группе: $(png grp ping -c2 -W1 203.0.113.1)"; cnt
positive "пакеты группы вышли в vpn с адресом выхода 10.2.0.2" "$(val c_vpn_ok)"; ok "пакетов группы через домашний шлюз" "$(val c_wlp)" 0
echo "  вне группы: $(png T ping -c2 -W1 203.0.113.1)"; cnt
positive "пакеты вне группы вышли через домашний шлюз" "$(val c_wlp)"; ok "пакетов вне группы через выход группы" "$(val c_vpn_ok)" 0

echo "== 2. вход пользователя (перезапуск user@) без ручного restore и без таймера: открывает хук drop-in"
systemctl stop per-app-routing-restore.timer
OLDID=$(stat -c %i "$SYS")
rmdir "$SYS/probe-test" 2>/dev/null
systemctl restart "user@$TUID.service"; sleep 1
NEWID=$(stat -c %i "$SYS" 2>/dev/null)
ok "slice группы создан заново (inode cgroup сменился: $OLDID -> $NEWID)" "$([ -n "$NEWID" ] && [ "$NEWID" != "$OLDID" ] && echo да || echo нет)" да
ok "флаг группы открыт хуком" "$(ls "$FLAGS" 2>/dev/null | wc -l)" 1
ok "slice группы запущен" "$(asu systemctl --user is-active probe.slice 2>&1 | head -1)" active
ok "правил метки nft (без стража)" "$(T nft list table inet per_app_routing | grep -c 'socket cgroupv2')" 1
echo "  в группе: $(png grp ping -c2 -W1 203.0.113.1)"; cnt
positive "пакеты нового slice вышли в vpn: правило метки пересобрано под него" "$(val c_vpn_ok)"; ok "пакетов группы через домашний шлюз" "$(val c_wlp)" 0

echo "== 3. сбой хука: slice не стартует, флаги сняты, ip rule strict на месте, вход не блокируется"
rmdir "$SYS/probe-test" 2>/dev/null
mv "$WR" "$WR.real"; printf '#!/bin/sh\nexit 1\n' > "$WR"; chmod 755 "$WR"
systemctl restart "user@$TUID.service"; sleep 1
ok "менеджер пользователя запущен (вход не заблокирован)" "$(systemctl is-active "user@$TUID.service")" active
ok "флагов открытых групп нет (Pre снял их без утилиты)" "$(ls "$FLAGS" 2>/dev/null | wc -l)" 0
ok "slice группы не запущен" "$(asu systemctl --user is-active probe.slice 2>&1 | head -1)" inactive
ok "cgroup slice не создан" "$([ -d "$SYS" ] && echo есть || echo нет)" нет
ok "ip rule группы на месте (strict держит группу закрытой)" "$(T ip rule show | grep -c fwmark)" 2
mv "$WR.real" "$WR"
systemctl start per-app-routing-restore.service
wait_for "ручной запуск сервиса сверки открывает группу" 20 slice_active
ok "флаг группы открыт сервисом" "$(ls "$FLAGS" 2>/dev/null | wc -l)" 1
wait_for "трафик группы снова идёт в выход" 10 via_vpn

echo "== 4. событие NM: скрипт dispatcher при остановленном таймере пересобирает таблицу группы"
TBL=$(table_id); positive "таблица группы найдена" "$TBL"
T ip route flush table "$TBL"; ok "таблица группы снесена" "$(route_rows "$TBL")" 0
ok "таймер остановлен" "$(systemctl is-active per-app-routing-restore.timer)" inactive
sh "$D/dispatcher.d/90-per-app-routing" wlp up; ok "код скрипта NM" "$?" 0
wait_for "таблица группы пересобрана" 20 sh -c "[ \$(nsenter --net=/run/netns/patest ip route show table $TBL | wc -l) -gt 0 ]"
sh "$D/dispatcher.d/90-per-app-routing" wlp pre-up; ok "pre-up игнорируется (код скрипта)" "$?" 0

echo "== 5. таймер: порча без события сети чинится сама"
systemctl start per-app-routing-restore.timer
T ip route flush table "$TBL"; T nft delete table inet per_app_routing_nat
wait_for "таблица группы и masquerade восстановлены таймером" 40 sh -c "[ \$(nsenter --net=/run/netns/patest ip route show table $TBL | wc -l) -gt 0 ] && [ \$(nsenter --net=/run/netns/patest nft list tables | grep -c per_app_routing_nat) = 1 ]"

echo "== 6. правка и битый config.yaml без apply не применяются: сверка идёт по снимку"
systemctl stop per-app-routing-restore.timer
printf 'groups:\n  probe:\n    user: %s\n    exit: Other\n' "$TU" > "$CFG"
T ip route flush table "$TBL"; systemctl start per-app-routing-restore.service
wait_for "правка конфига не применена: таблица группы восстановлена, группа на выходе Probe" 20 sh -c "[ \$(nsenter --net=/run/netns/patest ip route show table $TBL | wc -l) -gt 0 ]"
via_vpn; ok "группа на выходе Probe (правка конфига не применена)" "$?" 0
printf 'groups: [это: не конфиг\n' > "$CFG"
T ip route flush table "$TBL"; systemctl start per-app-routing-restore.service
wait_for "битый конфиг не мешает: таблица группы восстановлена" 20 sh -c "[ \$(nsenter --net=/run/netns/patest ip route show table $TBL | wc -l) -gt 0 ]"
rm -f "$CFG"; T ip route flush table "$TBL"; systemctl start per-app-routing-restore.service
wait_for "без config.yaml таблица группы восстановлена по снимку" 20 sh -c "[ \$(nsenter --net=/run/netns/patest ip route show table $TBL | wc -l) -gt 0 ]"
via_vpn; ok "без config.yaml группа на выходе Probe" "$?" 0
ok "restore не пишет состояние: в каталоге только lock и state.json" "$(ls "$ST" | tr '\n' ' ')" "lock state.json "

echo "== 7. groups: {} через apply снимает drop-in, сервис, таймер, скрипт NM и ссылку включения"
printf 'groups: {}\n' > "$CFG"; chmod 600 "$CFG"
apply; ok "код apply" "$?" 0
ok "хуки сняты, таймер выключен" "$(hooks_state)" "0000 inactive not-found"
ok "символическая ссылка включения таймера снята" "$([ -e /etc/systemd/system/timers.target.wants/per-app-routing-restore.timer ] && echo есть || echo нет)" нет
ok "ip rule с меткой сняты" "$(T ip rule show | grep -c fwmark)" 0
ok "таблицы nft утилиты сняты" "$(T nft list tables | grep -c per_app_routing)" 0
ok "systemd больше не видит drop-in user@" "$(systemctl show -p ExecStartPost "user@$TUID.service" | grep -c "restore --uid")" 0
