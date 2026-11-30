package grouprun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"per-app-routing/internal/dropout"
	"per-app-routing/internal/userunit"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type fakeMgr struct {
	info      userunit.LoadInfo
	infoErr   error
	watchErr  error
	events    chan userunit.UnitEvent
	onWatch   func()
	watchCtx  context.Context
	watched   atomic.Int32
	closed    atomic.Int32
	loadCalls atomic.Int32
	block     bool
	*fakeCgroups
}

func (m *fakeMgr) LoadInfo(ctx context.Context, unit string) (userunit.LoadInfo, error) {
	m.loadCalls.Add(1)
	if m.block {
		<-ctx.Done()
		return userunit.LoadInfo{}, ctx.Err()
	}
	return m.info, m.infoErr
}

func (m *fakeMgr) Watch(ctx context.Context) (<-chan userunit.UnitEvent, error) {
	m.watched.Add(1)
	m.watchCtx = ctx
	if m.onWatch != nil {
		m.onWatch()
	}
	if m.watchErr != nil {
		return nil, m.watchErr
	}
	return m.events, nil
}

func (m *fakeMgr) Close() { m.closed.Add(1) }

type flagState struct{ err error }

// Пути cgroup - под менеджером пользователя теста: uid у раннера CI не 1000.
func selfCgroup(uid uint32) string  { return "/" + dropout.CgroupDir(uid) + "/app.slice/terminal.scope" }
func scopeCgroup(uid uint32) string { return "/" + dropout.CgroupDir(uid) + "/vpn.slice/run-r1.scope" }

// cgroupProc - /proc с настоящей cgroup у pa run (selfCgroup) и у его дочернего процесса: pid ребёнка заранее не известен; пустая - не читается.
type cgroupProc struct {
	fs.FS
	self    int
	uid     uint32
	childCg atomic.Value // string
}

func (p *cgroupProc) Open(name string) (fs.File, error) {
	if n, ok := strings.CutSuffix(name, "/cgroup"); ok {
		cg := selfCgroup(p.uid)
		if n != strconv.Itoa(p.self) {
			cg, _ = p.childCg.Load().(string)
		}
		if cg == "" {
			return nil, fs.ErrNotExist
		}
		return fstest.MapFS{name: {Data: []byte("0::" + cg + "\n")}}.Open(name)
	}
	return p.FS.Open(name)
}

// lifetimeMgr - менеджер, чьё соединение живёт, пока жив переданный Dial ctx (как у godbus: по его отмене соединение закрывается, каналы сигналов закрываются, вызовы падают).
type lifetimeMgr struct {
	*fakeMgr
	dead atomic.Bool
}

func (m *lifetimeMgr) ControlGroup(ctx context.Context, unit string) (string, error) {
	if m.dead.Load() {
		return "", errors.New("соединение закрыто")
	}
	return m.fakeMgr.ControlGroup(ctx, unit)
}

type env struct {
	t      *testing.T
	d      Deps
	out    *syncBuf
	errw   *syncBuf
	mgr    *fakeMgr
	w      *world
	home   string
	dials  atomic.Int32
	flag   atomic.Value // error
	flagN  atomic.Int32
	stub   string
	marker string // существует, если systemd-run был запущен
	cg     *cgroupProc
}

const stubScript = `#!/bin/sh
: > "$0.ran"
printf '%s\n' "$@" > "$0.args"
while [ "$1" != "--" ]; do shift; done
shift
exec "$@"
`

func writeScript(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil { // #nosec G306 -- исполняемый скрипт теста во временном каталоге
		t.Fatal(err)
	}
	return p
}

