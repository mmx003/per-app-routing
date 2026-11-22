package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"per-app-routing/internal/dropout"
)

const (
	dropUnit   = "app.slice/app-newlauncher-code-1234.scope"
	dropPrefix = "app-newlauncher-code-.scope"
)

func prefCfg(apps, prefixes string) string {
	return boundCfg(apps) + "    prefixes: " + prefixes + "\n"
}

// dropEnv - группа vpn с приложением code применена, пользователь alice вошёл (дерево cgroup есть, юнитов нет).
func dropEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, boundCfg("[code]"))
	mustCode(t, e, 0)
	e.f.cgroupLogin(1000)
	return e
}

func (e *env) memoryPath() string { return filepath.Join(e.paths.RunDir, dropout.MemoryFile) }

func countLines(s, sub string) int { return strings.Count(s, sub) }

const droppedLine = "приложение code группы vpn запущено вне группы: юнит app-newlauncher-code-1234.scope; в конфиг группы: prefixes: ['" + dropPrefix + "']"

func TestDropoutRestoreNamesUnitWithPrefixOnceAndNotifies(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	mustRestore(t, e, nil, 0)
	if !strings.Contains(e.stderr.String(), "пользователь alice: "+droppedLine) {
		t.Fatalf("строки о выпавшем нет: %q", e.stderr.String())
	}
	if len(e.f.transient) != 1 {
		t.Fatalf("уведомлений %d, want 1: %v", len(e.f.transient), e.f.log)
	}
	c := e.f.transient[0]
	if c.uid != 1000 || !strings.HasPrefix(c.name, "per-app-routing-notify-") || !strings.HasSuffix(c.name, ".service") {
		t.Fatalf("служба уведомления: %+v", c)
	}
	if c.argv[0] != busctlPath || !strings.Contains(strings.Join(c.argv, "\x00"), "prefixes: ['"+dropPrefix+"']") || !strings.Contains(strings.Join(c.argv, "\x00"), "code") {
		t.Fatalf("команда уведомления: %q", c.argv)
	}
	if _, err := os.Stat(e.memoryPath()); err != nil {
		t.Fatalf("память не записана: %v", err)
	}
	mustRestore(t, e, nil, 0)
	if e.stderr.Len() != 0 || len(e.f.transient) != 1 {
		t.Fatalf("о названном сказано снова: %q, уведомлений %d", e.stderr.String(), len(e.f.transient))
	}
}

func TestDropoutMemoryDroppedWhenUnitGoneAndNamedAgainAfterReturn(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	mustRestore(t, e, nil, 0)
	e.f.cgroupStop(1000, dropUnit)
	mustRestore(t, e, nil, 0)
	if b, _ := readFile(e.memoryPath()); strings.Contains(string(b), "app-newlauncher") {
		t.Fatalf("исчезнувший юнит остался в памяти: %s", b)
	}
	e.f.cgroupUnit(1000, dropUnit)
	mustRestore(t, e, nil, 0)
	if !strings.Contains(e.stderr.String(), droppedLine) || len(e.f.transient) != 2 {
		t.Fatalf("вернувшийся юнит не назван заново: %q, %v", e.stderr.String(), e.f.log)
	}
}

func TestDropoutIgnoresUnitsInsideOrCoveredOrNotComponent(t *testing.T) {
	e := newEnv(t, oneGroup+"    apps: [code]\n  other:\n    user: alice\n    exit: Home\n    apps: [firefox]\n")
	mustCode(t, e, 0)
	for _, rel := range []string{
		"vpn.slice/app-newlauncher-code-1.scope",       // в группе
		"other.slice/app-newlauncher-code-2.scope",     // в slice другой группы того же пользователя
		"app.slice/app-code-3.scope",                   // накрыт drop-in app-code-.scope.d
		"app.slice/app-code@abc.service",               // накрыт шаблоном app-code@.service.d
		"app.slice/app-vscode-4.scope",                 // code не целый компонент
		"app.slice/app-codec-5.scope",                  // то же
		"app.slice/app-gnome-code-6.scope",             // накрыт app-gnome-code-.scope.d
		"app.slice/app-newlauncher-others-7.scope",     // чужое приложение
		"session.slice/dbus.service",                   // не приложение
		"app.slice/app-newlauncher-code-9.scope.other", // не юнит
	} {
		e.f.cgroupUnit(1000, rel)
	}
	mustRestore(t, e, nil, 0)
	if e.stderr.Len() != 0 || len(e.f.transient) != 0 {
		t.Fatalf("названо лишнее: %q, %v", e.stderr.String(), e.f.log)
	}
}

