package hooks

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"per-app-routing/internal/marker"
	"per-app-routing/internal/userunit"
)

const exe = "/usr/local/bin/pa"

func TestDropInHasMarkerAndDashPlusExecsWithAbsolutePath(t *testing.T) {
	want := "# per-app-routing: drop-in user@1001.service; файл ведёт утилита\n[Service]\n" +
		"ExecStartPre=-+rm -rf -- /run/per-app-routing/open/1001\nExecStartPost=-+/usr/local/bin/pa restore --uid 1001\n"
	if got := string(DropIn(exe, 1001)); got != want {
		t.Fatalf("DropIn =\n%s\nwant\n%s", got, want)
	}
	if !IsOwn(DropIn(exe, 1)) {
		t.Fatal("drop-in без маркера")
	}
}

// Флаги прошлого экземпляра user@ снимает сам systemd командой rm, а не утилита: удалённый или недоступный бинарник (префикс "-" прячет сбой) не должен оставлять slice открытым по старому флагу.
func TestDropInClosesFlagsWithoutTheBinary(t *testing.T) {
	got := string(DropIn("/нет/такого/pa", 1001))
	pre, _, _ := strings.Cut(strings.SplitN(got, "ExecStartPre=", 2)[1], "\n")
	if pre != "-+rm -rf -- "+userunit.FlagUserDir(1001) {
		t.Fatalf("ExecStartPre = %q", pre)
	}
	if strings.Count(got, "/нет/такого/pa") != 1 || !strings.Contains(got, "ExecStartPost=-+/нет/такого/pa restore --uid 1001\n") {
		t.Fatalf("бинарник утилиты вне ExecStartPost:\n%s", got)
	}
	if !strings.Contains(got, "ExecStartPre=-+") || strings.Index(got, "ExecStartPre=") > strings.Index(got, "ExecStartPost=") {
		t.Fatalf("ExecStartPre без \"-\" и \"+\" или после ExecStartPost:\n%s", got)
	}
}

func TestDispatcherIsShortShellScriptWithoutIPNftSystemctl(t *testing.T) {
	got := string(Dispatcher(exe))
	want := "#!/bin/sh\n# per-app-routing: скрипт NetworkManager; файл ведёт утилита\nexec '/usr/local/bin/pa' restore --trigger \"$2\"\n"
	if got != want {
		t.Fatalf("Dispatcher =\n%s\nwant\n%s", got, want)
	}
	for _, bad := range []string{"ip ", "nft", "systemctl"} {
		if strings.Contains(got, bad) {
			t.Fatalf("в скрипте %q", bad)
		}
	}
	if !IsOwn(Dispatcher(exe)) {
		t.Fatal("маркер на второй строке после shebang не узнан")
	}
}

func TestTimerPeriodFitsThirtySecondsMeasure(t *testing.T) {
	got := string(Timer())
	for _, want := range []string{"OnBootSec=10s\n", "OnUnitActiveSec=15s\n", "AccuracySec=1s\n", "Unit=per-app-routing-restore.service\n", "WantedBy=timers.target\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("в таймере нет %q:\n%s", want, got)
		}
	}
	if !IsOwn(Timer()) {
		t.Fatal("таймер без маркера")
	}
}

func TestServiceIsOneshotQuietAndUnlimitedStarts(t *testing.T) {
	got := string(Service(exe))
	for _, want := range []string{"Type=oneshot\n", "ExecStart=/usr/local/bin/pa restore\n", "TimeoutStartSec=90\n", "LogLevelMax=notice\n", "[Unit]\nDescription=per-app-routing: restore groups\nStartLimitIntervalSec=0\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("в сервисе нет %q:\n%s", want, got)
		}
	}
	if !IsOwn(Service(exe)) {
		t.Fatal("сервис без маркера")
	}
}