// newEnv - пользователь alice с группой vpn: файл slice утилиты в доме, менеджер загрузил его оттуда, флаг на месте, systemd-run - скрипт, исполняющий команду после --.
func newEnv(t *testing.T) *env {
	t.Helper()
	uid, gid := uint32(os.Getuid()), uint32(os.Getgid()) // #nosec G115 -- тест
	home := t.TempDir()
	if uid == 0 {
		uid, gid = 1000, 1000
		if err := os.Chown(home, 1000, 1000); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := userunit.WriteSlice(home, uid, gid, "vpn"); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, out: &syncBuf{}, errw: &syncBuf{}, home: home, w: newWorld()}
	e.w.uid = uid
	e.cg = &cgroupProc{FS: e.w.proc, self: selfPid, uid: uid}
	e.cg.childCg.Store(scopeCgroup(uid))
	e.stub = writeScript(t, "systemd-run", stubScript)
	e.marker = e.stub + ".ran"
	e.mgr = &fakeMgr{
		info:        userunit.LoadInfo{LoadState: "loaded", Fragment: filepath.Join(home, ".config/systemd/user/vpn.slice")},
		events:      make(chan userunit.UnitEvent, 8),
		fakeCgroups: e.w.mgr,
	}
	e.flag.Store(flagState{nil})
	e.d = Deps{
		UID: uid, Pid: selfPid, Stdout: e.out, Stderr: e.errw,
		Path: "/usr/bin:/bin", SystemdRun: e.stub, Proc: e.cg, Cgroup: e.w.cgroup,
		User: func(u uint32) (string, string, error) { return "alice", home, nil },
		Dial: func(ctx context.Context, u uint32) (Manager, error) {
			e.dials.Add(1)
			return e.mgr, nil
		},
		FlagErr: func(u uint32, g string) error {
			e.flagN.Add(1)
			return e.flag.Load().(flagState).err
		},
	}
	return e
}

func (e *env) run(args ...string) int { return Run(context.Background(), e.d, args) }

func (e *env) launched() bool {
	_, err := os.Stat(e.marker)
	return err == nil
}

func TestRunRefusalsComeInTheDocumentedOrder(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *env)
		args  []string
		want  string
		code  int
	}{
		{"sudo с командой", func(e *env) { e.d.UID = 0 }, []string{"vpn", "--", "true"}, "запускайте без sudo: группа - slice менеджера вашего пользователя", 2},
		{"sudo без аргументов", func(e *env) { e.d.UID = 0 }, nil, "запускайте без sudo", 2},
		{"sudo раньше разбора формы", func(e *env) { e.d.UID = 0 }, []string{"Не группа"}, "запускайте без sudo", 2},
		{"нет аргументов", nil, nil, "использование: pa run <группа> -- <команда> [аргументы…]", 2},
		{"только группа", nil, []string{"vpn"}, "использование:", 2},
		{"нет --", nil, []string{"vpn", "true"}, "использование:", 2},
		{"-- не вторым", nil, []string{"vpn", "x", "--", "true"}, "использование:", 2},
		{"нет команды", nil, []string{"vpn", "--"}, "использование:", 2},
		{"пустая команда", nil, []string{"vpn", "--", ""}, "использование:", 2},
		{"имя группы неверно", nil, []string{"Vpn", "--", "true"}, "использование:", 2},
		{"имя группы с дефисом", nil, []string{"v-pn", "--", "true"}, "использование:", 2},
		{"имя группы зарезервировано", nil, []string{"app", "--", "true"}, "использование:", 2},
		{"форма раньше группы: нет группы и неверная форма", func(e *env) { e.d.User = func(uint32) (string, string, error) { return "alice", t.TempDir(), nil } }, []string{"vpn"}, "использование:", 2},
		{"файла slice нет", func(e *env) { e.d.User = func(uint32) (string, string, error) { return "alice", e.homeWithout(), nil } }, []string{"vpn", "--", "true"}, "группы vpn у пользователя alice нет: выполните sudo pa apply", 2},
		{"slice без метки утилиты", func(e *env) { e.foreignSlice() }, []string{"vpn", "--", "true"}, "группы vpn у пользователя alice нет: выполните sudo pa apply", 2},
		{"другая группа есть, этой нет", nil, []string{"work", "--", "true"}, "группы work у пользователя alice нет", 2},
		{"менеджер не отвечает при подключении", func(e *env) {
			e.d.Dial = func(context.Context, uint32) (Manager, error) { return nil, userunit.ErrNotRunning }
		}, []string{"vpn", "--", "true"}, "менеджер пользователя не отвечает: менеджер пользователя не запущен", 2},
		{"менеджер не ответил на запрос юнита", func(e *env) { e.mgr.infoErr = context.DeadlineExceeded }, []string{"vpn", "--", "true"}, "менеджер пользователя не отвечает: context deadline exceeded", 2},
		{"менеджер не ответил, а флага нет: причина - менеджер", func(e *env) {
			e.mgr.infoErr = errors.New("нет шины")
			e.flag.Store(flagState{fs.ErrNotExist})
		}, []string{"vpn", "--", "true"}, "менеджер пользователя не отвечает: нет шины", 2},
		{"менеджер не загрузил юнит", func(e *env) { e.mgr.info = userunit.LoadInfo{LoadState: "not-found"} }, []string{"vpn", "--", "true"}, "группы vpn у пользователя alice нет", 2},
		{"менеджер загрузил юнит из другого файла", func(e *env) {
			e.mgr.info = userunit.LoadInfo{LoadState: "loaded", Fragment: "/usr/lib/systemd/user/vpn.slice"}
		}, []string{"vpn", "--", "true"}, "группы vpn у пользователя alice нет", 2},
		{"группы нет и флага нет: причина - нет группы", func(e *env) {
			e.mgr.info = userunit.LoadInfo{LoadState: "not-found"}
			e.flag.Store(flagState{fs.ErrNotExist})
		}, []string{"vpn", "--", "true"}, "группы vpn у пользователя alice нет", 2},
		{"группа закрыта", func(e *env) { e.flag.Store(flagState{fs.ErrNotExist}) }, []string{"vpn", "--", "true"},
			"группа vpn закрыта: выход не готов или восстановление не прошло; см. journalctl -u per-app-routing-restore", 2},
		{"флаг не прочитан", func(e *env) { e.flag.Store(flagState{fs.ErrPermission}) }, []string{"vpn", "--", "true"}, "группа vpn закрыта", 2},
		{"закрыта и команды нет: причина - закрыта", func(e *env) { e.flag.Store(flagState{fs.ErrNotExist}) }, []string{"vpn", "--", "no-such-command-xyz"}, "группа vpn закрыта", 2},
		{"команда не найдена", nil, []string{"vpn", "--", "no-such-command-xyz"}, "no-such-command-xyz: команда не найдена в PATH", 127},
		{"путь к команде не существует", nil, []string{"vpn", "--", "/no/such/dir/cmd"}, "нет такого файла", 127},
		{"команда не исполняется", func(e *env) { e.d.Path = "" }, []string{"vpn", "--", "/etc/passwd"}, "нет прав на исполнение", 126},
	}
	for _, c := range cases {
		e := newEnv(t)
		if c.setup != nil {
			c.setup(e)
		}
		code := e.run(c.args...)
		if code != c.code || !strings.Contains(e.errw.String(), c.want) {
			t.Errorf("%s: код %d (want %d), stderr %q, want %q", c.name, code, c.code, e.errw.String(), c.want)
		}
		if e.launched() {
			t.Errorf("%s: команда запущена при отказе", c.name)
		}
	}
}

