#!/usr/bin/env bash
# Общие функции проб на стенде pa-e2e (e2e-stand.sh, e2e-binding.sh): ssh на стенд, откат и запуск VM через pve, вход пользователя по ssh. Подключается через "." после того, как заданы STAND, PVE, VMID, SNAP, GUID; сам ничего не запускает.
SO=(-o BatchMode=yes -o ConnectTimeout=8 -o ServerAliveInterval=5)
S() { ssh "${SO[@]}" "$STAND" "$@"; }
now() { date +%s.%N; }
FAIL=0; HOLD=""; SUMMARY=(); LEAKS_EXCLUDED=""
ok() { if [ "$2" = "$3" ]; then echo "  ok: $1"; else echo "  НЕ ТАК: $1 (получено '$2', ожидалось '$3')"; FAIL=1; fi; }
vt() { S 'date +%s'; }
pve() { ssh "${SO[@]}" "$PVE" "$@" 2>&1 | grep -v -E '^perl:|LANGUAGE|LC_|LANG =|are supported|^\s*$'; }
wait_ssh() { local t0; t0=$(now); until S true 2>/dev/null; do awk -v a="$t0" -v b="$(now)" 'BEGIN{exit !(b-a>240)}' && return 1; sleep 3; done; }
wait_user() { local want=$1 i; for i in $(seq 1 60); do [ "$(S 'systemctl is-active user@1001.service' 2>/dev/null)" = "$want" ] && return 0; sleep 1; done; return 1; }
rollback() { pve "qm rollback $VMID $SNAP"; pve "qm status $VMID" | grep -q running || pve "qm start $VMID"; wait_ssh || { echo "стенд не поднялся"; exit 1; }; }
# сеанс пользователя - настоящий вход по ssh с терминалом, без keepalive: держится, пока жив клиент
login() { ssh -n -tt -o BatchMode=yes -o ConnectTimeout=8 -o ServerAliveInterval=0 pauser@${STAND#*@} 'exec sleep 86400' >/dev/null 2>&1 & HOLD=$!; wait_user active || { echo "  НЕ ТАК: вход не поднял user@1001"; FAIL=1; }; }
logout() { [ -n "$HOLD" ] && { kill "$HOLD" 2>/dev/null; wait "$HOLD" 2>/dev/null; }; HOLD=""; }
