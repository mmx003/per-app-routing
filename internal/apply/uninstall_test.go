package apply

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"per-app-routing/internal/hooks"
)

func (e *env) uninstall() int {
	e.t.Helper()
	e.stdout.Reset()
	e.stderr.Reset()
	e.f.log = nil
	return Uninstall(context.Background(), e.deps(), e.paths)
}

func (e *env) hookFiles() []string {
	e.t.Helper()
	var out []string
	for _, p := range []string{
		filepath.Join(e.paths.SystemDir, hooks.ServiceName),
		filepath.Join(e.paths.SystemDir, hooks.TimerName),
		filepath.Join(hooks.DropInDir(e.paths.SystemDir, 1000), hooks.DropInName),
		filepath.Join(e.paths.DispatcherDir, hooks.DispatcherName),
	} {
		if _, err := os.Lstat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func TestUninstallDoesWhatApplyOfEmptyConfigDoesWithoutTouchingConfigAndDropsState(t *testing.T) {
	cfg := boundCfg("[discord]")
	un, ap := newEnv(t, cfg), newEnv(t, cfg)
	for _, e := range []*env{un, ap} {
		mustCode(t, e, 0)
		if len(e.hookFiles()) != 4 || len(e.f.dropins) == 0 || len(e.f.marks) != 1 {
			t.Fatalf("после apply: хуки %v, drop-in %d, метки %d", e.hookFiles(), len(e.f.dropins), len(e.f.marks))
		}
	}
	if code := un.uninstall(); code != CodeOK {
		t.Fatalf("uninstall: код %d, stderr %q", code, un.stderr.String())
	}
	removeAll(ap)
	mustCode(t, ap, 0)
	out := func(e *env) string { return strings.ReplaceAll(e.stdout.String(), filepath.Dir(e.paths.Config), "D") }
	if !slices.Equal(un.f.log, ap.f.log) || out(un) != out(ap) {
		t.Fatalf("uninstall и apply пустого конфига расходятся:\n%v\n%v\n%q\n%q", un.f.log, ap.f.log, out(un), out(ap))
	}
	if h := un.hookFiles(); len(h) != 0 || len(un.f.dropins) != 0 || len(un.f.marks) != 0 || len(un.f.rules) != 0 || len(un.f.envFiles) != 0 {
		t.Fatalf("осталось: хуки %v, drop-in %v, метки %v, правила %v, файлы KDE %v", h, un.f.dropins, un.f.marks, un.f.rules, un.f.envFiles)
	}
	if un.readConfig() != cfg {
		t.Fatalf("конфиг изменён: %q", un.readConfig())
	}
	if un.state() != "" || ap.state() == "" {
		t.Fatalf("снимок после uninstall %q, после apply %q", un.state(), ap.state())
	}
	if code := un.uninstall(); code != CodeOK || len(un.f.log) != 0 || un.state() != "" || !strings.Contains(un.stdout.String(), "изменений нет") {
		t.Fatalf("повторный uninstall: код %d, журнал %v, вывод %q", code, un.f.log, un.stdout.String())
	}
}

func TestUninstallNotRootIsCode4AndNeverAppliedIsCode0WithoutCreatingState(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.euid = 1000
	if code := e.uninstall(); code != CodeNotRoot || !strings.Contains(e.stderr.String(), "нужен root") {
		t.Fatalf("не root: код %d, stderr %q", code, e.stderr.String())
	}
	e.noState()
	e.euid = 0
	if code := e.uninstall(); code != CodeOK || len(e.f.log) != 0 {
		t.Fatalf("без состояния: код %d, журнал %v", code, e.f.log)
	}
	e.noState()
}

func TestUninstallPartialKeepsStateForNextAttempt(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	e.f.fail["RuleDel"] = errors.New("boom")
	if code := e.uninstall(); code != CodePartial || e.state() == "" || !strings.Contains(e.stderr.String(), "снимок состояния") {
		t.Fatalf("код %d, снимок %q, stderr %q", code, e.state(), e.stderr.String())
	}
	delete(e.f.fail, "RuleDel")
	if code := e.uninstall(); code != CodeOK || e.state() != "" || len(e.f.rules) != 0 {
		t.Fatalf("повтор: код %d, снимок %q, правила %v", code, e.state(), e.f.rules)
	}
}

func TestUninstallWaitsForLockHeldByRestore(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	held, err := e.deps().LockWait(context.Background(), e.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	if code := e.uninstall(); code != CodePartial || !strings.Contains(e.stderr.String(), "блокировка") || e.state() == "" {
		t.Fatalf("занятая блокировка: код %d, stderr %q", code, e.stderr.String())
	}
	held()
	if code := e.uninstall(); code != CodeOK {
		t.Fatalf("после снятия блокировки: код %d, stderr %q", code, e.stderr.String())
	}
}
