package userunit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"per-app-routing/internal/appbind"
)

func envFile(home string) string {
	return filepath.Join(home, ".config/environment.d", appbind.EnvFile)
}

func TestWriteEnvFileCreatesOwnedDirIsIdempotentAndRestoresEdited(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	data := appbind.EnvContent()
	if ch, err := WriteEnvFile(home, uid, gid, data); err != nil || !ch {
		t.Fatalf("WriteEnvFile = %v, %v", ch, err)
	}
	if got, err := os.ReadFile(envFile(home)); err != nil || string(got) != string(data) {
		t.Fatalf("файл %q, %v", got, err)
	}
	if st, err := os.Stat(filepath.Dir(envFile(home))); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("каталог: %v, %v", st, err)
	}
	if ch, err := WriteEnvFile(home, uid, gid, data); err != nil || ch {
		t.Fatalf("повтор = %v, %v, want без изменений", ch, err)
	}
	if err := os.WriteFile(envFile(home), append(append([]byte(nil), data...), "X=1\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if ch, err := WriteEnvFile(home, uid, gid, data); err != nil || !ch {
		t.Fatalf("восстановление = %v, %v", ch, err)
	}
	if got, _ := os.ReadFile(envFile(home)); string(got) != string(data) {
		t.Fatalf("не восстановлен: %q", got)
	}
}

