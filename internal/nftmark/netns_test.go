package nftmark

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/nftables"
)

const inNetnsEnv = "NFTMARK_IN_NETNS"

// ownCgroup - путь cgroup текущего процесса: настоящий каталог, у которого есть id.
func ownCgroup(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Skip("нет /proc/self/cgroup:", err)
	}
	line := strings.TrimSpace(string(b))
	i := strings.LastIndex(line, ":")
	if !strings.HasPrefix(line, "0::") || i < 0 {
		t.Skip("не cgroup v2:", line)
	}
	return strings.TrimPrefix(line[i+1:], "/")
}

// TestApplyCheckKernelRoundTrip загружает правило в ядро и читает его обратно - в своём user+net namespace, без root.
func TestApplyCheckKernelRoundTrip(t *testing.T) {
	if os.Getenv(inNetnsEnv) == "" {
		path, err := exec.LookPath("unshare")
		if err != nil {
			t.Skip("нет unshare")
		}
		cmd := exec.Command( // #nosec G702 G204 -- перезапуск собственного тестового бинарника
			path, "-rn", os.Args[0], "-test.run=^TestApplyCheckKernelRoundTrip$", "-test.v")
		cmd.Env = append(os.Environ(), inNetnsEnv+"=1")
		out, err := cmd.CombinedOutput()
		if err != nil && strings.Contains(string(out), "unshare:") {
			t.Skipf("user namespace недоступен: %s", out)
		}
		if err != nil || !strings.Contains(string(out), "--- PASS") {
			t.Fatalf("прогон в netns: %v\n%s", err, out)
		}
		return
	}
	cg := ownCgroup(t)
	c, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	groups := []Group{{Name: "grp", Path: cg, Mark: 0x64}}
	if err := Apply(c, "pa", CgroupRoot, groups); err != nil {
		t.Fatal(err)
	}
	st, err := Check(c, "pa", CgroupRoot, groups)
	if err != nil {
		t.Fatal(err)
	}
	if len(st) != 1 || st[0].Stale() {
		t.Fatalf("после загрузки: %+v, want не устарело", st)
	}
	parent := cg[:strings.LastIndex(cg, "/")]
	st, err = Check(c, "pa", CgroupRoot, []Group{{Name: "grp", Path: parent, Mark: 0x64}})
	if err != nil {
		t.Fatal(err)
	}
	if !st[0].Stale() {
		t.Fatalf("другой cgroup: %+v, want устарело", st)
	}
}
