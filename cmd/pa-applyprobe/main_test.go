package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFileExitsActiveOnlyWithInterface(t *testing.T) {
	f := filepath.Join(t.TempDir(), "exits")
	if err := os.WriteFile(f, []byte("Office=vpn\nHome=\nBare\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := fileExits(f).Resolve(context.Background(), []string{"Office", "Home", "Bare", "Unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if e := got["Office"]; !e.Active || e.Iface != "vpn" {
		t.Errorf("Office = %+v", e)
	}
	for _, n := range []string{"Home", "Bare", "Unknown"} {
		if got[n].Active {
			t.Errorf("%s активно без интерфейса: %+v", n, got[n])
		}
	}
}

func TestFileExitsFollowsFileBetweenCalls(t *testing.T) {
	f := filepath.Join(t.TempDir(), "exits")
	ex := fileExits(f)
	if err := os.WriteFile(f, []byte("Office=vpn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := ex.Resolve(context.Background(), []string{"Office"}); !got["Office"].Active {
		t.Fatal("выход должен быть активен")
	}
	if err := os.WriteFile(f, []byte("Office\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := ex.Resolve(context.Background(), []string{"Office"}); got["Office"].Active {
		t.Fatal("выход должен опуститься после правки файла")
	}
}

func TestFileExitsMissingFileIsError(t *testing.T) {
	if _, err := fileExits(filepath.Join(t.TempDir(), "none")).Resolve(context.Background(), []string{"A"}); err == nil {
		t.Fatal("нет файла выходов - ошибка, а не молчаливо неактивный выход")
	}
}

func TestRunRejectsMissingExitsAndUnknownCommand(t *testing.T) {
	var b discard
	if c := run([]string{"apply"}, &b); c != 2 {
		t.Errorf("без -exits код %d", c)
	}
	if c := run([]string{"-exits", "x", "bogus"}, &b); c != 2 {
		t.Errorf("неизвестная команда: код %d", c)
	}
}

type discard struct{}

func (*discard) Write(p []byte) (int, error) { return len(p), nil }