// homeWithout - дом пользователя, где утилита не писала юнитов (владелец тот же).
func (e *env) homeWithout() string {
	e.t.Helper()
	h := e.t.TempDir()
	if os.Getuid() == 0 {
		if err := os.Chown(h, int(e.d.UID), int(e.d.UID)); err != nil { // #nosec G115 -- тест
			e.t.Fatal(err)
		}
	}
	return h
}

func (e *env) foreignSlice() {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.home, ".config/systemd/user/vpn.slice"), []byte("[Unit]\nDescription=чужой\n"), 0o644); err != nil { // #nosec G306 -- тест во временном каталоге
		e.t.Fatal(err)
	}
}

func TestRunRefusalsStopBeforeLaterSteps(t *testing.T) {
	e := newEnv(t)
	e.d.UID = 0
	e.run("vpn", "--", "true")
	if e.dials.Load() != 0 {
		t.Error("менеджер опрошен после отказа по sudo")
	}
	e = newEnv(t)
	e.run("vpn")
	if e.dials.Load() != 0 {
		t.Error("менеджер опрошен после отказа по форме вызова")
	}
	e = newEnv(t)
	e.foreignSlice()
	e.run("vpn", "--", "true")
	if e.dials.Load() != 0 || e.flagN.Load() != 0 {
		t.Error("менеджер и флаг опрошены после отказа: группы нет")
	}
	e = newEnv(t)
	e.flag.Store(flagState{fs.ErrNotExist})
	e.run("vpn", "--", "true")
	if e.mgr.watched.Load() != 0 {
		t.Error("слежение начато при закрытой группе")
	}
	if e.mgr.closed.Load() != 1 {
		t.Errorf("соединение закрыто %d раз", e.mgr.closed.Load())
	}
}