func TestDropoutUntrustedDropInsGiveNoSet(t *testing.T) {
	for name, mutate := range map[string]func(e *env){
		"симлинк или чужой владелец": func(e *env) {
			for _, d := range e.f.dropDirs(1000) {
				e.f.dropErr[dk(1000, d)] = errors.New("симлинк")
			}
		},
		"без маркера": func(e *env) {
			for _, d := range e.f.dropDirs(1000) {
				e.f.dropins[dk(1000, d)] = []byte("[Scope]\nSlice=vpn.slice\n")
			}
		},
		"без Slice": func(e *env) {
			for _, d := range e.f.dropDirs(1000) {
				e.f.dropins[dk(1000, d)] = []byte("# per-app-routing: файл ведёт утилита\n[Scope]\nMemoryMax=1G\n")
			}
		},
		"чужая группа": func(e *env) {
			for _, d := range e.f.dropDirs(1000) {
				e.f.dropins[dk(1000, d)] = []byte("# per-app-routing: файл ведёт утилита\n[Scope]\nSlice=elsewhere.slice\n")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := dropEnv(t)
			mutate(e)
			e.f.cgroupUnit(1000, dropUnit)
			mustRestore(t, e, nil, 0)
			if e.stderr.Len() != 0 || len(e.f.transient) != 0 {
				t.Fatalf("недоверенный файл дал выпавшего: %q", e.stderr.String())
			}
		})
	}
}

func TestDropoutPrefixDerivation(t *testing.T) {
	for name, tc := range map[string]struct{ rel, unit, hint string }{
		"scope":            {"app.slice/app-newlauncher-code-1234.scope", "app-newlauncher-code-1234.scope", "prefixes: ['app-newlauncher-code-.scope']"},
		"служба-экземпляр": {"app.slice/app-new-code@abc.service", "app-new-code@abc.service", "prefixes: ['app-new-code@.service']"},
		"служба-дефис":     {"app.slice/app-new-code-77.service", "app-new-code-77.service", "prefixes: ['app-new-code-.service']"},
		"id в конце имени": {"app.slice/app-new-code.scope", "app-new-code.scope", noPrefixNote},
	} {
		t.Run(name, func(t *testing.T) {
			e := dropEnv(t)
			e.f.cgroupUnit(1000, tc.rel)
			mustRestore(t, e, nil, 0)
			want := fmt.Sprintf("юнит %s; в конфиг группы: %s", tc.unit, tc.hint)
			if !strings.Contains(e.stderr.String(), want) {
				t.Fatalf("stderr %q, want %q", e.stderr.String(), want)
			}
		})
	}
}

func manyDrops(e *env, n int) {
	for i := range n {
		e.f.cgroupUnit(1000, fmt.Sprintf("app.slice/app-n%02d-code-1.scope", i))
	}
}

