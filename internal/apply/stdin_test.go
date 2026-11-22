package apply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"per-app-routing/internal/config"
	"per-app-routing/internal/state"
)

const newGroup = "groups:\n  vpn:\n    user: alice\n    exit: Office\n    lan: false\n"

func sumOf(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func (e *env) fromStdin(in io.Reader, expect string) int {
	e.t.Helper()
	e.stdout.Reset()
	e.stderr.Reset()
	e.f.log = nil
	return FromStdin(context.Background(), e.deps(), e.paths, in, expect)
}

func (e *env) readConfig() string {
	e.t.Helper()
	b, err := os.ReadFile(e.paths.Config) // #nosec G304 -- временный каталог теста
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

func (e *env) noState() {
	e.t.Helper()
	if _, err := os.Stat(e.paths.StateDir); !errors.Is(err, fs.ErrNotExist) {
		e.t.Fatalf("каталог состояния создан: %v", err)
	}
}

type tripwire struct{ t *testing.T }

func (w tripwire) Read([]byte) (int, error) {
	w.t.Helper()
	w.t.Fatal("stdin прочитан")
	return 0, io.EOF
}

func TestFromStdinNotRootIsCode4BeforeReadingStdin(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.euid = 1000
	if code := e.fromStdin(tripwire{t}, config.NoFile); code != CodeNotRoot {
		t.Fatalf("код %d, want %d", code, CodeNotRoot)
	}
	if !strings.Contains(e.stderr.String(), "нужен root") || len(e.f.log) != 0 || e.readConfig() != oneGroup {
		t.Fatalf("stderr %q, вызовы %v", e.stderr.String(), e.f.log)
	}
	e.noState()
}

func TestFromStdinEmptyOversizeAndInvalidConfigAreCode3WithoutTouchingSystem(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"пустой", "", "пустой"},
		{"больше 1 MiB", "groups:\n" + strings.Repeat("#", config.MaxSize), "размер больше"},
		{"неизвестное поле", "groups:\n  vpn:\n    user: alice\n    exit: Office\n    bogus: 1\n", "config.yaml:5"},
		{"нет пользователя", "groups:\n  vpn:\n    user: ghost\n    exit: Office\n", "ghost"},
	}
	for _, c := range cases {
		e := newEnv(t, oneGroup)
		if code := e.fromStdin(strings.NewReader(c.in), sumOf(oneGroup)); code != CodeConfig {
			t.Fatalf("%s: код %d, want 3", c.name, code)
		}
		if !strings.Contains(e.stderr.String(), c.want) {
			t.Errorf("%s: stderr %q, want %q", c.name, e.stderr.String(), c.want)
		}
		if e.readConfig() != oneGroup || len(e.f.log) != 0 {
			t.Errorf("%s: файл или система тронуты: %v", c.name, e.f.log)
		}
		e.noState()
	}
}

func TestFromStdinExpectMismatchIsCode3AndFileIsUntouched(t *testing.T) {
	e := newEnv(t, oneGroup)
	for _, expect := range []string{sumOf("другой файл"), config.NoFile} {
		if code := e.fromStdin(strings.NewReader(newGroup), expect); code != CodeConfig {
			t.Fatalf("expect %.8s: код %d, want 3", expect, code)
		}
		if !strings.Contains(e.stderr.String(), "конфиг изменён после чтения") || e.readConfig() != oneGroup || len(e.f.log) != 0 {
			t.Fatalf("expect %.8s: stderr %q файл %q", expect, e.stderr.String(), e.readConfig())
		}
	}
	if _, err := os.Stat(filepath.Join(e.paths.StateDir, "state.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("state.json создан при отказе: %v", err)
	}
	if err := os.Remove(e.paths.Config); err != nil {
		t.Fatal(err)
	}
	if code := e.fromStdin(strings.NewReader(newGroup), sumOf(oneGroup)); code != CodeConfig {
		t.Fatalf("файла нет, expect sha: код %d, want 3", code)
	}
	if _, err := os.Stat(e.paths.Config); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("файл создан при неверном expect: %v", err)
	}
}

