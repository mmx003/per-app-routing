package apply

import (
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"per-app-routing/internal/config"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/state"
)

const oneGroup = "groups:\n  vpn:\n    user: alice\n    exit: Office\n"

func at(t *testing.T, idx int, what string) int {
	t.Helper()
	if idx < 0 {
		t.Fatalf("в журнале нет: %s", what)
	}
	return idx
}

// find - номер первой записи журнала, в которой есть все подстроки.
func (f *fake) find(subs ...string) int {
	return slices.IndexFunc(f.log, func(s string) bool {
		for _, x := range subs {
			if !strings.Contains(s, x) {
				return false
			}
		}
		return true
	})
}

func TestRunRefusesNonRoot(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.euid = 1000
	e.paths.Config = filepath.Join(t.TempDir(), "нет-такого.yaml")
	if code := e.run(); code != CodeNotRoot {
		t.Fatalf("код %d, want %d", code, CodeNotRoot)
	}
	if !strings.Contains(e.stderr.String(), "нужен root") {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
	if len(e.f.log) != 0 {
		t.Fatalf("вызовы: %v", e.f.log)
	}
	if _, err := os.Stat(e.paths.StateDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("каталог состояния создан без root: %v", err)
	}
}

func TestRunBadConfigReportsEveryErrorAndTouchesNothing(t *testing.T) {
	e := newEnv(t, "groups:\n  my-vpn:\n    user: alice\n    exit: Office\n  ok:\n    user: alice\n    exit: Office\n    routes: []\n")
	if code := e.run(); code != CodeConfig {
		t.Fatalf("код %d, want %d; stderr %s", code, CodeConfig, e.stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(e.stderr.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], ":2:") || !strings.Contains(lines[1], ":8:") {
		t.Fatalf("сообщения: %q", lines)
	}
	if len(e.f.log) != 0 {
		t.Fatalf("вызовы записи: %v", e.f.log)
	}
	if _, err := os.Stat(e.paths.StateDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("каталог состояния создан при ошибке конфига: %v", err)
	}
}

func TestRunMissingConfigIsNotEmptyConfig(t *testing.T) {
	e := newEnv(t, oneGroup)
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	if err := os.Remove(e.paths.Config); err != nil {
		t.Fatal(err)
	}
	if code := e.run(); code != CodeConfig {
		t.Fatalf("код %d, want %d", code, CodeConfig)
	}
	if len(e.f.log) != 0 {
		t.Fatalf("при отсутствующем конфиге система тронута: %v", e.f.log)
	}
}

func TestRunAppliesInOrderWithoutLeak(t *testing.T) {
	e := newEnv(t, oneGroup)
	var stateAtFirstRule string
	e.f.onRuleAdd = func() {
		if stateAtFirstRule == "" {
			stateAtFirstRule = e.state()
		}
	}
	if code := e.run(); code != 0 {
		t.Fatalf("код %d: %s", code, e.stderr.String())
	}
	f := e.f
	order := []struct{ what, prefix string }{
		{"запись юнита", "WriteUnit vpn"}, {"перечитывание", "Reload 1000"}, {"включение", "Enable vpn.slice"}, {"запуск", "Start vpn.slice"},
		{"masquerade", "SyncMasq"}, {"маршрут", "RouteAdd"}, {"lookup", "RuleAdd 2 prio=1000 mark=0x1000 lookup 1000"},
		{"prohibit", "RuleAdd 2 prio=1001 mark=0x1000 prohibit"}, {"метка", "SetMarks vpn"},
	}
	prev := -1
	for _, o := range order {
		i := at(t, f.idx(o.prefix), o.what)
		if i <= prev {
			t.Fatalf("%s (%d) раньше предыдущего шага (%d): %v", o.what, i, prev, f.log)
		}
		prev = i
	}
	if n := f.count("RuleAdd"); n != 4 {
		t.Fatalf("правил %d, want 4 (lookup и prohibit для v4 и v6): %v", n, f.log)
	}
	if !strings.Contains(stateAtFirstRule, "\"vpn\"") {
		t.Fatalf("при первом RuleAdd состояние ещё не записано: %q", stateAtFirstRule)
	}
	if got := masqNames(f.masq); !slices.Equal(got, []string{"vpn/0x1000/vpn"}) {
		t.Fatalf("masquerade %v", got)
	}
	var dsts []string
	for _, r := range f.routes[1000] {
		dsts = append(dsts, r.Dst.String())
		if r.Protocol != 0xa5 {
			t.Errorf("маршрут %v без protocol 0xa5", r.Dst)
		}
	}
	slices.Sort(dsts)
	if want := []string{"0.0.0.0/0", "10.2.0.0/24", "::/0", "fd02::/64"}; !slices.Equal(dsts, want) {
		t.Fatalf("таблица группы %v, want %v", dsts, want)
	}
	entries, _ := os.ReadDir(e.paths.StateDir)
	var names []string
	for _, en := range entries {
		names = append(names, en.Name())
	}
	if !slices.Equal(names, []string{"lock", "state.json"}) {
		t.Fatalf("в каталоге состояния %v", names)
	}
}

func TestRunSecondRunChangesNothing(t *testing.T) {
	e := newEnv(t, oneGroup)
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	before := e.state()
	if code := e.run(); code != 0 {
		t.Fatalf("код %d: %s", code, e.stderr.String())
	}
	if len(e.f.log) != 0 {
		t.Fatalf("повторный apply изменил систему: %v", e.f.log)
	}
	if !strings.Contains(e.stdout.String(), "изменений нет") {
		t.Fatalf("вывод: %q", e.stdout.String())
	}
	if e.state() != before {
		t.Fatal("состояние переписано")
	}
}

func TestRunSkipsUserWhoIsNotLoggedIn(t *testing.T) {
	e := newEnv(t, "groups:\n  a:\n    user: alice\n    exit: Office\n  b:\n    user: bob\n    exit: Office\n")
	e.f.running[1001] = false
	if code := e.run(); code != CodePartial {
		t.Fatalf("код %d, want %d", code, CodePartial)
	}
	if !strings.Contains(e.stderr.String(), "группа b: пропущена - менеджер пользователя bob не запущен") {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
	f := e.f
	if f.idx("WriteUnit b") >= 0 || f.find("RuleAdd", "mark=0x1001") >= 0 {
		t.Fatalf("пропущенная группа тронута: %v", f.log)
	}
	if f.idx("SetMarks a") < 0 || strings.Contains(strings.Join(f.log, "\n"), "SetMarks a,b") {
		t.Fatalf("метки: %v", f.log)
	}
	if !strings.Contains(e.state(), "\"b\"") {
		t.Fatal("номера пропущенной группы не сохранены")
	}
}

func TestRunRuleAddFailureKeepsGroupOutOfMarks(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.ruleAddErr = errors.New("boom")
	if code := e.run(); code != CodePartial {
		t.Fatalf("код %d", code)
	}
	if !strings.Contains(e.stderr.String(), "группа vpn: ip rule") {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
	if e.f.idx("SetMarks") >= 0 || len(e.f.marks) != 0 {
		t.Fatalf("метка группы без её правил загружена: %v", e.f.log)
	}
}

func TestRunForeignUnitFileSkipsGroup(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.foreign["vpn"] = true
	if code := e.run(); code != CodePartial {
		t.Fatalf("код %d", code)
	}
	if !strings.Contains(e.stderr.String(), "файл юнита не от утилиты") {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
	if e.f.idx("RouteAdd") >= 0 || e.f.idx("RuleAdd") >= 0 || e.f.idx("SetMarks") >= 0 {
		t.Fatalf("группа с чужим юнитом применена: %v", e.f.log)
	}
}

func TestRunInactiveExitHasNoDefaultNoMasqueradeButProhibit(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{}
	if code := e.run(); code != 0 {
		t.Fatalf("код %d: %s", code, e.stderr.String())
	}
	for _, r := range e.f.routes[1000] {
		if ones, _ := r.Dst.Mask.Size(); ones == 0 {
			t.Fatalf("default-маршрут в таблице группы при неактивном выходе: %v", r.Dst)
		}
	}
	if len(e.f.masq) != 0 {
		t.Fatalf("masquerade при неактивном выходе: %v", e.f.masq)
	}
	if e.f.count("RuleAdd 2 prio=1001 mark=0x1000 prohibit") != 1 || len(e.f.marks) != 1 {
		t.Fatalf("strict-группа без выхода должна иметь prohibit и метку: %v", e.f.log)
	}
}

func TestRunNetworkManagerFailureFailsClosed(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exitsErr = errors.New("шина недоступна")
	if code := e.run(); code != CodePartial {
		t.Fatalf("код %d", code)
	}
	if !strings.Contains(e.stderr.String(), "NetworkManager") {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
	for _, r := range e.f.routes[1000] {
		if ones, _ := r.Dst.Mask.Size(); ones == 0 {
			t.Fatalf("default-маршрут при недоступном NetworkManager: %v", r.Dst)
		}
	}
}

func TestRunStrictChangeOrderAroundMarks(t *testing.T) {
	e := newEnv(t, "groups:\n  a:\n    user: alice\n    exit: Office\n    strict: false\n")
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	if n := len(e.f.rules); n != 2 {
		t.Fatalf("при strict=false правил %d, want 2 (только lookup)", n)
	}
	e.setConfig("groups:\n  a:\n    user: alice\n    exit: Office\n  b:\n    user: alice\n    exit: Office\n")
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	f := e.f
	prohibit := at(t, f.find("RuleAdd", "mark=0x1000", "prohibit"), "prohibit группы a")
	marks := at(t, f.idx("SetMarks"), "SetMarks")
	if prohibit > marks {
		t.Fatalf("prohibit (%d) после перестройки меток (%d): %v", prohibit, marks, f.log)
	}
	if f.idx("RuleDel") >= 0 {
		t.Fatalf("лишнее снятие правил: %v", f.log)
	}
	e.setConfig("groups:\n  a:\n    user: alice\n    exit: Office\n    strict: false\n  b:\n    user: alice\n    exit: Office\n  c:\n    user: alice\n    exit: Office\n")
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	del := at(t, f.find("RuleDel", "mark=0x1000", "prohibit"), "снятие prohibit группы a")
	if del < at(t, f.idx("SetMarks"), "SetMarks") {
		t.Fatalf("prohibit снят до перестройки меток: %v", f.log)
	}
	if f.find("RuleDel", "mark=0x1000", "lookup") >= 0 {
		t.Fatalf("снят lookup: %v", f.log)
	}
}

func TestRunRemovedGroupIsTornDownInSafeOrder(t *testing.T) {
	e := newEnv(t, oneGroup)
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	e.setConfig("groups: {}\n")
	if code := e.run(); code != 0 {
		t.Fatalf("код %d: %s", code, e.stderr.String())
	}
	f := e.f
	marks := at(t, f.idx("SetMarks "), "метка снята")
	masq := at(t, f.last("SyncMasq"), "masquerade снят")
	lookup := at(t, f.find("RuleDel", "lookup"), "снятие lookup")
	prohibit := at(t, f.find("RuleDel", "prohibit"), "снятие prohibit")
	route := at(t, f.idx("RouteDel"), "снятие маршрутов")
	disable := at(t, f.idx("Disable vpn.slice"), "выключение юнита")
	remove := at(t, f.idx("RemoveUnit vpn"), "удаление файла")
	chain := []int{marks, masq, lookup, prohibit, route, disable, remove}
	if !slices.IsSorted(chain) {
		t.Fatalf("порядок снятия %v нарушен: %v", chain, f.log)
	}
	if f.idx("Stop") >= 0 {
		t.Fatalf("запущенный slice остановлен: %v", f.log)
	}
	if len(f.rules) != 0 || len(f.routes[1000]) != 0 || len(f.masq) != 0 || len(f.marks) != 0 || f.units["vpn"] {
		t.Fatalf("остатки группы: rules=%v routes=%v masq=%v marks=%v", f.rules, f.routes[1000], f.masq, f.marks)
	}
	st, err := state.Load(e.paths.StateDir)
	if err != nil || len(st.Groups) != 0 {
		t.Fatalf("состояние %v, %v", st, err)
	}
}

func TestRunRemovedGroupWithoutUserSessionFinishesNextTime(t *testing.T) {
	e := newEnv(t, oneGroup)
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	e.setConfig("groups: {}\n")
	e.f.running[1000] = false
	if code := e.run(); code != 0 || !strings.Contains(e.stderr.String(), "доделает следующий apply") {
		t.Fatalf("код %d: %s", code, e.stderr.String())
	}
	if e.f.idx("RemoveUnit vpn") < 0 || e.f.idx("Disable") >= 0 {
		t.Fatalf("без менеджера файл удаляется, Disable нет: %v", e.f.log)
	}
	if !strings.Contains(e.state(), "unit_pending") {
		t.Fatalf("флаг unit_pending не записан: %s", e.state())
	}
	e.f.running[1000] = true
	if code := e.run(); code != 0 {
		t.Fatalf("код %d: %s", code, e.stderr.String())
	}
	if e.f.idx("Disable vpn.slice") < 0 {
		t.Fatalf("Disable не доделан: %v", e.f.log)
	}
	if st, _ := state.Load(e.paths.StateDir); len(st.Groups) != 0 {
		t.Fatalf("запись осталась: %v", st)
	}
}

func TestRunForeignObjectsAndNumbersAreRespected(t *testing.T) {
	e := newEnv(t, oneGroup)
	foreign := netlink.NewRule()
	foreign.Family, foreign.Priority, foreign.Mark, foreign.Table = netlink.FAMILY_V4, 1000, 0x1000, 1000
	own := netlink.NewRule()
	own.Family, own.Priority, own.Mark, own.Table, own.Protocol = netlink.FAMILY_V4, 1500, 0x77, 77, 0xa5
	e.f.rules = []netlink.Rule{*foreign, *own}
	e.f.routes[77] = []netlink.Route{{Family: netlink.FAMILY_V4, Table: 77, LinkIndex: wlpIdx, Protocol: unix.RTPROT_STATIC}}
	if code := e.run(); code != 0 {
		t.Fatalf("код %d: %s", code, e.stderr.String())
	}
	st, _ := state.Load(e.paths.StateDir)
	g := st.Groups["vpn"]
	if g.Table == 1000 || g.Mark == 0x1000 || g.Priority == 1000 || g.Priority == 999 {
		t.Fatalf("выбраны занятые чужим правилом номера: %+v", g)
	}
	e.setConfig("groups: {}\n")
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	if len(e.f.rules) != 2 || len(e.f.routes[77]) != 1 {
		t.Fatalf("чужие объекты тронуты: rules=%v routes=%v", e.f.rules, e.f.routes[77])
	}
}

func TestRunReloadsMarksWhenSliceIsRecreated(t *testing.T) {
	e := newEnv(t, oneGroup)
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	e.f.ids[SlicePath(config.Group{UID: 1000, Name: "vpn"})]++
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	if !slices.Equal(e.f.log, []string{"SetMarks vpn"}) {
		t.Fatalf("журнал %v, want только перезагрузка метки", e.f.log)
	}
}

func TestRunRepairsDeletedRuleAndUnit(t *testing.T) {
	e := newEnv(t, oneGroup)
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	e.f.rules = slices.DeleteFunc(e.f.rules, func(r netlink.Rule) bool { return r.Family == netlink.FAMILY_V6 })
	delete(e.f.units, "vpn")
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	if e.f.count("RuleAdd 10") != 2 || e.f.idx("WriteUnit vpn") < 0 || e.f.idx("Reload") < 0 {
		t.Fatalf("журнал %v", e.f.log)
	}
	if e.f.idx("SetMarks") >= 0 || e.f.idx("Enable") >= 0 || e.f.idx("Start") >= 0 {
		t.Fatalf("лишние изменения: %v", e.f.log)
	}
}

func TestProductCodeDoesNotSpawnProcesses(t *testing.T) {
	var bad []string
	for _, root := range []string{"../../internal", "../../cmd/pa"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "netnstest" {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, im := range f.Imports {
				if im.Path.Value == "\"os/exec\"" {
					bad = append(bad, path)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(bad) > 0 {
		t.Fatalf("os/exec в продуктовом коде: %v", bad)
	}
}