func TestDropoutCeilingsOnLinesAndNotifications(t *testing.T) {
	e := dropEnv(t)
	manyDrops(e, 25)
	mustRestore(t, e, nil, 0)
	out := e.stderr.String()
	if n := countLines(out, "запущено вне группы"); n != maxDropLines-1 {
		t.Fatalf("поимённых строк %d, want %d", n, maxDropLines-1)
	}
	if n := strings.Count(strings.TrimSpace(out), "\n") + 1; n != maxDropLines || !strings.Contains(out, "и ещё 6 выпавших юнитов") {
		t.Fatalf("строк %d, want %d вместе со сводной: %q", n, maxDropLines, out)
	}
	if len(e.f.transient) != maxNotify || !strings.Contains(strings.Join(e.f.transient[maxNotify-1].argv, " "), "и ещё 17") {
		t.Fatalf("уведомлений %d: %v", len(e.f.transient), e.f.transient)
	}
	mustRestore(t, e, nil, 0)
	if n := countLines(e.stderr.String(), "запущено вне группы"); n != 6 || strings.Contains(e.stderr.String(), "и ещё") {
		t.Fatalf("неназванные не названы следующим проходом: %q", e.stderr.String())
	}
}

func TestDropoutNeverChangesCodeButReadFailureDoes(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	mustRestore(t, e, nil, 0)
	e.f.cgFail[dropout.CgroupDir(1000)+"/app.slice"] = errors.New("доступ")
	mustRestore(t, e, nil, CodePartial)
	if !strings.Contains(e.stderr.String(), "пользователь alice: чтение cgroup") {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
	if b, _ := readFile(e.memoryPath()); !strings.Contains(string(b), "app-newlauncher-code-1234.scope") {
		t.Fatalf("сбой чтения стёр память: %s", b)
	}
	delete(e.f.cgFail, dropout.CgroupDir(1000)+"/app.slice")
	mustRestore(t, e, nil, 0)
	if e.stderr.Len() != 0 || len(e.f.transient) != 1 {
		t.Fatalf("после сбоя названное названо снова: %q", e.stderr.String())
	}
}

func TestDropoutDropInListFailureIsReadFailure(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	e.f.fail["ListDropIns"] = errors.New("дом")
	mustRestore(t, e, nil, CodePartial)
	if !strings.Contains(e.stderr.String(), "drop-in приложений") || len(e.f.transient) != 0 {
		t.Fatalf("stderr %q", e.stderr.String())
	}
}

func TestDropoutSearchRunsBeforeLockAndNetwork(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	var namedBeforeLock bool
	e.tweak = func(d *Deps) {
		d.LockWait = func(context.Context, string) (func(), error) {
			namedBeforeLock = len(e.f.transient) == 1 && strings.Contains(e.stderr.String(), droppedLine)
			return nil, errors.New("занято")
		}
	}
	e.f.exitsErr = errors.New("нет шины")
	e.restore(nil)
	if !namedBeforeLock {
		t.Fatalf("выпавший не назван до блокировки состояния: %q, %v", e.stderr.String(), e.f.log)
	}
}

func TestDropoutNotSearchedOutsideFullRestore(t *testing.T) {
	uid := uint32(1000)
	for name, run := range map[string]func(e *env) int{
		"--uid":    func(e *env) int { return e.restore(&uid) },
		"без root": func(e *env) int { e.euid = 1000; return e.restore(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			e := dropEnv(t)
			e.f.cgroupUnit(1000, dropUnit)
			run(e)
			if strings.Contains(e.stderr.String(), "вне группы") || len(e.f.transient) != 0 {
				t.Fatalf("поиск запущен: %q", e.stderr.String())
			}
		})
	}
	t.Run("нет снимка", func(t *testing.T) {
		e := newEnv(t, boundCfg("[code]"))
		e.f.cgroupUnit(1000, dropUnit)
		e.restore(nil)
		if strings.Contains(e.stderr.String(), "вне группы") || len(e.f.transient) != 0 {
			t.Fatalf("поиск без снимка: %q", e.stderr.String())
		}
	})
}

func TestDropoutUserNotLoggedInIsNotAnError(t *testing.T) {
	e := newEnv(t, boundCfg("[code]"))
	mustCode(t, e, 0)
	mustRestore(t, e, nil, 0)
	if e.stderr.Len() != 0 {
		t.Fatalf("не вошёл, а строка есть: %q", e.stderr.String())
	}
}

func TestDropoutCutByDepthKeepsMemoryAndNamesFound(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	mustRestore(t, e, nil, 0)
	deep := "a.slice/b.slice/c.slice/d.slice/e.slice/f.slice/g.slice/h.slice/i.slice/app-deep-code-1.scope"
	e.f.cgroupUnit(1000, deep)
	mustRestore(t, e, nil, 0)
	if !strings.Contains(e.stderr.String(), "обход cgroup оборван") || strings.Contains(e.stderr.String(), "вне группы") {
		t.Fatalf("stderr %q", e.stderr.String())
	}
	if b, _ := readFile(e.memoryPath()); !strings.Contains(string(b), "app-newlauncher-code-1234.scope") {
		t.Fatalf("обрыв стёр память: %s", b)
	}
}

func TestDropoutCorruptMemoryIsEmptyAndWriteFailureIsReported(t *testing.T) {
	e := dropEnv(t)
	if err := os.MkdirAll(e.paths.RunDir, 0o755); err != nil { // #nosec G301 -- временный каталог теста
		t.Fatal(err)
	}
	if err := os.WriteFile(e.memoryPath(), []byte("{не json"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.f.cgroupUnit(1000, dropUnit)
	mustRestore(t, e, nil, 0)
	if !strings.Contains(e.stderr.String(), droppedLine) {
		t.Fatalf("повреждённая память не пуста: %q", e.stderr.String())
	}
	if b, _ := readFile(e.memoryPath()); !strings.Contains(string(b), "app-newlauncher-code-1234.scope") {
		t.Fatalf("память не перезаписана: %s", b)
	}
	e2 := dropEnv(t)
	if err := os.WriteFile(e2.paths.RunDir, []byte("файл вместо каталога"), 0o600); err != nil {
		t.Fatal(err)
	}
	e2.f.cgroupUnit(1000, dropUnit)
	e2.stdout.Reset()
	mustRestore(t, e2, nil, CodePartial)
	if !strings.Contains(e2.stderr.String(), "память сообщённого") || !strings.Contains(e2.stderr.String(), droppedLine) || len(e2.f.transient) != 1 {
		t.Fatalf("stderr %q", e2.stderr.String())
	}
}

func TestDropoutNotificationFailureIsLoggedAndUnitStaysNamed(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(e *env)
		code int
	}{
		"служба":   {func(e *env) { e.f.fail["RunTransient"] = errors.New("нет busctl") }, 0},
		"менеджер": {func(e *env) { e.f.dialErr[1000] = errors.New("шина закрыта") }, CodePartial},
	} {
		t.Run(name, func(t *testing.T) {
			e := dropEnv(t)
			tc.set(e)
			e.f.cgroupUnit(1000, dropUnit)
			mustRestore(t, e, nil, tc.code)
			if !strings.Contains(e.stderr.String(), droppedLine) || !strings.Contains(e.stderr.String(), "уведомление пользователю alice не отправлено") {
				t.Fatalf("stderr %q", e.stderr.String())
			}
			e.f.fail = map[string]error{}
			delete(e.f.dialErr, 1000)
			mustRestore(t, e, nil, 0)
			if e.stderr.Len() != 0 || len(e.f.transient) != 0 {
				t.Fatalf("юнит после сбоя уведомления назван снова: %q", e.stderr.String())
			}
		})
	}
}

func TestDropoutNotificationsGoToTheOwnerOfTheGroup(t *testing.T) {
	e := newEnv(t, twoUsers+"    apps: [code]\n")
	mustCode(t, e, 0)
	e.f.cgroupUnit(1001, dropUnit)
	mustRestore(t, e, nil, 0)
	if len(e.f.transient) != 1 || e.f.transient[0].uid != 1001 || !strings.Contains(e.stderr.String(), "пользователь bob: ") {
		t.Fatalf("%v; %q", e.f.transient, e.stderr.String())
	}
}

// Потолок уведомлений - на проход, а не на пользователя: три вместе с «и ещё N», первые по uid.
func TestDropoutNotificationCeilingIsPerPassAcrossUsers(t *testing.T) {
	cfg := "groups:\n  a:\n    user: alice\n    exit: Office\n    apps: [code]\n  b:\n    user: bob\n    exit: Office\n    apps: [code]\n"
	for name, tc := range map[string]struct {
		alice, bob int
		owners     []uint32
		rest       string
	}{
		"по три":     {3, 3, []uint32{1000, 1000, 1000}, "и ещё 4"},
		"один и три": {1, 3, []uint32{1000, 1001, 1001}, "и ещё 2"},
		"два и два":  {2, 2, []uint32{1000, 1000, 1001}, "и ещё 2"},
		"всего три":  {1, 2, []uint32{1000, 1001, 1001}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, cfg)
			mustCode(t, e, 0)
			for i := range tc.alice {
				e.f.cgroupUnit(1000, fmt.Sprintf("app.slice/app-n%d-code-1.scope", i))
			}
			for i := range tc.bob {
				e.f.cgroupUnit(1001, fmt.Sprintf("app.slice/app-n%d-code-1.scope", i))
			}
			mustRestore(t, e, nil, 0)
			var got []uint32
			for _, c := range e.f.transient {
				got = append(got, c.uid)
			}
			if !slices.Equal(got, tc.owners) {
				t.Fatalf("адресаты уведомлений %v, want %v", got, tc.owners)
			}
			last := strings.Join(e.f.transient[len(got)-1].argv, " ")
			if has := strings.Contains(last, "и ещё"); has != (tc.rest != "") || !strings.Contains(last, tc.rest) {
				t.Fatalf("последнее уведомление %q, want «%s»", last, tc.rest)
			}
			if n := countLines(e.stderr.String(), "запущено вне группы"); n != tc.alice+tc.bob {
				t.Fatalf("строк журнала %d, want %d", n, tc.alice+tc.bob)
			}
		})
	}
}

