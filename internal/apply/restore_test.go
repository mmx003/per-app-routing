package apply

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vishvananda/netlink"

	"per-app-routing/internal/config"
	"per-app-routing/internal/hooks"
	"per-app-routing/internal/marker"
	"per-app-routing/internal/nftmark"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/state"
)

const twoUsers = "groups:\n  a:\n    user: alice\n    exit: Office\n  b:\n    user: bob\n    exit: Office\n"

// reboot сбрасывает всё, что живёт до перезагрузки: ip rule, таблицы, nft, запущенные юниты, cgroup и флаги; файлы юнитов и ссылки остаются.
func (e *env) reboot() {
	f := e.f
	f.rules = nil
	f.routes = map[int][]netlink.Route{0: mainRoutes()}
	f.marks = map[string]nftmark.LoadedRule{}
	f.masq = nil
	f.ids = map[string]uint64{}
	f.flags = map[string]bool{}
	for k, s := range f.status {
		if !strings.HasPrefix(k, "sys/") {
			s.Active = false
			f.status[k] = s
		}
	}
}

func readFile(path string) ([]byte, error) {
	return os.ReadFile(path) // #nosec G304 -- временный каталог теста
}

func mustRestore(t *testing.T, e *env, uid *uint32, want int) {
	t.Helper()
	if code := e.restore(uid); code != want {
		t.Fatalf("код %d, want %d; stderr: %s; журнал %v", code, want, e.stderr.String(), e.f.log)
	}
}

func appliedAndRebooted(t *testing.T, cfg string) *env {
	t.Helper()
	e := newEnv(t, cfg)
	mustCode(t, e, 0)
	e.reboot()
	return e
}

func TestApplyInstallsHooksForEveryGroupOwner(t *testing.T) {
	e := newEnv(t, twoUsers)
	mustCode(t, e, 0)
	sys := e.paths.SystemDir
	for _, uid := range []uint32{1000, 1001} {
		got, err := readFile(filepath.Join(hooks.DropInDir(sys, uid), hooks.DropInName))
		if err != nil || string(got) != string(hooks.DropIn(e.exe, uid)) {
			t.Fatalf("drop-in uid %d: %q, %v", uid, got, err)
		}
	}
	for name, want := range map[string][]byte{hooks.ServiceName: hooks.Service(e.exe), hooks.TimerName: hooks.Timer()} {
		if got, err := readFile(filepath.Join(sys, name)); err != nil || string(got) != string(want) {
			t.Fatalf("%s: %q, %v", name, got, err)
		}
	}
	dp := filepath.Join(e.paths.DispatcherDir, hooks.DispatcherName)
	fi, err := os.Stat(dp)
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("скрипт NetworkManager: %v, %v", fi, err)
	}
	f := e.f
	if f.idx("ReloadSystem") < 0 || f.idx("SysEnable "+hooks.TimerName) < 0 || f.idx("SysStart "+hooks.TimerName) < 0 {
		t.Fatalf("таймер не включён или юниты не перечитаны: %v", f.log)
	}
	if f.idx("ReloadSystem") > f.idx("SysEnable "+hooks.TimerName) || f.last("ReloadSystem") < f.idx("SysEnable "+hooks.TimerName) || f.last("ReloadSystem") > f.idx("SysStart "+hooks.TimerName) {
		t.Fatalf("юниты не перечитаны до и после включения таймера: %v", f.log)
	}
	if n := f.count("ReloadSystem"); n != 2 {
		t.Fatalf("системный менеджер перечитан %d раз, want 2 (до включения таймера и вместе с ним): %v", n, f.log)
	}
	mustCode(t, e, 0)
	if len(f.log) != 0 {
		t.Fatalf("повторный apply тронул хуки: %v", f.log)
	}
}

func TestApplyDropsStaleDropInAndKeepsOthers(t *testing.T) {
	e := newEnv(t, twoUsers)
	mustCode(t, e, 0)
	e.setConfig(oneGroup)
	mustCode(t, e, 0)
	sys := e.paths.SystemDir
	if _, err := os.Stat(hooks.DropInDir(sys, 1001)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("drop-in снятого пользователя остался: %v", err)
	}
	if _, err := os.Stat(filepath.Join(hooks.DropInDir(sys, 1000), hooks.DropInName)); err != nil {
		t.Fatalf("drop-in оставшегося пользователя снят: %v", err)
	}
	if e.f.idx("ReloadSystem") < 0 {
		t.Fatalf("юниты не перечитаны после снятия drop-in: %v", e.f.log)
	}
}

