package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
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

// Без одного из флагов путей проба не стартует: умолчаний на рабочие пути хоста нет.
func TestParseRequiresEveryPathFlag(t *testing.T) {
	d := t.TempDir()
	all := map[string]string{"-config": filepath.Join(d, "c.yaml"), "-state": d, "-run": d, "-system": d, "-dispatcher": d, "-exits": filepath.Join(d, "exits")}
	// Флаги идут до подкоманды: после позиционного аргумента пакет flag их не разбирает. skip - флаг опущен, empty - задан пустым.
	build := func(skip, empty string) []string {
		var a []string
		for k, v := range all {
			switch k {
			case skip:
			case empty:
				a = append(a, k, "")
			default:
				a = append(a, k, v)
			}
		}
		return append(a, "apply")
	}
	o, ok := parse(build("", ""))
	if !ok || o.paths.Config != all["-config"] || o.paths.StateDir != d || o.paths.RunDir != d || o.paths.SystemDir != d || o.paths.DispatcherDir != d || o.cmd != "apply" {
		t.Fatalf("полный набор флагов не принят: ok=%v %+v", ok, o.paths)
	}
	for flagName := range all {
		if _, ok := parse(build(flagName, "")); ok {
			t.Errorf("без %s проба стартует", flagName)
		}
		if _, ok := parse(build("", flagName)); ok {
			t.Errorf("пустой %s принят", flagName)
		}
	}
}

func TestRunWithoutPathFlagsExitsWithUsageAndTouchesNothing(t *testing.T) {
	d := t.TempDir()
	ex := filepath.Join(d, "exits")
	var b bytes.Buffer
	if c := run([]string{"-exits", ex, "apply"}, &b); c != 2 || !strings.Contains(b.String(), "использование") {
		t.Fatalf("код %d, вывод %q", c, b.String())
	}
	if ents, _ := os.ReadDir(d); len(ents) != 0 {
		t.Errorf("проба оставила файлы: %v", ents)
	}
}

type discard struct{}

func (*discard) Write(p []byte) (int, error) { return len(p), nil }
