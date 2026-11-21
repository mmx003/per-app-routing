#!/usr/bin/env bash
# Всё в двух тестовых netns (patest - "машина", paout - "интернет"); сеть хоста, её правила и маршруты не трогаются.
set -u
[ "$(id -u)" = 0 ] || { echo "запускать через sudo"; exit 1; }
U=${SUDO_USER:?запускать через sudo от своего пользователя}; UI=$(id -u "$U")
CGP="user.slice/user-$UI.slice/user@$UI.service/pacheck.slice"; SYS=/sys/fs/cgroup/$CGP
asuser() { sudo -u "$U" XDG_RUNTIME_DIR=/run/user/$UI DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$UI/bus "$@"; }
T() { nsenter --net=/run/netns/patest "$@"; }
O() { nsenter --net=/run/netns/paout "$@"; }
cleanup() {
  rmdir "$SYS/pacheck-test" 2>/dev/null
  asuser systemctl --user stop pacheck-hold.service pacheck.slice 2>/dev/null
  ip netns del patest 2>/dev/null; ip netns del paout 2>/dev/null
  echo "== уборка: netns $(ip netns list | grep -c -E 'patest|paout') осталось, slice $([ -d "$SYS" ] && echo ОСТАЛСЯ || echo удалён)"
}
trap cleanup EXIT

# --- группа: slice + тестовая cgroup внутри него
mkgroup() { asuser systemd-run --user --quiet --unit=pacheck-hold --slice=pacheck.slice sleep 900; sleep 1; mkdir -p "$SYS/pacheck-test"; }
grp() { sh -c 'echo $$ > "$0/cgroup.procs"; shift; exec "$@"' "$SYS/pacheck-test" x nsenter --net=/run/netns/patest "$@"; }
png() { local out; out=$("$@" 2>&1); [ $? = 0 ] && echo "ответ есть" || echo "нет ответа: $(echo "$out" | grep -m1 -i -E 'unreach|prohibit|filtered|denied|loss' | sed 's/^ *//')"; }

# --- сеть: patest (wlp -> "домашний шлюз", vpn -> "туннель") и paout с адресом "интернета"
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
T ip -6 route add default via fd01::1 dev wlp metric 600
vpn_up() { T ip route replace default via 10.2.0.1 dev vpn table 100; T ip route replace 10.1.0.0/24 dev wlp table 100; }
vpn_down() { T ip route del default table 100 2>/dev/null; }
vpn_up
O nft -f - <<'EOF'
table inet obs {
  counter c_wlp {}; counter c_vpn_ok {}; counter c_vpn_badsrc {}; counter c6_wlp {}; counter c6_vpn_ok {}; counter c6_vpn_badsrc {}
  chain in { type filter hook input priority 0;
    iifname "wlp-peer" ip daddr 203.0.113.1 counter name c_wlp
    iifname "vpn-peer" ip daddr 203.0.113.1 ip saddr 10.2.0.2 counter name c_vpn_ok
    iifname "vpn-peer" ip daddr 203.0.113.1 ip saddr != 10.2.0.2 counter name c_vpn_badsrc
    iifname "wlp-peer" ip6 daddr 2001:db8::1 counter name c6_wlp
    iifname "vpn-peer" ip6 daddr 2001:db8::1 ip6 saddr fd02::2 counter name c6_vpn_ok
    iifname "vpn-peer" ip6 daddr 2001:db8::1 ip6 saddr != fd02::2 counter name c6_vpn_badsrc
  }
}
EOF
cnt() { O nft list counters table inet obs | awk '/counter/{n=$2} /packets/{printf "%s=%s ", n, $2}'; O nft reset counters table inet obs >/dev/null; echo; }
NP=${PA_NFTPROBE:-}
npcheck() { [ -n "$NP" ] || return 0; local out; out=$(T "$NP" check pa grp "$CGP" 0x64); echo "  сверка Go: $out (код $?)"; }
load_mark() { if [ -n "$NP" ]; then T "$NP" load pa grp "$CGP" 0x64 >/dev/null; return; fi; T nft delete table inet pa 2>/dev/null; T nft -f - <<EOF
table inet pa {
  chain out {
    type route hook output priority mangle;
    socket cgroupv2 level 4 "$CGP" meta mark set 0x64
  }
}
EOF
}
masq() { T nft -f - <<'EOF'
table inet panat {
  chain post {
    type nat hook postrouting priority srcnat;
    oifname "vpn" masquerade
  }
}
EOF
}
T ip rule add fwmark 0x64 lookup 100 pref 1000

mkgroup; load_mark || { echo "правило метки не загрузилось - стоп"; exit 1; }
T nft list table inet pa | grep -q cgroupv2 || { echo "правила метки нет в таблице - стоп"; exit 1; }
echo "== 0. правило загрузил $([ -n "$NP" ] && echo "Go (google/nftables)" || echo nft): $(T nft list table inet pa | grep cgroupv2 | sed 's/^ *//')"
echo "== 1. вне группы: идёт домашним шлюзом";                 echo "  $(png T ping -c2 -W1 203.0.113.1)";  echo "  счётчики: $(cnt)"
echo "== 2. в группе, без masquerade: адрес источника";       echo "  $(png grp ping -c2 -W1 203.0.113.1)"; echo "  счётчики: $(cnt)"
masq
echo "== 3. в группе, с masquerade на туннеле";               echo "  $(png grp ping -c2 -W1 203.0.113.1)"; echo "  счётчики: $(cnt)"
echo "== 4. в группе: LAN и loopback";                        echo "  LAN 10.1.0.1: $(png grp ping -c1 -W1 10.1.0.1);  127.0.0.1: $(png grp ping -c1 -W1 127.0.0.1)"; cnt >/dev/null
T ip rule add fwmark 0x64 prohibit pref 1001; vpn_down
echo "== 5. strict, туннель упал";                            echo "  $(png grp ping -c2 -W1 203.0.113.1)"; echo "  счётчики: $(cnt)"
T ip rule del pref 1001
echo "== 6. без strict, туннель упал: уходит домашним шлюзом"; echo "  $(png grp ping -c2 -W1 203.0.113.1)"; echo "  счётчики: $(cnt)"
T ip rule add fwmark 0x64 prohibit pref 1001; vpn_up
echo "== 7. strict, туннель вернулся (маршрут восстановлен)";  echo "  $(png grp ping -c2 -W1 203.0.113.1)"; echo "  счётчики: $(cnt)"
T ip -6 route add default via fd02::1 dev vpn table 100
echo "== 8. IPv6 без ip -6 rule";                             echo "  $(png grp ping -6 -c2 -W1 2001:db8::1)"; echo "  счётчики: $(cnt)"
T ip -6 rule add fwmark 0x64 lookup 100 pref 1000; T ip -6 rule add fwmark 0x64 prohibit pref 1001
echo "== 9. IPv6 с ip -6 rule";                               echo "  $(png grp ping -6 -c2 -W1 2001:db8::1)"; echo "  счётчики: $(cnt)"
INO1=$(stat -c %i "$SYS")
rmdir "$SYS/pacheck-test"; asuser systemctl --user stop pacheck-hold.service pacheck.slice; sleep 1; mkgroup
echo "== 10. slice пересоздан (inode $INO1 -> $(stat -c %i "$SYS")), правило не перезагружено"
echo "  $(png grp ping -c2 -W1 203.0.113.1)"; echo "  счётчики: $(cnt)"; npcheck
load_mark
echo "== 11. правило перезагружено";                          echo "  $(png grp ping -c2 -W1 203.0.113.1)"; echo "  счётчики: $(cnt)"
npcheck
