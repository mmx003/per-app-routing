package userunit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func ids() (uint32, uint32) { return uint32(os.Getuid()), uint32(os.Getgid()) } // #nosec G115 -- тест во временном каталоге

func TestSliceUnitContent(t *testing.T) {
	want := "# per-app-routing: slice группы vpn; файл ведёт утилита\n" +
		"[Unit]\nDescription=per-app-routing group vpn\nRefuseManualStop=yes\n[Install]\nWantedBy=default.target\n"
	if got := string(SliceUnit("vpn")); got != want {
		t.Fatalf("SliceUnit =\n%s\nwant\n%s", got, want)
	}
	if !IsOwn(SliceUnit("x")) || IsOwn([]byte("[Unit]\n")) || IsOwn(nil) {
		t.Fatal("IsOwn не отличает свой файл")
	}
}

func TestStatusFrom(t *testing.T) {
	if s := statusFrom(map[string]any{"UnitFileState": "enabled", "ActiveState": "active"}); !s.Enabled || !s.Active {
		t.Fatalf("%+v", s)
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
	if err != nil || string(got) != string(SliceUnit("vpn")) {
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
