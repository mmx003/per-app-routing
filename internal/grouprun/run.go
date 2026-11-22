// Package grouprun - pa run: запуск команды в группе одной командой и слежение, не ушли ли её процессы в чужой юнит (ADR-0001, пп. 2, 13).
package grouprun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"per-app-routing/internal/config"
	"per-app-routing/internal/dropout"
	"per-app-routing/internal/userunit"
)

// CodeRefused - команда не запущена: отказ до запуска (код ошибки использования, как у pa).
const CodeRefused = 2

// managerTimeout - срок на соединение и первый ответ менеджера вместе, не срок жизни соединения: слежение держит его, пока работает команда; переменная ради теста.
var managerTimeout = 10 * time.Second

const usage = "использование: pa run <группа> -- <команда> [аргументы…]"

// Manager - менеджер systemd пользователя в части pa run; *userunit.Client.
type Manager interface {
	ControlGroups
	LoadInfo(ctx context.Context, unit string) (userunit.LoadInfo, error)
	Watch(ctx context.Context) (<-chan userunit.UnitEvent, error)
	Close()
}

// Deps - всё, что pa run берёт из системы; тесты подставляют своё.
type Deps struct {
	UID        uint32 // реальный uid
	Pid        int
	Stdin      io.Reader
	Stdout     io.Writer
	Stderr     io.Writer
	Path       string // PATH для поиска команды
	SystemdRun string // путь systemd-run
	Proc       fs.FS  // /proc
	Cgroup     fs.FS  // /sys/fs/cgroup
	User       func(uid uint32) (login, home string, err error)
	Dial       func(ctx context.Context, uid uint32) (Manager, error)
	// FlagErr - nil, если флаг «группа открыта» на месте; fs.ErrNotExist - флага нет.
	FlagErr func(uid uint32, group string) error
}

// runner - один запуск: сообщения идут в stderr построчно под замком (слежение пишет из своей горутины).
type runner struct {
	d  Deps
	mu sync.Mutex
}

func (r *runner) say(lines ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("pa run: " + l + "\n")
	}
	_, _ = io.WriteString(r.d.Stderr, b.String())
}

// Run выполняет pa run с аргументами после "run". Отказы до запуска - код 2, команда не запускается; дальше - код команды (128+N при сигнале).
func Run(ctx context.Context, d Deps, args []string) int {
	r := &runner{d: d}
	if d.UID == 0 {
		r.say("запускайте без sudo: группа - slice менеджера вашего пользователя")
		return CodeRefused
	}
	group, argv, ok := parseArgs(args)
	if !ok {
		r.say(usage)
		return CodeRefused
	}
	login, home, err := d.User(d.UID)
	if err != nil {
		r.say(fmt.Sprintf("пользователь uid %d: %v", d.UID, err))
		return CodeRefused
	}
	missing := fmt.Sprintf("группы %s у пользователя %s нет: выполните sudo pa apply", group, login)
	if present, err := userunit.CheckSlice(home, d.UID, group); err != nil || !present {
		if err != nil {
			missing += fmt.Sprintf(" (%v)", err)
		}
		r.say(missing)
		return CodeRefused
	}
	// Соединение живёт, пока жив mctx: Dial привязывает к нему соединение (godbus закрывает его с контекстом), поэтому срок менеджера - не контекст с таймаутом, а таймер, который отменяет mctx только до первого ответа.
	mctx, mcancel := context.WithCancel(ctx)
	defer mcancel()
	mgr, info, err := r.connect(mctx, mcancel, userunit.UnitName(group))
	if err != nil {
		r.say(fmt.Sprintf("менеджер пользователя не отвечает: %v", err))
		return CodeRefused
	}
	defer mgr.Close()
	if !loadedFrom(info, filepath.Join(home, ".config", "systemd", "user", userunit.UnitName(group))) {
		r.say(missing)
		return CodeRefused
	}
	if err := d.FlagErr(d.UID, group); err != nil {
		r.say(closedMessage(group, err))
		return CodeRefused
	}
	if err := resolveCommand(argv[0], d.Path); err != nil {
		var ee *execError
		errors.As(err, &ee)
		r.say(ee.Msg)
		return ee.Code
	}
	return r.launch(ctx, mgr, home, group, argv)
}

// connect соединяется с менеджером и получает ответ о юните за managerTimeout; по истечении срока отменяет mctx (соединение закрывается), после ответа срок снят и соединение живёт, пока жив mctx.
func (r *runner) connect(mctx context.Context, cancel context.CancelFunc, unit string) (Manager, userunit.LoadInfo, error) {
	var expired atomic.Bool
	timer := time.AfterFunc(managerTimeout, func() { expired.Store(true); cancel() })
	defer timer.Stop()
	fail := func(mgr Manager, err error) (Manager, userunit.LoadInfo, error) {
		if mgr != nil {
			mgr.Close()
		}
		if expired.Load() {
			err = fmt.Errorf("нет ответа за %s", managerTimeout)
		}
		return nil, userunit.LoadInfo{}, err
	}
	mgr, err := r.d.Dial(mctx, r.d.UID)
	if err != nil {
		return fail(nil, err)
	}
	info, err := mgr.LoadInfo(mctx, unit)
	if err != nil {
		return fail(mgr, err)
	}
	if !timer.Stop() {
		// Срок вышел вместе с ответом: mctx уже отменён, соединение закрыто.
		return fail(mgr, errors.New("срок вышел"))
	}
	return mgr, info, nil
}

func closedMessage(group string, err error) string {
	msg := fmt.Sprintf("группа %s закрыта: выход не готов или восстановление не прошло; см. journalctl -u per-app-routing-restore", group)
	if !errors.Is(err, fs.ErrNotExist) {
		msg += fmt.Sprintf(" (флаг группы: %v)", err)
	}
	return msg
}

