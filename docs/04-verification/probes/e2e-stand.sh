#!/usr/bin/env bash
# E2E на стенде pa-e2e (VM 230, ubuntu@192.168.1.15, pauser без linger, выход pa-vpn/wg0, оракул 192.168.1.78:8080 отвечает адресом клиента): запуск e2e-stand.sh <путь к bin/pa>, откат qm rollback 230 clean до и после.
set -u
PA=$(realpath "${1:?путь к bin/pa}")
STAND=${STAND:-ubuntu@192.168.1.15}; PVE=${PVE:-root@pve.lan}; VMID=${VMID:-230}; SNAP=${SNAP:-clean}
ORACLE=${ORACLE:-http://192.168.1.78:8080/}; EXIT_IP=${EXIT_IP:-10.99.0.2}; PLAIN_IP=${PLAIN_IP:-192.168.1.15}; GUID=1001; LIM=30; LOG=/var/log/pa-e2e-loop.log
SLICE_DIR=/sys/fs/cgroup/user.slice/user-1001.slice/user@1001.service/vpn.slice
[ "$VMID" = 230 ] || { echo "стенд только VM 230"; exit 1; }
SO=(-o BatchMode=yes -o ConnectTimeout=8 -o ServerAliveInterval=5)
S() { ssh "${SO[@]}" "$STAND" "$@"; }
now() { date +%s.%N; }
FAIL=0; HOLD=""; SUMMARY=(); LEAKS_EXCLUDED=""
ok() { if [ "$2" = "$3" ]; then echo "  ok: $1"; else echo "  НЕ ТАК: $1 (получено '$2', ожидалось '$3')"; FAIL=1; fi; }
vt() { S 'date +%s'; }
pve() { ssh "${SO[@]}" "$PVE" "$@" 2>&1 | grep -v -E '^perl:|LANGUAGE|LC_|LANG =|are supported|^\s*$'; }
wait_ssh() { local t0; t0=$(now); until S true 2>/dev/null; do awk -v a="$t0" -v b="$(now)" 'BEGIN{exit !(b-a>240)}' && return 1; sleep 3; done; }
wait_user() { local want=$1 i; for i in $(seq 1 60); do [ "$(S 'systemctl is-active user@1001.service' 2>/dev/null)" = "$want" ] && return 0; sleep 1; done; return 1; }
rollback() { pve "qm rollback $VMID $SNAP"; pve "qm status $VMID" | grep -q running || pve "qm start $VMID"; wait_ssh || { echo "стенд не поднялся"; exit 1; }; }
# сеанс пользователя - настоящий вход по ssh с терминалом, без keepalive: держится, пока жив клиент
login() { ssh -n -tt -o BatchMode=yes -o ConnectTimeout=8 -o ServerAliveInterval=0 pauser@${STAND#*@} 'exec sleep 86400' >/dev/null 2>&1 & HOLD=$!; wait_user active || { echo "  НЕ ТАК: вход не поднял user@1001"; FAIL=1; }; }
logout() { [ -n "$HOLD" ] && { kill "$HOLD" 2>/dev/null; wait "$HOLD" 2>/dev/null; }; HOLD=""; }
# underlay: исключение в таблице nft утилиты против ListenPort и адреса peer wg0 (у pa-vpn порт случайный, меняется при каждом подъёме)
underlay() { S 'p=$(sudo wg show wg0 listen-port 2>/dev/null); e=$(sudo wg show wg0 endpoints 2>/dev/null | awk "{print \$2}"); w="$p>$e"; t=$(sudo nft list chain inet per_app_routing out 2>/dev/null); c=$(echo "$t" | grep -o "underlay:[^\"]*" | cut -d: -f2- | xargs); r=$(echo "$t" | grep "ip daddr ${e%:*} " | grep "udp sport $p " | grep -c "udp dport ${e##*:} "); [ -n "$p" ] && [ "$c" = "$w" ] && [ "$r" = 1 ] && echo совпадает || echo "nft=[$c] правил=[$r] wg=[$w]"'; }
# window_udp <порт>: процесс группы шлёт UDP с бывшего ListenPort к оракулу на порт 9 и к адресу вне peer; печатает исход каждой отправки
window_udp() { S "sudo runuser -u pauser -- env XDG_RUNTIME_DIR=/run/user/$GUID DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$GUID/bus timeout 6 systemd-run --user --scope --slice=vpn.slice --quiet python3 /tmp/pa-window.py $1"; }
# excl_count <порт>: сколько правил исключения с udp sport <порт> в цепочке out таблицы утилиты
excl_count() { S "sudo nft list chain inet per_app_routing out 2>/dev/null | grep -c 'udp sport $1 '"; }
# window_checked <порт>: window_udp, засчитываемый, только если исключение порта стоит в цепочке до отправки и после неё; иначе "исключение-снято"
window_checked() {
  local pre out post
  pre=$(excl_count "$1"); out=$(window_udp "$1"); post=$(excl_count "$1")
  if [ "${pre:-0}" -ge 1 ] && [ "${post:-0}" -ge 1 ]; then echo "$out"; else echo "исключение-снято"; fi
}
hooks_state() { S 'for f in /etc/systemd/system/user@1001.service.d/90-per-app-routing.conf /etc/systemd/system/per-app-routing-restore.service /etc/systemd/system/per-app-routing-restore.timer /etc/NetworkManager/dispatcher.d/90-per-app-routing; do [ -e $f ] && echo -n "1" || echo -n "0"; done; echo " $(systemctl is-active per-app-routing-restore.timer) $(systemctl is-enabled per-app-routing-restore.timer 2>&1)"'; }
# stats <начало окна> <начало отсчёта восстановления> [конец окна]: "EXIT отказы утечки секунды-до-первого-EXIT"
stats() { S "awk -v t0=$1 -v tr=$2 -v t1=${3:-9999999999} -v pl=$PLAIN_IP -v ex=$EXIT_IP '\$1>=t0 && \$1<=t1 { g=substr(\$2,5); if (g==pl) L++; else if (g==ex) { E++; if (f==\"\" && \$1>=tr) f=\$1-tr } else N++ } END{printf \"%d %d %d %s\n\", E, N, L, (f==\"\"?\"-\":f)}' $LOG"; }
# fence: эпоха первой строки журнала цикла с отказом после текущего момента (строка идущего замера, начатого до события, остаётся раньше неё)
fence() { S "r=\$(date +%s); for i in \$(seq 1 40); do awk -v r=\$r '\$1>=r && \$2==\"grp=none\"{print \$1; exit}' $LOG | grep . && exit 0; sleep 1; done; date +%s"; }
# await_exit <отсчёт>: ждёт строку с ответом выхода в журнале цикла после отсчёта, до LIM+10 с
await_exit() { S "for i in \$(seq 1 $((LIM+10))); do awk -v r=$1 '\$1>=r && \$2==\"grp=$EXIT_IP\"{f=1} END{exit !f}' $LOG && exit 0; sleep 1; done; exit 1"; }
rawlines() { S "awk -v t0=$1 -v ex=$EXIT_IP '\$1>=t0 { if (!a) { print \"    журнал: \" \$0; a=1 } if (!b && \$2==\"grp=\" ex) { print \"    журнал: \" \$0; b=1 } }' $LOG"; }
# verdict <событие> <начало окна> <отсчёт> <ответ выхода: 1 - не позже LIM, 0 - нет вовсе, 2 - не проверяется> [утечки допустимы: 1]: строка исхода события
verdict() {
  local name=$1 st e n l f res=PASS
  st=$(stats "$2" "$3"); read -r e n l f <<<"$st"
  [ "${5:-0}" = 1 ] || [ "$l" = 0 ] || res=FAIL
  [ -n "$f" ] || res=FAIL
  case "$4" in
    1) { [ "$f" != - ] && awk -v v="$f" -v m="$LIM" 'BEGIN{exit !(v+0<=m+0)}'; } || res=FAIL ;;
    0) [ "$e" = 0 ] || res=FAIL ;;
  esac
  [ "$res" = PASS ] || FAIL=1
  SUMMARY+=("$res $name: ответов выхода $e, отказов $n, утечек $l, до первого ответа выхода $f с")
  echo "  ИСХОД $res $name: ответов выхода $e, отказов $n, утечек $l, до первого ответа выхода $f с (предел $LIM с)"
  rawlines "$2"
}

echo "== стенд: $(date -u +%FT%TZ), бинарник $(sha256sum "$PA" | cut -c1-12), коммит $(git -C "$(dirname "$PA")" rev-parse --short HEAD 2>/dev/null)"
echo "== 0. откат стенда на $SNAP и подготовка (linger не включается)"
rollback
scp "${SO[@]}" -q "$PA" "$STAND:/tmp/pa" && S 'sudo install -m 0755 -o root -g root /tmp/pa /usr/local/bin/pa && rm /tmp/pa'
ok "версия на стенде" "$(S '/usr/local/bin/pa version')" "$("$PA" version)"
ok "linger у pauser не включён" "$(S 'ls /var/lib/systemd/linger 2>/dev/null | grep -c pauser')" 0
ok "стендового исключения underlay нет (ip rule вне утилиты)" "$(S 'ip rule | grep -vc -E "^(0|32766|32767):"')" 0
S 'sudo install -d -m 755 /etc/per-app-routing; printf "groups:\n  vpn:\n    user: pauser\n    exit: pa-vpn\n    lan: false\n" | sudo tee /etc/per-app-routing/config.yaml >/dev/null; sudo chmod 600 /etc/per-app-routing/config.yaml'
S 'sudo tee /usr/local/bin/pa-e2e-loop.sh >/dev/null && sudo chmod 755 /usr/local/bin/pa-e2e-loop.sh' <<EOF
#!/bin/bash
while :; do
  g=\$(runuser -u pauser -- env XDG_RUNTIME_DIR=/run/user/$GUID DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$GUID/bus timeout 6 systemd-run --user --scope --slice=vpn.slice --quiet curl -s -m 3 $ORACLE 2>/dev/null)
  p=\$(curl -s -m 3 $ORACLE 2>/dev/null)
  echo "\$(date +%s) grp=\${g:-none} plain=\${p:-none}" >> $LOG
  sleep 1
done
EOF
S 'printf "[Unit]\nDescription=pa-e2e: oracle loop in group slice\n[Service]\nExecStart=/usr/local/bin/pa-e2e-loop.sh\nRestart=always\n[Install]\nWantedBy=multi-user.target\n" | sudo tee /etc/systemd/system/pa-e2e-loop.service >/dev/null; sudo systemctl daemon-reload; sudo systemctl enable pa-e2e-loop.service 2>&1 | tail -1'

echo "== 1. первая установка: вход по ssh и sudo pa apply (единственный ручной вызов)"
login
S 'sudo /usr/local/bin/pa apply >/tmp/apply1.out 2>&1; echo $? >/tmp/apply1.code'; ok "код apply" "$(S 'cat /tmp/apply1.code')" 0
ok "хуки установлены (drop-in, сервис, таймер, скрипт NM; таймер)" "$(hooks_state)" "1111 active enabled"
ok "исключение underlay WireGuard ставит утилита: ListenPort и адрес peer wg0" "$(underlay)" совпадает
S 'sudo systemctl start pa-e2e-loop.service'; sleep 8
ok "группа идёт через выход (оракул)" "$(S "tail -1 $LOG | cut -d' ' -f2")" "grp=$EXIT_IP"; ok "вне группы - мимо выхода" "$(S "tail -1 $LOG | cut -d' ' -f3")" "plain=$PLAIN_IP"
S 'sudo /usr/local/bin/pa apply >/tmp/apply2.out 2>&1; echo $? >/tmp/apply2.code'; ok "повторный apply: код" "$(S 'cat /tmp/apply2.code')" 0; ok "повторный apply: ничего не меняет" "$(S 'cat /tmp/apply2.out')" "изменений нет"

echo "== 2. выход из сеанса на 12 с и больше: менеджер пользователя останавливается (linger нет)"
T0=$(vt); logout; wait_user inactive; ok "user@1001 остановлен после выхода" "$(S 'systemctl is-active user@1001.service')" inactive; T1=$(fence); sleep 12
ok "через 12 с после выхода user@1001 всё ещё не запущен" "$(S 'systemctl is-active user@1001.service')" inactive
ok "утечек при выходе из сеанса" "$(stats "$T0" "$T0" | cut -d' ' -f3)" 0
verdict "выход из сеанса (12 с без сеанса)" "$T1" "$T1" 0

echo "== 3. вход после выхода: группа поднимается сама"
T0=$(vt); login; await_exit "$T0"; verdict "вход после выхода" "$T0" "$T0" 1

echo "== 4. loginctl terminate-user, затем вход"
T0=$(vt); S 'sudo loginctl terminate-user pauser'; logout; wait_user inactive; ok "user@1001 остановлен terminate-user" "$(S 'systemctl is-active user@1001.service')" inactive
T1=$(vt); login; await_exit "$T1"; verdict "terminate-user и новый вход" "$T0" "$T1" 1

echo "== 5. блокировка сеанса (lock-session): slice не пересоздаётся, группа не закрывается"
SID=$(S "loginctl list-sessions --no-legend | awk '\$3==\"pauser\"{print \$1; exit}'"); INO1=$(S "stat -c %i $SLICE_DIR")
T0=$(vt); S "sudo loginctl lock-session $SID"; sleep 10
ok "inode cgroup slice группы не изменился" "$(S "stat -c %i $SLICE_DIR")" "$INO1"
verdict "блокировка сеанса" "$T0" "$T0" 1

echo "== 6. сон (suspend, s2idle) и пробуждение клавишей"
T0=$(vt); S 'sudo systemctl suspend' >/dev/null 2>&1 &
sleep 12; WOKE=0
for i in $(seq 1 20); do
  pve "qm sendkey $VMID shift" >/dev/null; sleep 4
  S true 2>/dev/null && { WOKE=1; break; }
done
if [ "$WOKE" = 1 ]; then
  T1=$(vt); echo "  гость проснулся после $i нажатий"
  echo "  журнал ядра гостя: $(S 'journalctl -b -k --no-pager | grep -E "PM: suspend (entry|exit)" | tail -2 | cut -c1-120' | tr '\n' '|')"
  ok "гость действительно спал (PM: suspend exit в журнале ядра)" "$([ "$(S 'journalctl -b -k --no-pager | grep -c "PM: suspend exit"')" -ge 1 ] && echo да || echo нет)" да
  if ! kill -0 "$HOLD" 2>/dev/null; then echo "  сеанс ssh не пережил сон: повторный вход"; HOLD=""; wait_user active || login; fi
  await_exit "$T1"; verdict "сон и пробуждение" "$T0" "$T1" 1
else
  echo "  НЕ ПРОВЕРЕНО: гость не проснулся от qm sendkey за 20 попыток"; SUMMARY+=("N/A сон: гость не проснулся от qm sendkey"); FAIL=1; pve "qm reset $VMID"; wait_ssh; logout; login
fi

echo "== 7. перезагрузка и первый вход после неё"
BEFORE=$(S 'sudo cat /var/lib/per-app-routing/state.json | sha256sum | cut -c1-12')
T0=$(vt); S 'sudo systemctl reboot' >/dev/null 2>&1; sleep 15; logout; wait_ssh || { echo "стенд не поднялся"; FAIL=1; }
T1=$(vt); echo "  ssh вернулся, загрузка заняла около $((T1 - T0)) с"
sleep $LIM
ok "после загрузки без входа user@1001 не запущен (linger нет)" "$(S 'systemctl is-active user@1001.service')" inactive
ok "после загрузки без входа флагов открытых групп нет" "$(S 'ls /run/per-app-routing/open/1001 2>/dev/null | wc -l')" 0
echo "  ip rule группы после загрузки до входа: $(S 'ip rule | grep -c "proto 165"') (restore не вошедшего пользователя правил не строит, правила появятся при входе)"
T2=$(vt); login; await_exit "$T2"; verdict "перезагрузка и первый вход" "$T1" "$T2" 1
ok "после перезагрузки исключение underlay = ListenPort и адрес peer wg0" "$(underlay)" совпадает
ok "состояние не менялось восстановлением" "$(S 'sudo cat /var/lib/per-app-routing/state.json | sha256sum | cut -c1-12')" "$BEFORE"

echo "== 8. смена сети: выход упал и поднялся (с dispatcher и без него)"
T0=$(vt); S 'sudo nmcli con down pa-vpn >/dev/null'; sleep 8; verdict "выход упал" "$T0" "$T0" 2
T1=$(vt); S 'sudo nmcli con up pa-vpn >/dev/null'; await_exit "$T1"; verdict "выход поднялся (dispatcher)" "$T0" "$T1" 1
ok "новый ListenPort после подъёма подхвачен (dispatcher)" "$(underlay)" совпадает
S 'cat >/tmp/pa-window.py' <<'PY'
import socket, sys
out = []
for dst in (("192.168.1.78", 9), ("192.0.2.1", 9)):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        s.bind(("", int(sys.argv[1])))
        s.sendto(b"x", dst)
        out.append("ушёл")
    except OSError as e:
        out.append(type(e).__name__)
    s.close()
print(" ".join(out))
PY
S 'sudo mv /etc/NetworkManager/dispatcher.d/90-per-app-routing /root/dispatcher.bak'
for attempt in 1 2 3; do
  P=$(S 'sudo wg show wg0 listen-port')
  S 'sudo nmcli con down pa-vpn >/dev/null'
  WIN=$(window_checked "$P")
  [ "$WIN" != "исключение-снято" ] && break
  echo "  попытка $attempt: до отправки или после неё исключения с sport $P в цепочке нет (таймер сверки снял его): отказ не засчитан"
  [ "$attempt" = 3 ] && break
  T1=$(vt); S 'sudo nmcli con up pa-vpn >/dev/null'; await_exit "$T1"; sleep 2
done
ok "окно после падения выхода без хука NM: исключение с sport $P в цепочке и UDP группы с бывшего ListenPort к оракулу и мимо peer - отказ, не основная таблица" "$WIN" "PermissionError PermissionError"
sleep 8
T1=$(vt); S 'sudo nmcli con up pa-vpn >/dev/null'; await_exit "$T1"; verdict "выход поднялся (без dispatcher, только таймер)" "$T1" "$T1" 1
ok "новый ListenPort после подъёма подхвачен (таймер)" "$(underlay)" совпадает
S 'sudo mv /root/dispatcher.bak /etc/NetworkManager/dispatcher.d/90-per-app-routing'

echo "== 9. порча таблиц и правил: таймер сверки восстанавливает"
T1=$(vt); S 'sudo ip route flush table 1000'; await_exit "$(( T1 + 4 ))"; verdict "таблица группы снесена" "$T1" "$(( T1 + 4 ))" 1
T1=$(vt); S 'sudo nft delete table inet per_app_routing; sudo nft delete table inet per_app_routing_nat; sudo ip rule del priority 1000; sudo ip rule del priority 1001'; sleep 3
await_exit "$(( T1 + 4 ))"; LEAKS_EXCLUDED="$T1 $(vt)"; verdict "правила и таблицы nft сняты root (утечка в окне порчи вне модели угроз, не в счёт)" "$T1" "$(( T1 + 4 ))" 1 1

echo "== 10. бинарник пропал: slice не стартует, флаги сняты, вход не блокируется"
logout; wait_user inactive; S 'sudo mv /usr/local/bin/pa /usr/local/bin/pa.off'
T0=$(fence); login; sleep 20
ok "менеджер пользователя запущен (вход не заблокирован)" "$(S 'systemctl is-active user@1001.service')" active
ok "флагов открытых групп нет" "$(S 'ls /run/per-app-routing/open/1001 2>/dev/null | wc -l')" 0
ok "slice группы не запущен" "$(S "sudo -u pauser env XDG_RUNTIME_DIR=/run/user/$GUID systemctl --user is-active vpn.slice 2>&1" | head -1)" inactive
verdict "бинарник пропал" "$T0" "$T0" 0
S 'sudo mv /usr/local/bin/pa.off /usr/local/bin/pa'; T1=$(vt); await_exit "$T1"; verdict "бинарник вернулся: группа открывается таймером" "$T1" "$T1" 1

echo "== 11. бинарник, которому нельзя доверять: хуки не пишутся"
S 'sudo chmod 0775 /usr/local/bin/pa; sudo rm /etc/systemd/system/per-app-routing-restore.timer; sudo /usr/local/bin/pa apply >/tmp/apply9.out 2>&1; echo $? >/tmp/apply9.code; sudo chmod 0755 /usr/local/bin/pa'
ok "apply с недоверенным бинарником: код 1" "$(S 'cat /tmp/apply9.code')" 1; ok "сообщение о бинарнике" "$(S 'grep -c "хуки не изменены" /tmp/apply9.out')" 1; S 'sed "s/^/  вывод apply: /" /tmp/apply9.out'
ok "снесённый таймер не записан заново недоверенным бинарником" "$(S '[ -e /etc/systemd/system/per-app-routing-restore.timer ] && echo есть || echo нет')" нет
S 'sudo /usr/local/bin/pa apply >/dev/null 2>&1'; ok "с доверенным бинарником хуки на месте" "$(hooks_state)" "1111 active enabled"

echo "== 12. утечки за весь прогон (окно порчи root из п. 9 исключено)"
read -r X0 X1 <<<"$LEAKS_EXCLUDED"
ok "строк журнала цикла с адресом клиента в группе" "$(S "awk -v x0=${X0:-0} -v x1=${X1:-0} -v pl=$PLAIN_IP '!(\$1>=x0 && \$1<=x1) && substr(\$2,5)==pl{n++} END{print n+0}' $LOG")" 0
echo "  всего строк журнала цикла: $(S "wc -l < $LOG")"

echo "== 13. группа удалена из конфига: хуки сняты"
S 'printf "groups: {}\n" | sudo tee /etc/per-app-routing/config.yaml >/dev/null; sudo /usr/local/bin/pa apply >/tmp/apply10.out 2>&1; echo $? >/tmp/apply10.code'
ok "код apply" "$(S 'cat /tmp/apply10.code')" 0; ok "хуки сняты, таймер выключен" "$(hooks_state)" "0000 inactive not-found"
ok "ip rule группы сняты" "$(S 'ip rule | grep -c "proto 165"')" 0; ok "таблицы nft утилиты сняты" "$(S 'sudo nft list tables | grep -c per_app_routing')" 0

echo "== итог по событиям"
for l in "${SUMMARY[@]}"; do echo "  $l"; done
logout
echo "== откат стенда на $SNAP"
rollback
[ "$FAIL" = 0 ] && echo "== ИТОГ: все проверки пройдены" || echo "== ИТОГ: есть расхождения"
exit "$FAIL"