// Срок уведомлений - у каждого пользователя свой: молчащий менеджер первого не съедает срок второго.
func TestDropoutNotifyLimitIsPerUser(t *testing.T) {
	cfg := "groups:\n  a:\n    user: alice\n    exit: Office\n    apps: [code]\n  b:\n    user: bob\n    exit: Office\n    apps: [code]\n"
	old := notifyLimit
	notifyLimit = 20 * time.Millisecond
	t.Cleanup(func() { notifyLimit = old })
	e := newEnv(t, cfg)
	mustCode(t, e, 0)
	e.f.cgroupUnit(1000, dropUnit)
	e.f.cgroupUnit(1001, dropUnit)
	e.f.dialHangs[1000] = true
	mustRestore(t, e, nil, 0)
	if len(e.f.transient) != 1 || e.f.transient[0].uid != 1001 {
		t.Fatalf("уведомление второго пользователя не ушло: %v; %q", e.f.transient, e.stderr.String())
	}
	if !strings.Contains(e.stderr.String(), "уведомление пользователю alice не отправлено") || strings.Contains(e.stderr.String(), "уведомление пользователю bob не отправлено") {
		t.Fatalf("stderr %q", e.stderr.String())
	}
	e.f.dialHangs = map[uint32]bool{}
	mustRestore(t, e, nil, 0)
	if e.stderr.Len() != 0 || len(e.f.transient) != 1 {
		t.Fatalf("юниты после сбоя уведомления названы снова: %q", e.stderr.String())
	}
}