func TestFromStdinRefusesSymlinkAndLooseModeAndKeepsFile(t *testing.T) {
	e := newEnv(t, oneGroup)
	target := filepath.Join(t.TempDir(), "real.yaml")
	if err := os.WriteFile(target, []byte(oneGroup), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(e.paths.Config); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, e.paths.Config); err != nil {
		t.Fatal(err)
	}
	if code := e.fromStdin(strings.NewReader(newGroup), sumOf(oneGroup)); code != CodeConfig {
		t.Fatalf("симлинк: код %d, want 3", code)
	}
	if fi, err := os.Lstat(e.paths.Config); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("симлинк заменён: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(target); string(b) != oneGroup { // #nosec G304 -- временный каталог теста
		t.Fatalf("цель симлинка перезаписана: %q", b)
	}

	e2 := newEnv(t, oneGroup)
	if err := os.Chmod(e2.paths.Config, 0o664); err != nil { // #nosec G302 -- файл конфига, доступный на запись группе, - предмет теста
		t.Fatal(err)
	}
	if code := e2.fromStdin(strings.NewReader(newGroup), sumOf(oneGroup)); code != CodeConfig || e2.readConfig() != oneGroup {
		t.Fatalf("права 0664: код %d, файл %q", code, e2.readConfig())
	}
}

func TestFromStdinHeldLockIsCode1AndFileIsUntouched(t *testing.T) {
	e := newEnv(t, oneGroup)
	unlock, err := state.Lock(e.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if code := e.fromStdin(strings.NewReader(newGroup), sumOf(oneGroup)); code != CodePartial {
		t.Fatalf("код %d, want 1", code)
	}
	if !strings.Contains(e.stderr.String(), "уже работает другой pa apply") || e.readConfig() != oneGroup || len(e.f.log) != 0 {
		t.Fatalf("stderr %q файл %q вызовы %v", e.stderr.String(), e.readConfig(), e.f.log)
	}
}

func TestFromStdinWritesNewFile0644InNewDir0755EvenUnderUmask077(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.paths.Config = filepath.Join(t.TempDir(), "per-app-routing", "config.yaml")
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	code := e.fromStdin(strings.NewReader(newGroup), config.NoFile)
	if code != CodeOK {
		t.Fatalf("код %d, stderr %q", code, e.stderr.String())
	}
	if e.readConfig() != newGroup {
		t.Fatalf("файл %q", e.readConfig())
	}
	if fi, err := os.Stat(e.paths.Config); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("права файла %v %v, want 0644", fi, err)
	}
	if fi, err := os.Stat(filepath.Dir(e.paths.Config)); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("права каталога %v %v, want 0755", fi, err)
	}
	if _, errs := config.Load(e.paths.Config, config.Options{OwnerUID: uint32(os.Geteuid()), Lookup: func(n string) (config.User, error) { return e.lookup(n) }}); len(errs) > 0 { // #nosec G115 -- uid процесса неотрицателен
		t.Fatalf("записанный файл не проходит Load: %v", errs)
	}
	if !strings.Contains(e.stdout.String(), "изменения:") || e.f.idx("SetMarks") < 0 {
		t.Fatalf("apply не выполнен: stdout %q журнал %v", e.stdout.String(), e.f.log)
	}
}