func TestApplyRemovesAllHooksAfterLastGroup(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	removeAll(e)
	mustCode(t, e, 0)
	for _, p := range []string{
		filepath.Join(hooks.DropInDir(e.paths.SystemDir, 1000), hooks.DropInName),
		filepath.Join(e.paths.SystemDir, hooks.ServiceName), filepath.Join(e.paths.SystemDir, hooks.TimerName),
		filepath.Join(e.paths.DispatcherDir, hooks.DispatcherName),
	} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s остался: %v", p, err)
		}
	}
	f := e.f
	stop, dis, rl := f.idx("SysStop "+hooks.TimerName), f.idx("SysDisable "+hooks.TimerName), f.last("ReloadSystem")
	if stop < 0 || dis < 0 || rl < 0 || stop > rl || dis > rl {
		t.Fatalf("таймер не остановлен и выключен до перечитывания: %v", f.log)
	}
	mustCode(t, e, 0)
	if len(f.log) != 0 {
		t.Fatalf("повторный apply без групп что-то делает: %v", f.log)
	}
}

func TestApplyNeverTouchesForeignHookFiles(t *testing.T) {
	e := newEnv(t, oneGroup)
	drop := filepath.Join(hooks.DropInDir(e.paths.SystemDir, 1000), hooks.DropInName)
	disp := filepath.Join(e.paths.DispatcherDir, hooks.DispatcherName)
	for _, p := range []string{drop, disp} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { // #nosec G301 -- временный каталог теста
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("чужой\n"), 0o644); err != nil { // #nosec G306 -- временный каталог теста
			t.Fatal(err)
		}
	}
	mustCode(t, e, CodePartial)
	if !strings.Contains(e.stderr.String(), "чужой файл") {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
	removeAll(e)
	mustCode(t, e, 0)
	for _, p := range []string{drop, disp} {
		if b, err := readFile(p); err != nil || string(b) != "чужой\n" {
			t.Fatalf("%s тронут: %q, %v", p, b, err)
		}
	}
}

func TestApplyUntrustedBinaryWritesNoHooks(t *testing.T) {
	for name, set := range map[string]func(*env){
		"не доверяем":       func(e *env) { e.trustErr = errors.New("каталог доступен на запись не root") },
		"путь с пробелом":   func(e *env) { e.exe = "/opt/my pa/pa" },
		"путь не определён": func(e *env) { e.exeErr = errors.New("нет /proc") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, oneGroup)
			set(e)
			mustCode(t, e, CodePartial)
			if !strings.Contains(e.stderr.String(), "хуки не изменены") {
				t.Fatalf("stderr: %q", e.stderr.String())
			}
			if _, err := os.Stat(e.paths.SystemDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("хуки записаны для ненадёжного бинарника: %v", err)
			}
			if len(e.f.marks) != 1 {
				t.Fatal("группы не применены из-за хуков")
			}
		})
	}
}

