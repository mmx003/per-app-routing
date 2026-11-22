package userunit

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	sd "github.com/coreos/go-systemd/v22/dbus"
	godbus "github.com/godbus/dbus/v5"

	"per-app-routing/internal/marker"
)

func ids() (uint32, uint32) { return uint32(os.Getuid()), uint32(os.Getgid()) } // #nosec G115 -- тест во временном каталоге

func TestSliceUnitContent(t *testing.T) {
	want := "# per-app-routing: slice группы vpn; файл ведёт утилита\n" +
		"[Unit]\nDescription=per-app-routing group vpn\nRefuseManualStop=yes\nAssertPathExists=/run/per-app-routing/open/1000/vpn\n[Install]\nWantedBy=default.target\n"
	if got := string(SliceUnit("vpn", 1000)); got != want {
		t.Fatalf("SliceUnit =\n%s\nwant\n%s", got, want)
	}
	if !marker.IsOwn(SliceUnit("x", 1)) {
		t.Fatal("IsOwn не отличает свой файл")
	}
}

func TestStatusFrom(t *testing.T) {
	if s := statusFrom(map[string]any{"UnitFileState": "enabled", "ActiveState": "active"}); !s.Enabled || !s.Active || s.NeedReload {
		t.Fatalf("%+v", s)
	}
	if !statusFrom(map[string]any{"NeedDaemonReload": true}).NeedReload {
		t.Fatal("NeedDaemonReload не прочитан")
	}
	for _, st := range []string{"", "disabled", "linked", "enabled-runtime"} {
		if statusFrom(map[string]any{"UnitFileState": st}).Enabled {
			t.Errorf("UnitFileState %q принят за enabled", st)
		}
	}
	if statusFrom(map[string]any{"ActiveState": "inactive"}).Active {
		t.Error("inactive принят за active")
	}
}

func TestWriteSliceCreatesDirsWithOwnerAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	changed, err := WriteSlice(home, uid, gid, "vpn")
	if err != nil || !changed {
		t.Fatalf("WriteSlice = %v, %v, want changed", changed, err)
	}
	dir := filepath.Join(home, ".config/systemd/user")
	got, err := os.ReadFile(filepath.Join(dir, "vpn.slice")) // #nosec G304 -- тест во временном каталоге
	if err != nil || string(got) != string(SliceUnit("vpn", uid)) {
		t.Fatalf("файл = %q, %v", got, err)
	}
	for _, p := range []string{".config", ".config/systemd", ".config/systemd/user", ".config/systemd/user/vpn.slice"} {
		fi, err := os.Stat(filepath.Join(home, p))
		if err != nil {
			t.Fatal(err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		if st.Uid != uid || st.Gid != gid {
			t.Errorf("%s: владелец %d:%d, want %d:%d", p, st.Uid, st.Gid, uid, gid)
		}
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "vpn.slice"), old, old); err != nil {
		t.Fatal(err)
	}
	changed, err = WriteSlice(home, uid, gid, "vpn")
	if err != nil || changed {
		t.Fatalf("повторная запись = %v, %v, want changed=false", changed, err)
	}
	fi, _ := os.Stat(filepath.Join(dir, "vpn.slice"))
	if !fi.ModTime().Equal(old.Truncate(time.Second)) && fi.ModTime().Sub(old).Abs() > time.Second {
		t.Fatalf("mtime изменился: %v, want %v", fi.ModTime(), old)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("в каталоге %v, want только юнит без временных файлов", ents)
	}
}

func TestWriteSliceRestoresEditedOwnFile(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if _, err := WriteSlice(home, uid, gid, "vpn"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".config/systemd/user/vpn.slice")
	edited := append([]byte("# per-app-routing: правка\n"), []byte("[Unit]\n")...)
	if err := os.WriteFile(path, edited, 0o644); err != nil { // #nosec G306 -- тест во временном каталоге
		t.Fatal(err)
	}
	if changed, err := WriteSlice(home, uid, gid, "vpn"); err != nil || !changed {
		t.Fatalf("WriteSlice = %v, %v, want восстановление", changed, err)
	}
}

