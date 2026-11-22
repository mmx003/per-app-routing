package tui_test

import (
	"os/exec"
	"strings"
	"testing"
)

func goList(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("go", append([]string{"list"}, args...)...).CombinedOutput() // #nosec G204 -- аргументы заданы тестом
	if err != nil {
		t.Fatalf("go list %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// Интерфейс и черновик не тянут пакеты, которые меняют систему: nftables, netlink и фазы apply.
func TestInterfaceAndDraftDoNotImportSystemChangingPackages(t *testing.T) {
	for _, pkg := range []string{"per-app-routing/internal/tui", "per-app-routing/internal/draft"} {
		deps := goList(t, "-deps", "-f", "{{.ImportPath}}", pkg)
		for _, bad := range []string{"nftables", "netlink", "internal/nftmark", "internal/nftmasq", "internal/nfttable", "internal/route", "internal/apply"} {
			for _, d := range strings.Fields(deps) {
				if strings.Contains(d, bad) {
					t.Errorf("%s тянет %s", pkg, d)
				}
			}
		}
	}
}

// Библиотека интерфейса ограничена пакетом tui и командой pa (ADR-0005).
func TestOnlyTuiAndCmdImportTerminalLibraries(t *testing.T) {
	out := goList(t, "-f", "{{.ImportPath}}|{{join .Imports \" \"}}", "per-app-routing/...")
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		pkg, imps, _ := strings.Cut(l, "|")
		if !strings.Contains(imps, "charm.land/") && !strings.Contains(imps, "charmbracelet/") {
			continue
		}
		if pkg != "per-app-routing/internal/tui" && pkg != "per-app-routing/cmd/pa" {
			t.Errorf("%s импортирует библиотеку терминала", pkg)
		}
	}
}
