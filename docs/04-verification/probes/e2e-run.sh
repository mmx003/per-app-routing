#!/usr/bin/env bash
# E2E pa run на стенде pa-e2e (VM 230; pauser, выход pa-vpn/wg0, оракул отвечает адресом клиента): запуск e2e-run.sh <путь к bin/pa>, откат qm rollback 230 clean до и после. Команды идут от pauser без sudo; настоящий менеджер systemd пользователя и настоящий systemd-run. Уход процесса в чужой юнит: настоящий Chrome, который проба ставит из репозитория Google в сеансе после отката (базовый снимок не меняется; пакет не скачался - проба печатает причину и уходит имитацией), и команда, сама запускающая systemd-run --scope с нужным именем юнита (запускателей KDE и GNOME на стенде нет).
set -u
PA=$(realpath "${1:?путь к bin/pa}")
STAND=${STAND:-ubuntu@192.168.1.15}; PVE=${PVE:-root@pve.lan}; VMID=${VMID:-230}; SNAP=${SNAP:-clean}
ORACLE=${ORACLE:-http://192.168.1.78:8080/}; EXIT_IP=${EXIT_IP:-10.99.0.2}; PLAIN_IP=${PLAIN_IP:-192.168.1.15}; GUID=1001
[ "$VMID" = 230 ] || { echo "стенд только VM 230"; exit 1; }
. "$(dirname "${BASH_SOURCE[0]}")/e2e-lib.sh"
PU="sudo runuser -u pauser -- env XDG_RUNTIME_DIR=/run/user/$GUID DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$GUID/bus"
cfg() { S "printf 'groups:\n  vpn:\n    user: pauser\n    exit: pa-vpn\n    lan: false\n%b' '$1' | sudo tee /etc/per-app-routing/config.yaml >/dev/null; sudo chmod 600 /etc/per-app-routing/config.yaml"; }
slice_state() { S "$PU systemctl --user is-active vpn.slice 2>&1 | head -1"; }
wait_slice() { local i; for i in $(seq 1 60); do [ "$(slice_state)" = active ] && return 0; sleep 1; done; return 1; }
in_slice() { S "$PU systemctl --user show -p ControlGroup --value '$1' | sed -n 's#.*/user@$GUID.service/\\([^/]*\\)/.*#\\1#p'"; }
# fgr <имя> <аргументы pa run>: синхронный запуск; вывод и код в /tmp/<имя>.{out,err,code} на стенде. Аргументы разбирает оболочка стенда: пробел внутри аргумента пишется как \ , $ как \$
fgr() { S "$PU sh /tmp/pa-run-fg.sh $*"; }
out() { S "cat /tmp/$1.out 2>/dev/null"; }
err() { S "cat /tmp/$1.err 2>/dev/null"; }
code() { S "cat /tmp/$1.code 2>/dev/null"; }
# bgr <имя> <аргументы pa run>: запуск в фоне, pid pa в /tmp/<имя>.pid, код по завершении в /tmp/<имя>.code
bgr() { S "$PU setsid -f sh /tmp/pa-run-bg.sh $* >/dev/null 2>&1 </dev/null"; }
wait_code() { local i; for i in $(seq 1 ${2:-30}); do [ -n "$(code "$1")" ] && return 0; sleep 1; done; return 1; }
wait_out() { local i; for i in $(seq 1 ${3:-30}); do out "$1" | grep -qF "$2" && return 0; sleep 1; done; return 1; }
count() { grep -cF -- "$2" <<<"$1"; }
snap_files() { S "sudo find /home/pauser /etc/per-app-routing /var/lib/per-app-routing -xdev -printf '%p %T@ %s %m %u\n' 2>/dev/null | sort | sha256sum | cut -c1-16"; }

echo "== стенд: $(date -u +%FT%TZ)"
echo "== сборка бинарника: $(go version -m "$PA" | grep -E 'vcs\.(revision|modified)' | tr -s '\t ' ' ' | tr '\n' ';')"
echo "== 0. откат стенда на $SNAP, установка, группа vpn с apps: [paapp]"
rollback
scp "${SO[@]}" -q "$PA" "$STAND:/tmp/pa" && S 'sudo install -m 0755 -o root -g root /tmp/pa /usr/local/bin/pa && rm /tmp/pa'
S 'sudo install -d -m 755 /etc/per-app-routing'
ok "sha256 бинарника на стенде равен локальному ($(sha256sum "$PA" | cut -c1-16))" "$(S 'sha256sum /usr/local/bin/pa' | cut -d' ' -f1)" "$(sha256sum "$PA" | cut -d' ' -f1)"
S 'cat > /tmp/pa-run-fg.sh' <<'SHEOF'
n=$1; shift
rm -f /tmp/$n.out /tmp/$n.err /tmp/$n.code
/usr/local/bin/pa run "$@" >/tmp/$n.out 2>/tmp/$n.err </dev/null
echo $? >/tmp/$n.code
SHEOF
S 'cat > /tmp/pa-run-bg.sh' <<'SHEOF'
n=$1; shift
rm -f /tmp/$n.out /tmp/$n.err /tmp/$n.code /tmp/$n.pid
/usr/local/bin/pa run "$@" >/tmp/$n.out 2>/tmp/$n.err </dev/null &
p=$!
echo $p >/tmp/$n.pid
wait $p
echo $? >/tmp/$n.code
SHEOF
S 'cat > /tmp/pa-cmd-depart.sh' <<'SHEOF'
systemd-run --user --scope --quiet ${2:+--slice=$2} --unit="$1" sleep 3
echo done
SHEOF
S 'cat > /tmp/pa-cmd-sigs.sh' <<'SHEOF'
echo ready
grep SigIgn /proc/self/status
exec sleep 60
SHEOF
S 'cat > /tmp/pa-cmd-trap.sh' <<'SHEOF'
trap 'exit 5' TERM
echo ready
while :; do sleep 0.2; done
SHEOF
S 'cat > /tmp/pa-cmd-cg.sh' <<'SHEOF'
cat /proc/self/cgroup
SHEOF
S 'cat > /tmp/pa-cmd-exit1.sh' <<'SHEOF'
echo ready
while [ ! -e /tmp/pa-end ]; do sleep 0.2; done
exit 1
SHEOF
S 'cat > /tmp/pa-cmd-late.sh' <<'SHEOF'
echo ready
sleep 13
systemd-run --user --scope --quiet --unit=app-late-9.scope sleep 1
echo done
SHEOF
S 'cat > /tmp/pa-cmd-chrome.sh' <<'SHEOF'
D=$(mktemp -d)
google-chrome-stable --headless=new --disable-gpu --user-data-dir="$D" --no-first-run about:blank >/tmp/chrome.log 2>&1 &
p=$!
sleep 4
echo "chrome-cgroup $(cat /proc/$p/cgroup)"
kill $p; wait $p 2>/dev/null
sleep 1
rm -rf "$D" 2>/dev/null
exit 0
SHEOF
S 'cat > /tmp/pa-cmd-sleep.sh' <<'SHEOF'
echo ready
sleep ${1:-8}
echo done
SHEOF
cfg "    apps: [paapp]\n"
login
ok "код apply" "$(S 'sudo /usr/local/bin/pa apply >/tmp/apply.out 2>&1; echo $?')" 0
wait_slice; ok "slice группы запущен" "$(slice_state)" active
ok "флаг открытой группы стоит" "$(S 'test -e /run/per-app-routing/open/1001/vpn && echo да || echo нет')" да

echo "== 1. команда идёт в группе, как потомок pa run: оракул отвечает адресом выхода"
ok "контроль: curl вне pa run идёт мимо выхода" "$(S "$PU curl -s -m 4 $ORACLE")" "$PLAIN_IP"
fgr c1 vpn -- curl -s -m 4 $ORACLE
ok "pa run vpn -- curl: оракул отвечает адресом выхода" "$(out c1)" "$EXIT_IP"
ok "код 0" "$(code c1)" 0
ok "stderr пуст" "$(err c1)" ""
fgr c1b vpn -- sh /tmp/pa-cmd-cg.sh
ok "cgroup команды - scope внутри vpn.slice" "$(out c1b | grep -cE '/vpn\.slice/run-[^/]+\.scope$')" 1

echo "== 2. код возврата: код команды, 128+N при сигнале"
for c in "0 true" "1 false" "7 sh -c exit\ 7" "255 sh -c exit\ 255"; do
  set -- $c; want=$1; shift
  fgr c2 vpn -- "$@"; ok "pa run -- $* : код $want" "$(code c2)" "$want"
done
fgr c2 vpn -- sh -c 'kill\ -9\ \$\$'; ok "команда убита SIGKILL: код 137" "$(code c2)" 137
fgr c2 vpn -- sh -c 'kill\ -TERM\ \$\$'; ok "команда убита SIGTERM: код 143" "$(code c2)" 143
fgr c2 vpn -- sh -c 'kill\ -SEGV\ \$\$'; ok "команда убита SIGSEGV: код 139" "$(code c2)" 139

echo "== 3. отказы: код 2, команда не запущена"
S 'rm -f /tmp/pa-ran'
R=$(S 'sudo /usr/local/bin/pa run vpn -- touch /tmp/pa-ran 2>&1; echo "код $?"')
ok "sudo: отказ с кодом 2" "$(tail -1 <<<"$R")" "код 2"
ok "sudo: сообщение" "$(count "$R" 'запускайте без sudo')" 1
ok "sudo: команда не запущена" "$(S 'test -e /tmp/pa-ran && echo есть || echo нет')" нет
fgr c3 vpn true; ok "форма без --: код 2" "$(code c3)" 2; ok "форма без --: справка называет pa run" "$(count "$(err c3)" 'pa run <группа> -- <команда>')" 1
fgr c3 vpn --; ok "форма без команды: код 2" "$(code c3)" 2
fgr c3 Bad -- true; ok "неверное имя группы: код 2" "$(code c3)" 2
R=$(S '/usr/local/bin/pa 2>&1; echo "код $?"')
ok "pa без аргументов: код 2" "$(tail -1 <<<"$R")" "код 2"
ok "pa без аргументов: справка называет pa run" "$(count "$R" 'pa run ГРУППА -- КОМАНДА')" 1
fgr c3 nogrp -- touch /tmp/pa-ran; ok "группы нет: код 2" "$(code c3)" 2
ok "группы нет: сообщение" "$(count "$(err c3)" 'группы nogrp у пользователя pauser нет: выполните sudo pa apply')" 1
# файл slice с меткой утилиты есть, но менеджер грузит юнит с этим именем из каталога выше по приоритету: FragmentPath не совпадает
S 'cat > /tmp/pa-mkshadow.sh' <<'SHEOF'
cp ~/.config/systemd/user/vpn.slice ~/.config/systemd/user/ghost.slice
mkdir -p "$XDG_RUNTIME_DIR/systemd/user.control"
printf '[Unit]\nDescription=shadow\n' > "$XDG_RUNTIME_DIR/systemd/user.control/ghost.slice"
SHEOF
S "$PU sh /tmp/pa-mkshadow.sh"
fgr c3 ghost -- touch /tmp/pa-ran; ok "менеджер загрузил юнит из другого файла: код 2" "$(code c3)" 2
ok "менеджер загрузил юнит из другого файла: сообщение о группе" "$(count "$(err c3)" 'группы ghost у пользователя pauser нет')" 1
S "$PU rm -f /home/pauser/.config/systemd/user/ghost.slice /run/user/$GUID/systemd/user.control/ghost.slice"
S 'sudo rm -f /run/per-app-routing/open/1001/vpn'
fgr c3 vpn -- touch /tmp/pa-ran; ok "флага группы нет: код 2" "$(code c3)" 2
ok "флага группы нет: сообщение" "$(count "$(err c3)" 'группа vpn закрыта: выход не готов или восстановление не прошло; см. journalctl -u per-app-routing-restore')" 1
fgr c3 vpn -- no-such-command-xyz; ok "группа закрыта и команды нет: причина - закрыта (код 2)" "$(code c3)" 2
S 'sudo install -m 0644 -o root -g root /dev/null /run/per-app-routing/open/1001/vpn'
ok "флаг группы возвращён" "$(S 'test -e /run/per-app-routing/open/1001/vpn && echo да || echo нет')" да
ok "ни одна из отказанных команд не запущена" "$(S 'test -e /tmp/pa-ran && echo есть || echo нет')" нет
echo "== 3б. группа закрылась во время работы команды: код команды, а не отказ"
S 'rm -f /tmp/pa-end'
bgr x1 vpn -- sh /tmp/pa-cmd-exit1.sh; wait_out x1 ready 15
S 'sudo rm -f /run/per-app-routing/open/1001/vpn; touch /tmp/pa-end'
wait_code x1 15
ok "флаг снят во время работы, команда вышла с 1: код 1" "$(code x1)" 1
ok "сообщения о закрытой группе нет (stderr пуст)" "$(err x1)" ""
S 'sudo install -m 0644 -o root -g root /dev/null /run/per-app-routing/open/1001/vpn'
fgr c3 vpn -- no-such-command-xyz; ok "команда не найдена: код 127" "$(code c3)" 127; ok "сообщение называет команду" "$(count "$(err c3)" 'no-such-command-xyz: команда не найдена в PATH')" 1
fgr c3 vpn -- /no/such/file; ok "путь не существует: код 127" "$(code c3)" 127
fgr c3 vpn -- /etc/passwd; ok "файл без прав на исполнение: код 126" "$(code c3)" 126
fgr c3 vpn -- /etc; ok "каталог: код 126" "$(code c3)" 126
S 'printf "echo script-ran\n" > /tmp/pa-noshebang; chmod 755 /tmp/pa-noshebang'
fgr c3 vpn -- /tmp/pa-noshebang; ok "исполняемый файл без #!: execvp запускает его оболочкой, как bash: вывод скрипта" "$(out c3)" script-ran; ok "и код 0" "$(code c3)" 0

echo "== 4. слежение: уход процесса команды в юнит вне группы называется один раз, с конфиг-строкой"
BEFORE=$(snap_files)
UP="app-newl-paapp-1.scope"
bgr d1 vpn -- sh /tmp/pa-cmd-depart.sh "$UP"
for i in $(seq 1 20); do [ "$(in_slice "$UP")" = app.slice ] && break; sleep 0.5; done
ok "юнит $UP вне группы: в app.slice (pa run не вернул процесс в группу)" "$(in_slice "$UP")" app.slice
wait_code d1 20; E=$(err d1)
ok "код команды 0" "$(code d1)" 0
ok "названо: юнит $UP" "$(count "$E" "процесс команды ушёл из группы vpn в юнит $UP")" 1
ok "строка конфига: prefixes с готовым префиксом" "$(count "$E" "добавьте в группу vpn в конфиге: prefixes: ['app-newl-paapp-.scope']")" 1
ok "сообщение об уходе ровно одно" "$(count "$E" 'процесс команды ушёл')" 1
ok "pa run ничего не записал на диск (дом, конфиг, состояние)" "$(snap_files)" "$BEFORE"
ok "stdout команды дошёл" "$(out d1)" "done"
echo "$E" | sed 's/^/  stderr pa run: /'
echo "== 4а. поздний уход (после срока менеджера 10 с) сообщается, слежение не обрывается"
bgr l1 vpn -- sh /tmp/pa-cmd-late.sh
wait_code l1 40; E=$(err l1)
ok "код команды 0, done" "$(code l1) $(out l1 | tail -1)" "0 done"
ok "поздний юнит app-late-9.scope назван один раз" "$(count "$E" 'в юнит app-late-9.scope')" 1
ok "строка конфига apps: ['late']" "$(count "$E" "apps: ['late']")" 1
ok "предупреждения о слежении нет" "$(count "$E" 'слежение за уходом')" 0
for tc in "app-gnome-foo-1234.scope|apps: ['foo']" "snap.hello.world-123e4567-e89b-12d3-a456-426614174000.scope|apps: ['hello_world']" "app-flatpak-org.gnome.Calculator-77.scope|apps: ['org.gnome.Calculator']" "weird-thing.scope|схема имени не распознана, сообщите о ней"; do
  U=${tc%%|*}; W=${tc#*|}
  fgr d2 vpn -- sh /tmp/pa-cmd-depart.sh "$U"
  ok "юнит $U: код 0" "$(code d2)" 0
  ok "юнит $U: назван" "$(count "$(err d2)" "в юнит $U")" 1
  ok "юнит $U: $W" "$(count "$(err d2)" "$W")" 1
done
fgr d3 vpn -- sh /tmp/pa-cmd-depart.sh app-newl-paapp-2.scope vpn.slice
ok "контроль: юнит в slice группы не назван" "$(count "$(err d3)" 'ушёл')" 0
fgr d3b vpn -- sh /tmp/pa-cmd-depart.sh app-newl-paapp-3.scope
ok "контроль: тот же юнит вне группы назван (отличие - только slice)" "$(count "$(err d3b)" 'ушёл')" 1
bgr d4 vpn -- sh /tmp/pa-cmd-sleep.sh 8
wait_out d4 ready 15
S "$PU setsid -f systemd-run --user --scope --quiet --unit=app-newl-paapp-4.scope sleep 4 >/dev/null 2>&1 </dev/null"
wait_code d4 20
ok "контроль: юнит вне группы, процесс которого не потомок команды, не назван" "$(count "$(err d4)" 'ушёл')" 0

echo "== 4б. юнит под drop-in группы: имя app-paapp-5.scope накрыто каталогом app-paapp-.scope.d, --slice не задан"
bgr d5 vpn -- sh /tmp/pa-cmd-depart.sh app-paapp-5.scope
for i in $(seq 1 20); do [ "$(in_slice app-paapp-5.scope)" = vpn.slice ] && break; sleep 0.5; done
ok "юнит app-paapp-5.scope без --slice попал в vpn.slice (по drop-in группы)" "$(in_slice app-paapp-5.scope)" vpn.slice
wait_code d5 20
ok "юнит под drop-in группы не сообщён, stderr пуст" "$(err d5)" ""

echo "== 4в. настоящий Chrome (ADR-0001, п. 13): без google-chrome в группе назван, с ним - тишина и процессы в slice группы"
if S 'curl -fsSL -m 180 -o /tmp/chrome.deb https://dl.google.com/linux/direct/google-chrome-stable_current_amd64.deb && sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -q /tmp/chrome.deb' >/tmp/pa-chrome-install.log 2>&1; then
  echo "  Chrome установлен: $(S 'google-chrome-stable --version 2>&1')"
  fgr k1 vpn -- sh /tmp/pa-cmd-chrome.sh
  E=$(err k1)
  ok "без google-chrome в группе: назван app-com.google.Chrome-<pid>.scope, один раз" "$(grep -cE 'в юнит app-com\.google\.Chrome-[0-9]+\.scope$' <<<"$E")" 1
  ok "строка конфига apps: ['com.google.Chrome']" "$(count "$E" "apps: ['com.google.Chrome']")" 1
  ok "Chrome ушёл в app.slice" "$(out k1 | grep -c 'chrome-cgroup .*/app\.slice/app-com\.google\.Chrome-')" 1
  echo "$E" | sed 's/^/  stderr pa run: /'
  cfg "    apps: [paapp, google-chrome]\n"
  ok "код apply с google-chrome в apps" "$(S 'sudo /usr/local/bin/pa apply >/tmp/apply2.out 2>&1; echo $?')" 0
  wait_slice; ok "slice группы запущен" "$(slice_state)" active
  fgr k2 vpn -- sh /tmp/pa-cmd-chrome.sh
  ok "после google-chrome в apps и apply: pa run ничего не печатает" "$(err k2)" ""
  ok "процессы Chrome лежат в slice группы" "$(out k2 | grep -c 'chrome-cgroup .*/vpn\.slice/app-com\.google\.Chrome-')" 1
  echo "$(out k2 | grep chrome-cgroup | sed 's/^/  /')"
else
  echo "  Chrome не поставлен, причина (хвост журнала установки): $(tail -3 /tmp/pa-chrome-install.log | tr '\n' '|')"
  echo "  проверка имитацией ухода: потомок команды запускает systemd-run --scope --unit=app-test.x-<pid>.scope"
  S 'printf "systemd-run --user --scope --quiet --unit=app-test.x-\$\$.scope sleep 2\n" > /tmp/pa-cmd-sim.sh'
  fgr k1 vpn -- sh /tmp/pa-cmd-sim.sh
  ok "имитация: назван app-test.x-<pid>.scope с apps: ['test.x']" "$(count "$(err k1)" "apps: ['test.x']")" 1
fi

echo "== 5. сигналы: SIGINT и SIGQUIT pa run игнорирует и команде их не передаёт; SIGTERM и SIGHUP пересылает"
bgr s1 vpn -- sh /tmp/pa-cmd-sigs.sh
wait_out s1 SigIgn 15
PID=$(S 'cat /tmp/s1.pid')
ok "pa run работает от pauser, не от root" "$(S "ps -o user= -p $PID")" pauser
MASK=$(out s1 | awk '/SigIgn/{print $2}')
ok "команда не унаследовала игнорирование HUP, INT, QUIT и TERM (SigIgn $MASK)" "$(( 0x$MASK & (1 | 2 | 4 | (1<<14)) ))" 0
S "$PU kill -INT $PID; $PU kill -QUIT $PID"; sleep 2
ok "после SIGINT и SIGQUIT pa run жив" "$(S "$PU kill -0 $PID 2>/dev/null && echo жив || echo нет")" жив
ok "после SIGINT и SIGQUIT команда жива" "$(S "pgrep -fc '^sleep 60$'")" 1
S "$PU kill -TERM $PID"; wait_code s1 10
ok "SIGTERM: команда получила его, код 143" "$(code s1)" 143
bgr s2 vpn -- sh /tmp/pa-cmd-sigs.sh; wait_out s2 SigIgn 15; S "$PU kill -HUP $(S 'cat /tmp/s2.pid')"; wait_code s2 10
ok "SIGHUP: команда получила его, код 129" "$(code s2)" 129
bgr s3 vpn -- sh /tmp/pa-cmd-trap.sh; wait_out s3 ready 15; S "$PU kill -TERM $(S 'cat /tmp/s3.pid')"; wait_code s3 10
ok "команда перехватила SIGTERM и вышла с 5: код 5" "$(code s3)" 5

echo "== 6. менеджер пользователя перезапущен во время команды (daemon-reexec): команда идёт дальше, предупреждение не больше одной строки"
bgr m1 vpn -- sh /tmp/pa-cmd-sleep.sh 8
wait_out m1 ready 15
S "$PU systemctl --user daemon-reexec"
wait_code m1 20
ok "команда дошла до конца: код 0 и done" "$(code m1) $(out m1 | tail -1)" "0 done"
ok "строк о слежении не больше одной" "$(( $(count "$(err m1)" 'слежение за уходом процессов') <= 1 ? 1 : 0 ))" 1
echo "  stderr pa run после daemon-reexec: $(err m1 | tr '\n' '|')"

logout
echo "== откат стенда"
rollback
if [ "$FAIL" != 0 ]; then echo "== ИТОГ: есть расхождения"; exit 1; fi
echo "== ИТОГ: все проверки пройдены"