func TestWriteSliceRefusesForeignFile(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config/systemd/user")
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- тест во временном каталоге
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vpn.slice"), []byte("[Unit]\nDescription=моё\n"), 0o644); err != nil { // #nosec G306 -- тест во временном каталоге
		t.Fatal(err)
	}
	uid, gid := ids()
	if _, err := WriteSlice(home, uid, gid, "vpn"); !errors.Is(err, ErrForeign) {
		t.Fatalf("err = %v, want ErrForeign", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "vpn.slice")); !strings.Contains(string(b), "моё") { // #nosec G304 -- тест во временном каталоге
		t.Fatalf("чужой файл перезаписан: %q", b)
	}
	if _, err := RemoveSlice(home, uid, "vpn"); !errors.Is(err, ErrForeign) {
		t.Fatalf("RemoveSlice чужого файла: %v, want ErrForeign", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "vpn.slice")); err != nil {
		t.Fatalf("чужой файл удалён: %v", err)
	}
}

func TestWriteSliceRefusesSymlinkedConfig(t *testing.T) {
	home, target := t.TempDir(), t.TempDir()
	if err := os.Symlink(target, filepath.Join(home, ".config")); err != nil {
		t.Fatal(err)
	}
	uid, gid := ids()
	_, err := WriteSlice(home, uid, gid, "vpn")
	if !errors.Is(err, ErrSymlink) {
		t.Fatalf("err = %v, want ErrSymlink", err)
	}
	if ents, _ := os.ReadDir(target); len(ents) != 0 {
		t.Fatalf("по цели симлинка создано %v", ents)
	}
}

func TestWriteSliceRefusesRelativeSymlinkInsideHome(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "other/systemd/user"), 0o755); err != nil { // #nosec G301 -- тест во временном каталоге
		t.Fatal(err)
	}
	if err := os.Symlink("other", filepath.Join(home, ".config")); err != nil {
		t.Fatal(err)
	}
	uid, gid := ids()
	if _, err := WriteSlice(home, uid, gid, "vpn"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("err = %v, want ErrSymlink: симлинк внутри домашнего каталога тоже не проходим", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(home, "other/systemd/user")); len(ents) != 0 {
		t.Fatalf("по симлинку создано %v", ents)
	}
}