func TestApplyWithoutDispatcherDirStillInstallsRest(t *testing.T) {
	e := newEnv(t, oneGroup)
	if err := os.Remove(e.paths.DispatcherDir); err != nil {
		t.Fatal(err)
	}
	mustCode(t, e, CodePartial)
	if !strings.Contains(e.stderr.String(), "хук NetworkManager не установлен") {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
	if _, err := os.Stat(filepath.Join(e.paths.SystemDir, hooks.TimerName)); err != nil {
		t.Fatalf("таймер не записан: %v", err)
	}
	if e.f.idx("SysStart "+hooks.TimerName) < 0 {
		t.Fatalf("таймер не запущен: %v", e.f.log)
	}
}

func TestApplySystemManagerFailureIsReported(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.fail["DialSystem"] = errors.New("нет шины")
	mustCode(t, e, CodePartial)
	if !strings.Contains(e.stderr.String(), "системный менеджер") || len(e.f.marks) != 1 {
		t.Fatalf("stderr %q, метки %v", e.stderr.String(), e.f.marks)
	}
}

func TestRestoreRebuildsFromSnapshotWithoutConfig(t *testing.T) {
	e := appliedAndRebooted(t, oneGroup)
	if err := os.Remove(e.paths.Config); err != nil {
		t.Fatal(err)
	}
	mustRestore(t, e, nil, 0)
	f := e.f
	if len(f.routes[1000]) != 4 || len(f.rules) != 4 || len(f.marks) != 1 || len(masqNames(f.masq)) != 1 {
		t.Fatalf("система не восстановлена: маршрутов %d, правил %d, меток %d, masq %v; журнал %v", len(f.routes[1000]), len(f.rules), len(f.marks), masqNames(f.masq), f.log)
	}
	if e.stderr.String() != "" {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
	prev := -1
	for _, o := range []struct{ what, prefix string }{
		{"prohibit", "RuleAdd 2 prio=1001 mark=0x1000 prohibit"}, {"страж", "SetMarks  guard=vpn"}, {"флаг", "FlagOpen vpn uid=1000"},
		{"запуск", "Start vpn.slice"}, {"метка", "SetMarks vpn"},
	} {
		i := at(t, f.idx(o.prefix), o.what)
		if i <= prev {
			t.Fatalf("%s (%d) раньше предыдущего шага (%d): %v", o.what, i, prev, f.log)
		}
		prev = i
	}
	mustRestore(t, e, nil, 0)
	if len(f.log) != 0 {
		t.Fatalf("повторное восстановление изменило систему: %v", f.log)
	}
}

func TestRestoreIgnoresConfigChangesSinceApply(t *testing.T) {
	e := appliedAndRebooted(t, oneGroup)
	e.setConfig("groups:\n  vpn:\n    user: alice\n    exit: Home\n  other:\n    user: alice\n    exit: Home\n")
	mustRestore(t, e, nil, 0)
	if e.f.idx("RouteAdd table=1000 0.0.0.0/0 dev=3") < 0 || e.f.idx("Start other.slice") >= 0 || e.f.idx("WriteUnit other") >= 0 {
		t.Fatalf("восстановление пошло по config.yaml, а не по снимку: %v", e.f.log)
	}
	if got := stateGroups(t, e); len(got) != 1 {
		t.Fatalf("restore изменил состояние: %v", got)
	}
}

func TestRestoreKeepsOtherUsersMarks(t *testing.T) {
	e := newEnv(t, twoUsers)
	mustCode(t, e, 0)
	bob := uint32(1001)
	delete(e.f.marks, "b")
	e.f.flags = map[string]bool{}
	s := e.f.status[uk(1001, "b.slice")]
	s.Active = false
	e.f.status[uk(1001, "b.slice")] = s
	delete(e.f.ids, SlicePath(config.Group{UID: 1001, Name: "b"}))
	mustRestore(t, e, &bob, 0)
	f := e.f
	if len(f.marks) != 2 || f.idx("SetMarks a,b") < 0 {
		t.Fatalf("метки %v, журнал %v", f.marks, f.log)
	}
	if f.idx("Start a.slice") >= 0 || f.idx("FlagOpen a ") >= 0 || f.idx("WriteUnit a") >= 0 {
		t.Fatalf("тронута группа другого пользователя: %v", f.log)
	}
	if f.idx("SetMarks  ") >= 0 && !strings.Contains(f.log[f.idx("SetMarks  ")], "guard=b") {
		t.Fatalf("правило группы другого пользователя снято: %v", f.log)
	}
}

func TestRestoreSkipsLoggedOutUserQuietly(t *testing.T) {
	e := appliedAndRebooted(t, oneGroup)
	e.f.running[1000] = false
	mustRestore(t, e, nil, 0)
	if e.stderr.String() != "" || e.stdout.String() != "" || e.f.idx("FlagOpen") >= 0 || e.f.idx("Start") >= 0 {
		t.Fatalf("stderr %q, stdout %q, журнал %v", e.stderr.String(), e.stdout.String(), e.f.log)
	}
}

func TestRestoreWithExitDownKeepsGroupClosedWithoutDefault(t *testing.T) {
	e := appliedAndRebooted(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{}
	mustRestore(t, e, nil, 0)
	if e.stderr.String() != "" {
		t.Fatalf("штатное состояние шумит: %q", e.stderr.String())
	}
	for _, r := range e.f.routes[1000] {
		if ones, _ := r.Dst.Mask.Size(); ones == 0 {
			t.Fatalf("default-маршрут при неактивном выходе: %v", r.Dst)
		}
	}
	if e.f.count("RuleAdd 2 prio=1001 mark=0x1000 prohibit") != 1 || len(e.f.marks) != 1 || len(e.f.masq) != 0 {
		t.Fatalf("strict-группа без выхода не закрыта: %v", e.f.log)
	}
}

func TestRestoreExitComesBackWithoutApply(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{}
	mustCode(t, e, 0)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn"}
	mustRestore(t, e, nil, 0)
	if e.f.idx("RouteAdd table=1000 0.0.0.0/0 dev=3") < 0 || len(e.f.masq) != 1 {
		t.Fatalf("после подъёма выхода таблица не собрана: %v", e.f.log)
	}
}

func TestRestoreWithoutSnapshotAsksForApply(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	st, err := state.Load(e.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	st.Applied = nil
	if err := state.Save(e.paths.StateDir, st); err != nil {
		t.Fatal(err)
	}
	e.reboot()
	mustRestore(t, e, nil, CodePartial)
	if !strings.Contains(e.stderr.String(), "выполните pa apply") || len(e.f.log) != 0 {
		t.Fatalf("stderr %q, журнал %v", e.stderr.String(), e.f.log)
	}
}

func TestRestoreOnEmptyStateDoesNothing(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustRestore(t, e, nil, 0)
	if len(e.f.log) != 0 || e.stderr.String() != "" {
		t.Fatalf("stderr %q, журнал %v", e.stderr.String(), e.f.log)
	}
}

func TestRestoreRefusesNonRoot(t *testing.T) {
	e := appliedAndRebooted(t, oneGroup)
	e.euid = 1000
	mustRestore(t, e, nil, CodeNotRoot)
	if !strings.Contains(e.stderr.String(), "pa restore: нужен root") || len(e.f.log) != 0 {
		t.Fatalf("stderr %q, журнал %v", e.stderr.String(), e.f.log)
	}
}

func TestRestoreGivesUpWhenLockStaysBusy(t *testing.T) {
	e := appliedAndRebooted(t, oneGroup)
	unlock, err := state.Lock(e.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	mustRestore(t, e, nil, CodePartial)
	if !strings.Contains(e.stderr.String(), "состояние") || len(e.f.log) != 0 {
		t.Fatalf("stderr %q, журнал %v", e.stderr.String(), e.f.log)
	}
	unlock()
	mustRestore(t, e, nil, 0)
	if len(e.f.marks) != 1 {
		t.Fatalf("после снятия блокировки не восстановлено: %v", e.f.log)
	}
}

func TestRestoreFailsClosedWhenGuardCannotBeLoaded(t *testing.T) {
	e := appliedAndRebooted(t, oneGroup)
	e.f.fail["SetMarks"] = errors.New("nft отказал")
	mustRestore(t, e, nil, CodePartial)
	if e.f.idx("FlagOpen") >= 0 || e.f.idx("Start") >= 0 || len(e.f.flags) != 0 {
		t.Fatalf("slice открыт без стража: %v", e.f.log)
	}
}

func TestRestoreDoesNotRestartRunningGroup(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	mustRestore(t, e, nil, 0)
	if len(e.f.log) != 0 {
		t.Fatalf("запущенная группа тронута: %v", e.f.log)
	}
}

func TestRestoreOutputPriorityForJournal(t *testing.T) {
	for _, journal := range []bool{true, false} {
		e := appliedAndRebooted(t, oneGroup)
		e.tweak = func(d *Deps) { d.Journal = journal }
		e.f.exitsErr = errors.New("шина недоступна")
		mustRestore(t, e, nil, CodePartial)
		for _, c := range []struct{ stream, level string }{{e.stdout.String(), "<5>"}, {e.stderr.String(), "<4>"}} {
			lines := strings.Split(strings.TrimSpace(c.stream), "\n")
			if c.stream == "" {
				t.Fatalf("journal=%v: пустой поток", journal)
			}
			for _, l := range lines {
				if strings.HasPrefix(l, c.level) != journal {
					t.Fatalf("journal=%v: строка %q", journal, l)
				}
			}
		}
	}
}

func TestRestoreRoundsFollowNetworkEvents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events int
		rounds int
	}{{"нет событий", 0, 1}, {"два события", 2, 3}, {"события без конца", 100, maxRestoreRounds}} {
		t.Run(tc.name, func(t *testing.T) {
			e := appliedAndRebooted(t, oneGroup)
			pending := pendingPath(e.paths)
			if err := os.MkdirAll(e.paths.RunDir, 0o755); err != nil { // #nosec G301 -- временный каталог теста
				t.Fatal(err)
			}
			left := tc.events
			e.tweak = func(d *Deps) {
				d.Exits = exitsFunc(func(ctx context.Context, names []string) (map[string]nm.Exit, error) {
					if left > 0 {
						left--
						if err := os.WriteFile(pending, nil, 0o644); err != nil { // #nosec G306 -- временный каталог теста
							t.Fatal(err)
						}
					}
					return e.f.Resolve(ctx, names)
				})
			}
			e.f.resolves = 0
			mustRestore(t, e, nil, 0)
			if e.f.resolves != tc.rounds {
				t.Fatalf("проходов %d, want %d", e.f.resolves, tc.rounds)
			}
		})
	}
}

type exitsFunc func(ctx context.Context, names []string) (map[string]nm.Exit, error)

func (f exitsFunc) Resolve(ctx context.Context, names []string) (map[string]nm.Exit, error) {
	return f(ctx, names)
}

func TestRestoreForUserIsSinglePass(t *testing.T) {
	e := appliedAndRebooted(t, oneGroup)
	if err := os.MkdirAll(e.paths.RunDir, 0o755); err != nil { // #nosec G301 -- временный каталог теста
		t.Fatal(err)
	}
	if err := os.WriteFile(pendingPath(e.paths), nil, 0o644); err != nil { // #nosec G306 -- временный каталог теста
		t.Fatal(err)
	}
	uid := uint32(1000)
	e.f.resolves = 0
	mustRestore(t, e, &uid, 0)
	if e.f.resolves != 1 {
		t.Fatalf("хук пользователя сделал %d проходов", e.f.resolves)
	}
}

func TestCloseDropsUserFlags(t *testing.T) {
	e := newEnv(t, twoUsers)
	mustCode(t, e, 0)
	if len(e.f.flags) != 2 {
		t.Fatalf("флаги %v", e.f.flags)
	}
	if code := Close(e.deps(), 1000); code != CodeOK {
		t.Fatalf("код %d", code)
	}
	if len(e.f.flags) != 1 || !e.f.flags[uk(1001, "b")] {
		t.Fatalf("флаги %v: сняты не только флаги пользователя 1000", e.f.flags)
	}
	e.f.fail["FlagClose"] = errors.New("диск")
	if code := Close(e.deps(), 1001); code != CodePartial || !strings.Contains(e.stderr.String(), "диск") {
		t.Fatalf("код %d, stderr %q", code, e.stderr.String())
	}
}

func TestTriggerQueuesRestoreServiceWithoutWaiting(t *testing.T) {
	e := newEnv(t, oneGroup)
	for _, action := range []string{"up", "down", "dhcp4-change", "vpn-up", "connectivity-change-x", ""} {
		e.f.log = nil
		_ = os.Remove(pendingPath(e.paths))
		if code := Trigger(context.Background(), e.deps(), e.paths, action); code != 0 {
			t.Fatalf("%q: код %d", action, code)
		}
		if _, err := os.Stat(pendingPath(e.paths)); err != nil {
			t.Fatalf("%q: признак события не поставлен: %v", action, err)
		}
		if !slices.Equal(e.f.log, []string{"SysEnqueue " + hooks.ServiceName}) {
			t.Fatalf("%q: журнал %v", action, e.f.log)
		}
	}
}

func TestTriggerIgnoresEventsThatDoNotChangeRoutes(t *testing.T) {
	e := newEnv(t, oneGroup)
	for _, action := range triggerIgnored {
		if code := Trigger(context.Background(), e.deps(), e.paths, action); code != 0 {
			t.Fatalf("%q: код %d", action, code)
		}
	}
	if _, err := os.Stat(pendingPath(e.paths)); !errors.Is(err, os.ErrNotExist) || len(e.f.log) != 0 {
		t.Fatalf("игнорируемое событие сработало: %v, %v", err, e.f.log)
	}
}

func TestTriggerNeverFailsNetworkManagerQueue(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.fail["DialSystem"] = errors.New("нет шины")
	if code := Trigger(context.Background(), e.deps(), e.paths, "up"); code != 0 || !strings.Contains(e.stderr.String(), "сверку сделает таймер") {
		t.Fatalf("Dial: код %d, stderr %q", code, e.stderr.String())
	}
	delete(e.f.fail, "DialSystem")
	e.stderr.Reset()
	e.f.fail["Enqueue"] = errors.New("отказ")
	if code := Trigger(context.Background(), e.deps(), e.paths, "up"); code != 0 || !strings.Contains(e.stderr.String(), "сверку сделает таймер") {
		t.Fatalf("Enqueue: код %d, stderr %q", code, e.stderr.String())
	}
	e.stderr.Reset()
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil { // #nosec G306 -- временный каталог теста
		t.Fatal(err)
	}
	e.paths.RunDir = filepath.Join(blocker, "run")
	if code := Trigger(context.Background(), e.deps(), e.paths, "up"); code != 0 || e.stderr.String() == "" {
		t.Fatalf("RunDir: код %d, stderr %q", code, e.stderr.String())
	}
}

// Запуск из хука ждёт блокировку, а не отказывает сразу, как ручной apply: блокировка отпущена посреди ожидания.
func TestRestoreWaitsForBusyLockAndThenRestores(t *testing.T) {
	e := appliedAndRebooted(t, oneGroup)
	unlock, err := state.Lock(e.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(300*time.Millisecond, unlock)
	defer timer.Stop()
	mustRestore(t, e, nil, 0)
	if len(e.f.marks) != 1 || e.f.idx("Start vpn.slice") < 0 {
		t.Fatalf("после ожидания блокировки система не восстановлена: %v", e.f.log)
	}
}

func TestApplyDoesNotWaitForBusyLock(t *testing.T) {
	e := newEnv(t, oneGroup)
	unlock, err := state.Lock(e.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	start := time.Now()
	mustCode(t, e, CodePartial)
	if time.Since(start) > 200*time.Millisecond || !strings.Contains(e.stderr.String(), state.ErrLocked.Error()) || len(e.f.log) != 0 {
		t.Fatalf("за %v, stderr %q, журнал %v", time.Since(start), e.stderr.String(), e.f.log)
	}
}

func TestApplyKeepsDropInOfFormerOwnerUntilItsUnitIsGone(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	e.setConfig("groups:\n  vpn:\n    user: bob\n    exit: Office\n")
	e.f.fail["Remove"] = errors.New("диск")
	mustCode(t, e, CodePartial)
	st, err := state.Load(e.paths.StateDir)
	if err != nil || len(st.Groups["vpn"].Former) != 1 || st.Groups["vpn"].Former[0].UID != 1000 {
		t.Fatalf("прежний владелец не в состоянии: %+v, %v", st.Groups["vpn"], err)
	}
	dropIn := func(uid uint32) string {
		return filepath.Join(hooks.DropInDir(e.paths.SystemDir, uid), hooks.DropInName)
	}
	for _, uid := range []uint32{1000, 1001} {
		if _, err := os.Stat(dropIn(uid)); err != nil {
			t.Fatalf("drop-in uid %d при недоснятой группе: %v", uid, err)
		}
	}
	delete(e.f.fail, "Remove")
	mustCode(t, e, 0)
	if _, err := os.Stat(dropIn(1000)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("drop-in прежнего владельца остался после снятия его юнита: %v", err)
	}
	if _, err := os.Stat(dropIn(1001)); err != nil {
		t.Fatalf("drop-in нового владельца: %v", err)
	}
}

func TestRestoreForUserNeverTouchesOtherUsersGroups(t *testing.T) {
	e := newEnv(t, twoUsers)
	mustCode(t, e, 0)
	e.reboot()
	e.f.dials = map[uint32]int{}
	bob := uint32(1001)
	mustRestore(t, e, &bob, 0)
	f := e.f
	if f.idx("Start b.slice") < 0 {
		t.Fatalf("группа пользователя не открыта: %v", f.log)
	}
	if f.dials[1000] != 0 {
		t.Fatalf("менеджер чужого пользователя открывали %d раз", f.dials[1000])
	}
	for _, p := range []string{"Start a.slice", "FlagOpen a ", "WriteUnit a", "SetMarks  guard=a", "SetMarks a"} {
		if f.idx(p) >= 0 {
			t.Fatalf("тронута группа другого пользователя (%s): %v", p, f.log)
		}
	}
}

func TestRestoreFollowsTheLatestAppliedConfig(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	e.setConfig("groups:\n  vpn:\n    user: alice\n    exit: Home\n")
	mustCode(t, e, 0)
	e.reboot()
	if err := os.Remove(e.paths.Config); err != nil {
		t.Fatal(err)
	}
	mustRestore(t, e, nil, 0)
	if e.f.idx("RouteAdd table=1000 0.0.0.0/0 dev=2") < 0 || e.f.idx("RouteAdd table=1000 0.0.0.0/0 dev=3") >= 0 {
		t.Fatalf("восстановлен не последний применённый конфиг (выход Home - устройство 2): %v", e.f.log)
	}
}

func TestRestoreNarrowsMasqueradeAfterExitDeviceChange(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "wlp"}
	mustRestore(t, e, nil, 0)
	if len(e.f.masq) != 1 || e.f.masq[0].Iface != "wlp" {
		t.Fatalf("masquerade после смены устройства выхода: %v", masqNames(e.f.masq))
	}
	mustRestore(t, e, nil, 0)
	if len(e.f.log) != 0 {
		t.Fatalf("сошедшаяся система изменена: %v", e.f.log)
	}
}

func foreignHook(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- временный каталог теста
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("чужой\n"), 0o644); err != nil { // #nosec G306 -- временный каталог теста
		t.Fatal(err)
	}
}

func TestApplyEnablesNoTimerOverForeignServiceOrTimer(t *testing.T) {
	for name, file := range map[string]string{"сервис": hooks.ServiceName, "таймер": hooks.TimerName} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, oneGroup)
			p := filepath.Join(e.paths.SystemDir, file)
			foreignHook(t, p)
			mustCode(t, e, CodePartial)
			if !strings.Contains(e.stderr.String(), p+": чужой файл") {
				t.Fatalf("stderr: %q", e.stderr.String())
			}
			if e.f.idx("SysEnable") >= 0 || e.f.idx("SysStart") >= 0 {
				t.Fatalf("таймер включён поверх чужого файла: %v", e.f.log)
			}
			if b, err := readFile(p); err != nil || string(b) != "чужой\n" {
				t.Fatalf("%s тронут: %q, %v", p, b, err)
			}
		})
	}
}

