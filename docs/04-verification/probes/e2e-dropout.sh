#!/usr/bin/env bash
# E2E поиска выпавших приложений на стенде pa-e2e (VM 230; pauser, выход pa-vpn/wg0, оракул отвечает адресом клиента): запуск e2e-dropout.sh <путь к bin/pa>, откат qm rollback 230 clean до и после. Сверку ведёт настоящий таймер per-app-routing-restore (период 15 с): вне группы запускаются юниты по схеме запускателя (systemd-run --scope с именем app-newl-<id>-N.scope; запускателей KDE 6 и GNOME на стенде нет), в сеансе pauser работает подставная служба уведомлений на шине сеанса (python3-gi, вызовы Notify пишутся в файл): так проверяются доставка и тексты уведомления без графической сессии.
set -u
PA=$(realpath "${1:?путь к bin/pa}")
STAND=${STAND:-ubuntu@192.168.1.15}; PVE=${PVE:-root@pve.lan}; VMID=${VMID:-230}; SNAP=${SNAP:-clean}
ORACLE=${ORACLE:-http://192.168.1.78:8080/}; EXIT_IP=${EXIT_IP:-10.99.0.2}; PLAIN_IP=${PLAIN_IP:-192.168.1.15}; GUID=1001
[ "$VMID" = 230 ] || { echo "стенд только VM 230"; exit 1; }
. "$(dirname "${BASH_SOURCE[0]}")/e2e-lib.sh"
PU="sudo runuser -u pauser -- env XDG_RUNTIME_DIR=/run/user/$GUID DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$GUID/bus"
N=0
JRN="sudo journalctl -u per-app-routing-restore.service --no-pager"
DROP=/home/pauser/.config/systemd/user
# cfg <хвост группы>: текст идёт в printf '%b' внутри одинарных кавычек (своих кавычек в тексте быть не может), %b раскрывает \n, поэтому обратная косая пишется удвоенной
cfg() { S "printf 'groups:\n  vpn:\n    user: pauser\n    exit: pa-vpn\n    lan: false\n%b' '$1' | sudo tee /etc/per-app-routing/config.yaml >/dev/null; sudo chmod 600 /etc/per-app-routing/config.yaml"; }
applyc() { S 'sudo /usr/local/bin/pa apply >/tmp/apply.out 2>&1; echo $? >/tmp/apply.code'; echo "  apply: код $(S 'cat /tmp/apply.code'); $(S 'tail -n 4 /tmp/apply.out | tr "\n" "|"')" >&2; S 'cat /tmp/apply.code'; }
slice_state() { S "$PU systemctl --user is-active vpn.slice 2>&1 | head -1"; }
wait_slice() { local i; for i in $(seq 1 60); do [ "$(slice_state)" = active ] && return 0; sleep 1; done; return 1; }
# scope_bg <имя юнита> [slice]: scope приложения по схеме запускателя держит sleep 240; печатает время стенда до запуска
scope_bg() { S "t=\$(date +%s.%N); $PU setsid -f systemd-run --user --scope --quiet ${2:+--slice=$2} --unit='$1' sleep 240 >/dev/null 2>&1 </dev/null; echo \$t"; }
# app_ip <имя юнита>: адрес, который видит оракул у scope с этим именем; пусто - нет ответа
app_ip() { S "$PU timeout 15 systemd-run --user --scope --quiet --unit='$1' curl -s -m 4 $ORACLE 2>/dev/null"; }
newname() { N=$((N+1)); echo "$1$N$RANDOM"; }
# in_slice <имя юнита>: slice верхнего уровня юнита
in_slice() { S "$PU systemctl --user show -p ControlGroup --value '$1' | sed -n 's#.*/user@$GUID.service/\\([^/]*\\)/.*#\\1#p'"; }
# first_line <T0> <юнит>: время (unix) первой строки журнала сверки о юните не раньше T0; пусто - нет
first_line() { S "$JRN -o short-unix --since @${1%.*} | grep -F 'юнит $2;' | head -1 | cut -d' ' -f1"; }
lines_of() { S "$JRN | grep -cF 'юнит $1;'"; }
within() { awk -v a="$1" -v b="$2" -v l="$3" 'BEGIN{ if (a=="" || b=="") print "нет"; else printf "%s", (b-a<=l ? "да" : "нет (" b-a " с)") }'; }
elapsed() { awk -v a="$1" -v b="$2" 'BEGIN{printf "%.1f", b-a}'; }
US=$(printf '\037')
# notified <заголовок> <тело>: сколько вызовов Notify подставная служба приняла с таким заголовком и телом
notified() { S "n=\$(grep -cF \"per-app-routing$US$1$US$2\" /tmp/pa-notify.log 2>/dev/null); echo \${n:-0}"; }
nlines() { S 'cat /tmp/pa-notify.log 2>/dev/null | wc -l'; }
echo "== стенд: $(date -u +%FT%TZ)"
echo "== сборка бинарника: $(go version -m "$PA" | grep -E 'vcs\.(revision|modified)' | tr -s '\t ' ' ' | tr '\n' ';')"
echo "== 0. откат стенда на $SNAP, установка, подставная служба уведомлений"
rollback
scp "${SO[@]}" -q "$PA" "$STAND:/tmp/pa" && S 'sudo install -m 0755 -o root -g root /tmp/pa /usr/local/bin/pa && rm /tmp/pa'
S 'sudo install -d -m 755 /etc/per-app-routing'
ok "sha256 бинарника на стенде равен локальному ($(sha256sum "$PA" | cut -c1-16))" "$(S 'sha256sum /usr/local/bin/pa' | cut -d' ' -f1)" "$(sha256sum "$PA" | cut -d' ' -f1)"
S 'cat > /tmp/pa-fakenotify.py' <<'PYEOF'
import gi
gi.require_version("Gio", "2.0")
from gi.repository import Gio, GLib
XML = """<node><interface name="org.freedesktop.Notifications"><method name="Notify">
<arg type="s" direction="in"/><arg type="u" direction="in"/><arg type="s" direction="in"/><arg type="s" direction="in"/><arg type="s" direction="in"/>
<arg type="as" direction="in"/><arg type="a{sv}" direction="in"/><arg type="i" direction="in"/><arg type="u" direction="out"/></method></interface></node>"""
def call(conn, sender, path, iface, method, params, inv):
    a = params.unpack()
    with open("/tmp/pa-notify.log", "a") as f:
        f.write("\x1f".join([a[0], a[3], a[4]]) + "\n")
    inv.return_value(GLib.Variant("(u)", (1,)))
def acquired(conn, name):
    conn.register_object("/org/freedesktop/Notifications", Gio.DBusNodeInfo.new_for_xml(XML).interfaces[0], call, None, None)
Gio.bus_own_name(Gio.BusType.SESSION, "org.freedesktop.Notifications", Gio.BusNameOwnerFlags.NONE, acquired, None, None)
GLib.MainLoop().run()
PYEOF
APP=paapp; ID2='my-app'; ESC2='my\x2dapp'; ESC2B='my\\x2dapp'
cfg "    apps: [$APP, $ID2]\n"
login
S "sudo rm -f /tmp/pa-notify.log; $PU setsid -f python3 /tmp/pa-fakenotify.py >/tmp/pa-fakenotify.out 2>&1 </dev/null"
HAVE() { S "$PU busctl --user list --no-legend 2>/dev/null | grep -c '^org.freedesktop.Notifications '"; }
for i in $(seq 1 20); do [ "$(HAVE)" = 1 ] && break; sleep 1; done
ok "подставная служба уведомлений владеет именем на шине сеанса pauser" "$(HAVE)" 1

echo "== 0б. до apply: служба экземпляра шаблона app-$APP@x.service в app.slice - после apply её накроет каталог набора app-$APP@.service.d"
UC="app-$APP@x.service"
S "$PU systemd-run --user --quiet --unit='$UC' sleep 900 >/dev/null 2>&1"
ok "служба $UC запущена в app.slice" "$(in_slice "$UC")" app.slice

echo "== 1. apply: наборы приложений записаны, хуки и таймер стоят, группа открыта"
ok "код apply" "$(applyc | tail -1)" 0
ok "таймер сверки идёт" "$(S 'systemctl is-active per-app-routing-restore.timer')" active
wait_slice; ok "slice группы запущен" "$(slice_state)" active
U1="app-newl-$APP-1.scope"; U2="app-newl-$ESC2-1.scope"
ok "контроль: приложение по схеме запускателя вне группы идёт прежним путём (адрес без выхода)" "$(app_ip "$(newname app-newl-$APP-c).scope")" "$PLAIN_IP"

echo "== 2. запуск юнитов по новой схеме имён вне группы: строка сверки таймером не позже 30 с"
T0=$(scope_bg "$U1"); scope_bg "$U2" >/dev/null
ok "юнит запущен вне группы: в app.slice" "$(in_slice "$U1")" app.slice
L1=""; for i in $(seq 1 60); do L1=$(first_line "$T0" "$U1"); [ -n "$L1" ] && break; sleep 1; done
ok "строка о $U1 в журнале сервиса сверки не позже 30 с после запуска юнита ($(elapsed "$T0" "${L1:-$T0}") с)" "$(within "$T0" "$L1" 30)" да
ok "строка называет готовый префикс app-newl-$APP-.scope" "$(S "$JRN --since @${T0%.*} | grep -F 'юнит $U1;' | grep -cF \"prefixes: ['app-newl-$APP-.scope']\"")" 1
for i in $(seq 1 40); do [ "$(lines_of "$U2")" -ge 1 ] && break; sleep 1; done
ok "строка юнита с экранированным id называет id my-app и префикс с \\x2d" "$(S "$JRN --since @${T0%.*} | grep -F 'приложение $ID2 группы vpn запущено вне группы: юнит $U2;' | grep -cF \"prefixes: ['app-newl-$ESC2-.scope']\"")" 1
ok "приоритет строки warning" "$(S "$JRN -p warning --since @${T0%.*} | grep -cF 'юнит $U1;'")" 1
for i in $(seq 1 15); do [ "$(notified "per-app-routing: $ID2 вне группы vpn" "$U2: prefixes: ['app-newl-$ESC2-.scope']")" -ge 1 ] && break; sleep 1; done
ok "в журнале менеджера пользователя запущены транзиентные службы уведомления (не меньше двух)" "$([ "$(S "sudo journalctl -u user@$GUID.service --no-pager -o cat --since @${T0%.*} | grep -c 'уведомление о приложении вне группы'")" -ge 2 ] && echo да || echo нет)" да
ok "Notify: заголовок «per-app-routing: $APP вне группы vpn», тело - юнит и prefixes" "$(notified "per-app-routing: $APP вне группы vpn" "$U1: prefixes: ['app-newl-$APP-.scope']")" 1
ok "Notify: \\ из имени юнита и префикса дошёл без раскрытия (заголовок с my-app, тело с \\x2d)" "$(notified "per-app-routing: $ID2 вне группы vpn" "$U2: prefixes: ['app-newl-$ESC2-.scope']")" 1