func TestRunManagerSilenceIsRefusedAfterTheLimit(t *testing.T) {
	old := managerTimeout
	managerTimeout = 100 * time.Millisecond
	defer func() { managerTimeout = old }()
	for name, setup := range map[string]func(e *env){
		"молчит при соединении": func(e *env) {
			e.d.Dial = func(ctx context.Context, _ uint32) (Manager, error) { <-ctx.Done(); return nil, ctx.Err() }
		},
		"молчит на запрос юнита": func(e *env) { e.mgr.block = true },
	} {
		e := newEnv(t)
		setup(e)
		t0 := time.Now()
		var code int
		select {
		case code = <-e.runAsync("vpn", "--", "true"):
		case <-time.After(3 * time.Second):
			t.Errorf("%s: pa run не отказал за срок менеджера", name)
			continue
		}
		if code != 2 || !strings.Contains(e.errw.String(), "менеджер пользователя не отвечает") || time.Since(t0) > 3*time.Second || e.launched() {
			t.Errorf("%s: код %d, %q, за %s", name, code, e.errw.String(), time.Since(t0))
		}
	}
}

func TestRunRefusesUserLookupFailure(t *testing.T) {
	e := newEnv(t)
	e.d.User = func(uint32) (string, string, error) { return "", "", errors.New("нет записи") }
	if code := e.run("vpn", "--", "true"); code != 2 || !strings.Contains(e.errw.String(), "нет записи") {
		t.Fatalf("код %d, %q", code, e.errw.String())
	}
}

func TestRunStartsCommandViaSystemdRunInGroupSliceWithoutShell(t *testing.T) {
	e := newEnv(t)
	code := e.run("vpn", "--", "printf", "%s|", "a b", "$HOME", "*", ";", "rm")
	if code != 0 {
		t.Fatalf("код %d, stderr %q", code, e.errw.String())
	}
	if got := e.out.String(); got != "a b|$HOME|*|;|rm|" {
		t.Errorf("аргументы переданы не как есть: %q", got)
	}
	args, err := os.ReadFile(e.stub + ".args")
	if err != nil {
		t.Fatal(err)
	}
	want := "--user\n--scope\n--quiet\n--slice=vpn.slice\n--\nprintf\n%s|\na b\n$HOME\n*\n;\nrm\n"
	if string(args) != want {
		t.Errorf("argv systemd-run:\n%q\nwant\n%q", args, want)
	}
	if e.errw.String() != "" {
		t.Errorf("лишнее в stderr: %q", e.errw.String())
	}
}

func TestRunPassesStdinThrough(t *testing.T) {
	e := newEnv(t)
	e.d.Stdin = strings.NewReader("ping\n")
	if code := e.run("vpn", "--", "cat"); code != 0 || e.out.String() != "ping\n" {
		t.Fatalf("код %d, stdout %q", code, e.out.String())
	}
}

func TestRunReturnsCommandExitCode(t *testing.T) {
	for _, want := range []int{0, 1, 7, 255} {
		e := newEnv(t)
		if code := e.run("vpn", "--", "sh", "-c", fmt.Sprintf("exit %d", want)); code != want {
			t.Errorf("exit %d: код %d, stderr %q", want, code, e.errw.String())
		}
	}
}

func TestRunReturns128PlusSignalWhenCommandIsKilled(t *testing.T) {
	for sig, want := range map[string]int{"KILL": 137, "TERM": 143, "SEGV": 139, "HUP": 129} {
		e := newEnv(t)
		if code := e.run("vpn", "--", "sh", "-c", "kill -"+sig+" $$"); code != want {
			t.Errorf("%s: код %d, want %d", sig, code, want)
		}
	}
}

