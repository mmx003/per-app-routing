#!/usr/bin/env bash
# Проба pa apply на временном пользователе и в тестовых netns (patest - "машина", paout - "интернет"); pa-applyprobe идёт внутри patest, сеть хоста не трогается: в конце сверяется ip rule и nft хоста.
set -u
[ "$(id -u)" = 0 ] || { echo "запускать через sudo"; exit 1; }
AP=$(realpath "${1:?путь к bin/pa-applyprobe}")
HS() { { ip rule show; ip -6 rule show; nft list tables; } 2>&1; }
HB=$(HS)
TU=pa-probe; H=/var/tmp/pa-probe-home
id "$TU" >/dev/null 2>&1 && { echo "пользователь $TU уже есть - стоп"; exit 1; }
D=$(mktemp -d /run/pa-apply-probe.XXXXXX) || exit 1; chmod 700 "$D"
CFG=$D/config.yaml; ST=$D/state
useradd -m -d "$H" -s /usr/sbin/nologin "$TU" || exit 1
TUID=$(id -u "$TU"); SYS=/sys/fs/cgroup/user.slice/user-$TUID.slice/user@$TUID.service/probe.slice; UNIT=$H/.config/systemd/user/probe.slice
asu() { runuser -u "$TU" -- env XDG_RUNTIME_DIR=/run/user/$TUID timeout 10 "$@"; }
T() { nsenter --net=/run/netns/patest "$@"; }
O() { nsenter --net=/run/netns/paout "$@"; }
cleanup() {
  rmdir "$SYS/probe-test" 2>/dev/null
  systemctl stop "user@$TUID.service" 2>/dev/null
  userdel -r "$TU" 2>/dev/null; rm -rf "$H" "$D" "/run/per-app-routing/open/$TUID"; rmdir /run/per-app-routing/open /run/per-app-routing 2>/dev/null; ip netns del patest 2>/dev/null; ip netns del paout 2>/dev/null
  if [ "$(HS)" = "$HB" ]; then echo "== сеть хоста: ip rule, ip -6 rule и таблицы nft те же, что до пробы"; else echo "== НЕ ТАК: сеть хоста изменилась"; diff <(echo "$HB") <(HS) | head -20; FAIL=1; fi
  echo "== уборка: пользователь $(id "$TU" >/dev/null 2>&1 && echo ОСТАЛСЯ || echo удалён), netns $(ip netns list | grep -c -E 'patest|paout') осталось, каталог пробы $([ -d "$D" ] && echo ОСТАЛСЯ || echo удалён)"
  [ "$FAIL" = 0 ] && echo "== ИТОГ: все проверки пройдены" || echo "== ИТОГ: есть расхождения"
  exit "$FAIL"
}
FAIL=0
trap cleanup EXIT
ok() { if [ "$2" = "$3" ]; then echo "  ok: $1"; else echo "  НЕ ТАК: $1 (получено '$2', ожидалось '$3')"; FAIL=1; fi; }
positive() { if [ "$2" -gt 0 ] 2>/dev/null; then echo "  ok: $1 ($2)"; else echo "  НЕ ТАК: $1 (получено '$2', ожидалось больше 0)"; FAIL=1; fi; }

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
grp() { sh -c 'echo $$ > "$0/cgroup.procs"; shift; exec "$@"' "$SYS/probe-test" x nsenter --net=/run/netns/patest "$@"; }
EX=$D/exits; mkdir -p "$D/dispatcher.d"; apply() { printf '%s\n' "$@" > "$EX"; T "$AP" -config "$CFG" -state "$ST" -run "$D/run" -system "$D/system" -dispatcher "$D/dispatcher.d" -exits "$EX" -nosystem apply; local c=$?; echo "  код apply: $c"; return $c; }
snap() { { T ip rule show; T ip -6 rule show; T nft -a list table inet per_app_routing; T nft -a list table inet per_app_routing_nat; T ip route show table all; T ip -6 route show table all; stat -c '%Y %n' "$UNIT"; } 2>&1; }