echo "== 3. тот же юнит назван один раз за несколько периодов таймера"
NL=$(nlines); sleep 40
ok "строк о $U1 в журнале сверки" "$(lines_of "$U1")" 1
ok "уведомлений не прибавилось" "$(nlines)" "$NL"

echo "== 3б. менеджер не раскрывает % и сводит \$\$ к \$ в argv транзиентной службы (StartTransientUnit со свойством ExecStart, как RunTransient)"
S 'cat > /tmp/pa-argv.sh' <<'SHEOF'
u="pa-argv-$$.service"
busctl --user call org.freedesktop.systemd1 /org/freedesktop/systemd1 org.freedesktop.systemd1.Manager StartTransientUnit 'ssa(sv)a(sa(sv))' "$u" replace 2 Type s oneshot ExecStart 'a(sasb)' 1 /usr/bin/printf 3 /usr/bin/printf '<%s>\n' 'a%nb$$c\d' false 0 >/dev/null && echo "$u"
SHEOF
PE=$(S "$PU sh /tmp/pa-argv.sh"); sleep 3
ok "argv дошёл дословно: формат <%s> не раскрыт спецификатором, \$\$ стал \$, \\ сохранён" "$(S "sudo journalctl _SYSTEMD_USER_UNIT=$PE -o cat --no-pager | grep '^<'")" '<a%nb$c\d>'

