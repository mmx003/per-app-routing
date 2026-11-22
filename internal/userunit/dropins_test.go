package userunit

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"per-app-routing/internal/appbind"
)

const testDir = "app-discord-.scope.d"

func dropFile(home, dir string) string {
	return filepath.Join(home, ".config/systemd/user", dir, appbind.File)
}

func TestWriteDropInCreatesIsIdempotentAndRestoresEdited(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	data := appbind.Content("vpn", "Scope")
	if ch, err := WriteDropIn(home, uid, gid, testDir, data); err != nil || !ch {
		t.Fatalf("WriteDropIn = %v, %v", ch, err)
	}
	got, err := os.ReadFile(dropFile(home, testDir))
	if err != nil || string(got) != string(data) {
		t.Fatalf("файл %q, %v", got, err)
	}
	if st, err := os.Stat(filepath.Dir(dropFile(home, testDir))); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("каталог: %v, %v", st, err)
	}
	if ch, err := WriteDropIn(home, uid, gid, testDir, data); err != nil || ch {
		t.Fatalf("повтор = %v, %v, want без изменений", ch, err)
	}
	edited := append([]byte(nil), data...)
	edited = append(edited, "# правка\n"...)
	if err := os.WriteFile(dropFile(home, testDir), edited, 0o600); err != nil {
		t.Fatal(err)
	}
	if ch, err := WriteDropIn(home, uid, gid, testDir, data); err != nil || !ch {
		t.Fatalf("восстановление = %v, %v", ch, err)
	}
	if got, _ := os.ReadFile(dropFile(home, testDir)); string(got) != string(data) {
		t.Fatalf("не восстановлен: %q", got)
	}
}

