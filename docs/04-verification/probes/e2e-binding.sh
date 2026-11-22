#!/usr/bin/env bash
# E2E привязки приложений на стенде pa-e2e (VM 230; pauser, выход pa-vpn/wg0, оракул отвечает адресом клиента): запуск e2e-binding.sh <путь к bin/pa>, откат qm rollback 230 clean до и после. Приложение запускается лаунчером KDE 5 (kioclient5 exec из kde-cli-tools, без экрана: QT_QPA_PLATFORM=offscreen) в окружении сеанса Plasma 5.27 (KDE_APPLICATIONS_AS_SCOPE=1 плюс переменные окружения менеджера пользователя: файл environment.d утилиты даёт KDE_APPLICATIONS_AS_SERVICE=1, и KIO запускает службу app-<id>@<uuid>.service, процесс рождается внутри юнита) и автозапуском systemd (systemd-xdg-autostart-generator: app-<id>@autostart.service); схемы GNOME, KDE 6 и flatpak воспроизводятся systemd-run с теми же именами юнитов: оболочек GNOME и KDE 6 на стенде нет.
set -u
PA=$(realpath "${1:?путь к bin/pa}")
STAND=${STAND:-ubuntu@192.168.1.15}; PVE=${PVE:-root@pve.lan}; VMID=${VMID:-230}; SNAP=${SNAP:-clean}
ORACLE=${ORACLE:-http://192.168.1.78:8080/}; EXIT_IP=${EXIT_IP:-10.99.0.2}; PLAIN_IP=${PLAIN_IP:-192.168.1.15}; GUID=1001
[ "$VMID" = 230 ] || { echo "стенд только VM 230"; exit 1; }
. "$(dirname "${BASH_SOURCE[0]}")/e2e-lib.sh"
H=/home/pauser; DROP=$H/.config/systemd/user; APPS=$H/.local/share/applications; AUTO=$H/.config/autostart; ENVF=$H/.config/environment.d/90-per-app-routing.conf; N=0
PU="sudo runuser -u pauser -- env XDG_RUNTIME_DIR=/run/user/$GUID DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$GUID/bus"
# app_ip <scope|service> <имя юнита>: адрес, который видит оракул у юнита с этим именем; пусто - нет ответа
app_ip() {
  if [ "$1" = scope ]; then S "$PU timeout 15 systemd-run --user --scope --quiet --unit=$2 curl -s -m 4 $ORACLE 2>/dev/null"
  else S "$PU timeout 15 systemd-run --user --quiet --wait --pipe --unit=$2 curl -s -m 4 $ORACLE 2>/dev/null"; fi
}
newname() { N=$((N+1)); echo "$1$N$RANDOM"; }
# kde_start <id> <метка> [SESSION|SCOPE]: запуск ярлыка лаунчером KDE; приложение (скрипт /usr/local/bin/paapp или paauto) пишет адрес оракула в /tmp/pa-e2e-out.<метка> и живёт ещё 5 с. SESSION (по умолчанию) - окружение сеанса Plasma 5.27: KDE_APPLICATIONS_AS_SCOPE=1 плюс KDE_APPLICATIONS_AS_SERVICE=1, если оно есть в окружении менеджера пользователя; SCOPE - только KDE_APPLICATIONS_AS_SCOPE=1 (факт, как было бы без файла утилиты)
kde_start() {
  local ev="KDE_APPLICATIONS_AS_SCOPE=1"
  [ "${3:-SESSION}" = SESSION ] && ev="$ev \$($PU systemctl --user show-environment | grep -x 'KDE_APPLICATIONS_AS_SERVICE=1')"
  S "sudo rm -f /tmp/pa-e2e-out.$2; $PU env QT_QPA_PLATFORM=offscreen $ev timeout 25 kioclient5 exec $APPS/$1.desktop >/dev/null 2>&1; echo \$?"
}
kde_addr() { local i a; for i in $(seq 1 12); do a=$(S "cat /tmp/pa-e2e-out.$1 2>/dev/null"); [ -n "$a" ] && { echo "$a"; return; }; sleep 1; done; echo "нет ответа"; }
# kde_slice <метка>: slice cgroup процесса приложения, пока оно живо; пусто - процесса нет
kde_slice() { S "p=\$(pgrep -f '^/bin/sh /usr/local/bin/[a-z]* $1\$' | head -1); [ -n \"\$p\" ] && sed -n 's#^0::.*/\\([^/]*\\)/[^/]*\$#\\1#p' /proc/\$p/cgroup"; }
kde_run() { RC=$(kde_start "$1" "$2" "${3:-SESSION}"); sleep 1.5; SL=$(kde_slice "$2"); ADDR=$(kde_addr "$2"); }
files() { S "sudo sh -c \"grep -l '^# per-app-routing: ' $DROP/*.d/90-per-app-routing.conf 2>/dev/null | wc -l\""; }
cfg() { S "printf 'groups:\n  vpn:\n    user: pauser\n    exit: pa-vpn\n    lan: false\n%b' '$1' | sudo tee /etc/per-app-routing/config.yaml >/dev/null; sudo chmod 600 /etc/per-app-routing/config.yaml"; }
applyc() { S 'sudo /usr/local/bin/pa apply >/tmp/apply.out 2>&1; echo $? >/tmp/apply.code'; echo "  apply: код $(S 'cat /tmp/apply.code'); $(S 'tail -n 4 /tmp/apply.out | tr "\n" "|"')" >&2; S 'cat /tmp/apply.code'; }
slice_state() { S "$PU systemctl --user is-active vpn.slice 2>&1 | head -1"; }
wait_slice() { local i; for i in $(seq 1 60); do [ "$(slice_state)" = active ] && return 0; sleep 1; done; return 1; }
wait_exit() { local i; for i in $(seq 1 25); do kde_run paapp ONE; [ "$ADDR" = "$EXIT_IP" ] && return 0; sleep 1; done; return 1; }
sums() { S "sudo sh -c \"sha256sum $APPS/*.desktop $AUTO/*.desktop\""; }

echo "== стенд: $(date -u +%FT%TZ), бинарник $(sha256sum "$PA" | cut -c1-12)"
echo "== 0. откат стенда на $SNAP, установка, лаунчер KDE, ярлыки"
rollback
scp "${SO[@]}" -q "$PA" "$STAND:/tmp/pa" && S 'sudo install -m 0755 -o root -g root /tmp/pa /usr/local/bin/pa && rm /tmp/pa'
S 'sudo install -d -m 755 /etc/per-app-routing'
echo "  kde-cli-tools: $(S 'sudo DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends kde-cli-tools >/tmp/apt.out 2>&1; echo код $?; command -v kioclient5' | tr '\n' ' ')"
for a in paapp paauto; do
  S "printf '#!/bin/sh\ncurl -s -m 4 $ORACLE > /tmp/pa-e2e-out.\$1\nsleep 5\n' | sudo tee /usr/local/bin/$a >/dev/null; sudo chmod 755 /usr/local/bin/$a"
done
S "sudo -u pauser mkdir -p $APPS $AUTO"
for p in "paapp paapp ONE" "patwo paapp TWO" "paauto paauto AUTO"; do set -- $p
  S "printf '[Desktop Entry]\nType=Application\nName=E2E $1\nExec=/usr/local/bin/$2 $3\n' | sudo -u pauser tee $APPS/$1.desktop >/dev/null"
done
S "sudo -u pauser cp $APPS/paauto.desktop $AUTO/paauto.desktop"
SUMS0=$(sums)
cfg '    apps: [paapp, paauto]\n'
login

echo "== 1. до apply: приложение идёт обычным путём"
kde_run paapp ONE; ok "paapp из лаунчера KDE (сеанс Plasma 5.27): обычный адрес" "$ADDR" "$PLAIN_IP"
ok "файла режима службы KDE нет" "$(S "sudo test -e $ENVF && echo есть || echo нет")" нет

echo "== 2. apply: drop-in после юнита slice, приложение, сосед по исполняемому файлу и автозапуск через выход"
ok "код apply" "$(applyc | tail -1)" 0
ok "подсказка «выйдите из сеанса и войдите снова» (в окружении менеджера переменной ещё не было)" "$(S "grep -c 'выйдите из сеанса и войдите снова' /tmp/apply.out")" 1
ok "файлов утилиты: по 4 каталога на paapp, на соседа patwo (тот же исполняемый файл) и на paauto" "$(files)" 12
ok "файл режима службы KDE: маркер и KDE_APPLICATIONS_AS_SERVICE=1" "$(S "sudo sh -c \"head -c 19 $ENVF; sed -n 2p $ENVF\"" | tr '\n' '|')" "# per-app-routing: KDE_APPLICATIONS_AS_SERVICE=1|"
kde_run paapp ONE;  ok "KDE 5, сеанс Plasma 5.27 (scope + переменные менеджера): адрес выхода с первого пакета" "$ADDR" "$EXIT_IP"; ok "KDE 5: процесс в slice группы" "$SL" vpn.slice
kde_run patwo TWO;  ok "KDE 5, ярлык соседа patwo: адрес выхода" "$ADDR" "$EXIT_IP"
kde_run paapp ONE SCOPE; echo "  факт: KDE 5, только KDE_APPLICATIONS_AS_SCOPE=1 (без переменной менеджера): первый ответ оракула $ADDR, slice процесса через 1.5 с: $SL (процесс рождается до переноса в scope)"
ok "GNOME: app-gnome-paapp-N.scope: адрес выхода" "$(app_ip scope "$(newname app-gnome-paapp-).scope")" "$EXIT_IP"
ok "flatpak: app-flatpak-paapp-N.scope: адрес выхода" "$(app_ip scope "$(newname app-flatpak-paapp-).scope")" "$EXIT_IP"
ok "KDE 6: app-paapp@<uuid>.service: адрес выхода" "$(app_ip service "app-paapp@$(S 'cat /proc/sys/kernel/random/uuid').service")" "$EXIT_IP"
ok "контроль: чужое приложение app-other-N.scope: обычный адрес" "$(app_ip scope "$(newname app-other-).scope")" "$PLAIN_IP"
ok "автозапуск: app-paauto@autostart.service сгенерирован systemd" "$(S "$PU systemctl --user list-unit-files --no-legend 'app-paauto@autostart.service' | wc -l")" 1
S "sudo rm -f /tmp/pa-e2e-out.AUTO; $PU systemctl --user start app-paauto@autostart.service >/dev/null 2>&1"
ok "автозапуск: адрес выхода" "$(kde_addr AUTO)" "$EXIT_IP"
ok "повторный apply: изменений нет" "$(S 'sudo /usr/local/bin/pa apply 2>&1' | grep -c 'изменений нет')" 1