func TestWriteSliceRefusesSymlinkedUnitFile(t *testing.T) {
	home, victim := t.TempDir(), filepath.Join(t.TempDir(), "victim")
	dir := filepath.Join(home, ".config/systemd/user")
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- тест во временном каталоге
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("секрет"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "vpn.slice")); err != nil {
		t.Fatal(err)
	}
	uid, gid := ids()
	if _, err := WriteSlice(home, uid, gid, "vpn"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("err = %v, want ErrSymlink", err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "секрет" { // #nosec G304 -- тест во временном каталоге
		t.Fatalf("цель симлинка изменена: %q", b)
	}
}

func TestWriteSliceRefusesForeignHome(t *testing.T) {
	uid, gid := ids()
	if _, err := WriteSlice(t.TempDir(), uid+1, gid, "vpn"); err == nil || !strings.Contains(err.Error(), "принадлежит uid") {
		t.Fatalf("err = %v, want отказ: дом не принадлежит пользователю", err)
	}
}

func TestRemoveSlice(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if removed, err := RemoveSlice(home, uid, "vpn"); err != nil || removed {
		t.Fatalf("без каталога: %v, %v, want removed=false", removed, err)
	}
	if _, err := WriteSlice(home, uid, gid, "vpn"); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveSlice(home, uid, "vpn"); err != nil || !removed {
		t.Fatalf("RemoveSlice = %v, %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(home, ".config/systemd/user/vpn.slice")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("файл остался: %v", err)
	}
	if removed, err := RemoveSlice(home, uid, "vpn"); err != nil || removed {
		t.Fatalf("повторно: %v, %v, want removed=false", removed, err)
	}
}

func linkWants(t *testing.T, home, target string) string {
	t.Helper()
	wants := filepath.Join(home, ".config/systemd/user/default.target.wants")
	if err := os.MkdirAll(wants, 0o755); err != nil { // #nosec G301 -- тест во временном каталоге
		t.Fatal(err)
	}
	link := filepath.Join(wants, "vpn.slice")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}

func TestRemoveSliceRemovesWantsLinkEvenWithoutFile(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if _, err := WriteSlice(home, uid, gid, "vpn"); err != nil {
		t.Fatal(err)
	}
	unit := filepath.Join(home, ".config/systemd/user/vpn.slice")
	link := linkWants(t, home, unit)
	if err := os.Remove(unit); err != nil {
		t.Fatal(err)
	}
	if removed, err := RemoveSlice(home, uid, "vpn"); err != nil || !removed {
		t.Fatalf("RemoveSlice = %v, %v, want removed: ссылка без файла тоже снимается", removed, err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ссылка осталась: %v", err)
	}
	if removed, err := RemoveSlice(home, uid, "vpn"); err != nil || removed {
		t.Fatalf("повторно: %v, %v", removed, err)
	}
}

func TestRemoveSliceKeepsForeignWantsEntries(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if _, err := WriteSlice(home, uid, gid, "vpn"); err != nil {
		t.Fatal(err)
	}
	wants := filepath.Join(home, ".config/systemd/user/default.target.wants")
	if err := os.MkdirAll(wants, 0o755); err != nil { // #nosec G301 -- тест во временном каталоге
		t.Fatal(err)
	}
	regular := filepath.Join(wants, "vpn.slice")
	if err := os.WriteFile(regular, []byte("моё"), 0o644); err != nil { // #nosec G306 -- тест во временном каталоге
		t.Fatal(err)
	}
	if _, err := RemoveSlice(home, uid, "vpn"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(regular); err != nil {
		t.Fatalf("обычный файл пользователя в wants удалён: %v", err)
	}
	other := filepath.Join(wants, "other.slice")
	if err := os.Symlink(filepath.Join(home, "x/other.slice"), other); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveSlice(home, uid, "vpn"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(other); err != nil {
		t.Fatalf("ссылка другого юнита снята: %v", err)
	}
}

func TestRemoveSliceForeignFileKeepsLink(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config/systemd/user")
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- тест во временном каталоге
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vpn.slice"), []byte("[Unit]\n"), 0o644); err != nil { // #nosec G306 -- тест во временном каталоге
		t.Fatal(err)
	}
	link := linkWants(t, home, filepath.Join(dir, "vpn.slice"))
	uid, _ := ids()
	if _, err := RemoveSlice(home, uid, "vpn"); !errors.Is(err, ErrForeign) {
		t.Fatalf("err = %v, want ErrForeign", err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("ссылка на чужой юнит снята: %v", err)
	}
}

func TestCheckSlice(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if present, err := CheckSlice(home, uid, "vpn"); err != nil || present {
		t.Fatalf("без каталога: %v, %v", present, err)
	}
	if _, err := WriteSlice(home, uid, gid, "vpn"); err != nil {
		t.Fatal(err)
	}
	if present, err := CheckSlice(home, uid, "vpn"); err != nil || !present {
		t.Fatalf("свой файл: %v, %v", present, err)
	}
	if err := os.WriteFile(filepath.Join(home, ".config/systemd/user/vpn.slice"), []byte("[Unit]\n"), 0o644); err != nil { // #nosec G306 -- тест во временном каталоге
		t.Fatal(err)
	}
	if _, err := CheckSlice(home, uid, "vpn"); !errors.Is(err, ErrForeign) {
		t.Fatalf("чужой файл: %v, want ErrForeign", err)
	}
}

func TestOwnershipChangesGoThroughDescriptors(t *testing.T) {
	src, err := os.ReadFile("files.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "Fchownat") {
		t.Fatal("chown по имени: между созданием и chown имя можно подменить, владелец меняется через дескриптор")
	}
}

func TestDialWithoutSocketIsNotRunning(t *testing.T) {
	if _, err := Dial(t.Context(), t.TempDir(), 4242); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("err = %v, want ErrNotRunning", err)
	}
}

func listenUnix(t *testing.T, path string) net.Listener {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func TestDialRefusesSymlinkedSocket(t *testing.T) {
	dir := t.TempDir()
	uid := uint32(os.Getuid()) // #nosec G115 -- uid процесса умещается в uint32
	listenUnix(t, filepath.Join(dir, "real.sock"))
	sys := filepath.Join(dir, fmt.Sprint(uid), "systemd")
	if err := os.MkdirAll(sys, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "real.sock"), filepath.Join(sys, "private")); err != nil {
		t.Fatal(err)
	}
	_, err := Dial(t.Context(), dir, uid)
	if err == nil || errors.Is(err, ErrNotRunning) || !strings.Contains(err.Error(), "не сокет") {
		t.Fatalf("err = %v, want отказ: симлинк вместо сокета", err)
	}
}

func TestDialRefusesSocketOfOtherOwner(t *testing.T) {
	dir := t.TempDir()
	other := uint32(os.Getuid()) + 1 // #nosec G115 -- uid процесса умещается в uint32
	listenUnix(t, filepath.Join(dir, fmt.Sprint(other), "systemd", "private"))
	_, err := Dial(t.Context(), dir, other)
	if err == nil || errors.Is(err, ErrNotRunning) || !strings.Contains(err.Error(), "владелец") {
		t.Fatalf("err = %v, want отказ: сокет чужого владельца", err)
	}
}

func TestDialSilentSocketTimesOut(t *testing.T) {
	old := dialLimit
	dialLimit = 200 * time.Millisecond
	t.Cleanup(func() { dialLimit = old })
	dir := t.TempDir()
	uid := uint32(os.Getuid()) // #nosec G115 -- uid процесса умещается в uint32
	listenUnix(t, filepath.Join(dir, fmt.Sprint(uid), "systemd", "private"))
	start := time.Now()
	if _, err := Dial(t.Context(), dir, uid); err == nil {
		t.Fatal("молчащий сокет принят как менеджер")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("Dial ждал %v", d)
	}
}

// silentAfterAuth отвечает на рукопожатие D-Bus и дальше молчит.
func silentAfterAuth(t *testing.T, l net.Listener) {
	t.Helper()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				r := bufio.NewReader(c)
				if _, err := r.ReadByte(); err != nil {
					return
				}
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch {
					case strings.TrimSpace(line) == "AUTH":
						_, _ = c.Write([]byte("REJECTED EXTERNAL\r\n"))
					case strings.HasPrefix(line, "AUTH"):
						_, _ = c.Write([]byte("OK 0123456789abcdef0123456789abcdef\r\n"))
					case strings.HasPrefix(line, "BEGIN"):
						_, _ = io.Copy(io.Discard, r)
						return
					default:
						_, _ = c.Write([]byte("ERROR\r\n"))
					}
				}
			}()
		}
	}()
}

