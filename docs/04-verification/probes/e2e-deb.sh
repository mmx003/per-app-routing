#!/usr/bin/env bash
# E2E пакета deb на стенде pa-e2e (VM 230; pauser, выход pa-vpn/wg0, оракул отвечает адресом клиента): запуск e2e-deb.sh <путь к bin/pa>, откат qm rollback 230 clean до и после. bin/pa ставится вручную в /usr/local/bin, как до пакета; пакеты версий VERSION и VERSION+e2e1 проба собирает сама packaging/deb/build.sh. Проверяется переход с ручной установки, обновление, удаление (pa uninstall из prerm), повторная установка без автоприменения, сбой apply в postinst и purge.
set -u
PA=$(realpath "${1:?путь к bin/pa}")
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
STAND=${STAND:-ubuntu@192.168.1.15}; PVE=${PVE:-root@pve.lan}; VMID=${VMID:-230}; SNAP=${SNAP:-clean}
ORACLE=${ORACLE:-http://192.168.1.78:8080/}; EXIT_IP=${EXIT_IP:-10.99.0.2}; PLAIN_IP=${PLAIN_IP:-192.168.1.15}; GUID=1001
[ "$VMID" = 230 ] || { echo "стенд только VM 230"; exit 1; }
. "$(dirname "${BASH_SOURCE[0]}")/e2e-lib.sh"
PU="sudo runuser -u pauser -- env XDG_RUNTIME_DIR=/run/user/$GUID DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$GUID/bus"
CONF=/etc/per-app-routing/config.yaml; UHOME=/home/pauser
HOOKS="/etc/systemd/system/per-app-routing-restore.service /etc/systemd/system/per-app-routing-restore.timer /etc/systemd/system/user@$GUID.service.d/90-per-app-routing.conf /etc/NetworkManager/dispatcher.d/90-per-app-routing"
USERFILES="$UHOME/.config/systemd/user/vpn.slice $UHOME/.config/systemd/user/app-paapp-.scope.d/90-per-app-routing.conf $UHOME/.config/environment.d/90-per-app-routing.conf"
V1=$(cat "$ROOT/VERSION"); V2="$V1+e2e1"
DIST=$(mktemp -d); trap 'rm -rf "$DIST"' EXIT
DEB1=$(OUT=$DIST sh "$ROOT/packaging/deb/build.sh" "$V1") && DEB2=$(OUT=$DIST sh "$ROOT/packaging/deb/build.sh" "$V2") || { echo "сборка пакета не удалась"; exit 1; }
# hooks_on <путь>: сколько из трёх хуков с путём бинарника (сервис, drop-in user@, dispatcher) ссылаются на него; present <пути>: сколько файлов есть
hooks_on() { S "sudo grep -lF -- '$1' $HOOKS 2>/dev/null | wc -l"; }
present() { S "n=0; for f in $*; do sudo test -e \"\$f\" && n=\$((n+1)); done; echo \$n"; }
rules() { S 'ip rule | grep -c "proto 165"'; }
nft_tables() { S 'sudo nft list tables | grep -c per_app_routing'; }
status() { S "dpkg-query -W -f='\${db:Status-Abbrev}' per-app-routing 2>/dev/null | xargs; echo"; }
wait_slice() { local i; for i in $(seq 1 60); do [ "$(S "$PU systemctl --user is-active vpn.slice 2>&1 | head -1")" = active ] && return 0; sleep 1; done; return 1; }
via_group() { S "$PU /usr/bin/pa run vpn -- curl -s -m 4 $ORACLE"; }
dpkg_do() { S "sudo dpkg $* 2>&1; echo \"код \$?\""; }

echo "== стенд: $(date -u +%FT%TZ)"
echo "== сборка: bin/pa $(go version -m "$PA" | grep -E 'vcs\.(revision|modified)' | tr -s '\t ' ' ' | tr '\n' ';') пакеты $(basename "$DEB1") $(sha256sum "$DEB1" | cut -c1-16), $(basename "$DEB2") $(sha256sum "$DEB2" | cut -c1-16)"
echo "== 0. откат стенда на $SNAP, ручная установка в /usr/local/bin, ярлык paapp, вход pauser"
rollback
scp "${SO[@]}" -q "$PA" "$DEB1" "$DEB2" "$STAND:/tmp/" && S "sudo install -m 0755 -o root -g root /tmp/pa /usr/local/bin/pa && rm /tmp/pa"
S "printf '#!/bin/sh\ncurl -s -m 4 $ORACLE\n' | sudo tee /usr/local/bin/paapp >/dev/null; sudo chmod 755 /usr/local/bin/paapp"
S "sudo -u pauser mkdir -p $UHOME/.local/share/applications; printf '[Desktop Entry]\nType=Application\nName=E2E paapp\nExec=/usr/local/bin/paapp\n' | sudo -u pauser tee $UHOME/.local/share/applications/paapp.desktop >/dev/null"
S "sudo install -d -m 755 /etc/per-app-routing; printf 'groups:\n  vpn:\n    user: pauser\n    exit: pa-vpn\n    lan: false\n    apps: [paapp]\n' | sudo tee $CONF >/dev/null"
login
ok "ручной sudo pa apply: код 0" "$(S 'sudo /usr/local/bin/pa apply >/dev/null 2>&1; echo $?')" 0
ok "хуки ссылаются на /usr/local/bin/pa" "$(hooks_on /usr/local/bin/pa)" 3
wait_slice; ok "до пакета: группа через pa-vpn" "$(S "$PU /usr/local/bin/pa run vpn -- curl -s -m 4 $ORACLE")" "$EXIT_IP"

echo "== 1. dpkg -i $V1 поверх ручной установки: postinst применяет конфиг, хуки переходят на /usr/bin/pa"
R=$(dpkg_do -i /tmp/$(basename "$DEB1"))
ok "dpkg -i: код 0" "$(tail -1 <<<"$R")" "код 0"
ok "статус пакета ii" "$(status)" ii
ok "pa version - $V1" "$(S '/usr/bin/pa version')" "$V1"
ok "хуки ссылаются на /usr/bin/pa" "$(hooks_on /usr/bin/pa)" 3
ok "на /usr/local/bin/pa хуки больше не ссылаются" "$(hooks_on /usr/local/bin/pa)" 0
S 'sudo rm -f /usr/local/bin/pa'
ok "сверка таймера без ручного бинарника: сервис restore завершился успешно" "$(S 'sudo systemctl start per-app-routing-restore.service; systemctl show -p Result --value per-app-routing-restore.service')" success
ok "таймер сверки включён" "$(S 'systemctl is-enabled per-app-routing-restore.timer')" enabled
ok "pa run vpn через пакетный бинарник: адрес выхода pa-vpn" "$(via_group)" "$EXIT_IP"
ok "контроль: curl вне группы идёт мимо выхода" "$(S "$PU curl -s -m 4 $ORACLE")" "$PLAIN_IP"

echo "== 2. обновление на $V2: версия и хуки, группа работает"
R=$(dpkg_do -i /tmp/$(basename "$DEB2"))
ok "dpkg -i $V2: код 0" "$(tail -1 <<<"$R")" "код 0"
ok "pa version - $V2" "$(S '/usr/bin/pa version')" "$V2"
ok "при обновлении prerm ничего не снял: postinst - изменений нет" "$(grep -cF 'изменений нет' <<<"$R")" 1
ok "хуки ссылаются на /usr/bin/pa" "$(hooks_on /usr/bin/pa)" 3
ok "группа через pa-vpn после обновления" "$(via_group)" "$EXIT_IP"
RULES=$(rules); echo "  ip rule группы на стенде: $RULES"

echo "== 3. pa uninstall не от root отказывает кодом 4 и ничего не снимает"
ok "pa uninstall от pauser: код 4" "$(S "$PU /usr/bin/pa uninstall >/dev/null 2>&1; echo \$?")" 4
ok "ip rule группы на месте" "$(rules)" "$RULES"

echo "== 4. dpkg -r: pa uninstall снимает всё, конфиг остаётся"
R=$(dpkg_do -r per-app-routing)
ok "dpkg -r: код 0" "$(tail -1 <<<"$R")" "код 0"
ok "вывод pa uninstall: группа снята" "$(grep -cF 'группа vpn: снята' <<<"$R")" 1
ok "ip rule protocol 0xa5 нет" "$(rules)" 0
ok "таблиц nft per_app_routing нет" "$(nft_tables)" 0
ok "маршрутов proto 0xa5 нет" "$(S 'ip route show table all proto 165 | wc -l')" 0
ok "хуков нет (сервис, таймер, drop-in user@, dispatcher)" "$(present $HOOKS)" 0
ok "юнит restore неизвестен менеджеру" "$(S 'systemctl show -p LoadState --value per-app-routing-restore.timer')" not-found
ok "файлов утилиты у пользователя нет (slice, drop-in paapp, режим KDE)" "$(present $USERFILES)" 0
ok "у vpn.slice нет файла юнита (запущенный slice остаётся до конца сессии, config.md, п. 8)" "$(S "$PU systemctl --user show -p FragmentPath --value vpn.slice")" ""
ok "снимка состояния нет" "$(present /var/lib/per-app-routing/state.json)" 0
ok "конфиг на месте и не изменён" "$(S "sudo grep -c 'apps: \[paapp\]' $CONF")" 1
ok "бинарника нет" "$(present /usr/bin/pa)" 0
echo "  статус dpkg после remove: '$(status)'"
ok "без группы curl идёт обычным маршрутом" "$(S "$PU curl -s -m 4 $ORACLE")" "$PLAIN_IP"

echo "== 5. повторная установка $V2: группы сами не применяются"
R=$(dpkg_do -i /tmp/$(basename "$DEB2"))
ok "dpkg -i: код 0" "$(tail -1 <<<"$R")" "код 0"
ok "ip rule группы нет" "$(rules)" 0
ok "хуков нет" "$(present $HOOKS)" 0
ok "sudo pa apply по оставшемуся конфигу: код 0" "$(S 'sudo /usr/bin/pa apply >/dev/null 2>&1; echo $?')" 0
wait_slice; ok "группа через pa-vpn" "$(via_group)" "$EXIT_IP"

echo "== 6. сбой apply в postinst установку не срывает"
S "sudo cp $CONF /tmp/conf.ok; printf 'groups:\n  vpn:\n    user: nobody-here\n' | sudo tee $CONF >/dev/null"
R=$(dpkg_do -i /tmp/$(basename "$DEB1"))
ok "dpkg -i $V1 при неверном конфиге: код 0" "$(tail -1 <<<"$R")" "код 0"
ok "предупреждение postinst с кодом 3" "$(grep -cF 'pa apply завершился с кодом 3' <<<"$R")" 1
ok "статус пакета ii" "$(status)" ii
ok "группа осталась прежней (неверный конфиг не применён)" "$(via_group)" "$EXIT_IP"
S "sudo cp /tmp/conf.ok $CONF"

echo "== 7. purge: снято всё, /var/lib и /run утилиты удалены, конфиг остаётся"
R=$(dpkg_do -P per-app-routing)
ok "dpkg -P: код 0" "$(tail -1 <<<"$R")" "код 0"
ok "ip rule protocol 0xa5 нет" "$(rules)" 0
ok "таблиц nft нет" "$(nft_tables)" 0
ok "хуков нет" "$(present $HOOKS)" 0
ok "/var/lib/per-app-routing и /run/per-app-routing удалены" "$(present /var/lib/per-app-routing /run/per-app-routing)" 0
ok "конфиг на месте, сообщение об этом" "$(present $CONF):$(grep -cF 'конфиг /etc/per-app-routing/config.yaml оставлен' <<<"$R")" "1:1"
ok "пакета в базе dpkg нет" "$(status)" ""

logout
echo "== откат стенда"
rollback
if [ "$FAIL" != 0 ]; then echo "== ИТОГ: есть расхождения"; exit 1; fi
echo "== ИТОГ: все проверки пройдены"
