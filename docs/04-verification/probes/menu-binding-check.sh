#!/usr/bin/env bash
# Проба привязки приложений (apps) на временном пользователе и в тестовых netns (patest - "машина", paout - "интернет"): настоящий менеджер systemd пользователя создаёт scope и службы приложений по именам KDE, GNOME и flatpak, drop-in пишет и снимает pa-applyprobe через apply; запуск от root на стенде, не на рабочей машине; сеть хоста не трогается, хуки apply уходят в /run/systemd/system и снимаются уборкой.
set -u
[ "$(id -u)" = 0 ] || { echo "запускать через sudo"; exit 1; }
AP=$(realpath "${1:?путь к bin/pa-applyprobe}")
HS() { { ip rule show; ip -6 rule show; nft list tables; } 2>&1; }
HB=$(HS)
HOOKFILES() { { ls /etc/systemd/system/user@*.service.d/90-per-app-routing.conf /etc/systemd/system/per-app-routing-restore.* /etc/NetworkManager/dispatcher.d/90-per-app-routing; } 2>/dev/null; }
[ -z "$(HOOKFILES)" ] && [ "$(systemctl show -p LoadState --value per-app-routing-restore.timer)" = not-found ] && [ "$(systemctl show -p LoadState --value per-app-routing-restore.service)" = not-found ] || { echo "на хосте уже стоят хуки утилиты - стоп"; exit 1; }
TU=pa-probe; H=/var/tmp/pa-probe-home
id "$TU" >/dev/null 2>&1 && { echo "пользователь $TU уже есть - стоп"; exit 1; }
D=$(mktemp -d /run/pa-binding-probe.XXXXXX) || exit 1; chmod 700 "$D"
WD=$(mktemp -d /usr/local/lib/pa-binding-probe.XXXXXX) || exit 1; chmod 755 "$WD"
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
# wait_for <описание> <предел, с> <команда...>: опрос раз в полсекунды
wait_for() { local d=$1 lim=$2 t0; shift 2; t0=$(date +%s.%N); until "$@"; do awk -v a="$t0" -v b="$(date +%s.%N)" -v l="$lim" 'BEGIN{exit !(b-a>l)}' && { echo "  НЕ ТАК: $d (не наступило за $lim с)"; FAIL=1; return 1; }; sleep 0.5; done; echo "  ok: $d ($(awk -v a="$t0" -v b="$(date +%s.%N)" 'BEGIN{printf "%.1f", b-a}') с)"; }

# --- сеть: patest (wlp - "домашний шлюз", vpn - "выход группы") и paout с их концами veth; apply строит в patest таблицу и правила, трафик проба не гоняет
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
apply() { PA apply; local c=$?; echo "  код apply: $c"; return $c; }
slice_active() { [ "$(asu systemctl --user is-active probe.slice 2>&1 | head -1)" = active ]; }

# wrapper лежит на файловой системе без noexec (в /run Trust его отклонит): внутри netns patest, с путями пробы; его путь - "бинарник" хуков
printf '#!/bin/sh\nexec nsenter --net=/run/netns/patest %s -config %s -state %s -run %s -system %s -dispatcher %s -exits %s -exe %s "$@"\n' "$AP" "$CFG" "$ST" "$D/run" "$SD" "$D/dispatcher.d" "$EX" "$WR" > "$WR"; chmod 755 "$WR"
mkdir -p "$D/dispatcher.d"; chmod 755 "$D/dispatcher.d"
cfg_apps() { printf 'groups:\n  probe:\n    user: %s\n    exit: Probe\n%b' "$TU" "$1" > "$CFG"; chmod 600 "$CFG"; }
APPID=pa-bind; NEIGHBOR=org.pa.Bind; ESC='pa\x2dbind'; DROP=$H/.config/systemd/user; CONF=90-per-app-routing.conf; APPS=$H/.local/share/applications
DIRS=("app-$ESC-.scope.d" "app-$ESC@.service.d" "app-gnome-$ESC-.scope.d" "app-flatpak-$ESC-.scope.d")
NDIRS=("app-$NEIGHBOR-.scope.d" "app-$NEIGHBOR@.service.d" "app-gnome-$NEIGHBOR-.scope.d" "app-flatpak-$NEIGHBOR-.scope.d")
ALL=("${DIRS[@]}" "${NDIRS[@]}")
cfg_apps "    apps: [$APPID]\n"
printf 'Probe=vpn\n' > "$EX"
systemctl start "user@$TUID.service"; sleep 2