echo "== 3. выход упал и поднялся без apply: приложение не уходит мимо (strict)"
S 'sudo nmcli con down pa-vpn >/dev/null 2>&1'; sleep 2
kde_run paapp ONE; ok "при упавшем выходе нет обычного адреса (утечки нет)" "$([ "$ADDR" = "$PLAIN_IP" ] && echo утечка || echo нет)" нет
S 'sudo nmcli con up pa-vpn >/dev/null 2>&1'
wait_exit; ok "после подъёма выхода приложение снова идёт через него (apply не запускался)" "$ADDR" "$EXIT_IP"

echo "== 4. выход и вход пользователя: drop-in на диске, группу открывает хук входа"
logout; wait_user inactive; login
ok "после входа в окружении менеджера KDE_APPLICATIONS_AS_SERVICE=1 (environment.d прочитан при старте менеджера)" "$(S "$PU systemctl --user show-environment | grep -cx KDE_APPLICATIONS_AS_SERVICE=1")" 1
wait_slice; ok "slice группы запущен после входа" "$(slice_state)" active
wait_exit; ok "после повторного входа приложение идёт через выход" "$ADDR" "$EXIT_IP"

echo "== 5. группа закрыта (хук входа не отработал): приложение не стартует и не уходит мимо"
logout; wait_user inactive; S 'sudo mv /usr/local/bin/pa /usr/local/bin/pa.off'
login; sleep 8
ok "менеджер пользователя запущен (вход не заблокирован)" "$(S 'systemctl is-active user@1001.service')" active
ok "флагов открытых групп нет, slice группы не запущен" "$(S 'ls /run/per-app-routing/open/1001 2>/dev/null | wc -l') $(slice_state)" "0 inactive"
kde_run paapp ONE; ok "paapp из лаунчера KDE 5 (сеанс Plasma 5.27) при закрытой группе: запуск отклонён, ответа нет" "$RC $ADDR" "1 нет ответа"
ok "процесса приложения нет" "$(kde_slice ONE)" ""
kde_run paapp ONE SCOPE; echo "  факт: KDE 5, только KDE_APPLICATIONS_AS_SCOPE=1 при закрытой группе: код $RC, адрес $ADDR, slice процесса: $SL"
ok "GNOME-схема при закрытой группе не отвечает" "$(app_ip scope "$(newname app-gnome-paapp-).scope")" ""
ok "контроль: чужое приложение запускается обычным путём" "$(app_ip scope "$(newname app-other-).scope")" "$PLAIN_IP"
S 'sudo mv /usr/local/bin/pa.off /usr/local/bin/pa; sudo systemctl start per-app-routing-restore.service'
wait_slice; wait_exit; ok "после открытия группы приложение идёт через выход" "$ADDR" "$EXIT_IP"