// parseArgs: <группа> -- <команда> [аргументы…]; группа проходит проверку имени из конфига.
func parseArgs(args []string) (group string, argv []string, ok bool) {
	if len(args) < 3 || args[1] != "--" || args[2] == "" || config.CheckGroupName(args[0]) != nil {
		return "", nil, false
	}
	return args[0], args[2:], true
}

// loadedFrom - менеджер загрузил юнит из этого файла: тем же путём или через симлинки каталогов (дом может лежать за симлинком).
func loadedFrom(info userunit.LoadInfo, want string) bool {
	if info.LoadState != "loaded" || info.Fragment == "" {
		return false
	}
	if filepath.Clean(info.Fragment) == filepath.Clean(want) {
		return true
	}
	a, errA := filepath.EvalSymlinks(info.Fragment)
	b, errB := filepath.EvalSymlinks(want)
	return errA == nil && errB == nil && a == b
}

// launch запускает systemd-run потомком pa run: он помещает себя в scope внутри slice группы и исполняет команду, поэтому код команды не стартует вне группы; stdin, stdout, stderr и группа процессов - как у pa run.
func (r *runner) launch(ctx context.Context, mgr Manager, home, group string, argv []string) int {
	d := r.d
	cctx, cancel := context.WithCancel(ctx)
	watching := r.startWatch(cctx, mgr, home, group)

	// Перехват, а не игнорирование: SIG_IGN унаследовала бы команда, а SIGINT и SIGQUIT ей идут от терминала напрямую.
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)

	cmd := exec.Command(d.SystemdRun, slices.Concat([]string{ // #nosec G204 -- путь systemd-run из Deps, аргументы команды пользователя после --
		"--user", "--scope", "--quiet", "--slice=" + userunit.UnitName(group), "--",
	}, argv)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = d.Stdin, d.Stdout, d.Stderr
	if err := cmd.Start(); err != nil {
		cancel()
		<-watching
		r.say(fmt.Sprintf("systemd-run не запущен: %v", err))
		return CodeRefused
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-sigs:
				if s == syscall.SIGTERM || s == syscall.SIGHUP {
					_ = cmd.Process.Signal(s)
				}
			case <-done:
				return
			}
		}
	}()
	// Статус не забирается, пока не прочитана cgroup процесса: systemd-run, не создавший scope, остаётся в cgroup pa run, а исполнивший команду - в scope.
	notCreated := waitExited(cmd.Process.Pid) == nil && scopeNotCreated(d.Proc, d.Pid, cmd.Process.Pid)
	err := cmd.Wait()
	close(done)
	cancel()
	<-watching
	code := exitCode(cmd.ProcessState, err)
	if code == 1 && notCreated && errors.Is(d.FlagErr(d.UID, group), fs.ErrNotExist) {
		// systemd-run отвечает 1 и когда команда не стартовала: менеджер не запустил slice без флага (AssertPathExists); причину он уже напечатал.
		r.say(closedMessage(group, fs.ErrNotExist))
		return CodeRefused
	}
	return code
}

// exitCode: код команды; убита сигналом - 128+номер, как у оболочки.
func exitCode(ps *os.ProcessState, err error) int {
	if ps == nil {
		return CodeRefused
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	if err != nil && ps.ExitCode() < 0 {
		return CodeRefused
	}
	return ps.ExitCode()
}

// startWatch подписывается на сигналы менеджера до запуска команды и следит, пока не отменён ctx; канал результата закрывается, когда слежение закончено. Подписка не удалась или менеджер пропал - одна строка предупреждения, команда работает дальше (слежение - видимость, не защита).
func (r *runner) startWatch(ctx context.Context, mgr Manager, home, group string) <-chan struct{} {
	done := make(chan struct{})
	tr, err := r.tracker(mgr, home, group)
	var events <-chan userunit.UnitEvent
	if err == nil {
		events, err = mgr.Watch(ctx)
	}
	if err != nil {
		r.say(fmt.Sprintf("слежение за уходом процессов недоступно: %v; команда работает в группе", err))
		close(done)
		return done
	}
	go func() {
		defer close(done)
		for {
			select {
			case ev, ok := <-events:
				if !ok {
					if ctx.Err() == nil {
						r.say("слежение за уходом процессов остановлено: менеджер пользователя перезапущен или недоступен; команда работает в группе")
					}
					return
				}
				if dep, found := tr.Check(ctx, ev.Name); found {
					r.say(dep.Lines(group)...)
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	return done
}

// tracker собирает данные решения: группы пользователя по файлам slice утилиты и набор drop-in своей группы (тот же, что у поиска выпавших).
func (r *runner) tracker(mgr Manager, home, group string) (*Tracker, error) {
	d := r.d
	slices_, err := userunit.ListSlices(home, d.UID)
	if err != nil {
		return nil, fmt.Errorf("группы пользователя: %w", err)
	}
	dropIns, err := userunit.ListDropIns(home, d.UID)
	if err != nil {
		return nil, fmt.Errorf("drop-in приложений: %w", err)
	}
	groups := []string{group}
	for _, g := range slices_ {
		if config.CheckGroupName(g) == nil && !slices.Contains(groups, g) {
			groups = append(groups, g)
		}
	}
	return &Tracker{
		Group: group, UID: d.UID, Self: d.Pid, Groups: groups,
		Set:  dropout.NewSet(dropIns, []string{group}),
		Proc: d.Proc, Cgroup: d.Cgroup, Mgr: mgr,
	}, nil
}
