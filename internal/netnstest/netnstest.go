// Package netnstest перезапускает тестовый бинарник в своём user+net namespace: сеть хоста тест не трогает.
package netnstest

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

const (
	// RequireEnv=1 превращает пропуск теста в падение: гейт, который тихо пропускается, ничего не проверяет.
	RequireEnv = "PA_REQUIRE_NETNS"
	innerEnv   = "PA_NETNSTEST_INNER"
)

// T - то, что Run берёт от *testing.T; отдельный интерфейс даёт проверить сам Run подставным значением.
type T interface {
	Helper()
	Skipf(format string, args ...any)
	Fatalf(format string, args ...any)
}

type seams struct {
	getenv   func(string) string
	lookPath func(string) (string, error)
	run      func(path string, args, env []string) ([]byte, error)
}

func liveSeams() seams {
	return seams{getenv: os.Getenv, lookPath: exec.LookPath, run: func(path string, args, env []string) ([]byte, error) {
		cmd := exec.Command(path, args...) // #nosec G702 G204 -- перезапуск собственного тестового бинарника
		cmd.Env = env
		return cmd.CombinedOutput()
	}}
}

// Run снаружи перезапускает тест в `unshare -rn`, проверяет `--- PASS` вложенного прогона и возвращает false; внутри namespace возвращает true.
func Run(t *testing.T, testName string) bool {
	t.Helper()
	return run(t, testName, liveSeams())
}

func run(t T, testName string, s seams) bool {
	t.Helper()
	if s.getenv(innerEnv) != "" {
		return true
	}
	path, err := s.lookPath("unshare")
	if err != nil {
		unavailable(t, s.getenv, "нет unshare: %v", err)
		return false
	}
	env := append(os.Environ(), innerEnv+"="+testName)
	out, err := s.run(path, []string{"-rn", os.Args[0], "-test.run=^" + testName + "$", "-test.v", "-test.count=1"}, env)
	if err != nil && strings.Contains(string(out), "unshare:") {
		unavailable(t, s.getenv, "user namespace недоступен: %s", out)
		return false
	}
	if err != nil || !strings.Contains(string(out), "--- PASS: "+testName) {
		t.Fatalf("прогон в netns: %v\n%s", err, out)
	}
	return false
}

// unavailable: окружения для теста нет - пропуск, а при PA_REQUIRE_NETNS=1 падение.
func unavailable(t T, getenv func(string) string, format string, args ...any) {
	t.Helper()
	if getenv(RequireEnv) == "1" {
		t.Fatalf(format, args...)
		return
	}
	t.Skipf(format, args...)
}

// OwnCgroup - путь cgroup текущего процесса относительно корня cgroup v2: настоящий каталог, у которого есть id.
func OwnCgroup(t *testing.T) string {
	t.Helper()
	return ownCgroup(t, os.ReadFile, os.Getenv)
}

func ownCgroup(t T, read func(string) ([]byte, error), getenv func(string) string) string {
	t.Helper()
	b, err := read("/proc/self/cgroup")
	if err != nil {
		unavailable(t, getenv, "нет /proc/self/cgroup: %v", err)
		return ""
	}
	line := strings.TrimSpace(string(b))
	i := strings.LastIndex(line, ":")
	if !strings.HasPrefix(line, "0::") || i < 0 {
		unavailable(t, getenv, "не cgroup v2: %s", line)
		return ""
	}
	return strings.TrimPrefix(line[i+1:], "/")
}