// hangingUsersEnv - два пользователя с новыми выпавшими и молчащими менеджерами.
func hangingUsersEnv(t *testing.T, limit, block time.Duration) *env {
	t.Helper()
	cfg := "groups:\n  a:\n    user: alice\n    exit: Office\n    apps: [code]\n  b:\n    user: bob\n    exit: Office\n    apps: [code]\n"
	oldLimit, oldBlock := notifyLimit, notifyBlockLimit
	notifyLimit, notifyBlockLimit = limit, block
	t.Cleanup(func() { notifyLimit, notifyBlockLimit = oldLimit, oldBlock })
	e := newEnv(t, cfg)
	mustCode(t, e, 0)
	for _, uid := range []uint32{1000, 1001} {
		e.f.cgroupUnit(uid, dropUnit)
		e.f.dialHangs[uid] = true
	}
	return e
}

// Блок уведомлений ограничен целиком: два молчащих менеджера не съедают 2×notifyLimit из общего срока restore, сверке сети и ожиданию блокировки остаётся срок.
func TestDropoutNotifyBlockIsCapped(t *testing.T) {
	e := hangingUsersEnv(t, 300*time.Millisecond, 350*time.Millisecond)
	parent, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	start := time.Now()
	if code := e.deps().restoreDropouts(parent, e.paths); code != 0 {
		t.Fatalf("код %d: %q", code, e.stderr.String())
	}
	if el := time.Since(start); el >= 550*time.Millisecond {
		t.Fatalf("блок уведомлений шёл %s при потолке 350ms", el)
	}
	if parent.Err() != nil {
		t.Fatalf("срок прохода истёк после блока уведомлений: %v", parent.Err())
	}
}