printf 'groups:\n  probe:\n    user: %s\n    exit: Probe\n' "$TU" > "$CFG"; chmod 600 "$CFG"
systemctl start "user@$TUID.service"; sleep 2

echo "== 1. apply: трафик группы - в выход, вне группы - домашним шлюзом"
apply Probe=vpn; ok "код apply" "$?" 0
ok "хуки пробы записаны (drop-in, сервис, таймер, скрипт NM)" "$(ls "$D/system/user@$TUID.service.d" "$D/system" "$D/dispatcher.d" 2>/dev/null | grep -c -E '90-per-app-routing|per-app-routing-restore')" 4
ok "в хосте хуки не тронуты" "$([ -e /etc/systemd/system/per-app-routing-restore.timer ] && echo тронуты || echo нет)" нет
mkdir -p "$SYS/probe-test" || { echo "slice группы не запущен - стоп"; FAIL=1; exit 1; }
T ip rule show | sed 's/^/  v4: /'; T ip -6 rule show | grep fwmark | sed 's/^/  v6: /'
T nft list table inet per_app_routing | grep cgroupv2 | sed 's/^ *//; s/^/  /'
T nft list table inet per_app_routing_nat | grep masquerade | sed 's/^ *//; s/^/  /'
echo "  в группе: $(png grp ping -c2 -W1 203.0.113.1)"; cnt
positive "пакеты группы вышли в vpn с адресом выхода 10.2.0.2" "$(val c_vpn_ok)"; ok "пакетов группы с чужим адресом на выходе" "$(val c_vpn_badsrc)" 0; ok "пакетов группы через домашний шлюз" "$(val c_wlp)" 0
echo "  вне группы: $(png T ping -c2 -W1 203.0.113.1)"; cnt
positive "пакеты вне группы вышли через домашний шлюз" "$(val c_wlp)"; ok "пакетов вне группы через выход группы" "$(val c_vpn_ok)" 0
ok "юнит включён" "$(asu systemctl --user is-enabled probe.slice 2>&1)" enabled
asu systemctl --user stop probe.slice >/dev/null 2>&1; ok "ручная остановка slice отклонена" "$(asu systemctl --user is-active probe.slice 2>&1)" active

echo "== 2. повторный apply ничего не меняет"
A=$(snap); apply Probe=vpn; ok "код apply" "$?" 0
B=$(snap); [ "$A" = "$B" ] && echo "  ok: ip rule, таблицы nft со счётчиками, маршруты и mtime юнита не изменились" || { echo "  НЕ ТАК: состояние изменилось"; diff <(echo "$A") <(echo "$B") | head -20; FAIL=1; }

echo "== 3. выход не активен, strict: пакетов группы нет"
apply Probe; ok "код apply" "$?" 0
echo "  в группе: $(png grp ping -c2 -W1 203.0.113.1)"; cnt
ok "пакетов группы на домашнем шлюзе" "$(val c_wlp)" 0; ok "пакетов группы на выходе" "$(val c_vpn_ok)$(val c_vpn_badsrc)" 00

echo "== 4. группа удалена из конфига: её правила, таблицы, masquerade и файл сняты"
printf 'groups: {}\n' > "$CFG"; chmod 600 "$CFG"
apply Probe=vpn; ok "код apply" "$?" 0
ok "ip rule с меткой (v4)" "$(T ip rule show | grep -c fwmark)" 0; ok "ip rule с меткой (v6)" "$(T ip -6 rule show | grep -c fwmark)" 0
ok "таблиц nft утилиты" "$(T nft list tables | grep -c per_app_routing)" 0
ok "файл юнита" "$([ -e "$UNIT" ] && echo есть || echo нет)" нет
ok "юнит выключен" "$(asu systemctl --user is-enabled probe.slice 2>&1 | head -1 | grep -c -x enabled)" 0
ok "хуки пробы сняты вместе с последней группой" "$(ls "$D/system" "$D/dispatcher.d" 2>/dev/null | grep -c -E '90-per-app-routing|per-app-routing-restore')" 0
ok "запущенный slice остался до конца сессии" "$(asu systemctl --user is-active probe.slice 2>&1)" active