func TestEnvFileModTimeFollowsRewriteNotRepeat(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if _, err := EnvFileModTime(home, uid); !errors.Is(err, unix.ENOENT) {
		t.Fatalf("нет файла: %v", err)
	}
	if _, err := WriteEnvFile(home, uid, gid, appbind.EnvContent()); err != nil {
		t.Fatal(err)
	}
	old := time.Unix(1_600_000_000, 0)
	if err := os.Chtimes(envFile(home), old, old); err != nil {
		t.Fatal(err)
	}
	if ch, err := WriteEnvFile(home, uid, gid, appbind.EnvContent()); err != nil || ch {
		t.Fatalf("повтор: %v, %v", ch, err)
	}
	if got, err := EnvFileModTime(home, uid); err != nil || !got.Equal(old) {
		t.Fatalf("повтор записи сдвинул время: %v, %v", got, err)
	}
	if err := os.WriteFile(envFile(home), []byte("# per-app-routing: правка\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteEnvFile(home, uid, gid, appbind.EnvContent()); err != nil {
		t.Fatal(err)
	}
	if got, err := EnvFileModTime(home, uid); err != nil || !got.After(old) {
		t.Fatalf("переписанный файл: %v, %v", got, err)
	}
}

func TestEnvFileRefusesForeignFileOnWriteAndRemove(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if err := os.MkdirAll(filepath.Dir(envFile(home)), 0o700); err != nil {
		t.Fatal(err)
	}
	const mine = "FOO=bar\n"
	if err := os.WriteFile(envFile(home), []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteEnvFile(home, uid, gid, appbind.EnvContent()); !errors.Is(err, ErrForeign) {
		t.Fatalf("WriteEnvFile: %v, want ErrForeign", err)
	}
	if ch, err := RemoveEnvFile(home, uid); !errors.Is(err, ErrForeign) || ch {
		t.Fatalf("RemoveEnvFile = %v, %v, want ErrForeign", ch, err)
	}
	if got, _ := os.ReadFile(envFile(home)); string(got) != mine {
		t.Fatalf("чужой файл изменён: %q", got)
	}
}

func TestRemoveEnvFileKeepsDirWithNeighborsAndDropsEmptyDir(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	if ch, err := RemoveEnvFile(home, uid); err != nil || ch {
		t.Fatalf("без каталога = %v, %v", ch, err)
	}
	if _, err := WriteEnvFile(home, uid, gid, appbind.EnvContent()); err != nil {
		t.Fatal(err)
	}
	neighbor := filepath.Join(home, ".config/environment.d/10-mine.conf")
	if err := os.WriteFile(neighbor, []byte("A=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ch, err := RemoveEnvFile(home, uid); err != nil || !ch {
		t.Fatalf("RemoveEnvFile = %v, %v", ch, err)
	}
	if _, err := os.Stat(neighbor); err != nil {
		t.Fatalf("соседний файл тронут: %v", err)
	}
	if err := os.Remove(neighbor); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteEnvFile(home, uid, gid, appbind.EnvContent()); err != nil {
		t.Fatal(err)
	}
	if ch, err := RemoveEnvFile(home, uid); err != nil || !ch {
		t.Fatalf("RemoveEnvFile = %v, %v", ch, err)
	}
	if _, err := os.Stat(filepath.Dir(envFile(home))); !os.IsNotExist(err) {
		t.Fatalf("пустой каталог остался: %v", err)
	}
	if ch, err := RemoveEnvFile(home, uid); err != nil || ch {
		t.Fatalf("повтор = %v, %v", ch, err)
	}
}

func TestEnvFileRefusesSymlinksAndForeignHomeAndForeignDir(t *testing.T) {
	home := t.TempDir()
	uid, gid := ids()
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(home, ".config")); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteEnvFile(home, uid, gid, appbind.EnvContent()); !errors.Is(err, ErrSymlink) {
		t.Fatalf(".config симлинк: %v, want ErrSymlink", err)
	}
	if ents, _ := os.ReadDir(target); len(ents) != 0 {
		t.Fatalf("запись ушла по симлинку: %v", ents)
	}
	home2 := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home2, ".config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(home2, ".config/environment.d")); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteEnvFile(home2, uid, gid, appbind.EnvContent()); !errors.Is(err, ErrSymlink) {
		t.Fatalf("environment.d симлинк: %v, want ErrSymlink", err)
	}
	if _, err := RemoveEnvFile(home2, uid); !errors.Is(err, ErrSymlink) {
		t.Fatalf("снятие через симлинк: %v, want ErrSymlink", err)
	}
	if ents, _ := os.ReadDir(target); len(ents) != 0 {
		t.Fatalf("запись ушла по симлинку: %v", ents)
	}
	if _, err := WriteEnvFile(t.TempDir(), uid+1, gid, appbind.EnvContent()); err == nil {
		t.Fatal("чужой дом принят")
	}
	home3 := t.TempDir()
	if _, err := WriteEnvFile(home3, uid, gid, appbind.EnvContent()); err != nil {
		t.Fatal(err)
	}
	// Каталог создан текущим пользователем, а владельцем назван uid+1: так проверка владельца видит чужой каталог (дом чужого пользователя до него не пускает).
	parentfd, err := openHomeDir(home3, uid, gid, []string{configDir}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(parentfd) }()
	if fd, err := openDropInDir(parentfd, envDir, uid+1, gid, false); !errors.Is(err, ErrForeignDir) {
		if err == nil {
			_ = unix.Close(fd)
		}
		t.Fatalf("err = %v, want ErrForeignDir", err)
	}
}

func TestWithSlicesDropsUnitsWithoutCgroupAndKeepsOthers(t *testing.T) {
	units := []UnitSlice{
		{Name: "app-gone-1.scope", Prefix: UnitPrefix{Prefix: "app-gone-", Type: "scope"}},
		{Name: "app-live-2.scope", Prefix: UnitPrefix{Prefix: "app-live-", Type: "scope"}},
		{Name: "app-live@3.service", Prefix: UnitPrefix{Prefix: "app-live@", Type: "service"}},
	}
	read := func(_ context.Context, unit, typ string) (string, error) {
		switch unit {
		case "app-gone-1.scope":
			return "", nil // завершился между перечнем и чтением: заглушка not-found
		case "app-live-2.scope":
			return "vpn.slice", nil
		}
		return "app.slice", nil
	}
	got, err := withSlices(context.Background(), units, read)
	if err != nil || len(got) != 2 || got[0].Name != "app-live-2.scope" || got[0].Slice != "vpn.slice" || got[1].Slice != "app.slice" {
		t.Fatalf("withSlices = %+v, %v", got, err)
	}
	boom := errors.New("шина")
	if _, err := withSlices(context.Background(), units, func(context.Context, string, string) (string, error) { return "", boom }); !errors.Is(err, boom) {
		t.Fatalf("ошибка чтения не вернулась: %v", err)
	}
}