// Срок блока исчерпан - следующему пользователю уведомление не шлётся, журнал называет причину; юнит остаётся названным.
func TestDropoutNotifyBlockExhaustedSkipsNextUser(t *testing.T) {
	e := hangingUsersEnv(t, 300*time.Millisecond, 50*time.Millisecond)
	mustRestore(t, e, nil, 0)
	out := e.stderr.String()
	if !strings.Contains(out, "уведомление пользователю bob не отправлено: срок блока уведомлений 50ms исчерпан") || strings.Contains(out, "bob не отправлено: менеджер") {
		t.Fatalf("stderr %q", out)
	}
	// Строка, по которой оператор ищет причину в журнале, названа в config.md тем же текстом, значения подставлены местами «<логин>» и «<срок>».
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "03-architecture", "design", "config.md"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "уведомление пользователю <логин> не отправлено: срок блока уведомлений <срок> исчерпан"; !strings.Contains(string(doc), want) {
		t.Fatalf("config.md не называет строку журнала %q", want)
	}
	if countLines(out, "запущено вне группы") != 2 {
		t.Fatalf("выпавшие названы не оба: %q", out)
	}
	e.f.dialHangs = map[uint32]bool{}
	mustRestore(t, e, nil, 0)
	if len(e.f.transient) != 0 || e.stderr.Len() != 0 {
		t.Fatalf("юниты после сбоя уведомления названы снова: %q", e.stderr.String())
	}
}

// Без «--» busctl принимает срок «-1» за опцию (стенд: invalid option -- '1').
func TestNotifyArgvEndsOptionsBeforeCommand(t *testing.T) {
	argv := notifyArgv(notification{title: "заголовок", body: "тело"})
	end := slices.Index(argv, "--")
	if argv[0] != busctlPath || end < 0 || argv[end+1] != "call" {
		t.Fatalf("argv %q: «--» должен стоять сразу перед call", argv)
	}
	for _, a := range argv[end+1:] {
		if a != "-1" && strings.HasPrefix(a, "-") {
			t.Fatalf("после «--» аргумент %q", a)
		}
	}
	if argv[len(argv)-1] != "-1" || !slices.Contains(argv, "заголовок") || !slices.Contains(argv, "тело") {
		t.Fatalf("argv %q", argv)
	}
}

func TestDropoutJournalPrefixIsWarning(t *testing.T) {
	e := dropEnv(t)
	e.tweak = func(d *Deps) { d.Journal = true }
	e.f.cgroupUnit(1000, dropUnit)
	mustRestore(t, e, nil, 0)
	if !strings.Contains(e.stderr.String(), "<4>пользователь alice: "+droppedLine) {
		t.Fatalf("stderr %q", e.stderr.String())
	}
}