func TestWriteDropInRefusesForeignFile(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if err := os.MkdirAll(filepath.Dir(dropFile(home, testDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dropFile(home, testDir), []byte("[Scope]\nSlice=mine.slice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteDropIn(home, uid, gid, testDir, appbind.Content("vpn", "Scope")); !errors.Is(err, ErrForeign) {
		t.Fatalf("err = %v, want ErrForeign", err)
	}
	if got, _ := os.ReadFile(dropFile(home, testDir)); string(got) != "[Scope]\nSlice=mine.slice\n" {
		t.Fatalf("чужой файл изменён: %q", got)
	}
}

func TestWriteDropInRefusesSymlinkedDirAndForeignHome(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	target := t.TempDir()
	base := filepath.Join(home, ".config/systemd/user")
	if err := os.MkdirAll(base, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(base, testDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteDropIn(home, uid, gid, testDir, appbind.Content("vpn", "Scope")); !errors.Is(err, ErrSymlink) {
		t.Fatalf("err = %v, want ErrSymlink", err)
	}
	if ents, _ := os.ReadDir(target); len(ents) != 0 {
		t.Fatalf("запись ушла по симлинку: %v", ents)
	}
	if _, err := WriteDropIn(home, uid+1, gid, "app-x-.scope.d", appbind.Content("vpn", "Scope")); err == nil {
		t.Fatal("чужой дом принят")
	}
}

func TestDropInDirNameIsValidated(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	for _, dir := range []string{"", "../x.scope.d", "a/b.scope.d", "x.d", "x.timer.d", "a b.scope.d", ".scope.d"} {
		if _, err := WriteDropIn(home, uid, gid, dir, appbind.Content("vpn", "Scope")); err == nil {
			t.Errorf("WriteDropIn(%q) принят", dir)
		}
		if _, err := RemoveDropIn(home, uid, dir); err == nil {
			t.Errorf("RemoveDropIn(%q) принят", dir)
		}
	}
	if _, err := WriteDropIn(home, uid, gid, `app-patest\x2ddesk@.service.d`, appbind.Content("vpn", "Service")); err != nil {
		t.Fatalf("имя с экранированием: %v", err)
	}
}

func TestRemoveDropInRemovesFileAndEmptyDirButKeepsNeighbors(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	data := appbind.Content("vpn", "Scope")
	if _, err := WriteDropIn(home, uid, gid, testDir, data); err != nil {
		t.Fatal(err)
	}
	if ch, err := RemoveDropIn(home, uid, testDir); err != nil || !ch {
		t.Fatalf("RemoveDropIn = %v, %v", ch, err)
	}
	if _, err := os.Stat(filepath.Dir(dropFile(home, testDir))); !os.IsNotExist(err) {
		t.Fatalf("пустой каталог остался: %v", err)
	}
	if ch, err := RemoveDropIn(home, uid, testDir); err != nil || ch {
		t.Fatalf("повтор = %v, %v", ch, err)
	}
	if _, err := WriteDropIn(home, uid, gid, testDir, data); err != nil {
		t.Fatal(err)
	}
	neighbor := filepath.Join(filepath.Dir(dropFile(home, testDir)), "50-oom.conf")
	if err := os.WriteFile(neighbor, []byte("[Scope]\nOOMPolicy=kill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ch, err := RemoveDropIn(home, uid, testDir); err != nil || !ch {
		t.Fatalf("при соседе = %v, %v", ch, err)
	}
	if _, err := os.Stat(neighbor); err != nil {
		t.Fatalf("соседний файл снят: %v", err)
	}
	if _, err := os.Stat(dropFile(home, testDir)); !os.IsNotExist(err) {
		t.Fatalf("файл утилиты остался: %v", err)
	}
}

func TestRemoveDropInKeepsForeignFileAndHandlesNoUserDir(t *testing.T) {
	home := t.TempDir()
	uid, _ := ids()
	if ch, err := RemoveDropIn(home, uid, testDir); err != nil || ch {
		t.Fatalf("без каталога = %v, %v", ch, err)
	}
	if err := os.MkdirAll(filepath.Dir(dropFile(home, testDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dropFile(home, testDir), []byte("[Scope]\nSlice=mine.slice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ch, err := RemoveDropIn(home, uid, testDir); !errors.Is(err, ErrForeign) || ch {
		t.Fatalf("= %v, %v, want ErrForeign", ch, err)
	}
	if _, err := os.Stat(dropFile(home, testDir)); err != nil {
		t.Fatalf("чужой файл снят: %v", err)
	}
}

func TestRemoveDropInRefusesSymlinkedDir(t *testing.T) {
	home := t.TempDir()
	uid, _ := ids()
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, appbind.File), appbind.Content("vpn", "Scope"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(home, ".config/systemd/user")
	if err := os.MkdirAll(base, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(base, testDir)); err != nil {
		t.Fatal(err)
	}
	if ch, err := RemoveDropIn(home, uid, testDir); !errors.Is(err, ErrSymlink) || ch {
		t.Fatalf("= %v, %v, want ErrSymlink", ch, err)
	}
	if _, err := os.Stat(filepath.Join(target, appbind.File)); err != nil {
		t.Fatalf("файл за симлинком снят: %v", err)
	}
}

func TestListDropIns(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if got, err := ListDropIns(home, uid); err != nil || got != nil {
		t.Fatalf("без каталога: %v, %v", got, err)
	}
	own := appbind.Content("vpn", "Scope")
	if _, err := WriteDropIn(home, uid, gid, "app-a-.scope.d", own); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteDropIn(home, uid, gid, "app-b@.service.d", appbind.Content("vpn", "Service")); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(home, ".config/systemd/user")
	foreign := filepath.Join(base, "app-f-.scope.d")
	if err := os.MkdirAll(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, appbind.File), []byte("[Scope]\nSlice=mine.slice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "app-empty-.scope.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "app-other-.scope.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "app-other-.scope.d", "50-oom.conf"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "unrelated.d"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(base, "app-link-.scope.d")); err != nil {
		t.Fatal(err)
	}
	got, err := ListDropIns(home, uid)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]DropIn{}
	for _, d := range got {
		by[d.Dir] = d
	}
	if len(by) != 4 {
		t.Fatalf("записей %d: %+v", len(by), got)
	}
	if d := by["app-a-.scope.d"]; !d.Own || d.Err != nil || string(d.Data) != string(own) {
		t.Errorf("a: %+v", d)
	}
	if d := by["app-b@.service.d"]; !d.Own || d.Err != nil {
		t.Errorf("b: %+v", d)
	}
	if d := by["app-f-.scope.d"]; d.Own || d.Err != nil || d.Data == nil {
		t.Errorf("чужой файл: %+v", d)
	}
	if d := by["app-link-.scope.d"]; !errors.Is(d.Err, ErrSymlink) {
		t.Errorf("симлинк: %+v", d)
	}
}

func TestListDropInsRefusesForeignHome(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if _, err := WriteDropIn(home, uid, gid, "app-a-.scope.d", appbind.Content("vpn", "Scope")); err != nil {
		t.Fatal(err)
	}
	got, err := ListDropIns(home, uid+1)
	if err == nil {
		t.Fatalf("чужой дом принят: %+v", got)
	}
}

// Чужого владельца без root не создать: ожидаемый владелец подменяется на uid+1.
func openUnitBase(t *testing.T) int {
	t.Helper()
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, testDir), 0o700); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(base, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	return fd
}

func TestOpenDropInDirRefusesForeignOwner(t *testing.T) {
	unitfd := openUnitBase(t)
	uid, gid := ids()
	fd, err := openDropInDir(unitfd, testDir, uid, gid, false)
	if err != nil {
		t.Fatalf("свой каталог: %v", err)
	}
	_ = unix.Close(fd)
	if fd, err := openDropInDir(unitfd, testDir, uid+1, gid, false); !errors.Is(err, ErrForeignDir) {
		if err == nil {
			_ = unix.Close(fd)
		}
		t.Fatalf("err = %v, want ErrForeignDir", err)
	}
}

func TestListOneReportsForeignOwnedDir(t *testing.T) {
	unitfd := openUnitBase(t)
	uid, _ := ids()
	if d, ok := listOne(unitfd, testDir, uid); ok {
		t.Fatalf("свой пустой каталог в перечне: %+v", d)
	}
	d, ok := listOne(unitfd, testDir, uid+1)
	if !ok || !errors.Is(d.Err, ErrForeignDir) {
		t.Fatalf("listOne = %+v, %v, want запись с ErrForeignDir", d, ok)
	}
}

func TestDropInOverLimitIsForeignNotTruncated(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if err := os.MkdirAll(filepath.Dir(dropFile(home, testDir)), 0o700); err != nil {
		t.Fatal(err)
	}
	// Маркер в первой строке есть, но файл больше предела чтения: прежний readUnit обрезал его и принимал за свой.
	big := append(appbind.Content("vpn", "Scope"), make([]byte, maxUnitFile+1)...)
	if err := os.WriteFile(dropFile(home, testDir), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteDropIn(home, uid, gid, testDir, appbind.Content("vpn", "Scope")); !errors.Is(err, ErrForeign) {
		t.Fatalf("WriteDropIn: %v, want ErrForeign", err)
	}
	if ch, err := RemoveDropIn(home, uid, testDir); !errors.Is(err, ErrForeign) || ch {
		t.Fatalf("RemoveDropIn = %v, %v, want ErrForeign", ch, err)
	}
	if got, _ := os.ReadFile(dropFile(home, testDir)); len(got) != len(big) {
		t.Fatalf("файл изменён: %d байт, было %d", len(got), len(big))
	}
}