echo "== 4. контроли: юнит в группе, чужое приложение, id не целым компонентом, юнит под набором вне группы: строк нет"
scope_bg "app-newl-$APP-7.scope" vpn.slice >/dev/null; scope_bg "app-newl-otherapp-5.scope" >/dev/null; scope_bg "app-newl-v$APP-6.scope" >/dev/null
ok "контроль жив: юнит в slice группы" "$(in_slice "app-newl-$APP-7.scope")" vpn.slice
ok "контроль жив: чужое приложение вне группы" "$(in_slice "app-newl-otherapp-5.scope")" app.slice
sleep 35
ok "юнит в slice группы (app-newl-$APP-7.scope) не назван" "$(lines_of app-newl-$APP-7.scope)" 0
ok "чужое приложение (app-newl-otherapp-5.scope) не названо" "$(lines_of app-newl-otherapp-5.scope)" 0
ok "id не целым компонентом (app-newl-v$APP-6.scope) не назван" "$(lines_of app-newl-v$APP-6.scope)" 0
ok "контроль жив: $UC, запущенная до apply, под набором и вне группы" "$(in_slice "$UC")" app.slice
ok "юнит под набором вне группы ($UC) сверкой не назван" "$(lines_of "$UC")" 0

echo "== 5. apply называет выпавшего на каждом запуске, без уведомления"
NL=$(nlines)
ok "код apply" "$(applyc | tail -1)" 0
ok "apply назвал $U1" "$(S "grep -cF 'юнит $U1;' /tmp/apply.out")" 1
S 'sudo /usr/local/bin/pa apply >/tmp/apply2.out 2>&1'
ok "повторный apply назвал снова" "$(S "grep -cF 'юнит $U1;' /tmp/apply2.out")" 1
ok "apply не называет юнит под набором вне группы ($UC)" "$(S "grep -cF 'юнит $UC;' /tmp/apply.out /tmp/apply2.out | awk -F: '{s+=\$2} END{print s}'")" 0
ok "уведомлений от apply нет" "$(nlines)" "$NL"