# ярлыки: приложение и сосед с тем же исполняемым файлом; побайтно прежними они должны остаться до конца пробы
install -d -o "$TU" -g "$TU" -m 755 "$H/.local" "$H/.local/share" "$APPS"
for f in "$APPID" "$NEIGHBOR"; do printf '[Desktop Entry]\nType=Application\nName=%s\nExec=/usr/bin/sleep 300\n' "$f" > "$APPS/$f.desktop"; chown "$TU:$TU" "$APPS/$f.desktop"; done
SHA0=$(sha256sum "$APPS"/*.desktop)

# файлов утилиты в наборе: первая строка - маркер
own_files() { local n=0 d; for d in "${ALL[@]}"; do [ "$(head -c 19 "$DROP/$d/$CONF" 2>/dev/null)" = "# per-app-routing: " ] && n=$((n+1)); done; echo $n; }
dirs_left() { local n=0 d; for d in "${ALL[@]}"; do [ -e "$DROP/$d" ] && n=$((n+1)); done; echo $n; }
# scope_bg <имя юнита> <секунд>: scope приложения, как его создаёт оболочка (systemd-run --scope держит процесс, пока жив sleep)
scope_bg() { runuser -u "$TU" -- env XDG_RUNTIME_DIR=/run/user/$TUID timeout "$2" systemd-run --user --scope --quiet --unit="$1" sleep "$2" >/dev/null 2>&1 & sleep 1.5; }
unit_prop() { asu systemctl --user show -p "$2" --value "$1" 2>&1 | head -1; }
in_group() { case "$(unit_prop "$1" ControlGroup)" in */probe.slice/*) echo да ;; *) echo нет ;; esac; }
in_app_slice() { case "$(unit_prop "$1" ControlGroup)" in */app.slice/*) echo да ;; *) echo нет ;; esac; }
ino() { stat -c %i "$DROP/${DIRS[0]}/$CONF" 2>/dev/null; }
ENVD=$H/.config/environment.d; ENVF=$ENVD/$CONF
env_state() { echo "$(head -c 19 "$ENVF" 2>/dev/null)|$(sed -n 2p "$ENVF" 2>/dev/null)|$(stat -c '%u:%a' "$ENVD" "$ENVF" 2>/dev/null | tr '\n' ' ')"; }
ENV_OK="# per-app-routing: |KDE_APPLICATIONS_AS_SERVICE=1|$TUID:700 $TUID:644 "
# try_unit <имя юнита> <тип: scope|service>: код systemd-run и число запущенных процессов sleep 4321 (после попытки запуска)
try_unit() {
  local rc
  if [ "$2" = scope ]; then asu systemd-run --user --scope --quiet --unit="$1" sleep 4321 >/dev/null 2>&1 & sleep 2; kill %% 2>/dev/null; wait 2>/dev/null; rc=$(pgrep -fc "^sleep 4321$"); pkill -f "^sleep 4321$"; echo "процессов $rc"
  else asu systemd-run --user --quiet --unit="$1" sleep 4321 >/dev/null 2>&1; local c=$?; rc=$(pgrep -fc "^sleep 4321$"); pkill -f "^sleep 4321$"; echo "код $([ $c = 0 ] && echo 0 || echo не0) процессов $rc"; fi
}
UUID() { cat /proc/sys/kernel/random/uuid; }

echo "== 1. приложение запущено до apply: apply его не двигает и просит перезапустить"
scope_bg "app-$ESC-77.scope" 40
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "код apply" "$(echo "$OUT" | grep -c 'код apply: 0')" 1
ok "файлов утилиты: четыре каталога на приложение и четыре на соседа" "$(own_files)" 8
ok "каталоги 0700 и файлы 0644 с владельцем пользователя" "$(for d in "${ALL[@]}"; do stat -c '%u:%a' "$DROP/$d" "$DROP/$d/$CONF"; done | sort | uniq -c | tr -s ' ' | tr '\n' ';')" " 8 $TUID:644; 8 $TUID:700;"
ok "предупреждение «закройте ... полностью»" "$(echo "$OUT" | grep -c "закройте $APPID полностью")" 1
ok "запущенное до apply приложение осталось вне группы" "$(in_group "app-$ESC-77.scope")" нет
ok "файл режима службы KDE: маркер, KDE_APPLICATIONS_AS_SERVICE=1, каталог 0700, файл 0644, владелец пользователя" "$(env_state)" "$ENV_OK"
ok "подсказка «выйдите из сеанса и войдите снова» (файл режима службы новее старта менеджера)" "$(echo "$OUT" | grep -c 'выйдите из сеанса и войдите снова: KDE начнёт запускать приложения службами')" 1

echo "== 2. новые запуски идут в slice группы по схемам имён KDE, GNOME, flatpak и службе (в том числе автозапуска)"
scope_bg "app-$ESC-1.scope" 25;        ok "KDE 5: app-<id>-N.scope в slice группы" "$(in_group "app-$ESC-1.scope")" да
scope_bg "app-gnome-$ESC-2.scope" 25;  ok "GNOME: app-gnome-<id>-N.scope" "$(in_group "app-gnome-$ESC-2.scope")" да
ok "systemd видит drop-in в DropInPaths scope GNOME" "$(unit_prop "app-gnome-$ESC-2.scope" DropInPaths | grep -cF "app-gnome-${ESC//\\/\\\\}-.scope.d/$CONF")" 1
scope_bg "app-flatpak-$ESC-3.scope" 25; ok "flatpak: app-flatpak-<id>-N.scope" "$(in_group "app-flatpak-$ESC-3.scope")" да
scope_bg "app-$NEIGHBOR-6.scope" 25;   ok "сосед по исполняемому файлу: app-org.pa.Bind-N.scope" "$(in_group "app-$NEIGHBOR-6.scope")" да
SVC="app-$ESC@$(UUID).service"
asu systemd-run --user --quiet --unit="$SVC" sleep 25 >/dev/null 2>&1; sleep 1
ok "KDE 6: служба app-<id>@<uuid>.service" "$(in_group "$SVC")" да
asu systemd-run --user --quiet --unit="app-$ESC@autostart.service" sleep 25 >/dev/null 2>&1; sleep 1
ok "автозапуск: app-<id>@autostart.service" "$(in_group "app-$ESC@autostart.service")" да
scope_bg "app-other-4.scope" 25;       ok "контроль: чужое приложение вне группы" "$(in_group "app-other-4.scope")" нет
ok "в группе работает slice, флаг открыт" "$(asu systemctl --user is-active probe.slice 2>&1 | head -1) $(ls "$FLAGS" 2>/dev/null | wc -l)" "active 1"

echo "== 3. повторный apply ничего не меняет"
I1=$(ino); IE1=$(stat -c %i "$ENVF"); OUT=$(PA apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "вывод" "$(echo "$OUT" | grep -c 'изменений нет')" 1
ok "файл drop-in не переписан (inode тот же)" "$(ino)" "$I1"
ok "файл режима службы KDE не переписан (inode тот же)" "$(stat -c %i "$ENVF")" "$IE1"

echo "== 4. restore drop-in не восстанавливает и не снимает, apply возвращает"
rm -f "$DROP/${DIRS[0]}/$CONF"
PA restore >/dev/null 2>&1; ok "restore: код" "$?" 0
ok "restore не вернул удалённый файл" "$(own_files)" 7
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "apply вернул файл" "$(own_files)" 8

echo "== 5. чужой файл и чужой каталог на месте нашего: не тронуты, остальные пишутся, код 1"
PA restore >/dev/null 2>&1
rm -f "$DROP/${DIRS[0]}/$CONF"; printf '[Scope]\nSlice=mine.slice\n' > "$DROP/${DIRS[0]}/$CONF"
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "код apply" "$(echo "$OUT" | grep -c 'код apply: 1')" 1
ok "чужой файл не изменён" "$(cat "$DROP/${DIRS[0]}/$CONF")" "$(printf '[Scope]\nSlice=mine.slice')"
ok "остальные семь файлов утилиты на месте" "$(own_files)" 7
rm -f "$DROP/${DIRS[0]}/$CONF"; apply >/dev/null 2>&1; ok "после снятия чужого файла набор полный" "$(own_files)" 8
chown root:root "$DROP/${DIRS[1]}"
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "каталог чужого владельца: код 1 и сообщение" "$(echo "$OUT" | grep -c 'код apply: 1') $(echo "$OUT" | grep -c 'каталог drop-in чужого владельца')" "1 1"
ok "каталог и файл в нём не тронуты, остальные семь на месте" "$(stat -c %u "$DROP/${DIRS[1]}") $(own_files)" "0 8"
chown "$TU:$TU" "$DROP/${DIRS[1]}"
rm -f "$ENVF"; printf 'FOO=bar\n' > "$ENVF"
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "чужой файл окружения: код 1, сообщение, файл не тронут" "$(echo "$OUT" | grep -c 'код apply: 1') $(echo "$OUT" | grep -c 'чужой файл, не тронут: режим службы KDE не включён') $(cat "$ENVF")" "1 1 FOO=bar"
rm -f "$ENVF"; apply >/dev/null 2>&1; ok "после снятия чужого файла окружения наш на месте" "$(env_state)" "$ENV_OK"

echo "== 6. группа закрыта (хук восстановления при входе упал): юнит с именем схемы не стартует, процесса нет"
mv "$WR" "$WR.real"; printf '#!/bin/sh\nexit 1\n' > "$WR"; chmod 755 "$WR"
systemctl restart "user@$TUID.service"; sleep 1
ok "после перезапуска менеджера KDE_APPLICATIONS_AS_SERVICE=1 в его окружении (environment.d прочитан)" "$(asu systemctl --user show-environment | grep -c '^KDE_APPLICATIONS_AS_SERVICE=1$')" 1
ok "менеджер пользователя запущен (вход не заблокирован)" "$(systemctl is-active "user@$TUID.service")" active
ok "флагов открытых групп нет, slice группы не запущен" "$(ls "$FLAGS" 2>/dev/null | wc -l) $(asu systemctl --user is-active probe.slice 2>&1 | head -1)" "0 inactive"
ok "GNOME: app-gnome-<id>-N.scope не стартует" "$(try_unit "app-gnome-$ESC-11.scope" scope)" "процессов 0"
ok "KDE 5: app-<id>-N.scope не стартует" "$(try_unit "app-$ESC-12.scope" scope)" "процессов 0"
ok "flatpak: app-flatpak-<id>-N.scope не стартует" "$(try_unit "app-flatpak-$ESC-13.scope" scope)" "процессов 0"
ok "сосед: app-org.pa.Bind-N.scope не стартует" "$(try_unit "app-$NEIGHBOR-14.scope" scope)" "процессов 0"
ok "KDE 6: app-<id>@<uuid>.service не стартует (код ≠0)" "$(try_unit "app-$ESC@$(UUID).service" service)" "код не0 процессов 0"
ok "автозапуск: app-<id>@autostart.service не стартует (код ≠0)" "$(try_unit "app-$ESC@autostart.service" service)" "код не0 процессов 0"
scope_bg "app-other-15.scope" 3; ok "контроль: чужое приложение запускается вне группы" "$(in_app_slice "app-other-15.scope")" да
mv "$WR.real" "$WR"
systemctl start per-app-routing-restore.service
wait_for "ручной запуск сервиса сверки открывает группу" 20 slice_active
scope_bg "app-gnome-$ESC-16.scope" 10; ok "после открытия группы тот же запуск идёт в slice группы" "$(in_group "app-gnome-$ESC-16.scope")" да

echo "== 7. приложение убрано из apps: файлы сняты, новые запуски в app.slice"
cfg_apps ""
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "код apply" "$(echo "$OUT" | grep -c 'код apply: 0')" 1
ok "файлов нет, каталогов нет" "$(own_files) $(dirs_left)" "0 0"
ok "файл режима службы KDE и его каталог сняты вместе с последней привязкой" "$([ -e "$ENVF" ] && echo есть || echo нет) $([ -e "$ENVD" ] && echo есть || echo нет)" "нет нет"
scope_bg "app-$ESC-5.scope" 15; ok "новый запуск вне группы" "$(in_group "app-$ESC-5.scope")" нет
ok "новый запуск в app.slice" "$(in_app_slice "app-$ESC-5.scope")" да
ok "slice группы остался (группа в конфиге)" "$(asu systemctl --user is-active probe.slice 2>&1 | head -1)" active

echo "== 8. группа убрана из конфига: drop-in снимаются вместе с группой"
cfg_apps "    apps: [$APPID]\n"; apply >/dev/null 2>&1; ok "набор записан снова" "$(own_files) $(env_state)" "8 $ENV_OK"
printf 'groups: {}\n' > "$CFG"; chmod 600 "$CFG"
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "код apply" "$(echo "$OUT" | grep -c 'код apply: 0')" 1
ok "файлов нет, каталогов нет" "$(own_files) $(dirs_left)" "0 0"
ok "файл режима службы KDE снят" "$([ -e "$ENVF" ] && echo есть || echo нет)" нет
ok "юнит slice группы снят" "$([ -e "$UNIT" ] && echo есть || echo нет)" нет
ok "ip rule с меткой сняты" "$(T ip rule show | grep -c fwmark)" 0

echo "== 9. ярлыки приложения и соседа побайтно прежние"
ok "sha256 ярлыков" "$(sha256sum "$APPS"/*.desktop)" "$SHA0"
