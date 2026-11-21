#!/usr/bin/env bash
# E2E на стенде pa-e2e (VM 230, ssh ubuntu@192.168.1.15, pauser, выход pa-vpn/wg0, оракул 192.168.1.78:8080 отвечает адресом клиента): восстановление без ручного pa apply; запуск: e2e-stand.sh <путь к bin/pa> с машины разработчика, откат qm rollback 230 clean до и после
set -u
PA=$(realpath "${1:?путь к bin/pa}")
STAND=${STAND:-ubuntu@192.168.1.15}; PVE=${PVE:-root@pve.lan}; VMID=${VMID:-230}; SNAP=${SNAP:-clean}
ORACLE=${ORACLE:-http://192.168.1.78:8080/}; EXIT_IP=${EXIT_IP:-10.99.0.2}; PLAIN_IP=${PLAIN_IP:-192.168.1.15}; GUID=1001; LIM=30
[ "$VMID" = 230 ] || { echo "стенд только VM 230"; exit 1; }
SO=(-o BatchMode=yes -o ConnectTimeout=8 -o ServerAliveInterval=5)
S() { ssh "${SO[@]}" "$STAND" "$@"; }
now() { date +%s.%N; }
since() { awk -v a="$1" -v b="$(now)" 'BEGIN{printf "%.1f", b-a}'; }
FAIL=0; LEAKS=0; DUMPS=0; declare -A T
dump() { [ "$DUMPS" -ge 4 ] && return; DUMPS=$((DUMPS+1)); S 'echo "  --- ip rule:"; ip rule | grep -E "^(999|1000|1001)"; echo "  --- таблицы nft: $(sudo nft list tables | tr "\n" " ")"; echo "  --- таймер: $(systemctl is-active per-app-routing-restore.timer), сервис: $(systemctl is-active per-app-routing-restore.service)"; echo "  --- журнал сервиса сверки:"; journalctl -u per-app-routing-restore.service -n 6 -o cat --no-pager' 2>&1 | sed 's/^/  /'; }
ok() { if [ "$2" = "$3" ]; then echo "  ok: $1"; else echo "  НЕ ТАК: $1 (получено '$2', ожидалось '$3')"; FAIL=1; dump; fi; }
under() { if awk -v v="$2" -v l="$3" 'BEGIN{exit !(v!="" && v+0<l+0)}'; then echo "  ok: $1 ($2 с, предел $3 с)"; else echo "  НЕ ТАК: $1 (получено '$2' с, предел $3 с)"; FAIL=1; dump; fi; }
GRP='sudo -u pauser env XDG_RUNTIME_DIR=/run/user/'$GUID' DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/'$GUID'/bus systemd-run --user --scope --slice=vpn.slice --quiet curl -s -m 3 '$ORACLE
grp() { local a; a=$(S "$GRP" 2>/dev/null); [ "$a" = "$PLAIN_IP" ] && { LEAKS=$((LEAKS+1)); echo "УТЕЧКА($a)"; return; }; echo "$a"; }
plain() { S "curl -s -m 3 $ORACLE" 2>/dev/null; }
# wait_grp <ожидаемый ответ группы, "" - нет ответа> <предел, с> <имя замера>: опрос раз в секунду, время - в T[имя]
wait_grp() {
  local t0 got; t0=$(now)
  while :; do
    got=$(grp)
    [ "$got" = "$1" ] && { T[$3]=$(since "$t0"); return 0; }
    awk -v a="$t0" -v b="$(now)" -v l="$2" 'BEGIN{exit !(b-a>l)}' && { T[$3]=""; return 1; }
    sleep 1
  done
}
wait_ssh() { local t0; t0=$(now); until S true 2>/dev/null; do awk -v a="$t0" -v b="$(now)" 'BEGIN{exit !(b-a>240)}' && return 1; sleep 3; done; }
hooks_state() { S 'for f in /etc/systemd/system/user@1001.service.d/90-per-app-routing.conf /etc/systemd/system/per-app-routing-restore.service /etc/systemd/system/per-app-routing-restore.timer /etc/NetworkManager/dispatcher.d/90-per-app-routing; do [ -e $f ] && echo -n "1" || echo -n "0"; done; echo " $(systemctl is-active per-app-routing-restore.timer) $(systemctl is-enabled per-app-routing-restore.timer 2>&1)"'; }
pve() { ssh "${SO[@]}" "$PVE" "$@" 2>&1 | grep -v -E '^perl:|LANGUAGE|LC_|LANG =|are supported|^\s*$'; }
rollback() { pve "qm rollback $VMID $SNAP"; pve "qm status $VMID" | grep -q running || pve "qm start $VMID"; wait_ssh || { echo "стенд не поднялся"; exit 1; }; }

echo "== стенд: $(date -u +%FT%TZ), бинарник $(sha256sum "$PA" | cut -c1-12), коммит $(git -C "$(dirname "$PA")" rev-parse --short HEAD 2>/dev/null)"
echo "== 0. откат стенда на $SNAP и подготовка"
rollback
S 'sudo systemctl stop user@1001.service 2>/dev/null; true'
scp "${SO[@]}" -q "$PA" "$STAND:/tmp/pa" && S 'sudo install -m 0755 -o root -g root /tmp/pa /usr/local/bin/pa && rm /tmp/pa'
ok "версия на стенде" "$(S '/usr/local/bin/pa version')" "$("$PA" version)"
# Стенд-обвязка: пакеты wireguard, исходящие от процессов группы, метятся как сама группа и без исключения уходят обратно в wg0 (петля); оракул стоит на адресе endpoint, поэтому UDP-порт туннеля исключён правилом выше таблицы группы.
S 'printf "[Unit]\nDescription=pa-e2e: wireguard underlay exemption\nBefore=user@1001.service\n[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStartPre=-/usr/sbin/ip rule del priority 999\nExecStart=/usr/sbin/ip rule add priority 999 ipproto udp dport 51820 lookup main\n[Install]\nWantedBy=multi-user.target\n" | sudo tee /etc/systemd/system/pa-e2e-underlay.service >/dev/null; sudo systemctl daemon-reload; sudo systemctl enable --now pa-e2e-underlay.service 2>&1 | tail -1; sudo loginctl enable-linger pauser; sudo install -d -m 755 /etc/per-app-routing; printf "groups:\n  vpn:\n    user: pauser\n    exit: pa-vpn\n    lan: false\n" | sudo tee /etc/per-app-routing/config.yaml >/dev/null; sudo chmod 600 /etc/per-app-routing/config.yaml; sudo systemctl start user@1001.service; sleep 2; systemctl is-active user@1001.service'
ok "до pa apply оракул виден как обычный адрес" "$(plain)" "$PLAIN_IP"

echo "== 1. первая установка: sudo pa apply (единственный ручной вызов)"
S 'sudo /usr/local/bin/pa apply >/tmp/apply1.out 2>&1; echo $? >/tmp/apply1.code'; ok "код apply" "$(S 'cat /tmp/apply1.code')" 0
ok "хуки установлены (drop-in, сервис, таймер, скрипт NM; таймер)" "$(hooks_state)" "1111 active enabled"
ok "группа идёт через выход" "$(grp)" "$EXIT_IP"; ok "вне группы - мимо выхода" "$(plain)" "$PLAIN_IP"
S 'sudo /usr/local/bin/pa apply >/tmp/apply2.out 2>&1; echo $? >/tmp/apply2.code'; ok "повторный apply: код" "$(S 'cat /tmp/apply2.code')" 0; ok "повторный apply: ничего не меняет" "$(S 'cat /tmp/apply2.out')" "изменений нет"

echo "== 2. выход и вход пользователя (user@1001): группа поднимается сама"
S 'sudo systemctl stop user@1001.service'; ok "флаги группы сняты после остановки менеджера и до его старта" "$(S 'sudo /usr/local/bin/pa restore --close --uid 1001; ls /run/per-app-routing/open/1001 2>/dev/null | wc -l')" 0
S 'sudo systemctl start user@1001.service'; wait_grp "$EXIT_IP" $LIM login; echo "  время от старта менеджера до ответа через выход: ${T[login]:-нет ответа} с"; under "вход: группа на выходе без ручного apply" "${T[login]}" $LIM
ok "вне группы - мимо выхода" "$(plain)" "$PLAIN_IP"

echo "== 3. fail-closed: менеджер пользователя без хука не открывает группу"
S 'sudo systemctl stop user@1001.service; sudo mv /etc/systemd/system/user@1001.service.d/90-per-app-routing.conf /root/dropin.bak; sudo systemctl daemon-reload; sudo /usr/local/bin/pa restore --close --uid 1001; sudo systemctl start user@1001.service; sleep 3'
ok "slice группы не запущен без флага" "$(S "sudo -u pauser env XDG_RUNTIME_DIR=/run/user/$GUID systemctl --user is-active vpn.slice 2>&1" | head -1)" inactive
ok "процесс в группе не стартует (нет ответа, нет утечки)" "$(grp)" ""
S 'sudo /usr/local/bin/pa apply >/tmp/apply3.out 2>&1; echo $? >/tmp/apply3.code'
ok "apply чинит снесённый drop-in" "$(hooks_state)" "1111 active enabled"; ok "после починки группа на выходе" "$(grp)" "$EXIT_IP"

echo "== 4. смена сети: падение и подъём выхода"
S 'sudo nmcli con down pa-vpn >/dev/null'; wait_grp "" 10 down; ok "выход упал: группа без ответа" "$(grp)" ""; ok "выход упал: вне группы - мимо выхода" "$(plain)" "$PLAIN_IP"
S 'sudo nmcli con up pa-vpn >/dev/null'; wait_grp "$EXIT_IP" $LIM up; echo "  время от nmcli up до ответа через выход: ${T[up]:-нет ответа} с"; under "подъём выхода: группа вернулась без ручного apply" "${T[up]}" $LIM
S 'journalctl -u per-app-routing-restore.service -o cat --no-pager | tail -3' | sed 's/^/  журнал: /'

echo "== 5. таймер сверки: порча таблицы и правил без события сети"
S 'sudo ip route flush table 1000'; wait_grp "$EXIT_IP" $LIM timer1; under "таблица группы снесена: восстановлена таймером" "${T[timer1]}" $LIM
S 'sudo nft delete table inet per_app_routing; sudo nft delete table inet per_app_routing_nat; sudo ip rule del priority 1000; sudo ip rule del priority 1001'
t0=$(now); until [ "$(S 'echo $(ip rule | grep -c "proto 165") $(sudo nft list tables | grep -c per_app_routing)')" = "2 2" ]; do awk -v a="$t0" -v b="$(now)" 'BEGIN{exit !(b-a>40)}' && break; sleep 1; done; T[timer2]=$(since "$t0")
under "таблицы nft и ip rule снесены: восстановлены таймером" "${T[timer2]}" $LIM; ok "после восстановления группа на выходе" "$(grp)" "$EXIT_IP"

echo "== 6. блокировка сеанса"
S 'sudo loginctl lock-sessions'; sleep 2; ok "после блокировки группа на выходе" "$(grp)" "$EXIT_IP"; ok "после блокировки вне группы - мимо выхода" "$(plain)" "$PLAIN_IP"

echo "== 7. перезагрузка"
BEFORE=$(S 'sudo cat /var/lib/per-app-routing/state.json | sha256sum | cut -c1-12')
S 'sudo systemctl reboot' >/dev/null 2>&1; sleep 15; wait_ssh || { echo "стенд не поднялся"; FAIL=1; }
wait_grp "$EXIT_IP" $LIM reboot; echo "  время от появления ssh до ответа через выход: ${T[reboot]:-нет ответа} с"; under "перезагрузка: группа на выходе без ручного apply" "${T[reboot]}" $LIM
ok "вне группы - мимо выхода" "$(plain)" "$PLAIN_IP"; ok "состояние не менялось восстановлением" "$(S 'sudo cat /var/lib/per-app-routing/state.json | sha256sum | cut -c1-12')" "$BEFORE"
S 'sudo mv /etc/per-app-routing/config.yaml /root/config.bak; sudo ip route flush table 1000'
wait_grp "$EXIT_IP" $LIM noconfig; under "без config.yaml группа восстановлена по снимку" "${T[noconfig]}" $LIM; S 'sudo mv /root/config.bak /etc/per-app-routing/config.yaml'

echo "== 8. шум журнала в установившемся режиме"
sleep 45
ok "предупреждений сервиса сверки за загрузку (priority warning и выше)" "$(S 'journalctl -b -u per-app-routing-restore.service -p warning -o cat --no-pager | grep -c .')" 0
echo "  записей сервиса сверки уровня notice и выше за загрузку: $(S 'journalctl -b -u per-app-routing-restore.service -p notice -o cat --no-pager | grep -c .')"

echo "== 9. бинарник, которому нельзя доверять: хуки не пишутся"
S 'sudo chmod 0775 /usr/local/bin/pa; sudo rm /etc/systemd/system/per-app-routing-restore.timer; sudo /usr/local/bin/pa apply >/tmp/apply9.out 2>&1; echo $? >/tmp/apply9.code; sudo chmod 0755 /usr/local/bin/pa'
ok "apply с недоверенным бинарником: код 1" "$(S 'cat /tmp/apply9.code')" 1; ok "сообщение о бинарнике" "$(S 'grep -c "хуки не изменены" /tmp/apply9.out')" 1; S 'sed "s/^/  вывод apply: /" /tmp/apply9.out'
ok "снесённый таймер не записан заново недоверенным бинарником" "$(S '[ -e /etc/systemd/system/per-app-routing-restore.timer ] && echo есть || echo нет')" нет
S 'sudo /usr/local/bin/pa apply >/dev/null 2>&1'; ok "с доверенным бинарником хуки на месте" "$(hooks_state)" "1111 active enabled"

echo "== 10. группа удалена из конфига: хуки сняты"
S 'printf "groups: {}\n" | sudo tee /etc/per-app-routing/config.yaml >/dev/null; sudo /usr/local/bin/pa apply >/tmp/apply10.out 2>&1; echo $? >/tmp/apply10.code'
ok "код apply" "$(S 'cat /tmp/apply10.code')" 0; ok "хуки сняты, таймер выключен" "$(hooks_state)" "0000 inactive not-found"
ok "ip rule группы сняты" "$(S 'ip rule | grep -c "proto 165"')" 0; ok "таблицы nft утилиты сняты" "$(S 'sudo nft list tables | grep -c per_app_routing')" 0

ok "утечек группы мимо выхода за весь прогон" "$LEAKS" 0
echo "== замеры, с: вход ${T[login]:-?}; подъём выхода ${T[up]:-?}; таймер (таблица) ${T[timer1]:-?}; таймер (правила, nft) ${T[timer2]:-?}; перезагрузка ${T[reboot]:-?}; без конфига ${T[noconfig]:-?}"
echo "== откат стенда на $SNAP"
rollback
[ "$FAIL" = 0 ] && echo "== ИТОГ: все проверки пройдены" || echo "== ИТОГ: есть расхождения"
exit "$FAIL"