func TestDropoutApplyReportsEveryRunWithoutMemoryAndNotification(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	for range 2 {
		mustCode(t, e, 0)
		if !strings.Contains(e.stderr.String(), droppedLine) {
			t.Fatalf("apply не назвал выпавшего: %q", e.stderr.String())
		}
	}
	if len(e.f.transient) != 0 {
		t.Fatalf("apply шлёт уведомления: %v", e.f.log)
	}
	if _, err := os.Stat(e.memoryPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("apply пишет память: %v", err)
	}
}

func TestDropoutApplyReportsForHeldGroupToo(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	e.f.exitsErr = errors.New("нет шины")
	mustCode(t, e, CodePartial)
	if !strings.Contains(e.stderr.String(), droppedLine) {
		t.Fatalf("удержанная группа не названа: %q", e.stderr.String())
	}
}

func TestDropoutApplySkippedOnConfigErrorAndWithoutRoot(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	e.setConfig("groups: [")
	mustCode(t, e, CodeConfig)
	e.setConfig(boundCfg("[code]"))
	e.euid = 1000
	mustCode(t, e, CodeNotRoot)
	if strings.Contains(e.stderr.String(), "вне группы") {
		t.Fatalf("поиск без root: %q", e.stderr.String())
	}
}

func TestDropoutApplyCutByDepthIsOneWarningAndNamesFound(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	e.f.cgroupUnit(1000, "a.slice/b.slice/c.slice/d.slice/e.slice/f.slice/g.slice/h.slice/i.slice/app-deep-code-1.scope")
	mustCode(t, e, 0)
	out := e.stderr.String()
	if n := countLines(out, "обход cgroup оборван"); n != 1 {
		t.Fatalf("строк об обрыве %d, want 1: %q", n, out)
	}
	if !strings.Contains(out, droppedLine) {
		t.Fatalf("найденное до обрыва не названо: %q", out)
	}
}

func TestDropoutApplyReadFailureIsPartialAndJournaled(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	e.f.cgFail[dropout.CgroupDir(1000)+"/app.slice"] = errors.New("доступ")
	mustCode(t, e, CodePartial)
	if !strings.Contains(e.stderr.String(), "чтение cgroup") {
		t.Fatalf("stderr %q", e.stderr.String())
	}
}

func TestPrefixAddedByUserReturnsLaunchIntoGroup(t *testing.T) {
	e := dropEnv(t)
	e.f.cgroupUnit(1000, dropUnit)
	mustCode(t, e, 0)
	if !strings.Contains(e.stderr.String(), droppedLine) {
		t.Fatalf("до prefixes выпавший не назван: %q", e.stderr.String())
	}
	e.setConfig(prefCfg("[code]", "['"+dropPrefix+"']"))
	mustCode(t, e, 0)
	if _, ok := e.f.dropins[dk(1000, dropPrefix+".d")]; !ok {
		t.Fatalf("drop-in по префиксу не записан: %v", e.f.dropDirs(1000))
	}
	data := string(e.f.dropins[dk(1000, dropPrefix+".d")])
	if !strings.Contains(data, "[Scope]\nSlice=vpn.slice\n") {
		t.Fatalf("содержимое %q", data)
	}
	mustCode(t, e, 0)
	if strings.Contains(e.stderr.String(), "вне группы") {
		t.Fatalf("после prefixes юнит всё ещё выпавший: %q", e.stderr.String())
	}
	mustRestore(t, e, nil, 0)
	if strings.Contains(e.stderr.String(), "вне группы") {
		t.Fatalf("restore после prefixes: %q", e.stderr.String())
	}
}