func TestApplyWithoutGroupsNeverStopsForeignTimer(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	timer := filepath.Join(e.paths.SystemDir, hooks.TimerName)
	if err := os.WriteFile(timer, []byte("чужой\n"), 0o644); err != nil { // #nosec G306 -- временный каталог теста
		t.Fatal(err)
	}
	removeAll(e)
	mustCode(t, e, 0)
	if e.f.idx("SysStop "+hooks.TimerName) >= 0 || e.f.idx("SysDisable "+hooks.TimerName) >= 0 {
		t.Fatalf("остановлен или выключен чужой таймер: %v", e.f.log)
	}
	if b, err := readFile(timer); err != nil || string(b) != "чужой\n" {
		t.Fatalf("чужой таймер тронут: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(e.paths.SystemDir, hooks.ServiceName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("свой сервис не снят: %v", err)
	}
}

func TestApplyReloadsSystemManagerWhenOnlyServiceOrTimerWasRewritten(t *testing.T) {
	for _, name := range []string{hooks.ServiceName, hooks.TimerName} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, oneGroup)
			mustCode(t, e, 0)
			p := filepath.Join(e.paths.SystemDir, name)
			if err := os.WriteFile(p, []byte(marker.Prefix+"старый текст\n"), 0o644); err != nil { // #nosec G306 -- временный каталог теста
				t.Fatal(err)
			}
			mustCode(t, e, 0)
			if e.f.idx("ReloadSystem") < 0 {
				t.Fatalf("юниты не перечитаны после перезаписи %s: %v", name, e.f.log)
			}
			if b, _ := readFile(p); len(b) == 0 || strings.Contains(string(b), "старый текст") {
				t.Fatalf("%s не переписан: %q", name, b)
			}
		})
	}
}

func TestApplyReloadsSystemManagerWhenItReportsNeedReload(t *testing.T) {
	for _, unit := range []string{hooks.TimerName, hooks.ServiceName, hooks.UserUnit(1000)} {
		t.Run(unit, func(t *testing.T) {
			e := newEnv(t, oneGroup)
			mustCode(t, e, 0)
			key := "sys/" + unit
			s := e.f.status[key]
			s.NeedReload = true
			e.f.status[key] = s
			mustCode(t, e, 0)
			if e.f.idx("ReloadSystem") < 0 {
				t.Fatalf("NeedReload у %s не привёл к перечитыванию: %v", unit, e.f.log)
			}
		})
	}
}