echo "== 6. префикс из строки журнала в prefixes: apply пишет drop-in, новые запуски идут в группу, оракул отвечает только адресом выхода"
cfg "    apps: [$APP, $ID2]\n    prefixes: [app-newl-$APP-.scope, app-newl-$ESC2B-.scope]\n"
ok "код apply" "$(applyc | tail -1)" 0
ok "apply больше не называет юниты этих схем" "$(S "grep -cE 'юнит app-newl-($APP|my.x2dapp)-1.scope;' /tmp/apply.out")" 0
ok "каталог префикса записан: Slice=vpn.slice и секция Scope" "$(S "sudo grep -c -x -e '\[Scope\]' -e 'Slice=vpn.slice' $DROP/app-newl-$APP-.scope.d/90-per-app-routing.conf")" 2
R=""; for i in $(seq 1 25); do R=$(app_ip "$(newname app-newl-$APP-).scope"); [ "$R" = "$EXIT_IP" ] && break; sleep 1; done
ok "новый запуск по схеме префикса: оракул отвечает только адресом выхода" "$R" "$EXIT_IP"
UN="app-newl-$APP-8.scope"; scope_bg "$UN" >/dev/null; sleep 1
ok "новый юнит $UN в slice группы" "$(in_slice "$UN")" vpn.slice
UE="app-newl-$ESC2-8.scope"; scope_bg "$UE" >/dev/null; sleep 1
ok "новый юнит с экранированным id в slice группы" "$(in_slice "$UE")" vpn.slice
sleep 35
ok "после префикса таймер новых юнитов не называет" "$(lines_of "$UN") $(lines_of "$UE")" "0 0"

echo "== 7. префикс убран: каталог снят"
cfg "    apps: [$APP, $ID2]\n"
ok "код apply" "$(applyc | tail -1)" 0
ok "каталог префикса снят" "$(S "sudo test -e $DROP/app-newl-$APP-.scope.d && echo есть || echo нет")" нет

logout
echo "== откат стенда"
rollback
if [ "$FAIL" != 0 ]; then echo "== ИТОГ: есть расхождения"; exit 1; fi
echo "== ИТОГ: все проверки пройдены"
