package netnstest

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// fakeT записывает исход вместо остановки теста.
type fakeT struct {
	skipped, fatal string
}

func (f *fakeT) Helper() {}
func (f *fakeT) Skipf(format string, args ...any) {
	f.skipped = fmt.Sprintf(format, args...)
}
func (f *fakeT) Fatalf(format string, args ...any) {
	f.fatal = fmt.Sprintf(format, args...)
}

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func missingUnshare(string) (string, error) { return "", errors.New("not found") }

func TestRunRequiredNetnsFailsInsteadOfSkip(t *testing.T) {
	ft := &fakeT{}
	s := seams{getenv: envOf(map[string]string{RequireEnv: "1"}), lookPath: missingUnshare}
	if run(ft, "TestX", s) {
		t.Fatal("снаружи namespace Run вернул true")
	}
	if ft.fatal == "" || ft.skipped != "" {
		t.Fatalf("fatal=%q skipped=%q, want падение без пропуска", ft.fatal, ft.skipped)
	}
}

func TestRunWithoutRequireSkips(t *testing.T) {
	ft := &fakeT{}
	run(ft, "TestX", seams{getenv: envOf(nil), lookPath: missingUnshare})
	if ft.skipped == "" || ft.fatal != "" {
		t.Fatalf("fatal=%q skipped=%q, want пропуск", ft.fatal, ft.skipped)
	}
}

func TestRunClosedUserNamespace(t *testing.T) {
	for _, require := range []string{"", "1"} {
		ft := &fakeT{}
		s := seams{
			getenv:   envOf(map[string]string{RequireEnv: require}),
			lookPath: func(string) (string, error) { return "/bin/unshare", nil },
			run: func(string, []string, []string) ([]byte, error) {
				return []byte("unshare: write failed /proc/self/uid_map: Operation not permitted"), errors.New("exit 1")
			},
		}
		run(ft, "TestX", s)
		if require == "1" && (ft.fatal == "" || ft.skipped != "") {
			t.Fatalf("require=1: fatal=%q skipped=%q", ft.fatal, ft.skipped)
		}
		if require == "" && (ft.skipped == "" || ft.fatal != "") {
			t.Fatalf("require пуст: fatal=%q skipped=%q", ft.fatal, ft.skipped)
		}
	}
}

func TestRunNestedFailureIsReported(t *testing.T) {
	ft := &fakeT{}
	s := seams{
		getenv:   envOf(nil),
		lookPath: func(string) (string, error) { return "/bin/unshare", nil },
		run: func(string, []string, []string) ([]byte, error) {
			return []byte("--- FAIL: TestX"), errors.New("exit 1")
		},
	}
	run(ft, "TestX", s)
	if !strings.Contains(ft.fatal, "--- FAIL: TestX") {
		t.Fatalf("fatal=%q, want вывод вложенного прогона", ft.fatal)
	}
}

func TestRunInsideReturnsTrue(t *testing.T) {
	if !run(&fakeT{}, "TestX", seams{getenv: envOf(map[string]string{innerEnv: "TestX"})}) {
		t.Fatal("внутри namespace Run вернул false")
	}
}

func TestOwnCgroupParsing(t *testing.T) {
	ft := &fakeT{}
	read := func(string) ([]byte, error) { return []byte("0::/user.slice/a.scope\n"), nil }
	if got := ownCgroup(ft, read, envOf(nil)); got != "user.slice/a.scope" {
		t.Fatalf("got %q", got)
	}
	ft = &fakeT{}
	v1 := func(string) ([]byte, error) { return []byte("12:cpu:/x\n"), nil }
	ownCgroup(ft, v1, envOf(map[string]string{RequireEnv: "1"}))
	if ft.fatal == "" {
		t.Fatal("cgroup v1 при PA_REQUIRE_NETNS=1 должен падать")
	}
}
