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
cfg_apps() { printf 'groups:\n  probe:\n    user: %s\n    exit: Probe\n%b' "$TU" "$1" > "$CFG"; chmod 600 "$CFG"; }
APPID=patest-desk; ESC='patest\x2ddesk'; DROP=$H/.config/systemd/user; CONF=90-per-app-routing.conf
DIRS=("app-$ESC-.scope.d" "app-$ESC@.service.d" "app-gnome-$ESC-.scope.d" "app-flatpak-$ESC-.scope.d")
cfg_apps "    apps: [$APPID]\n"; chmod 600 "$CFG"
printf 'Probe=vpn\n' > "$EX"
systemctl start "user@$TUID.service"; sleep 2

# файлов утилиты в наборе: первая строка - маркер
own_files() { local n=0 d; for d in "${DIRS[@]}"; do [ "$(head -c 19 "$DROP/$d/$CONF" 2>/dev/null)" = "# per-app-routing: " ] && n=$((n+1)); done; echo $n; }
dirs_left() { local n=0 d; for d in "${DIRS[@]}"; do [ -e "$DROP/$d" ] && n=$((n+1)); done; echo $n; }
# scope_bg <имя юнита> <секунд>: scope приложения, как его создаёт оболочка (systemd-run --scope держит процесс, пока жив sleep)
scope_bg() { runuser -u "$TU" -- env XDG_RUNTIME_DIR=/run/user/$TUID timeout "$2" systemd-run --user --scope --quiet --unit="$1" sleep "$2" >/dev/null 2>&1 & sleep 1.5; }
unit_prop() { asu systemctl --user show -p "$2" --value "$1" 2>&1 | head -1; }
in_group() { case "$(unit_prop "$1" ControlGroup)" in */probe.slice/*) echo да ;; *) echo нет ;; esac; }
ino() { stat -c %i "$DROP/${DIRS[0]}/$CONF" 2>/dev/null; }

echo "== 1. приложение запущено до apply: apply его не двигает и просит перезапустить"
scope_bg "app-$ESC-77.scope" 40
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "код apply" "$(echo "$OUT" | grep -c 'код apply: 0')" 1
ok "файлов утилиты в четырёх каталогах" "$(own_files)" 4
ok "предупреждение «закройте ... полностью»" "$(echo "$OUT" | grep -c "закройте $APPID полностью")" 1
ok "запущенное до apply приложение осталось вне группы" "$(in_group "app-$ESC-77.scope")" нет

echo "== 2. новые запуски идут в slice группы по схемам имён KDE, GNOME, flatpak и службе автозапуска"
scope_bg "app-$ESC-1.scope" 25;        ok "KDE: app-<id>-N.scope в slice группы" "$(in_group "app-$ESC-1.scope")" да
scope_bg "app-gnome-$ESC-2.scope" 25;  ok "GNOME: app-gnome-<id>-N.scope" "$(in_group "app-gnome-$ESC-2.scope")" да
scope_bg "app-flatpak-$ESC-3.scope" 25; ok "flatpak: app-flatpak-<id>-N.scope" "$(in_group "app-flatpak-$ESC-3.scope")" да
asu systemd-run --user --quiet --unit="app-$ESC@autostart.service" sleep 25 >/dev/null 2>&1; sleep 1
ok "автозапуск: app-<id>@autostart.service" "$(in_group "app-$ESC@autostart.service")" да
scope_bg "app-other-4.scope" 25;       ok "контроль: чужое приложение вне группы" "$(in_group "app-other-4.scope")" нет
ok "в группе работает slice, флаг открыт" "$(asu systemctl --user is-active probe.slice 2>&1 | head -1) $(ls "$FLAGS" 2>/dev/null | wc -l)" "active 1"

echo "== 3. повторный apply ничего не меняет"
I1=$(ino); OUT=$(PA apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "вывод" "$(echo "$OUT" | grep -c 'изменений нет')" 1
ok "файл drop-in не переписан (inode тот же)" "$(ino)" "$I1"

echo "== 4. restore drop-in не восстанавливает и не снимает, apply возвращает"
rm -f "$DROP/${DIRS[0]}/$CONF"
PA restore >/dev/null 2>&1; ok "restore: код" "$?" 0
ok "restore не вернул удалённый файл" "$(own_files)" 3
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "apply вернул файл" "$(own_files)" 4

echo "== 5. чужой файл на месте нашего: не тронут, остальные пишутся, код 1"
PA restore >/dev/null 2>&1
rm -f "$DROP/${DIRS[0]}/$CONF"; printf '[Scope]\nSlice=mine.slice\n' > "$DROP/${DIRS[0]}/$CONF"
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "код apply" "$(echo "$OUT" | grep -c 'код apply: 1')" 1
ok "чужой файл не изменён" "$(cat "$DROP/${DIRS[0]}/$CONF")" "$(printf '[Scope]\nSlice=mine.slice')"
ok "остальные три файла утилиты на месте" "$(own_files)" 3
rm -f "$DROP/${DIRS[0]}/$CONF"; apply >/dev/null 2>&1; ok "после снятия чужого файла набор полный" "$(own_files)" 4

echo "== 6. приложение убрано из apps: файлы сняты, новые запуски вне группы"
cfg_apps ""
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "код apply" "$(echo "$OUT" | grep -c 'код apply: 0')" 1
ok "файлов нет, каталогов нет" "$(own_files) $(dirs_left)" "0 0"
scope_bg "app-$ESC-5.scope" 15; ok "новый запуск вне группы" "$(in_group "app-$ESC-5.scope")" нет
ok "slice группы остался (группа в конфиге)" "$(asu systemctl --user is-active probe.slice 2>&1 | head -1)" active

echo "== 7. группа убрана из конфига: drop-in снимаются вместе с группой"
cfg_apps "    apps: [$APPID]\n"; apply >/dev/null 2>&1; ok "набор записан снова" "$(own_files)" 4
printf 'groups: {}\n' > "$CFG"; chmod 600 "$CFG"
OUT=$(apply 2>&1); echo "$OUT" | sed 's/^/    /'
ok "код apply" "$(echo "$OUT" | grep -c 'код apply: 0')" 1
ok "файлов нет, каталогов нет" "$(own_files) $(dirs_left)" "0 0"
ok "юнит slice группы снят" "$([ -e "$UNIT" ] && echo есть || echo нет)" нет
ok "ip rule с меткой сняты" "$(T ip rule show | grep -c fwmark)" 0