func TestFromStdinExistingDirIsNotChmodded(t *testing.T) {
	e := newEnv(t, oneGroup)
	dir := filepath.Dir(e.paths.Config)
	if err := os.Chmod(dir, 0o750); err != nil { // #nosec G302 -- каталог, ограничивающий чтение, - предмет теста
		t.Fatal(err)
	}
	if code := e.fromStdin(strings.NewReader(newGroup), strings.ToUpper(sumOf(oneGroup))); code != CodeOK {
		t.Fatalf("код %d (expect с заглавными hex), stderr %q", code, e.stderr.String())
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o750 {
		t.Fatalf("существующий каталог изменён: %v", fi.Mode().Perm())
	}
}

func TestFromStdinSameContentKeepsFileAndStillApplies(t *testing.T) {
	e := newEnv(t, oneGroup)
	past := time.Unix(1_600_000_000, 0)
	if err := os.Chtimes(e.paths.Config, past, past); err != nil {
		t.Fatal(err)
	}
	if code := e.fromStdin(strings.NewReader(oneGroup), sumOf(oneGroup)); code != CodeOK {
		t.Fatalf("код %d, stderr %q", code, e.stderr.String())
	}
	fi, err := os.Stat(e.paths.Config)
	if err != nil || !fi.ModTime().Equal(past) || fi.Mode().Perm() != 0o600 {
		t.Fatalf("файл переписан: %v %v", fi, err)
	}
	if e.f.idx("SetMarks") < 0 {
		t.Fatalf("apply не выполнен (сверка чинит дрейф): %v", e.f.log)
	}
}

func TestFromStdinFileStaysWhenApplyReturnsCode1(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exitsErr = errors.New("NetworkManager молчит")
	code := e.fromStdin(strings.NewReader(newGroup), sumOf(oneGroup))
	if code != CodePartial {
		t.Fatalf("код %d, want 1", code)
	}
	if e.readConfig() != newGroup {
		t.Fatalf("файл после кода 1: %q, want записанный", e.readConfig())
	}
}

func TestFromStdinConfigWriteFailureIsCode1KeepsFileAndSkipsApply(t *testing.T) {
	// каталога конфига нет, а его родителя тоже нет: Mkdir отказывает
	e := newEnv(t, oneGroup)
	e.paths.Config = filepath.Join(t.TempDir(), "нет", "per-app-routing", "config.yaml")
	if code := e.fromStdin(strings.NewReader(newGroup), config.NoFile); code != CodePartial {
		t.Fatalf("Mkdir: код %d, want 1", code)
	}
	if !strings.Contains(e.stderr.String(), "каталог конфига") || len(e.f.log) != 0 {
		t.Fatalf("Mkdir: stderr %q вызовы %v", e.stderr.String(), e.f.log)
	}
	if _, err := os.Stat(e.paths.Config); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("файл появился: %v", err)
	}

	// каталог есть, но запись в него не вышла: atomicfile.Write отказывает
	if os.Geteuid() == 0 {
		t.Skip("root пишет в каталог без права записи")
	}
	w := newEnv(t, oneGroup)
	dir := filepath.Join(filepath.Dir(w.paths.Config), "conf")
	if err := os.Mkdir(dir, 0o755); err != nil { // #nosec G301 -- временный каталог теста
		t.Fatal(err)
	}
	w.paths.Config = filepath.Join(dir, "config.yaml")
	w.setConfig(oneGroup)
	if err := os.Chmod(dir, 0o555); err != nil { // #nosec G302 -- каталог без записи - предмет теста
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o755) }() // #nosec G302 -- вернуть каталогу доступ для очистки
	if code := w.fromStdin(strings.NewReader(newGroup), sumOf(oneGroup)); code != CodePartial {
		t.Fatalf("запись: код %d, want 1", code)
	}
	if !strings.Contains(w.stderr.String(), "запись конфига") || len(w.f.log) != 0 {
		t.Fatalf("запись: stderr %q вызовы %v", w.stderr.String(), w.f.log)
	}
	if got := w.readConfig(); got != oneGroup {
		t.Fatalf("прежний файл изменён: %q", got)
	}
}

func TestFromStdinChmodOfNewConfigDirFailureIsCode1AndSkipsApply(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.paths.Config = filepath.Join(t.TempDir(), "per-app-routing", "config.yaml")
	prev := chmodDir
	chmodDir = func(string, os.FileMode) error { return syscall.EPERM }
	defer func() { chmodDir = prev }()
	if code := e.fromStdin(strings.NewReader(newGroup), config.NoFile); code != CodePartial {
		t.Fatalf("код %d, want 1", code)
	}
	if !strings.Contains(e.stderr.String(), "каталог конфига") || len(e.f.log) != 0 {
		t.Fatalf("stderr %q вызовы %v", e.stderr.String(), e.f.log)
	}
	if _, err := os.Stat(e.paths.Config); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("файл появился: %v", err)
	}
}

func TestFromStdinAppliesWithSameCodesAsRunOnSameConfig(t *testing.T) {
	a := newEnv(t, newGroup)
	want := a.run()
	b := newEnv(t, oneGroup)
	got := b.fromStdin(strings.NewReader(newGroup), sumOf(oneGroup))
	norm := func(e *env) string { return strings.ReplaceAll(e.stdout.String(), filepath.Dir(e.paths.Config), "TMP") }
	if got != want || norm(a) != norm(b) {
		t.Fatalf("код %d и вывод %q, want как у Run: %d %q", got, norm(b), want, norm(a))
	}
}
