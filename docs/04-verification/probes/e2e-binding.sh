#!/usr/bin/env bash
# E2E привязки приложений на стенде pa-e2e (VM 230; pauser, выход pa-vpn/wg0, оракул отвечает адресом клиента): запуск e2e-binding.sh <путь к bin/pa>, откат qm rollback 230 clean до и после. Приложение запускается так, как его создаёт оболочка: transient scope с именем app-<id>-N.scope (systemd-run --user --scope) от имени pauser; ярлыки лежат в ~pauser/.local/share/applications. Реальная оболочка рабочего стола на стенде не запускается: запуск из меню KDE и GNOME этим сценарием не проверяется.
set -u
PA=$(realpath "${1:?путь к bin/pa}")
STAND=${STAND:-ubuntu@192.168.1.15}; PVE=${PVE:-root@pve.lan}; VMID=${VMID:-230}; SNAP=${SNAP:-clean}
ORACLE=${ORACLE:-http://192.168.1.78:8080/}; EXIT_IP=${EXIT_IP:-10.99.0.2}; PLAIN_IP=${PLAIN_IP:-192.168.1.15}; GUID=1001
[ "$VMID" = 230 ] || { echo "стенд только VM 230"; exit 1; }
. "$(dirname "${BASH_SOURCE[0]}")/e2e-lib.sh"
DROP=/home/pauser/.config/systemd/user; APPS=/home/pauser/.local/share/applications; N=0
# app_ip <имя юнита>: адрес, который видит оракул у приложения, запущенного как scope с этим именем; пусто - нет ответа
app_ip() { S "sudo runuser -u pauser -- env XDG_RUNTIME_DIR=/run/user/$GUID timeout 15 systemd-run --user --scope --quiet --unit=$1 curl -s -m 4 $ORACLE 2>/dev/null"; }
newname() { N=$((N+1)); echo "app-$1-$N$RANDOM.scope"; }
launch() { app_ip "$(newname "$1")"; }
files() { S "sudo grep -l '^# per-app-routing: ' $DROP/*.d/90-per-app-routing.conf 2>/dev/null | wc -l"; }
cfg() { S "printf 'groups:\n  vpn:\n    user: pauser\n    exit: pa-vpn\n    lan: false\n%b' '$1' | sudo tee /etc/per-app-routing/config.yaml >/dev/null; sudo chmod 600 /etc/per-app-routing/config.yaml"; }
applyc() { S 'sudo /usr/local/bin/pa apply >/tmp/apply.out 2>&1; echo $? >/tmp/apply.code'; echo "  apply: код $(S 'cat /tmp/apply.code'); $(S 'tail -n 4 /tmp/apply.out | tr "\n" "|"')"; S 'cat /tmp/apply.code'; }

echo "== стенд: $(date -u +%FT%TZ), бинарник $(sha256sum "$PA" | cut -c1-12)"
echo "== 0. откат стенда на $SNAP, установка, ярлыки"
rollback
scp "${SO[@]}" -q "$PA" "$STAND:/tmp/pa" && S 'sudo install -m 0755 -o root -g root /tmp/pa /usr/local/bin/pa && rm /tmp/pa'
S 'sudo install -d -m 755 /etc/per-app-routing'
S "sudo -u pauser mkdir -p $APPS && printf '[Desktop Entry]\nType=Application\nName=E2E one\nExec=/usr/bin/curl -s %%U\n' | sudo -u pauser tee $APPS/e2eone.desktop >/dev/null && printf '[Desktop Entry]\nType=Application\nName=E2E two\nExec=/usr/bin/curl -s --head %%U\n' | sudo -u pauser tee $APPS/e2etwo.desktop >/dev/null"
cfg '    apps: [e2eone]\n'
login

echo "== 1. привязка: apply пишет drop-in после юнита slice, приложение идёт через выход"
ok "до apply приложение идёт обычным путём" "$(launch e2eone)" "$PLAIN_IP"
ok "код apply" "$(applyc | tail -1)" 0
ok "файлов утилиты: 4 каталога на e2eone и на соседа e2etwo (тот же curl)" "$(files)" 8
ok "e2eone: scope в slice группы - адрес выхода" "$(launch e2eone)" "$EXIT_IP"
ok "e2etwo (сосед по исполняемому файлу): адрес выхода" "$(launch e2etwo)" "$EXIT_IP"
ok "чужое приложение: обычный адрес" "$(launch other)" "$PLAIN_IP"
ok "ярлык flatpak-схемы app-flatpak-e2eone-N.scope: адрес выхода" "$(app_ip "app-flatpak-e2eone-$RANDOM.scope")" "$EXIT_IP"
ok "повторный apply: изменений нет" "$(S 'sudo /usr/local/bin/pa apply 2>&1' | grep -c 'изменений нет')" 1

echo "== 2. выход упал: приложение группы не уходит мимо (strict)"
S 'sudo nmcli con down pa-vpn >/dev/null 2>&1'; sleep 2
R=$(launch e2eone); ok "при упавшем выходе нет обычного адреса (утечки нет)" "$([ "$R" = "$PLAIN_IP" ] && echo утечка || echo нет)" нет
S 'sudo nmcli con up pa-vpn >/dev/null 2>&1'
for i in $(seq 1 30); do [ "$(launch e2eone)" = "$EXIT_IP" ] && break; sleep 1; done
ok "после подъёма выхода приложение снова идёт через него" "$(launch e2eone)" "$EXIT_IP"

echo "== 3. приложение убрано из apps"
cfg ''
ok "код apply" "$(applyc | tail -1)" 0
ok "файлов утилиты нет" "$(files)" 0
ok "приложение снова идёт обычным путём" "$(launch e2eone)" "$PLAIN_IP"

echo "== 4. группа убрана: файлов нет, хуки сняты"
cfg '    apps: [e2eone]\n'; applyc >/dev/null
ok "набор записан снова" "$(files)" 8
S 'printf "groups: {}\n" | sudo tee /etc/per-app-routing/config.yaml >/dev/null'
ok "код apply" "$(applyc | tail -1)" 0
ok "файлов утилиты нет" "$(files)" 0

logout
echo "== откат стенда"
rollback
[ "$FAIL" = 0 ] && echo "== ИТОГ: все проверки пройдены" || echo "== ИТОГ: есть расхождения"
exit "$FAIL"