func TestPrefixRemovedFromConfigUnbindsItsDirectory(t *testing.T) {
	e := newEnv(t, prefCfg("[code]", "['"+dropPrefix+"']"))
	mustCode(t, e, 0)
	if _, ok := e.f.dropins[dk(1000, dropPrefix+".d")]; !ok {
		t.Fatalf("не записан: %v", e.f.dropDirs(1000))
	}
	e.setConfig(boundCfg("[code]"))
	mustCode(t, e, 0)
	if _, ok := e.f.dropins[dk(1000, dropPrefix+".d")]; ok || e.f.count("RemoveDropIn") != 1 {
		t.Fatalf("каталог префикса остался: %v; %v", e.f.dropDirs(1000), e.f.log)
	}
	mustCode(t, e, 0)
	if e.f.idx("RemoveDropIn") >= 0 || e.f.idx("WriteDropIn") >= 0 {
		t.Fatalf("повтор что-то делает: %v", e.f.log)
	}
}

func TestPrefixWithoutIDOfGroupIsRejectedWithCodeOne(t *testing.T) {
	for name, cfg := range map[string]string{
		"чужое имя":       prefCfg("[code]", "['app-other-.scope']"),
		"группа без apps": oneGroup + "    prefixes: ['" + dropPrefix + "']\n",
		"gnome":           prefCfg("[code]", "['app-gnome-.scope']"),
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, cfg)
			mustCode(t, e, CodePartial)
			if !strings.Contains(e.stderr.String(), "префикс") || !strings.Contains(e.stderr.String(), "drop-in не записан") {
				t.Fatalf("stderr %q", e.stderr.String())
			}
			for _, d := range e.f.dropDirs(1000) {
				if strings.Contains(d, "other") || strings.Contains(d, "gnome-.scope.d") && d != "app-gnome-code-.scope.d" || strings.Contains(d, "newlauncher") {
					t.Fatalf("записан каталог отклонённого префикса: %v", e.f.dropDirs(1000))
				}
			}
		})
	}
}

func TestPrefixEqualToSetDirectoryChangesNothing(t *testing.T) {
	e := newEnv(t, prefCfg("[code]", "['app-code-.scope']"))
	mustCode(t, e, 0)
	if got, want := e.f.dropDirs(1000), idDirs("code"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("каталоги %v, want %v", got, want)
	}
}

func TestPrefixClaimedByOtherGroupIsConflict(t *testing.T) {
	cfg := oneGroup + "    apps: [code]\n    prefixes: ['app-code.x-.scope']\n  other:\n    user: alice\n    exit: Home\n    apps: [code.x]\n"
	e := newEnv(t, cfg)
	mustCode(t, e, CodePartial)
	if !strings.Contains(e.stderr.String(), "претендуют на один каталог drop-in через prefixes или apps") {
		t.Fatalf("stderr %q", e.stderr.String())
	}
	for _, d := range e.f.dropDirs(1000) {
		if d == "app-code.x-.scope.d" {
			t.Fatalf("конфликтный каталог записан: %v", e.f.dropDirs(1000))
		}
	}
}

func TestPrefixAfterFailedScanStillUsesOnlyAppsIDs(t *testing.T) {
	e := newEnv(t, prefCfg("[code]", "['"+dropPrefix+"']"))
	e.f.scanErrs = []error{errors.New("ярлыки нечитаемы")}
	mustCode(t, e, CodePartial)
	if _, ok := e.f.dropins[dk(1000, dropPrefix+".d")]; !ok {
		t.Fatalf("префикс по id из apps не записан при неудачном поиске ярлыков: %v", e.f.dropDirs(1000))
	}
}

func TestPrefixOfProtectedGroupKeepsFiles(t *testing.T) {
	e := newEnv(t, prefCfg("[code]", "['"+dropPrefix+"']"))
	mustCode(t, e, 0)
	e.setConfig(boundCfg("[code]"))
	e.f.exitsErr = errors.New("нет шины")
	mustCode(t, e, CodePartial)
	if _, ok := e.f.dropins[dk(1000, dropPrefix+".d")]; !ok || e.f.idx("RemoveDropIn") >= 0 {
		t.Fatalf("файл удержанной группы тронут: %v", e.f.log)
	}
}
