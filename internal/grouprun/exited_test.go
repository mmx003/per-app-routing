package grouprun

import (
	"os"
	"os/exec"
	"testing"
	"testing/fstest"
)

// Контракт с ядром: зомби, чей статус не забран, остаётся читаемым в /proc со своей cgroup, а cmd.Wait после waitExited отдаёт код.
func TestWaitExitedLeavesZombieReadableAndStatusForWait(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := waitExited(cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	proc := os.DirFS("/proc")
	child, err := cgroupOf(proc, cmd.Process.Pid)
	if err != nil || child == "" {
		t.Fatalf("cgroup зомби не прочитана: %q, %v", child, err)
	}
	if !scopeNotCreated(proc, os.Getpid(), cmd.Process.Pid) {
		t.Errorf("процесс в cgroup родителя принят за ушедший в scope: %q", child)
	}
	if err := cmd.Wait(); cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("код %d (%v): статус забран до Wait", cmd.ProcessState.ExitCode(), err)
	}
}

func TestScopeNotCreated(t *testing.T) {
	file := func(cg string) *fstest.MapFile { return &fstest.MapFile{Data: []byte("0::" + cg + "\n")} }
	cases := []struct {
		name string
		proc fstest.MapFS
		want bool
	}{
		{"та же cgroup: scope не создан", fstest.MapFS{"1/cgroup": file("/a"), "2/cgroup": file("/a")}, true},
		{"другая cgroup: процесс в scope", fstest.MapFS{"1/cgroup": file("/a"), "2/cgroup": file("/a/run.scope")}, false},
		{"cgroup ребёнка не читается", fstest.MapFS{"1/cgroup": file("/a")}, false},
		{"cgroup pa run не читается", fstest.MapFS{"2/cgroup": file("/a")}, false},
	}
	for _, c := range cases {
		if got := scopeNotCreated(c.proc, 1, 2); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