func TestDialSilentAfterAuthDoesNotHang(t *testing.T) {
	old := dialLimit
	dialLimit = 200 * time.Millisecond
	t.Cleanup(func() { dialLimit = old })
	dir := t.TempDir()
	uid := uint32(os.Getuid()) // #nosec G115 -- uid процесса умещается в uint32
	silentAfterAuth(t, listenUnix(t, filepath.Join(dir, fmt.Sprint(uid), "systemd", "private")))
	done := make(chan struct{})
	go func() {
		defer close(done)
		if c, err := Dial(t.Context(), dir, uid); err == nil {
			c.Close()
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Dial висит на собеседнике, который молчит после рукопожатия")
	}
}

func TestCheckPeerComparesUID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sock")
	listenUnix(t, path)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	own := uint32(os.Getuid()) // #nosec G115 -- uid процесса умещается в uint32
	if err := checkPeer(c, own); err != nil {
		t.Fatalf("свой uid: %v", err)
	}
	if err := checkPeer(c, own+1); err == nil {
		t.Fatal("чужой uid принят")
	}
}

func TestRemoveSliceKeepsLinkToForeignSameNameUnit(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if _, err := WriteSlice(home, uid, gid, "vpn"); err != nil {
		t.Fatal(err)
	}
	unit := filepath.Join(home, ".config/systemd/user/vpn.slice")
	if err := os.Remove(unit); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{
		filepath.Join(home, ".local/share/systemd/user/vpn.slice"),
		"/usr/lib/systemd/user/vpn.slice",
		"../../../../.local/share/systemd/user/vpn.slice",
		"../other/vpn.slice",
	} {
		link := linkWants(t, home, target)
		if removed, err := RemoveSlice(home, uid, "vpn"); err != nil || removed {
			t.Fatalf("цель %s: RemoveSlice = %v, %v, want removed=false", target, removed, err)
		}
		if _, err := os.Lstat(link); err != nil {
			t.Fatalf("цель %s: ссылка на чужой юнит снята: %v", target, err)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRemoveSliceRemovesLinkToOwnUnitInRelativeForm(t *testing.T) {
	home := t.TempDir()
	uid, _ := ids()
	link := linkWants(t, home, "../vpn.slice")
	if removed, err := RemoveSlice(home, uid, "vpn"); err != nil || !removed {
		t.Fatalf("RemoveSlice = %v, %v, want removed", removed, err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ссылка на файл утилиты в относительной форме осталась: %v", err)
	}
}

// Дом за симлинком: менеджер пишет ссылку wants через реальный путь дома (F16); мутация ветки /proc/self/fd в ownLinkTarget делает тест красным.
func TestRemoveSliceRemovesWantsLinkWrittenThroughRealPathOfSymlinkedHome(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realHome := filepath.Join(base, "var-home", "alice")
	if err := os.MkdirAll(realHome, 0o755); err != nil { // #nosec G301 -- тест во временном каталоге
		t.Fatal(err)
	}
	home := filepath.Join(base, "home-alice")
	if err := os.Symlink(realHome, home); err != nil {
		t.Fatal(err)
	}
	uid, gid := ids()
	if _, err := WriteSlice(home, uid, gid, "vpn"); err != nil {
		t.Fatal(err)
	}
	link := linkWants(t, realHome, filepath.Join(realHome, ".config/systemd/user/vpn.slice"))
	removed, err := RemoveSlice(home, uid, "vpn")
	if err != nil || !removed {
		t.Fatalf("RemoveSlice = %v, %v, want removed=true", removed, err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ссылка default.target.wants на реальный путь дома осталась: %v", err)
	}
}

func TestRemoveSliceRemovesRealPathLinkWhenOnlyTheLinkIsLeft(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realHome := filepath.Join(base, "real")
	home := filepath.Join(base, "link")
	if err := os.MkdirAll(filepath.Join(realHome, ".config/systemd/user"), 0o755); err != nil { // #nosec G301 -- тест во временном каталоге
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, home); err != nil {
		t.Fatal(err)
	}
	link := linkWants(t, realHome, filepath.Join(realHome, ".config/systemd/user/vpn.slice"))
	uid, _ := ids()
	removed, err := RemoveSlice(home, uid, "vpn")
	if err != nil || !removed {
		t.Fatalf("RemoveSlice = %v, %v, want removed=true: снята только ссылка", removed, err)
	}
	if _, err := os.Lstat(link); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ссылка осталась: %v", err)
	}
}

func TestFlagsOpenCloseAreScopedToUserAndWorldReadable(t *testing.T) {
	f := Flags{Dir: filepath.Join(t.TempDir(), "run", "open")}
	if err := f.Open(1000, "vpn"); err != nil {
		t.Fatal(err)
	}
	if err := f.Open(1000, "work"); err != nil {
		t.Fatal(err)
	}
	if err := f.Open(1001, "vpn"); err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{"1000": 0o755, "1000/vpn": 0o644, "": 0o755} {
		fi, err := os.Stat(filepath.Join(f.Dir, p))
		if err != nil || fi.Mode().Perm() != mode {
			t.Fatalf("%q: %v, %v, want права %v", p, fi, err, mode)
		}
	}
	if err := f.Close(1000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.Dir, "1000/vpn")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("флаг 1000 остался: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.Dir, "1001/vpn")); err != nil {
		t.Fatalf("флаг чужого uid снят: %v", err)
	}
	if err := f.Close(4242); err != nil {
		t.Fatalf("снятие несуществующих флагов: %v", err)
	}
}

func TestMatchUnitsFiltersByStatePrefixAndType(t *testing.T) {
	units := []sd.UnitStatus{
		{Name: "app-discord-1.scope", ActiveState: "active"},
		{Name: "app-discord@x.service", ActiveState: "activating"},
		{Name: "app-discord-2.scope", ActiveState: "inactive"},
		{Name: "app-discord-3.scope", ActiveState: "failed"},
		{Name: "app-discord-4.service", ActiveState: "active"},
		{Name: "app-discordx-5.scope", ActiveState: "active"},
		{Name: "app-other-6.scope", ActiveState: "active"},
		{Name: "snap.foo.bar-7.scope", ActiveState: "deactivating"},
	}
	scope, svc, snap := UnitPrefix{"app-discord-", "scope"}, UnitPrefix{"app-discord@", "service"}, UnitPrefix{"snap.foo.bar-", "scope"}
	got := matchUnits(units, []UnitPrefix{scope, svc, snap})
	want := []UnitSlice{
		{Name: "app-discord-1.scope", Prefix: scope},
		{Name: "app-discord@x.service", Prefix: svc},
		{Name: "snap.foo.bar-7.scope", Prefix: snap},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("matchUnits = %+v, want %+v", got, want)
	}
}

func TestEnvOfChecksType(t *testing.T) {
	if env, err := envOf(godbus.MakeVariant([]string{"A=1", "B=2"})); err != nil || len(env) != 2 {
		t.Fatalf("[]string: %v, %v", env, err)
	}
	if _, err := envOf(godbus.MakeVariant("A=1")); err == nil || !strings.Contains(err.Error(), "ожидался []string") {
		t.Fatalf("строка: %v", err)
	}
}

func TestStartOfChecksTypeAndRange(t *testing.T) {
	if got, err := startOf(godbus.MakeVariant(uint64(1794757519457340))); err != nil || got.UnixMicro() != 1794757519457340 {
		t.Fatalf("uint64: %v, %v", got, err)
	}
	for _, v := range []any{"x", int64(5), uint64(0), uint64(math.MaxUint64)} {
		if _, err := startOf(godbus.MakeVariant(v)); err == nil {
			t.Fatalf("%v: ошибки нет", v)
		}
	}
}

func TestSliceOfCgroup(t *testing.T) {
	for cg, want := range map[string]string{
		"/user.slice/user-1000.slice/user@1000.service/app.slice/app-x-1.scope":           "app.slice",
		"/user.slice/user-1000.slice/user@1000.service/vpn.slice/app-gnome-x-2.scope":     "vpn.slice",
		"/user.slice/user-1000.slice/user@1000.service/vpn.slice/app-x@autostart.service": "vpn.slice",
		"": "",
	} {
		if got := sliceOfCgroup(cg); got != want {
			t.Errorf("sliceOfCgroup(%q) = %q, want %q", cg, got, want)
		}
	}
}

func TestTransientPropsAreOneshotCollectedWithEscapedCommand(t *testing.T) {
	argv := []string{"/usr/bin/busctl", "--user", "$HOME", "100%"}
	got := map[string]godbus.Variant{}
	for _, p := range transientProps("описание", argv) {
		got[p.Name] = p.Value
	}
	if len(got) != 4 || got["Type"].Value() != "oneshot" || got["CollectMode"].Value() != "inactive-or-failed" || got["Description"].Value() != "описание" {
		t.Fatalf("свойства %v", got)
	}
	exec := reflect.ValueOf(got["ExecStart"].Value())
	if exec.Kind() != reflect.Slice || exec.Len() != 1 {
		t.Fatalf("ExecStart %v", got["ExecStart"])
	}
	cmd := exec.Index(0)
	if path := cmd.FieldByName("Path").String(); path != "/usr/bin/busctl" {
		t.Fatalf("Path %q", path)
	}
	if args, _ := cmd.FieldByName("Args").Interface().([]string); !slices.Equal(args, []string{"/usr/bin/busctl", "--user", "$$HOME", "100%"}) {
		t.Fatalf("Args %q", args)
	}
	if cmd.FieldByName("UncleanIsFailure").Bool() {
		t.Fatal("UncleanIsFailure должен быть false")
	}
}

func TestEscapeExecDoublesDollarOnly(t *testing.T) {
	in := []string{"/usr/bin/busctl", "--user", "$HOME", "${X}", "a$$b", "100%", "обычный текст", ""}
	want := []string{"/usr/bin/busctl", "--user", "$$HOME", "$${X}", "a$$$$b", "100%", "обычный текст", ""}
	got := escapeExec(in)
	if !slices.Equal(got, want) {
		t.Fatalf("escapeExec = %q, want %q", got, want)
	}
	if in[2] != "$HOME" {
		t.Fatal("входной срез изменён")
	}
}
