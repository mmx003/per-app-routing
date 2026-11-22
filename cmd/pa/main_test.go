package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"per-app-routing/internal/apply"
)

type calls struct {
	apply, restore, close, trigger, run int
	runArgs                             []string
	mode                                apply.Mode
	uid                                 uint32
	action                              string
	code                                int
}

func (k *calls) commands() commands {
	return commands{
		run:     func(_ context.Context, a []string) int { k.run++; k.runArgs = a; return k.code },
		apply:   func(context.Context) int { k.apply++; return k.code },
		restore: func(_ context.Context, m apply.Mode) int { k.restore++; k.mode = m; return k.code },
		close:   func(uid uint32) int { k.close++; k.uid = uid; return k.code },
		trigger: func(_ context.Context, a string) int { k.trigger++; k.action = a; return k.code },
	}
}

// Связывающий предел - общий срок restore: блок уведомлений, ожидание блокировки и сверка сети под одним контекстом; сверке сети остаётся не меньше 10 с.
func TestRestoreTimeoutLeavesReserveForReconcile(t *testing.T) {
	if reserve := restoreTimeout - apply.NotifyBlockLimit - apply.LockWaitLimit; reserve < 10*time.Second {
		t.Fatalf("запас сверки сети %s: restoreTimeout %s, уведомления %s, блокировка %s", reserve, restoreTimeout, apply.NotifyBlockLimit, apply.LockWaitLimit)
	}
}

func TestRunVersion(t *testing.T) {
	var out, errw bytes.Buffer
	if code := run([]string{"version"}, &out, &errw, commands{}); code != 0 || strings.TrimSpace(out.String()) != version {
		t.Fatalf("код %d, вывод %q", code, out.String())
	}
}

func TestRunApplyPassesItsCode(t *testing.T) {
	for _, want := range []int{0, 1, 3, 4} {
		k := &calls{code: want}
		code := run([]string{"apply"}, &bytes.Buffer{}, &bytes.Buffer{}, k.commands())
		if code != want || k.apply != 1 {
			t.Fatalf("код %d вызовов %d, want %d и 1", code, k.apply, want)
		}
	}
}

func TestRunRestoreForms(t *testing.T) {
	k := &calls{code: 1}
	if code := run([]string{"restore"}, &bytes.Buffer{}, &bytes.Buffer{}, k.commands()); code != 1 || k.restore != 1 || k.mode.UID != nil {
		t.Fatalf("restore без uid: код %d, вызовов %d, режим %+v", code, k.restore, k.mode)
	}
	k = &calls{}
	if code := run([]string{"restore", "--uid", "1001"}, &bytes.Buffer{}, &bytes.Buffer{}, k.commands()); code != 0 || k.restore != 1 || k.mode.UID == nil || *k.mode.UID != 1001 {
		t.Fatalf("restore --uid: код %d, вызовов %d, режим %+v", code, k.restore, k.mode)
	}
	k = &calls{code: 7}
	if code := run([]string{"restore", "--close", "--uid", "1001"}, &bytes.Buffer{}, &bytes.Buffer{}, k.commands()); code != 7 || k.close != 1 || k.uid != 1001 || k.restore != 0 {
		t.Fatalf("restore --close: код %d, close %d, uid %d, restore %d", code, k.close, k.uid, k.restore)
	}
	for _, action := range []string{"up", ""} {
		k = &calls{}
		if code := run([]string{"restore", "--trigger", action}, &bytes.Buffer{}, &bytes.Buffer{}, k.commands()); code != 0 || k.trigger != 1 || k.action != action {
			t.Fatalf("restore --trigger %q: код %d, вызовов %d, действие %q", action, code, k.trigger, k.action)
		}
	}
}

func TestRunUnknownCommandPrintsUsageWithAllCommands(t *testing.T) {
	bad := [][]string{nil, {"rebuild"}, {"apply", "--dry"}, {"version", "x"},
		{"restore", "--close"}, {"restore", "--uid", "x"}, {"restore", "--uid", "-1"}, {"restore", "--uid", "99999999999"},
		{"restore", "extra"}, {"restore", "--trigger", "up", "--uid", "1"}, {"restore", "--trigger", "up", "--close"}, {"restore", "--nope"}}
	for _, args := range bad {
		var errw bytes.Buffer
		k := &calls{}
		code := run(args, &bytes.Buffer{}, &errw, k.commands())
		if code != 2 || k.apply+k.restore+k.close+k.trigger+k.run != 0 {
			t.Fatalf("%v: код %d, вызовы %+v", args, code, k)
		}
		for _, w := range []string{"version", "run", "apply", "restore"} {
			if !strings.Contains(errw.String(), w) {
				t.Fatalf("%v: в справке нет %q: %q", args, w, errw.String())
			}
		}
	}
}

func TestRunPassesEverythingAfterRunToPaRun(t *testing.T) {
	for _, args := range [][]string{{"run", "vpn", "--", "curl", "-s", "x"}, {"run"}, {"run", "vpn"}, {"run", "apply"}, {"run", "--", "version"}} {
		k := &calls{code: 7}
		if code := run(args, &bytes.Buffer{}, &bytes.Buffer{}, k.commands()); code != 7 || k.run != 1 || strings.Join(k.runArgs, "\x00") != strings.Join(args[1:], "\x00") {
			t.Fatalf("%v: код %d, вызовы %+v", args, code, k)
		}
		if k.apply+k.restore+k.close+k.trigger != 0 {
			t.Fatalf("%v: вызвана не та подкоманда: %+v", args, k)
		}
	}
}
