package grouprun

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/dropout"
	"per-app-routing/internal/userunit"
)

const (
	selfPid = 4242
	uid1000 = uint32(1000)
)

type fakeCgroups struct {
	cg    map[string]string
	err   map[string]error
	calls int
}

func (f *fakeCgroups) ControlGroup(_ context.Context, unit string) (string, error) {
	f.calls++
	if err := f.err[unit]; err != nil {
		return "", err
	}
	return f.cg[unit], nil
}

// world - подставные /proc и /sys/fs/cgroup: процессы с родителями и cgroup юнитов с процессами.
type world struct {
	uid    uint32
	proc   fstest.MapFS
	cgroup fstest.MapFS
	mgr    *fakeCgroups
}

func newWorld() *world {
	return &world{uid: uid1000, proc: fstest.MapFS{}, cgroup: fstest.MapFS{}, mgr: &fakeCgroups{cg: map[string]string{}, err: map[string]error{}}}
}

func (w *world) userCg() string { return "/" + dropout.CgroupDir(w.uid) }

func (w *world) proc_(pid, ppid int, comm string) {
	w.proc[fmt.Sprintf("%d/stat", pid)] = &fstest.MapFile{Data: []byte(fmt.Sprintf("%d (%s) S %d 1 1 0 -1 4194560 0\n", pid, comm, ppid))}
}

// unit кладёт юнит по пути cgroup (после user@<uid>.service/) и процессы в него.
func (w *world) unit(name, rel string, pids ...int) {
	cg := w.userCg() + "/" + rel
	w.mgr.cg[name] = cg
	var b strings.Builder
	for _, p := range pids {
		fmt.Fprintf(&b, "%d\n", p)
	}
	w.cgroup[strings.TrimPrefix(cg, "/")+"/cgroup.procs"] = &fstest.MapFile{Data: []byte(b.String())}
}

func (w *world) tracker(set dropout.Set, groups ...string) *Tracker {
	if groups == nil {
		groups = []string{"vpn"}
	}
	return &Tracker{Group: "vpn", UID: w.uid, Self: selfPid, Groups: groups, Set: set, Proc: w.proc, Cgroup: w.cgroup, Mgr: w.mgr}
}

func ownDropIn(dir, group string) userunit.DropIn {
	return userunit.DropIn{Dir: dir, Data: appbind.Content(group, appbind.Section(dir)), Own: true}
}

