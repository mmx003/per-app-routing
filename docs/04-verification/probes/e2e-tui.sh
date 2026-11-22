#!/usr/bin/env bash
# E2E интерфейса pa (pa без аргументов) на стенде pa-e2e (VM 230; pauser, выход pa-vpn/wg0, оракул отвечает адресом клиента): запуск e2e-tui.sh <путь к bin/pa>, откат qm rollback 230 clean до и после. Интерфейс работает в tmux под pauser (окно 120x40) и управляется нажатиями клавиш; применение идёт настоящим sudo с правилом sudoers.d без пароля, которое проба ставит на время прогона (оно же исчезает при откате) и которое разрешает pauser только /usr/local/bin/pa apply --from-stdin. Система проверяется независимо от экрана: файл конфига, drop-in, выход pa run через pa-vpn, записи журнала sudo.
set -u
PA=$(realpath "${1:?путь к bin/pa}")
STAND=${STAND:-ubuntu@192.168.1.15}; PVE=${PVE:-root@pve.lan}; VMID=${VMID:-230}; SNAP=${SNAP:-clean}
ORACLE=${ORACLE:-http://192.168.1.78:8080/}; EXIT_IP=${EXIT_IP:-10.99.0.2}; PLAIN_IP=${PLAIN_IP:-192.168.1.15}; GUID=1001
[ "$VMID" = 230 ] || { echo "стенд только VM 230"; exit 1; }
. "$(dirname "${BASH_SOURCE[0]}")/e2e-lib.sh"
PU="sudo runuser -u pauser -- env XDG_RUNTIME_DIR=/run/user/$GUID DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$GUID/bus"
CONF=/etc/per-app-routing/config.yaml; DROP=/home/pauser/.config/systemd/user/app-paapp-.scope.d/90-per-app-routing.conf; TS=/tmp/pa-tui.sock
JRN='sudo journalctl _COMM=sudo --no-pager'
# tm <команда tmux>: tmux пользователя pauser; screen - текст окна без атрибутов; keys <клавиши tmux…>: по одной с паузой; typ <текст>: буквами
tm() { S "sudo -u pauser tmux -S $TS $*"; }
screen() { tm capture-pane -p -t tui; }
screen_all() { tm capture-pane -p -S - -t tui; }
keys() { local k; for k in "$@"; do tm send-keys -t tui "$k"; sleep 0.3; done; sleep 0.6; }
typ() { tm "send-keys -t tui -l '$1'"; sleep 0.5; }
wait_screen() { local i; for i in $(seq 1 ${2:-30}); do screen | grep -qF -- "$1" && return 0; sleep 1; done; return 1; }
has() { screen | grep -cF -- "$1"; }
# wait_more <текст> <было> [секунд]: ждёт, пока в окне с историей текста станет больше, чем было (вывод прежнего apply остаётся в истории окна)
wait_more() { local i; for i in $(seq 1 ${3:-60}); do [ "$(screen_all | grep -cF -- "$1")" -gt "$2" ] && return 0; sleep 1; done; return 1; }
# start_tui: интерфейс в окне 120x40; код процесса пишет обёртка в /tmp/pa-tui.code
start_tui() { S "sudo rm -f /tmp/pa-tui.code; sudo -u pauser tmux -S $TS kill-server 2>/dev/null; sudo -u pauser tmux -S $TS new-session -d -s tui -x 120 -y 40 /tmp/pa-tui.sh"; sleep 2.5; }
stop_tui() { tm kill-server >/dev/null; }
tui_code() { S 'cat /tmp/pa-tui.code 2>/dev/null'; }
sudo_count() { S "$JRN 2>&1 | grep -c 'COMMAND=/usr/local/bin/pa apply --from-stdin'"; }
wait_slice() { local i; for i in $(seq 1 60); do [ "$(S "$PU systemctl --user is-active vpn.slice 2>&1 | head -1")" = active ] && return 0; sleep 1; done; return 1; }
conf() { S "sudo cat $CONF"; }
# apply_in_tui <код>: экран "что изменится" -> Enter -> вывод sudo и код -> Enter -> главный экран
apply_in_tui() {
  keys a; wait_screen 'Что изменится' 10
  ok "экран «что изменится»: один запрос sudo" "$(has 'один запрос sudo')" 1
  local b; b=$(screen_all | grep -cF 'apply завершился с кодом')
  keys Enter
  wait_more 'apply завершился с кодом' "$b" 60
  ok "вывод apply виден, код $1" "$(screen_all | grep -F 'apply завершился с кодом' | tail -1)" "apply завершился с кодом $1. Enter - вернуться в интерфейс"
  keys Enter; wait_screen 'Enter открыть' 10
}

echo "== стенд: $(date -u +%FT%TZ)"
echo "== сборка бинарника: $(go version -m "$PA" | grep -E 'vcs\.(revision|modified)' | tr -s '\t ' ' ' | tr '\n' ';')"
echo "== 0. откат стенда на $SNAP, установка, ярлык paapp, правило sudoers на время пробы"
rollback
scp "${SO[@]}" -q "$PA" "$STAND:/tmp/pa" && S 'sudo install -m 0755 -o root -g root /tmp/pa /usr/local/bin/pa && rm /tmp/pa'
S 'sudo install -d -m 755 /etc/per-app-routing'
ok "sha256 бинарника на стенде равен локальному ($(sha256sum "$PA" | cut -c1-16))" "$(S 'sha256sum /usr/local/bin/pa' | cut -d' ' -f1)" "$(sha256sum "$PA" | cut -d' ' -f1)"
S "printf '#!/bin/sh\ncurl -s -m 4 $ORACLE > /tmp/pa-e2e-out.\$1\nsleep 5\n' | sudo tee /usr/local/bin/paapp >/dev/null; sudo chmod 755 /usr/local/bin/paapp"
S "sudo -u pauser mkdir -p /home/pauser/.local/share/applications; printf '[Desktop Entry]\nType=Application\nName=E2E paapp\nExec=/usr/local/bin/paapp ONE\n' | sudo -u pauser tee /home/pauser/.local/share/applications/paapp.desktop >/dev/null"
S "echo 'pauser ALL=(root) NOPASSWD: /usr/local/bin/pa apply --from-stdin *' | sudo tee /etc/sudoers.d/pa-tui-probe >/dev/null; sudo chmod 440 /etc/sudoers.d/pa-tui-probe"
ok "sudoers проверен visudo" "$(S 'sudo visudo -cf /etc/sudoers.d/pa-tui-probe >/dev/null 2>&1; echo $?')" 0
S 'cat > /tmp/pa-tui.sh' <<'SHEOF'
#!/bin/sh
export XDG_RUNTIME_DIR=/run/user/1001 DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/1001/bus TERM=xterm-256color
/usr/local/bin/pa
echo $? > /tmp/pa-tui.code
sleep 600
SHEOF
S 'chmod 755 /tmp/pa-tui.sh'
login

echo "== 1. допуск: root и запуск без терминала отказывают кодом 2; конфиг 0600 - код 3 с подсказкой"
R=$(S 'sudo /usr/local/bin/pa 2>&1; echo "код $?"')
ok "pa от root: код 2" "$(tail -1 <<<"$R")" "код 2"
ok "pa от root: запускайте без sudo, права запросятся при применении" "$(grep -cF 'pa: запускайте без sudo: права запросятся при применении' <<<"$R")" 1
R=$(S "$PU /usr/local/bin/pa </dev/null 2>&1; echo \"код \$?\"")
ok "pa без терминала: код 2" "$(tail -1 <<<"$R")" "код 2"
ok "pa без терминала: справка с pa без аргументов" "$(grep -cF 'pa (без аргументов' <<<"$R")" 1
S "printf 'groups: {}\n' | sudo tee $CONF >/dev/null; sudo chmod 600 $CONF"
start_tui
ok "конфиг 0600: код 3" "$(tui_code)" 3
ok "конфиг 0600: подсказка про права 0644" "$(has 'sudo chmod 644 /etc/per-app-routing/config.yaml')" 1
S "sudo rm -f $CONF"

echo "== 2. главный экран без файла и минимальное окно"
start_tui
ok "главный экран: групп нет, подсказка n" "$(has 'групп нет: n - новая группа')" 1
ok "заголовок: пользователь pauser, соединение pa-vpn из NM" "$(screen | grep -c 'пользователь pauser\|pa-vpn')" 2
ok "последняя строка - подсказки клавиш" "$(screen | grep -cF 'Enter открыть  n новая  a применить  r обновить  ? справка  q выход')" 1
tm resize-window -t tui -x 70 -y 20 >/dev/null; sleep 1
ok "окно 70x20: просьба увеличить, с размерами" "$(has 'Увеличьте окно: нужно не меньше 80×24, сейчас 70×20')" 1
tm resize-window -t tui -x 120 -y 40 >/dev/null; sleep 1
ok "окно возвращено: главный экран на месте" "$(has 'групп нет: n - новая группа')" 1

echo "== 3. мастер: группа vpn, выход pa-vpn, без локальной сети, ярлык paapp; применение одним sudo"
N0=$(sudo_count)
keys n; typ vpn; keys Enter
ok "шаг выхода: список соединений NM" "$(screen | grep -cE '^(> |  )pa-vpn')" 1
for i in 1 2 3 4 5 6; do screen | grep -qE '^> +pa-vpn' && break; keys Down; done
ok "курсор на pa-vpn" "$(screen | grep -cE '^> +pa-vpn')" 1
keys Enter Space Enter Enter
typ paapp; keys Space Enter
ok "сводка: имя, выход, ярлык, строка pa run" "$(screen | grep -cE 'Имя: vpn|Выход: pa-vpn|Ярлыки: \[paapp\]|pa run vpn -- <команда>')" 4
keys Enter
ok "группа в черновике, строка состояния" "$(has 'изменено, не применено')" 1
ok "до применения файла конфига нет (интерфейс систему не меняет)" "$(S "test -e $CONF && echo есть || echo нет")" нет
apply_in_tui 0
ok "главный экран: применено (код 0)" "$(has 'применено (код 0)')" 1
ok "ровно один запуск sudo на применение" "$(( $(sudo_count) - N0 ))" 1
ok "файл конфига: root:root 0644" "$(S "stat -c '%U:%G %a' $CONF")" "root:root 644"
ok "в файле группа vpn, выход pa-vpn, lan: false, apps с paapp" "$(conf | grep -cE 'vpn:|pa-vpn|lan: false|paapp')" 4
ok "drop-in привязки paapp записан" "$(S "sudo test -f $DROP && echo да || echo нет")" да
wait_slice; ok "slice группы запущен" "$(S "$PU systemctl --user is-active vpn.slice 2>&1 | head -1")" active
ok "контроль: curl вне группы идёт мимо выхода" "$(S "$PU curl -s -m 4 $ORACLE")" "$PLAIN_IP"
ok "pa run vpn -- curl: оракул отвечает адресом выхода pa-vpn" "$(S "$PU /usr/local/bin/pa run vpn -- curl -s -m 4 $ORACLE")" "$EXIT_IP"

echo "== 4. смена режима тем же путём"
keys Enter Down Down Enter
ok "экран группы: режим «обычный маршрут», состояние изменено" "$(screen | grep -cE 'Режим при падении выхода: обычный маршрут|Состояние: изменено, не применено')" 2
keys Escape
apply_in_tui 0
ok "в файле strict: false" "$(conf | grep -cE 'strict: false')" 1
ok "pa run по-прежнему через pa-vpn" "$(S "$PU /usr/local/bin/pa run vpn -- curl -s -m 4 $ORACLE")" "$EXIT_IP"

echo "== 5. удаление группы"
keys Enter End Enter
ok "подтверждение удаления" "$(has 'Удалить группу vpn из черновика')" 1
keys Enter
ok "главный экран: удалено в черновике" "$(has 'удалено в черновике: vpn')" 1
ok "до применения группа в файле остаётся" "$(conf | grep -c 'vpn:')" 1
apply_in_tui 0
ok "в файле групп нет" "$(conf | grep -c 'groups: {}')" 1
ok "ip rule группы снят" "$(S 'ip rule | grep -c "lookup 1000"')" 0
ok "drop-in привязки снят" "$(S "sudo test -e $DROP && echo есть || echo нет")" нет

echo "== 6. чужая правка конфига между чтением и применением: --expect даёт код 3, файл не перезаписан"
stop_tui
S "printf 'groups:\n  vpn:\n    user: pauser\n    exit: pa-vpn\n    lan: false\n' | sudo tee $CONF >/dev/null; sudo chmod 644 $CONF"
start_tui
keys Enter Down Down Enter Escape a
wait_screen 'Что изменится' 10
S "echo '# foreign edit' | sudo tee -a $CONF >/dev/null"
N1=$(sudo_count)
keys Enter
wait_more 'apply завершился с кодом' 0 60
ok "apply завершился с кодом 3" "$(screen_all | grep -cF 'apply завершился с кодом 3. Enter - вернуться в интерфейс')" 1
ok "сообщение apply: конфиг изменён после чтения" "$(screen_all | grep -cF 'конфиг изменён после чтения, откройте интерфейс заново')" 1
keys Enter; wait_screen 'Enter открыть' 10
ok "интерфейс: черновик перенесён на новый файл" "$(has 'конфиг изменён после чтения: черновик перенесён на новый файл')" 1
ok "чужая правка в файле на месте, правка интерфейса не записана" "$(conf | grep -cE '^# foreign edit$')$(conf | grep -c 'strict')" "10"
ok "sudo запущен один раз" "$(( $(sudo_count) - N1 ))" 1
stop_tui

echo "== 7. pa apply --from-stdin без интерфейса: коды"
SUM=$(S "sudo sha256sum $CONF" | cut -d' ' -f1)
ok "--expect none при существующем файле: код 3" "$(S "sudo /usr/local/bin/pa apply --from-stdin --expect none </dev/null >/dev/null 2>&1; echo \$?")" 3
ok "--expect с чужим хешем: код 3" "$(S "sudo cat $CONF | sudo /usr/local/bin/pa apply --from-stdin --expect $(printf 'a%.0s' $(seq 64)) >/dev/null 2>&1; echo \$?")" 3
ok "неверный конфиг на stdin: код 3, файл не тронут" "$(S "echo 'groups: [' | sudo /usr/local/bin/pa apply --from-stdin --expect $SUM >/dev/null 2>&1; echo \$?; sudo sha256sum $CONF | cut -c1-64")" "3
$SUM"
ok "неверный --expect: код 2" "$(S "sudo /usr/local/bin/pa apply --from-stdin --expect xyz </dev/null >/dev/null 2>&1; echo \$?")" 2
ok "--expect без --from-stdin: код 2" "$(S "sudo /usr/local/bin/pa apply --expect none </dev/null >/dev/null 2>&1; echo \$?")" 2
ok "верный хеш и тот же конфиг: код 0" "$(S "sudo cat $CONF | sudo /usr/local/bin/pa apply --from-stdin --expect $SUM >/dev/null 2>&1; echo \$?")" 0

logout
echo "== снятие правила sudoers и откат стенда"
S 'sudo rm -f /etc/sudoers.d/pa-tui-probe'
rollback
ok "после отката правила sudoers нет" "$(S 'test -e /etc/sudoers.d/pa-tui-probe && echo есть || echo нет')" нет
if [ "$FAIL" != 0 ]; then echo "== ИТОГ: есть расхождения"; exit 1; fi
echo "== ИТОГ: все проверки пройдены"