echo "== 6. перезагрузка и первый вход после неё"
S 'sudo systemctl reboot' >/dev/null 2>&1; sleep 15; logout; wait_ssh || { echo "стенд не поднялся"; FAIL=1; }
login; wait_slice; wait_exit; ok "после перезагрузки приложение идёт через выход" "$ADDR" "$EXIT_IP"

echo "== 7. приложение убрано из apps: файлы сняты, новые запуски в app.slice"
cfg '    apps: [paauto]\n'
ok "код apply" "$(applyc | tail -1)" 0
ok "файлов утилиты: остались только 4 каталога paauto" "$(files)" 4
ok "файл режима службы KDE остался: paauto ещё привязан" "$(S "sudo test -e $ENVF && echo есть || echo нет")" есть
kde_run paapp ONE; ok "paapp: обычный адрес" "$ADDR" "$PLAIN_IP"; ok "paapp: процесс в app.slice" "$SL" app.slice

echo "== 8. группа убрана: файлов нет"
cfg '    apps: [paapp]\n'; applyc >/dev/null
ok "набор записан снова" "$(files)" 8
S 'printf "groups: {}\n" | sudo tee /etc/per-app-routing/config.yaml >/dev/null'
ok "код apply" "$(applyc | tail -1)" 0
ok "файлов утилиты нет" "$(files)" 0
ok "файл режима службы KDE снят" "$(S "sudo test -e $ENVF && echo есть || echo нет")" нет
kde_run paapp ONE; ok "paapp: обычный адрес, app.slice" "$ADDR $SL" "$PLAIN_IP app.slice"

echo "== 9. ярлыки побайтно прежние"
ok "sha256 ярлыков приложений и автозапуска" "$(sums)" "$SUMS0"

logout
echo "== откат стенда"
rollback
if [ "$FAIL" != 0 ]; then echo "== ИТОГ: есть расхождения"; exit 1; fi
echo "== ИТОГ: все проверки пройдены"