func TestTrackerDecidesByWhereTheCommandsDescendantLies(t *testing.T) {
	const unit = "app-com.google.Chrome-5000.scope"
	cases := []struct {
		name  string
		setup func(w *world)
		want  bool
	}{
		{"потомок вне группы", func(w *world) { w.proc_(5000, selfPid, "chrome"); w.unit(unit, "app.slice/"+unit, 5000) }, true},
		{"внук: цепочка родителей до pa run", func(w *world) {
			w.proc_(5000, 4900, "chrome")
			w.proc_(4900, 4800, "sh")
			w.proc_(4800, selfPid, "google-chrome")
			w.unit(unit, "app.slice/"+unit, 5000)
		}, true},
		{"юнит прямо под менеджером пользователя", func(w *world) { w.proc_(5000, selfPid, "c"); w.unit(unit, unit, 5000) }, true},
		{"вложенный slice вне групп", func(w *world) {
			w.proc_(5000, selfPid, "c")
			w.unit(unit, "app.slice/inner.slice/"+unit, 5000)
		}, true},
		{"потомок в cgroup внутри юнита", func(w *world) {
			w.proc_(5000, selfPid, "c")
			w.unit(unit, "app.slice/"+unit+"/sub/deep", 5000)
			w.mgr.cg[unit] = w.userCg() + "/app.slice/" + unit
			w.cgroup[strings.TrimPrefix(w.userCg(), "/")+"/app.slice/"+unit+"/cgroup.procs"] = &fstest.MapFile{}
		}, true},
		{"юнит в slice группы запуска", func(w *world) { w.proc_(5000, selfPid, "c"); w.unit(unit, "vpn.slice/"+unit, 5000) }, false},
		{"юнит в slice другой группы пользователя", func(w *world) { w.proc_(5000, selfPid, "c"); w.unit(unit, "work.slice/"+unit, 5000) }, false},
		{"чужой процесс: родитель не pa run", func(w *world) { w.proc_(5000, 1, "dbus"); w.unit(unit, "app.slice/"+unit, 5000) }, false},
		{"в юните и чужой, и потомок", func(w *world) {
			w.proc_(5000, 1, "other")
			w.proc_(5001, selfPid, "c")
			w.unit(unit, "app.slice/"+unit, 5000, 5001)
		}, true},
		{"сам pa run в юните не потомок", func(w *world) { w.proc_(selfPid, 100, "pa"); w.unit(unit, "app.slice/"+unit, selfPid) }, false},
		{"в юните нет процессов", func(w *world) { w.unit(unit, "app.slice/"+unit) }, false},
		{"путь cgroup пуст: юнит не запущен", func(w *world) { w.mgr.cg[unit] = "" }, false},
		{"юнит исчез: менеджер ответил ошибкой", func(w *world) { w.mgr.err[unit] = errors.New("нет юнита") }, false},
		{"юнит под менеджером другого пользователя", func(w *world) {
			w.proc_(5000, selfPid, "c")
			w.mgr.cg[unit] = "/user.slice/user-1001.slice/user@1001.service/app.slice/" + unit
			w.cgroup["user.slice/user-1001.slice/user@1001.service/app.slice/"+unit+"/cgroup.procs"] = &fstest.MapFile{Data: []byte("5000\n")}
		}, false},
		{"процесс исчез из /proc до чтения", func(w *world) { w.unit(unit, "app.slice/"+unit, 5000) }, false},
	}
	for _, c := range cases {
		w := newWorld()
		c.setup(w)
		_, got := w.tracker(dropout.Set{}, "vpn", "work").Check(context.Background(), unit)
		if got != c.want {
			t.Errorf("%s: сообщено %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTrackerIgnoresUnitsOfOtherTypes(t *testing.T) {
	w := newWorld()
	w.proc_(5000, selfPid, "c")
	for _, name := range []string{"x.slice", "x.socket", "dbus", "x.scope.d"} {
		w.unit(name, "app.slice/"+name, 5000)
		if _, ok := w.tracker(dropout.Set{}).Check(context.Background(), name); ok {
			t.Errorf("%s сообщён", name)
		}
	}
	if w.mgr.calls != 0 {
		t.Errorf("менеджера спросили %d раз о юнитах не scope и не service", w.mgr.calls)
	}
}

func TestTrackerReportsUnitOnce(t *testing.T) {
	const unit = "app-com.google.Chrome-5000.scope"
	w := newWorld()
	w.proc_(5000, selfPid, "c")
	w.unit(unit, "app.slice/"+unit, 5000)
	tr := w.tracker(dropout.Set{})
	if _, ok := tr.Check(context.Background(), unit); !ok {
		t.Fatal("первое сообщение пропало")
	}
	for i := 0; i < 3; i++ {
		if _, ok := tr.Check(context.Background(), unit); ok {
			t.Fatal("юнит назван повторно")
		}
	}
}

func TestTrackerSeesProcessThatArrivesAfterTheFirstSignal(t *testing.T) {
	const unit = "app-com.google.Chrome-5000.scope"
	w := newWorld()
	w.unit(unit, "app.slice/"+unit) // UnitNew: юнит есть, процесс ещё не в нём
	tr := w.tracker(dropout.Set{})
	if _, ok := tr.Check(context.Background(), unit); ok {
		t.Fatal("пустой юнит назван")
	}
	w.proc_(5000, selfPid, "chrome") // переход в active: процесс пришёл
	w.unit(unit, "app.slice/"+unit, 5000)
	if d, ok := tr.Check(context.Background(), unit); !ok || d.Unit != unit {
		t.Fatalf("процесс, пришедший после первого сигнала, не найден: %+v, %v", d, ok)
	}
}

func TestTrackerHint(t *testing.T) {
	const uuid = "0a1b2c3d-4e5f-6789-abcd-ef0123456789"
	set := dropout.NewSet([]userunit.DropIn{ownDropIn("app-foo-.scope.d", "vpn"), ownDropIn("app-foo@.service.d", "vpn")}, []string{"vpn"})
	cases := []struct {
		unit string
		want Departure
	}{
		// id набора группы целым компонентом: prefixes
		{"app-newl-foo-1.scope", Departure{Unit: "app-newl-foo-1.scope", Hint: HintPrefix, Value: "app-newl-foo-.scope"}},
		{"app-newl-foo@x.service", Departure{Unit: "app-newl-foo@x.service", Hint: HintPrefix, Value: "app-newl-foo@.service"}},
		// id набора есть, но префикс не выводится (id не перед - и @): id по схеме запускателя
		{"app-foo.1-77.scope", Departure{Unit: "app-foo.1-77.scope", Hint: HintApps, Value: "foo.1"}},
		// id набора есть, префикс не выводится, схема не распознана
		{"x-foo.scope", Departure{Unit: "x-foo.scope", Hint: HintNone}},
		// накрыто привязкой группы
		{"app-foo-1.scope", Departure{Unit: "app-foo-1.scope", Hint: HintCovered}},
		// id набора нет: apps по схеме запускателя
		{"app-com.google.Chrome-5000.scope", Departure{Unit: "app-com.google.Chrome-5000.scope", Hint: HintApps, Value: "com.google.Chrome"}},
		{"app-gnome-org.gnome.Calculator-9.scope", Departure{Unit: "app-gnome-org.gnome.Calculator-9.scope", Hint: HintApps, Value: "org.gnome.Calculator"}},
		{"app-flatpak-org.mozilla.firefox-9.scope", Departure{Unit: "app-flatpak-org.mozilla.firefox-9.scope", Hint: HintApps, Value: "org.mozilla.firefox"}},
		{"app-org.kde.kate@abc.service", Departure{Unit: "app-org.kde.kate@abc.service", Hint: HintApps, Value: "org.kde.kate"}},
		{"snap.discord.discord-" + uuid + ".scope", Departure{Unit: "snap.discord.discord-" + uuid + ".scope", Hint: HintApps, Value: "discord_discord"}},
		// схема не распознана
		{"run-r0123456789abcdef.scope", Departure{Unit: "run-r0123456789abcdef.scope", Hint: HintNone}},
		{"vte-spawn-1.scope", Departure{Unit: "vte-spawn-1.scope", Hint: HintNone}},
	}
	for _, c := range cases {
		w := newWorld()
		w.proc_(5000, selfPid, "c")
		w.unit(c.unit, "app.slice/"+c.unit, 5000)
		got, ok := w.tracker(set).Check(context.Background(), c.unit)
		if !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v (%v), want %+v", c.unit, got, ok, c.want)
		}
	}
}

func TestTrackerHintUsesOnlyTheRunGroupsSet(t *testing.T) {
	// id другой группы в имени юнита - не id набора группы запуска: prefixes для неё apply отверг бы.
	set := dropout.NewSet([]userunit.DropIn{ownDropIn("app-bar-.scope.d", "work")}, []string{"vpn"})
	w := newWorld()
	const unit = "app-newl-bar-1.scope"
	w.proc_(5000, selfPid, "c")
	w.unit(unit, "app.slice/"+unit, 5000)
	if d, ok := w.tracker(set).Check(context.Background(), unit); !ok || d.Hint != HintNone {
		t.Fatalf("%+v, %v", d, ok)
	}
}

func TestDepartureLines(t *testing.T) {
	cases := []struct {
		d    Departure
		want []string
	}{
		{Departure{Unit: "app-newl-foo-1.scope", Hint: HintPrefix, Value: "app-newl-foo-.scope"}, []string{
			"процесс команды ушёл из группы vpn в юнит app-newl-foo-1.scope",
			"добавьте в группу vpn в конфиге: prefixes: ['app-newl-foo-.scope']",
			"затем sudo pa apply и перезапуск приложения"}},
		{Departure{Unit: "app-com.google.Chrome-5.scope", Hint: HintApps, Value: "com.google.Chrome"}, []string{
			"процесс команды ушёл из группы vpn в юнит app-com.google.Chrome-5.scope",
			"добавьте в группу vpn в конфиге: apps: ['com.google.Chrome']",
			"затем sudo pa apply и перезапуск приложения"}},
		{Departure{Unit: "run-r1.scope", Hint: HintNone}, []string{
			"процесс команды ушёл из группы vpn в юнит run-r1.scope",
			"схема имени не распознана, сообщите о ней"}},
	}
	for _, c := range cases {
		if got := c.d.Lines("vpn"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v:\n%q\nwant\n%q", c.d, got, c.want)
		}
	}
	covered := Departure{Unit: "app-foo-1.scope", Hint: HintCovered}.Lines("vpn")
	if len(covered) != 2 || !strings.Contains(covered[1], "daemon-reload") {
		t.Errorf("накрытый привязкой: %q", covered)
	}
}

func TestParentOfReadsFieldsAfterTheLastParenthesis(t *testing.T) {
	proc := fstest.MapFS{
		"10/stat": &fstest.MapFile{Data: []byte("10 (a) b (c d) S 77 1\n")},
		"11/stat": &fstest.MapFile{Data: []byte("garbage")},
		"12/stat": &fstest.MapFile{Data: []byte("12 (x) S\n")},
	}
	if p, ok := parentOf(proc, 10); !ok || p != 77 {
		t.Errorf("имя со скобками и пробелами: %d, %v", p, ok)
	}
	for _, pid := range []int{11, 12, 13} {
		if _, ok := parentOf(proc, pid); ok {
			t.Errorf("pid %d: разобрано", pid)
		}
	}
}

func TestDescendsStopsOnCyclesAndInit(t *testing.T) {
	w := newWorld()
	w.proc_(10, 11, "a")
	w.proc_(11, 10, "b") // цикл
	w.proc_(20, 1, "c")
	tr := w.tracker(dropout.Set{})
	if tr.descends(10) || tr.descends(20) || tr.descends(1) {
		t.Fatal("цикл или init приняты за потомка")
	}
}

func TestTrackerWalkLimits(t *testing.T) {
	const unit = "app-newl-deep-1.scope"
	base := "app.slice/" + unit
	nest := func(n int) string { return base + strings.Repeat("/d", n) }
	cases := []struct {
		name string
		rel  func(w *world) string // cgroup, где лежит потомок
		want bool
	}{
		{"на предельной глубине", func(*world) string { return nest(maxCgroupDepth) }, true},
		{"глубже предела", func(*world) string { return nest(maxCgroupDepth + 1) }, false},
		{"в пределе числа каталогов", func(w *world) string {
			for i := 0; i < maxCgroupDirs-2; i++ {
				w.cgroup[fmt.Sprintf("%s/%s/a%03d/cgroup.procs", strings.TrimPrefix(w.userCg(), "/"), base, i)] = &fstest.MapFile{}
			}
			return base + "/z"
		}, true},
		{"за пределом числа каталогов", func(w *world) string {
			for i := 0; i < maxCgroupDirs; i++ {
				w.cgroup[fmt.Sprintf("%s/%s/a%03d/cgroup.procs", strings.TrimPrefix(w.userCg(), "/"), base, i)] = &fstest.MapFile{}
			}
			return base + "/z"
		}, false},
	}
	for _, c := range cases {
		w := newWorld()
		w.proc_(5000, selfPid, "c")
		w.mgr.cg[unit] = w.userCg() + "/" + base
		w.cgroup[strings.TrimPrefix(w.userCg(), "/")+"/"+base+"/cgroup.procs"] = &fstest.MapFile{}
		rel := c.rel(w)
		w.cgroup[strings.TrimPrefix(w.userCg(), "/")+"/"+rel+"/cgroup.procs"] = &fstest.MapFile{Data: []byte("5000\n")}
		if _, got := w.tracker(dropout.Set{}).Check(context.Background(), unit); got != c.want {
			t.Errorf("%s: сообщено %v, want %v", c.name, got, c.want)
		}
	}
}

func TestDescendsAncestryLimit(t *testing.T) {
	for _, c := range []struct {
		links int
		want  bool
	}{{maxAncestry, true}, {maxAncestry + 1, false}} {
		w := newWorld()
		for i := 0; i < c.links; i++ {
			parent := 10000 + i + 1
			if i == c.links-1 {
				parent = selfPid
			}
			w.proc_(10000+i, parent, "p")
		}
		if got := w.tracker(dropout.Set{}).descends(10000); got != c.want {
			t.Errorf("цепочка из %d процессов: %v, want %v", c.links, got, c.want)
		}
	}
}