func TestRunCommandDoesNotInheritIgnoredInterrupts(t *testing.T) {
	e := newEnv(t)
	if code := e.run("vpn", "--", "grep", "SigIgn", "/proc/self/status"); code != 0 {
		t.Fatalf("код %d", code)
	}
	var mask uint64
	if _, err := fmt.Sscanf(strings.Fields(e.out.String())[1], "%x", &mask); err != nil {
		t.Fatalf("%q: %v", e.out.String(), err)
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP} {
		if mask&(1<<(uint(sig)-1)) != 0 {
			t.Errorf("команда унаследовала игнорирование %v: SigIgn %x", sig, mask)
		}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("не дождались: %s", what)
}

// Без этого цикл заглушки переживает прерванный прогон.
const parentAlive = "kill -0 $PPID 2>/dev/null"

func untilFile(path string) string {
	return "echo ready; while [ ! -e " + path + " ] && " + parentAlive + "; do sleep 0.02; done"
}

// runAsync запускает Run и сообщает код в канал; команда печатает ready и ждёт сигнала.
func (e *env) runAsync(args ...string) <-chan int {
	res := make(chan int, 1)
	go func() { res <- e.run(args...) }()
	return res
}

func TestRunIgnoresInterruptAndQuitAndForwardsTermAndHup(t *testing.T) {
	for sig, want := range map[syscall.Signal]int{syscall.SIGTERM: 143, syscall.SIGHUP: 129} {
		e := newEnv(t)
		res := e.runAsync("vpn", "--", "sh", "-c", "echo ready; exec sleep 30")
		waitFor(t, "команда запущена", func() bool { return strings.Contains(e.out.String(), "ready") })
		for _, s := range []syscall.Signal{syscall.SIGINT, syscall.SIGQUIT} {
			if err := syscall.Kill(os.Getpid(), s); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case code := <-res:
			t.Fatalf("pa run завершился по SIGINT или SIGQUIT раньше команды: код %d", code)
		case <-time.After(300 * time.Millisecond):
		}
		if err := syscall.Kill(os.Getpid(), sig); err != nil {
			t.Fatal(err)
		}
		select {
		case code := <-res:
			if code != want {
				t.Errorf("%v: код %d, want %d (команда получила сигнал и умерла от него)", sig, code, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%v: pa run не завершился после завершения команды", sig)
		}
	}
}

func TestRunWaitsForCommandAfterSignalIsHandled(t *testing.T) {
	e := newEnv(t)
	// Команда перехватывает SIGTERM и выходит позже: pa run не завершается раньше неё и возвращает её код.
	res := e.runAsync("vpn", "--", "sh", "-c", "trap 'sleep 0.3; exit 5' TERM; echo ready; while "+parentAlive+"; do sleep 0.05; done")
	waitFor(t, "команда запущена", func() bool { return strings.Contains(e.out.String(), "ready") })
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-res:
		if code != 5 {
			t.Fatalf("код %d, want 5", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("не завершился")
	}
}

func TestRunLaunchFailureWithMissingFlagIsRefusalNotCommandCode(t *testing.T) {
	e := newEnv(t)
	e.d.SystemdRun = writeScript(t, "systemd-run", "#!/bin/sh\necho 'Failed to start transient scope unit: Assertion failed' >&2\nexit 1\n")
	e.cg.childCg.Store(selfCgroup(e.d.UID)) // scope не создан: процесс остался в cgroup pa run
	// Флаг был при проверке и пропал до запуска: slice не стартовал.
	e.d.FlagErr = func(uint32, string) error {
		if e.flagN.Add(1) == 1 {
			return nil
		}
		return fs.ErrNotExist
	}
	code := e.run("vpn", "--", "true")
	if code != 2 || !strings.Contains(e.errw.String(), "группа vpn закрыта") || !strings.Contains(e.errw.String(), "Assertion failed") {
		t.Fatalf("код %d, stderr %q", code, e.errw.String())
	}
}

// Группа закрылась во время работы команды (менеджер перезапущен и снял флаги, pa restore --close): команда уже в scope, её код 1 остаётся кодом команды.
func TestRunCommandExitOneAfterGroupClosedDuringRunStaysOne(t *testing.T) {
	flag := filepath.Join(t.TempDir(), "end")
	for name, run := range map[string]func(e *env) <-chan int{
		"команда выходит с 1 сама": func(e *env) <-chan int {
			res := e.runAsync("vpn", "--", "sh", "-c", untilFile(flag)+"; exit 1")
			waitFor(t, "команда запущена", func() bool { return strings.Contains(e.out.String(), "ready") })
			e.flag.Store(flagState{fs.ErrNotExist})
			if err := os.WriteFile(flag, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return res
		},
		"команда перехватила SIGTERM и вышла с 1": func(e *env) <-chan int {
			res := e.runAsync("vpn", "--", "sh", "-c", "trap 'exit 1' TERM; echo ready; while "+parentAlive+"; do sleep 0.02; done")
			waitFor(t, "команда запущена", func() bool { return strings.Contains(e.out.String(), "ready") })
			e.flag.Store(flagState{fs.ErrNotExist})
			if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			return res
		},
	} {
		_ = os.Remove(flag)
		e := newEnv(t)
		select {
		case code := <-run(e):
			if code != 1 || e.errw.String() != "" {
				t.Errorf("%s: код %d, stderr %q (want 1 без сообщения о закрытой группе)", name, code, e.errw.String())
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: не завершился", name)
		}
	}
}

// Cgroup процесса не прочитана: отказом код команды не подменяется.
func TestRunExitOneWithUnreadableCgroupStaysOne(t *testing.T) {
	e := newEnv(t)
	e.cg.childCg.Store("")
	e.d.FlagErr = func(uint32, string) error {
		if e.flagN.Add(1) == 1 {
			return nil
		}
		return fs.ErrNotExist
	}
	if code := e.run("vpn", "--", "false"); code != 1 || e.errw.String() != "" {
		t.Fatalf("код %d, stderr %q", code, e.errw.String())
	}
}

// Срок менеджера - на соединение и первый ответ; слежение после него продолжается, и поздний уход сообщается (godbus закрывает соединение с контекстом Dial).
func TestRunKeepsWatchingAfterManagerLimit(t *testing.T) {
	old := managerTimeout
	managerTimeout = 150 * time.Millisecond
	defer func() { managerTimeout = old }()
	e := newEnv(t)
	lm := &lifetimeMgr{fakeMgr: e.mgr}
	e.d.Dial = func(ctx context.Context, _ uint32) (Manager, error) {
		go func() {
			<-ctx.Done()
			lm.dead.Store(true)
			close(e.mgr.events)
		}()
		return lm, nil
	}
	const unit = "app-late-9.scope"
	e.w.proc_(5000, selfPid, "late")
	e.w.unit(unit, "app.slice/"+unit, 5000)
	flag := filepath.Join(t.TempDir(), "end")
	res := e.runAsync("vpn", "--", "sh", "-c", untilFile(flag))
	waitFor(t, "команда запущена", func() bool { return strings.Contains(e.out.String(), "ready") })
	time.Sleep(3 * managerTimeout)
	func() {
		defer func() {
			if recover() != nil {
				t.Fatalf("соединение закрыто по сроку менеджера: слежение прекращено; stderr %q", e.errw.String())
			}
		}()
		e.mgr.events <- userunit.UnitEvent{Name: unit, New: true}
	}()
	waitFor(t, "сообщение о позднем уходе", func() bool { return strings.Contains(e.errw.String(), "затем sudo pa apply") })
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := <-res; code != 0 {
		t.Fatalf("код %d", code)
	}
	if strings.Contains(e.errw.String(), "остановлено") || strings.Count(e.errw.String(), "\n") != 3 {
		t.Fatalf("stderr %q", e.errw.String())
	}
}

func TestRunCommandExitOneWithFlagInPlaceStaysOne(t *testing.T) {
	e := newEnv(t)
	if code := e.run("vpn", "--", "false"); code != 1 || e.errw.String() != "" {
		t.Fatalf("код %d, stderr %q", code, e.errw.String())
	}
}

func TestRunSystemdRunNotStartable(t *testing.T) {
	e := newEnv(t)
	e.d.SystemdRun = "/no/such/systemd-run"
	if code := e.run("vpn", "--", "true"); code != 2 || !strings.Contains(e.errw.String(), "systemd-run не запущен") {
		t.Fatalf("код %d, stderr %q", code, e.errw.String())
	}
	if e.mgr.closed.Load() != 1 {
		t.Error("соединение не закрыто")
	}
}

func TestRunSubscribesBeforeTheCommandStarts(t *testing.T) {
	e := newEnv(t)
	var ranBefore bool
	e.mgr.onWatch = func() { ranBefore = e.launched() }
	if code := e.run("vpn", "--", "true"); code != 0 {
		t.Fatalf("код %d", code)
	}
	if e.mgr.watched.Load() != 1 || ranBefore {
		t.Fatalf("подписок %d, команда уже запущена к подписке: %v", e.mgr.watched.Load(), ranBefore)
	}
}

func TestRunWatchFailureWarnsOnceAndCommandRunsInGroup(t *testing.T) {
	e := newEnv(t)
	e.mgr.watchErr = errors.New("нет шины")
	code := e.run("vpn", "--", "echo", "работает")
	if code != 0 || !e.launched() || e.out.String() != "работает\n" {
		t.Fatalf("код %d, запущена %v, stdout %q", code, e.launched(), e.out.String())
	}
	if n := strings.Count(e.errw.String(), "слежение за уходом процессов недоступно: нет шины"); n != 1 || strings.Count(e.errw.String(), "\n") != 1 {
		t.Fatalf("предупреждение должно быть одной строкой: %q", e.errw.String())
	}
}

func TestWatchSetupFailureOnTrackerWarnsOnceAndDoesNotSubscribe(t *testing.T) {
	e := newEnv(t)
	d := e.d
	d.UID++ // дом не этого пользователя: набор юнитов не прочитать
	r := &runner{d: d}
	<-r.startWatch(context.Background(), e.mgr, e.home, "vpn")
	if e.mgr.watched.Load() != 0 {
		t.Error("подписка при неготовом слежении")
	}
	if got := e.errw.String(); !strings.Contains(got, "слежение за уходом процессов недоступно: группы пользователя") || strings.Count(got, "\n") != 1 {
		t.Fatalf("stderr %q", got)
	}
}

func TestRunManagerRestartDuringCommandWarnsOnceAndCommandKeepsRunning(t *testing.T) {
	e := newEnv(t)
	res := e.runAsync("vpn", "--", "sh", "-c", "echo ready; sleep 0.6; echo done")
	waitFor(t, "команда запущена", func() bool { return strings.Contains(e.out.String(), "ready") })
	close(e.mgr.events) // соединение с менеджером закрыто: менеджер перезапущен
	waitFor(t, "предупреждение", func() bool {
		return strings.Contains(e.errw.String(), "слежение за уходом процессов остановлено")
	})
	select {
	case code := <-res:
		if code != 0 || !strings.Contains(e.out.String(), "done") {
			t.Fatalf("команда прервана: код %d, stdout %q", code, e.out.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("не завершился")
	}
	if n := strings.Count(e.errw.String(), "\n"); n != 1 {
		t.Fatalf("строк предупреждения %d: %q", n, e.errw.String())
	}
}

func TestRunNormalEndDoesNotWarnAboutStoppedWatch(t *testing.T) {
	e := newEnv(t)
	if code := e.run("vpn", "--", "true"); code != 0 || e.errw.String() != "" {
		t.Fatalf("код %d, stderr %q", code, e.errw.String())
	}
	if e.mgr.watchCtx.Err() == nil {
		t.Error("слежение не остановлено с концом команды")
	}
}

func TestRunReportsDepartureOnceWithConfigLine(t *testing.T) {
	e := newEnv(t)
	const unit = "app-com.google.Chrome-5000.scope"
	e.w.proc_(5000, selfPid, "chrome")
	e.w.unit(unit, "app.slice/"+unit, 5000)
	e.w.unit("app-x-1.scope", "vpn.slice/app-x-1.scope", 5000) // юнит в группе рядом: не сообщается
	flag := filepath.Join(t.TempDir(), "end")
	res := e.runAsync("vpn", "--", "sh", "-c", untilFile(flag))
	waitFor(t, "команда запущена", func() bool { return strings.Contains(e.out.String(), "ready") })
	e.mgr.events <- userunit.UnitEvent{Name: "app-x-1.scope", New: true}
	e.mgr.events <- userunit.UnitEvent{Name: unit, New: true}
	e.mgr.events <- userunit.UnitEvent{Name: unit}
	waitFor(t, "сообщение об уходе", func() bool { return strings.Contains(e.errw.String(), "затем sudo pa apply") })
	e.mgr.events <- userunit.UnitEvent{Name: unit}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := <-res; code != 0 {
		t.Fatalf("код %d", code)
	}
	want := "pa run: процесс команды ушёл из группы vpn в юнит " + unit + "\n" +
		"pa run: добавьте в группу vpn в конфиге: apps: ['com.google.Chrome']\n" +
		"pa run: затем sudo pa apply и перезапуск приложения\n"
	if e.errw.String() != want {
		t.Fatalf("stderr:\n%q\nwant\n%q", e.errw.String(), want)
	}
}

func TestRunSeesGroupsOfUserFromTheirSliceFiles(t *testing.T) {
	e := newEnv(t)
	uid, gid := e.d.UID, uint32(os.Getgid()) // #nosec G115 -- тест
	if _, err := userunit.WriteSlice(e.home, uid, gid, "work"); err != nil {
		t.Fatal(err)
	}
	tr, err := (&runner{d: e.d}).tracker(e.mgr, e.home, "vpn")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tr.Groups, ","); got != "vpn,work" {
		t.Fatalf("группы: %s", got)
	}
}

func TestLoadedFromAcceptsSymlinkedHome(t *testing.T) {
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "vpn.slice"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	loaded := func(frag string) userunit.LoadInfo { return userunit.LoadInfo{LoadState: "loaded", Fragment: frag} }
	if !loadedFrom(loaded(filepath.Join(real, "vpn.slice")), filepath.Join(link, "vpn.slice")) {
		t.Error("тот же файл через симлинк каталога не принят")
	}
	if !loadedFrom(loaded(filepath.Join(real, "./vpn.slice")), filepath.Join(real, "vpn.slice")) {
		t.Error("тот же путь не принят")
	}
	for name, info := range map[string]userunit.LoadInfo{
		"не loaded":      {LoadState: "masked", Fragment: filepath.Join(real, "vpn.slice")},
		"пустой путь":    loaded(""),
		"другой файл":    loaded(filepath.Join(real, "other.slice")),
		"нет файла":      loaded("/no/such/vpn.slice"),
		"юнит из /usr/…": loaded("/usr/lib/systemd/user/vpn.slice"),
	} {
		if loadedFrom(info, filepath.Join(link, "vpn.slice")) {
			t.Errorf("%s: принято", name)
		}
	}
}

func TestParseArgs(t *testing.T) {
	g, argv, ok := parseArgs([]string{"vpn", "--", "cmd", "--", "-x", "a b"})
	if !ok || g != "vpn" || strings.Join(argv, "|") != "cmd|--|-x|a b" {
		t.Fatalf("%q %q %v", g, argv, ok)
	}
	for _, bad := range [][]string{nil, {"vpn"}, {"vpn", "--"}, {"vpn", "cmd"}, {"vpn", "-", "cmd"}, {"vpn", "--", ""}, {"", "--", "c"}, {"a b", "--", "c"}} {
		if _, _, ok := parseArgs(bad); ok {
			t.Errorf("%q принят", bad)
		}
	}
}

func TestResolveCommand(t *testing.T) {
	dir1, dir2 := t.TempDir(), t.TempDir()
	script := func(dir, name string, mode os.FileMode, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), mode); err != nil { // #nosec G306 -- тест
			t.Fatal(err)
		}
	}
	script(dir1, "ok-script", 0o755, "#!/bin/sh\n")
	script(dir1, "noexec", 0o644, "#!/bin/sh\n")
	script(dir2, "noexec", 0o755, "#!/bin/sh\n")
	script(dir1, "onlynoexec", 0o644, "#!/bin/sh\n")
	script(dir1, "garbage", 0o755, "just text\n")
	script(dir1, "empty", 0o755, "")
	if err := os.Symlink("loop", filepath.Join(dir1, "loop")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir1, "isdir"), 0o750); err != nil {
		t.Fatal(err)
	}
	script(dir2, "isdir", 0o755, "#!/bin/sh\n")
	path := dir1 + ":" + dir2
	cases := []struct {
		name, cmd, path string
		code            int
	}{
		{"скрипт с #! в PATH", "ok-script", path, 0},
		{"бинарник ELF по PATH", "sh", "/usr/bin:/bin", 0},
		{"не найдена", "nothing-here", path, CodeNotFound},
		{"без прав в первом каталоге, исполняемая во втором", "noexec", path, 0},
		{"есть, но без прав", "onlynoexec", path, CodeCannotExec},
		{"каталог в PATH пропущен", "isdir", path, 0},
		{"только каталог с таким именем: как EACCES у execvp", "isdir", dir1, CodeCannotExec},
		{"заголовок неизвестного формата: execvp запустит оболочкой", "garbage", path, 0},
		{"пустой файл", "empty", path, 0},
		{"путь с / существует", filepath.Join(dir1, "ok-script"), "", 0},
		{"путь с / не существует", filepath.Join(dir1, "none"), path, CodeNotFound},
		{"путь с / - каталог", dir1, path, CodeCannotExec},
		{"путь с / без прав", filepath.Join(dir1, "noexec"), path, CodeCannotExec},
		{"путь с / идёт мимо PATH", "./ok-script", "", CodeNotFound},
		{"путь с / не читается: цикл симлинков", filepath.Join(dir1, "loop"), "", CodeCannotExec},
		{"PATH не задан: путь по умолчанию", "sh", "", 0},
	}
	for _, c := range cases {
		err := resolveCommand(c.cmd, c.path)
		got := 0
		var ee *execError
		if errors.As(err, &ee) {
			got = ee.Code
		} else if err != nil {
			t.Errorf("%s: ошибка не *execError: %v", c.name, err)
		}
		if got != c.code {
			t.Errorf("%s: код %d (%v), want %d", c.name, got, err, c.code)
		}
	}
}