func TestIsOwn(t *testing.T) {
	for in, want := range map[string]bool{
		"":                              false,
		"[Unit]\n":                      false,
		marker.Prefix + "x\n":           true,
		"#!/bin/sh\n" + marker.Prefix:   true,
		"#!/bin/sh\nexec x\n":           false,
		"\n" + marker.Prefix:            false,
		"#!/bin/sh\n":                   false,
		"#!/bin/sh\n\n" + marker.Prefix: false,
	} {
		if got := IsOwn([]byte(in)); got != want {
			t.Errorf("IsOwn(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestSafePath(t *testing.T) {
	for p, want := range map[string]bool{"/usr/local/bin/pa": true, "/opt/a+b-c_d.e/pa": true, "/usr/bin/p a": false, "/usr/bin/p'a": false, "pa": false, "/usr/$x": false, "": false, "/a\nb": false} {
		if SafePath(p) != want {
			t.Errorf("SafePath(%q) = %v", p, !want)
		}
	}
}

func TestPutWritesOnlyWhenDifferentAndKeepsForeign(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "f")
	body := []byte(marker.Prefix + "x\n")
	if ch, err := Put(p, body, 0o644); err != nil || !ch {
		t.Fatalf("первая запись: %v, %v", ch, err)
	}
	st1, _ := os.Stat(p)
	if ch, err := Put(p, body, 0o644); err != nil || ch {
		t.Fatalf("повторная запись: %v, %v, want без изменений", ch, err)
	}
	st2, _ := os.Stat(p)
	if !os.SameFile(st1, st2) {
		t.Fatal("файл переписан без изменений")
	}
	if ch, err := Put(p, []byte(marker.Prefix+"y\n"), 0o644); err != nil || !ch {
		t.Fatalf("другое содержимое: %v, %v", ch, err)
	}
	if ch, err := Put(p, []byte(marker.Prefix+"y\n"), 0o755); err != nil || !ch {
		t.Fatalf("другие права: %v, %v, want перезапись", ch, err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o755 {
		t.Fatalf("права %v", fi.Mode())
	}
}

func TestForeignFilesAreNeitherWrittenNorRemoved(t *testing.T) {
	dir := t.TempDir()
	foreign := filepath.Join(dir, "foreign")
	empty := filepath.Join(dir, "empty")
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "link")
	for p, b := range map[string]string{foreign: "[Service]\n", empty: "", target: marker.Prefix + "чужая цель\n"} {
		if err := os.WriteFile(p, []byte(b), 0o644); err != nil { // #nosec G306 -- временный каталог теста
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{foreign, empty, link} {
		before, _ := os.ReadFile(p) // #nosec G304 -- временный каталог теста
		if _, err := Put(p, []byte(marker.Prefix+"x\n"), 0o644); !errors.Is(err, ErrForeign) {
			t.Errorf("Put(%s) = %v, want ErrForeign", filepath.Base(p), err)
		}
		if _, err := Remove(p); !errors.Is(err, ErrForeign) {
			t.Errorf("Remove(%s) = %v, want ErrForeign", filepath.Base(p), err)
		}
		after, _ := os.ReadFile(p) // #nosec G304 -- временный каталог теста
		if string(before) != string(after) {
			t.Errorf("%s изменён", filepath.Base(p))
		}
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("симлинк заменён: %v, %v", fi, err)
	}
	if b, _ := os.ReadFile(target); string(b) != marker.Prefix+"чужая цель\n" { // #nosec G304 -- временный каталог теста
		t.Fatalf("цель симлинка изменена: %q", b)
	}
}

func TestRemoveDeletesOwnAndToleratesMissing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if ch, err := Remove(p); err != nil || ch {
		t.Fatalf("нет файла: %v, %v", ch, err)
	}
	if _, err := Put(p, []byte(marker.Prefix+"x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ch, err := Remove(p); err != nil || !ch {
		t.Fatalf("свой файл: %v, %v", ch, err)
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("файл остался")
	}
}

func TestRemoveEmptyDirKeepsNonEmpty(t *testing.T) {
	dir := t.TempDir()
	full, empty := filepath.Join(dir, "full"), filepath.Join(dir, "empty")
	for _, d := range []string{full, empty} {
		if err := os.Mkdir(d, 0o755); err != nil { // #nosec G301 -- временный каталог теста
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(full, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{full, empty, filepath.Join(dir, "нет")} {
		if err := RemoveEmptyDir(d); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
	}
	if _, err := os.Stat(full); err != nil {
		t.Fatal("непустой каталог снят")
	}
	if _, err := os.Stat(empty); err == nil {
		t.Fatal("пустой каталог остался")
	}
}

func uid32() uint32 { return uint32(os.Getuid()) } // #nosec G115 -- uid процесса умещается в uint32

func tree(t *testing.T) (top, bin string) {
	t.Helper()
	top = filepath.Join(t.TempDir(), "root")
	dir := filepath.Join(top, "usr", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- временный каталог теста
		t.Fatal(err)
	}
	bin = filepath.Join(dir, "pa")
	if err := os.WriteFile(bin, []byte("x"), 0o755); err != nil { // #nosec G306 -- временный каталог теста
		t.Fatal(err)
	}
	return top, bin
}

func noNoexec(string, *unix.Statfs_t) error { return nil }

func TestTrustAcceptsOwnedTreeAndRefusesEveryBreach(t *testing.T) {
	top, bin := tree(t)
	if err := trust(bin, uid32(), top, noNoexec); err != nil {
		t.Fatalf("дерево владельца без записи группе: %v", err)
	}
	if err := trust(bin, uid32()+1, top, noNoexec); err == nil || !strings.Contains(err.Error(), "владелец") {
		t.Fatalf("чужой владелец файла: %v", err)
	}
	dir := filepath.Dir(bin)
	for _, mode := range []os.FileMode{0o775, 0o757} {
		if err := os.Chmod(dir, mode); err != nil { // #nosec G302 -- временный каталог теста
			t.Fatal(err)
		}
		if err := trust(bin, uid32(), top, noNoexec); err == nil || !strings.Contains(err.Error(), dir) {
			t.Fatalf("каталог %v с записью: %v, want отказ с именем каталога", mode, err)
		}
	}
	if err := os.Chmod(dir, 0o755); err != nil { // #nosec G302 -- временный каталог теста
		t.Fatal(err)
	}
	if err := os.Chmod(top, 0o777); err != nil { // #nosec G302 -- временный каталог теста
		t.Fatal(err)
	}
	if err := trust(bin, uid32(), top, noNoexec); err == nil || !strings.Contains(err.Error(), top) {
		t.Fatalf("верхний каталог o+w: %v, want отказ", err)
	}
	if err := os.Chmod(top, 0o755); err != nil { // #nosec G302 -- временный каталог теста
		t.Fatal(err)
	}
	if err := os.Chmod(bin, 0o775); err != nil { // #nosec G302 -- временный каталог теста
		t.Fatal(err)
	}
	if err := trust(bin, uid32(), top, noNoexec); err == nil {
		t.Fatal("файл с записью группе принят")
	}
}

func TestTrustRefusesNoexecSymlinkAndUnsafePath(t *testing.T) {
	top, bin := tree(t)
	noexec := func(_ string, st *unix.Statfs_t) error { st.Flags = unix.ST_NOEXEC; return nil }
	if err := trust(bin, uid32(), top, noexec); err == nil || !strings.Contains(err.Error(), "noexec") {
		t.Fatalf("noexec: %v", err)
	}
	link := filepath.Join(filepath.Dir(bin), "pa-link")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	if err := trust(link, uid32(), top, noNoexec); err == nil {
		t.Fatal("симлинк принят: путь должен быть реальным")
	}
	spaced := filepath.Join(filepath.Dir(bin), "p a")
	if err := os.WriteFile(spaced, []byte("x"), 0o755); err != nil { // #nosec G306 -- временный каталог теста
		t.Fatal(err)
	}
	if err := trust(spaced, uid32(), top, noNoexec); err == nil {
		t.Fatal("путь с пробелом принят")
	}
	if err := trust("usr/bin/pa", uid32(), top, noNoexec); err == nil {
		t.Fatal("относительный путь принят")
	}
	if err := trust(filepath.Join(top, "нет"), uid32(), top, noNoexec); err == nil {
		t.Fatal("несуществующий файл принят")
	}
}

func TestTrustFromRealTmpIsRefused(t *testing.T) {
	_, bin := tree(t)
	if err := Trust(bin); err == nil {
		t.Fatal("бинарник во временном каталоге пользователя принят как доверенный")
	}
}

func TestExeIsRealPathWithoutSymlinks(t *testing.T) {
	p, err := Exe()
	if err != nil {
		t.Fatal(err)
	}
	if real, err := filepath.EvalSymlinks(p); err != nil || real != p {
		t.Fatalf("Exe = %q, реальный путь %q, %v", p, real, err)
	}
}
