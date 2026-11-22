package dropout

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/userunit"
)

type faultFS struct {
	fs.FS
	fail map[string]error
}

func (f faultFS) Open(name string) (fs.File, error) {
	if err := f.fail[name]; err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return f.FS.Open(name)
}

var root = CgroupDir(1000)

func tree(rel ...string) fstest.MapFS {
	m := fstest.MapFS{root: {Mode: fs.ModeDir | 0o755}}
	for _, r := range rel {
		m[root+"/"+r] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
	}
	return m
}

func names(us []Unit) []string {
	var out []string
	for _, u := range us {
		out = append(out, u.Top+"|"+u.Name)
	}
	slices.Sort(out)
	return out
}

func TestCgroupDir(t *testing.T) {
	if got := CgroupDir(1000); got != "user.slice/user-1000.slice/user@1000.service" {
		t.Fatal(got)
	}
}

func TestWalkNotLoggedInIsNotAnError(t *testing.T) {
	tr := Walk(fstest.MapFS{}, 1000, []string{"vpn"})
	if tr.LoggedIn || tr.Err != nil || !tr.Complete() || len(tr.Units) != 0 {
		t.Fatalf("%+v", tr)
	}
}

func TestWalkCollectsUnitsWithTopSliceAndSkipsGroupSlices(t *testing.T) {
	tr := Walk(tree(
		"app.slice/app-a-1.scope",
		"app.slice/app-b@x.service",
		"app.slice/sub.slice/app-c-2.scope",
		"app.slice/vpn.slice/app-d-3.scope", // группа на втором уровне - обычный slice
		"vpn.slice/app-e-4.scope",           // slice группы пропущен
		"vpn.slice/inner.slice/app-f-5.scope",
		"other.slice/app-g-6.scope",
		"app-h-7.scope",
		"app.slice/app-i-8.scope/leaf-9.scope", // внутрь юнита не заходим
		"app.slice/not-a-unit.mount",
		"app.slice/app-k-1.scope.d",
	), 1000, []string{"vpn", "other"})
	want := []string{
		"app.slice|app-a-1.scope",
		"app.slice|app-b@x.service",
		"app.slice|app-c-2.scope",
		"app.slice|app-d-3.scope",
		"app.slice|app-i-8.scope",
		"|app-h-7.scope",
	}
	if got := names(tr.Units); !slices.Equal(got, want) {
		t.Fatalf("Units = %v, want %v", got, want)
	}
	if !tr.LoggedIn || !tr.Complete() {
		t.Fatalf("%+v", tr)
	}
}

func TestWalkIgnoresFilesAndCountsOnlyDirectories(t *testing.T) {
	m := tree("app.slice/app-a-1.scope")
	m[root+"/cgroup.procs"] = &fstest.MapFile{Data: []byte("1\n")}
	m[root+"/app.slice/memory.max"] = &fstest.MapFile{Data: []byte("max\n")}
	if tr := Walk(m, 1000, nil); len(tr.Units) != 1 || !tr.Complete() {
		t.Fatalf("%+v", tr)
	}
}

func TestWalkReadFailureIsKeptAndWalkContinues(t *testing.T) {
	base := tree("app.slice/app-a-1.scope", "a.slice/app-b-2.scope", "b.slice/app-c-3.scope")
	bad := errors.New("доступ")
	tr := Walk(faultFS{base, map[string]error{root + "/a.slice": bad, root + "/b.slice": bad}}, 1000, nil)
	if !errors.Is(tr.Err, bad) || tr.ErrCount != 2 || tr.Complete() {
		t.Fatalf("%+v", tr)
	}
	if got := names(tr.Units); !slices.Equal(got, []string{"app.slice|app-a-1.scope"}) {
		t.Fatalf("Units = %v", got)
	}
}

func TestWalkVanishedDirectoryIsNotAnError(t *testing.T) {
	base := tree("app.slice/app-a-1.scope", "gone.slice/app-b-2.scope")
	tr := Walk(faultFS{base, map[string]error{root + "/gone.slice": fs.ErrNotExist}}, 1000, nil)
	if tr.Err != nil || !tr.Complete() || len(tr.Units) != 1 {
		t.Fatalf("%+v", tr)
	}
}

func TestWalkRootStatFailureIsError(t *testing.T) {
	bad := errors.New("доступ")
	tr := Walk(faultFS{tree(), map[string]error{root: bad}}, 1000, nil)
	if !errors.Is(tr.Err, bad) || tr.LoggedIn || tr.Complete() {
		t.Fatalf("%+v", tr)
	}
}

func TestWalkDepthLimitIsExactlySevenNestedSlices(t *testing.T) {
	chain := func(n int) string {
		var parts []string
		for i := range n {
			parts = append(parts, fmt.Sprintf("s%d.slice", i))
		}
		return strings.Join(parts, "/")
	}
	ok := Walk(tree(chain(7)+"/app-a-1.scope"), 1000, nil)
	if ok.Cut != "" || len(ok.Units) != 1 || !ok.Complete() {
		t.Fatalf("7 slice: %+v", ok)
	}
	cut := Walk(tree("app.slice/app-z-1.scope", chain(8)+"/app-a-1.scope"), 1000, nil)
	if cut.Cut == "" || cut.Complete() || !strings.Contains(cut.Cut, "глубина") {
		t.Fatalf("8 slice: %+v", cut)
	}
	if got := names(cut.Units); !slices.Equal(got, []string{"app.slice|app-z-1.scope"}) {
		t.Fatalf("найденное до обрыва потеряно: %v", got)
	}
}

func TestWalkEntryLimitCutsAndKeepsFound(t *testing.T) {
	m := tree()
	for i := range MaxEntries + 1 {
		m[fmt.Sprintf("%s/app.slice/app-u%05d-1.scope", root, i)] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
	}
	tr := Walk(m, 1000, nil)
	if tr.Cut == "" || !strings.Contains(tr.Cut, "записей") || tr.Complete() {
		t.Fatalf("Cut = %q", tr.Cut)
	}
	if len(tr.Units) != MaxEntries-1 {
		t.Fatalf("юнитов %d, want %d (app.slice сам тратит запись)", len(tr.Units), MaxEntries-1)
	}
	exact := tree()
	for i := range MaxEntries - 1 {
		exact[fmt.Sprintf("%s/app.slice/app-u%05d-1.scope", root, i)] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
	}
	if tr := Walk(exact, 1000, nil); tr.Cut != "" || len(tr.Units) != MaxEntries-1 {
		t.Fatalf("ровно предел: Cut = %q, юнитов %d", tr.Cut, len(tr.Units))
	}
}

func TestWalkGroupSliceDoesNotSpendEntryLimit(t *testing.T) {
	m := tree()
	for i := range MaxEntries + 5 {
		m[fmt.Sprintf("%s/vpn.slice/app-u%05d-1.scope", root, i)] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
	}
	m[root+"/app.slice/app-a-1.scope"] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
	tr := Walk(m, 1000, []string{"vpn"})
	if tr.Cut != "" || len(tr.Units) != 1 {
		t.Fatalf("Cut = %q, юнитов %d", tr.Cut, len(tr.Units))
	}
}

func TestInGroup(t *testing.T) {
	groups := []string{"vpn", "work"}
	for top, want := range map[string]bool{"vpn.slice": true, "work.slice": true, "app.slice": false, "": false, "vpn": false, "vpn.scope": false, "vpn-x.slice": false} {
		if got := InGroup(top, groups); got != want {
			t.Errorf("InGroup(%q) = %v", top, got)
		}
	}
}

func own(dir, group string) userunit.DropIn {
	return userunit.DropIn{Dir: dir, Data: appbind.Content(group, appbind.Section(dir)), Own: true}
}

func TestNewSetTrustsOnlyOwnFilesOfUsersGroups(t *testing.T) {
	foreign := own("app-f-.scope.d", "vpn")
	foreign.Own = false
	broken := own("app-b-.scope.d", "vpn")
	broken.Err = errors.New("симлинк")
	noSlice := userunit.DropIn{Dir: "app-n-.scope.d", Data: []byte("# per-app-routing: x\n[Scope]\nMemoryMax=1G\n"), Own: true}
	s := NewSet([]userunit.DropIn{
		own("app-code@.service.d", "vpn"),
		own("app-code-.scope.d", "vpn"),
		own("app-gnome-code-.scope.d", "vpn"),
		own("app-elsewhere-.scope.d", "elsewhere"),
		own("snap.discord.discord-.scope.d", "work"),
		own("app-new-code-.scope.d", "vpn"),
		foreign, broken, noSlice,
	}, []string{"vpn", "work"})
	wantDirs := []string{"app-code-.scope.d", "app-code@.service.d", "app-gnome-code-.scope.d", "app-new-code-.scope.d", "snap.discord.discord-.scope.d"}
	var gotDirs []string
	for d := range s.dirs {
		gotDirs = append(gotDirs, d)
	}
	slices.Sort(gotDirs)
	if !slices.Equal(gotDirs, wantDirs) {
		t.Fatalf("dirs = %v, want %v", gotDirs, wantDirs)
	}
	want := []setID{{"vpn", "code"}, {"work", "discord"}}
	if !slices.Equal(s.ids, want) {
		t.Fatalf("ids = %v, want %v", s.ids, want)
	}
}

func TestIDOfDir(t *testing.T) {
	for dir, want := range map[string]string{
		"app-code@.service.d":           "code",
		`app-a\x2db@.service.d`:         `a\x2db`,
		"snap.discord.discord-.scope.d": "discord",
		"app-code-.scope.d":             "",
		"app-@.service.d":               "",
		"app-new-code-.scope.d":         "",
		"snap..x-.scope.d":              "",
		"snap.x.y.service.d":            "",
	} {
		got, ok := idOfDir(dir)
		if got != want || ok != (want != "") {
			t.Errorf("idOfDir(%q) = %q, %v, want %q", dir, got, ok, want)
		}
	}
}

func TestCovered(t *testing.T) {
	dirs := map[string]bool{"app-code-.scope.d": true, "app-code@.service.d": true, "app-x-y-.service.d": true, "app-full-1.scope.d": true}
	for _, c := range []struct {
		base, typ string
		want      bool
	}{
		{"app-code-1", "scope", true},
		{"app-code-new-1", "scope", true},
		{"app-code@abc", "service", true},
		{"app-code@abc", "scope", false},
		{"app-code-1", "service", false},
		{"app-x-y-9", "service", true},
		{"app-x-z-9", "service", false},
		{"app-full-1", "scope", true},
		{"app-full-2", "scope", false},
		{"app-new-code-1", "scope", false},
		{"app-vscode-1", "scope", false},
		{"app-code", "scope", false},
	} {
		if got := Covered(dirs, c.base, c.typ); got != c.want {
			t.Errorf("Covered(%q, %q) = %v", c.base, c.typ, got)
		}
	}
}

func TestDerive(t *testing.T) {
	for _, c := range []struct {
		base, typ string
		ends      []int
		want      string
	}{
		{"app-new-code-1", "scope", []int{12}, "app-new-code-.scope"},
		{"app-new-code-1", "service", []int{12}, "app-new-code-.service"},
		{"app-new-code@x", "service", []int{12}, "app-new-code@.service"},
		{"app-new-code@x", "scope", []int{12}, ""},
		{"app-new-code", "scope", []int{12}, ""},
		{"app-new-code.x", "scope", []int{12}, ""},
		{".code-1", "scope", []int{5}, ""},
		{"code-x-code-1", "scope", []int{4, 11}, "code-.scope"},
		{".code-x-code-1", "scope", []int{5, 12}, ""},
		{"app-code-1", "scope", nil, ""},
	} {
		got, ok := Derive(c.base, c.typ, c.ends)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("Derive(%q, %q, %v) = %q, %v, want %q", c.base, c.typ, c.ends, got, ok, c.want)
		}
	}
}

func setOf(groups ...string) Set {
	var ds []userunit.DropIn
	for _, g := range groups {
		id, group, _ := strings.Cut(g, ":")
		ds = append(ds, own("app-"+id+"@.service.d", group), own("app-"+id+"-.scope.d", group))
	}
	return NewSet(ds, []string{"a", "b", "vpn"})
}

func TestFindSelectsOnlyUncoveredOutsideGroupSlices(t *testing.T) {
	set := setOf("code:vpn")
	units := []Unit{
		{"app-new-code-1.scope", "app.slice"},
		{"app-code-2.scope", "app.slice"},
		{"app-new-code-3.scope", "vpn.slice"},
		{"app-new-other-4.scope", "app.slice"},
		{"app-new-vscode-5.scope", "app.slice"},
		{"app-new-code@6.service", "app.slice"},
		{"app-new-code.scope", ""},
		{"app-new-code-7.mount", "app.slice"},
		{"app-new-code-8.scope", "vpn.slice"},
	}
	got := Find(set, units, []string{"vpn"})
	want := []Dropout{
		{Group: "vpn", ID: "code", Unit: "app-new-code-1.scope", Prefix: "app-new-code-.scope"},
		{Group: "vpn", ID: "code", Unit: "app-new-code.scope", Prefix: ""},
		{Group: "vpn", ID: "code", Unit: "app-new-code@6.service", Prefix: "app-new-code@.service"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Find = %+v, want %+v", got, want)
	}
}

func TestFindUnitWithIDsOfTwoGroupsIsOneFindingOfFirstGroup(t *testing.T) {
	set := setOf("x:b", "y:a")
	got := Find(set, []Unit{{"app-new-x-y-1.scope", "app.slice"}}, []string{"a", "b"})
	if len(got) != 1 || got[0].Group != "a" || got[0].ID != "y" {
		t.Fatalf("Find = %+v", got)
	}
}

func TestFindPicksSecondIDOfSameGroupWhenFirstGivesNoPrefix(t *testing.T) {
	set := setOf("a:vpn", "b:vpn")
	got := Find(set, []Unit{{"x-b-a.scope", "app.slice"}}, []string{"vpn"})
	if len(got) != 1 || got[0].ID != "b" || got[0].Prefix != "x-b-.scope" {
		t.Fatalf("Find = %+v", got)
	}
}

func TestFindIsSortedByGroupThenUnit(t *testing.T) {
	set := setOf("x:b", "y:a", "z:a")
	got := Find(set, []Unit{{"app-n-z-2.scope", "app.slice"}, {"app-n-x-1.scope", "app.slice"}, {"app-n-y-3.scope", "app.slice"}, {"app-n-z-1.scope", "app.slice"}}, []string{"a", "b"})
	var units []string
	for _, d := range got {
		units = append(units, d.Group+"/"+d.Unit)
	}
	if want := []string{"a/app-n-y-3.scope", "a/app-n-z-1.scope", "a/app-n-z-2.scope", "b/app-n-x-1.scope"}; !slices.Equal(units, want) {
		t.Fatalf("%v", units)
	}
}

func TestFindEscapedIDMatchesEscapedUnitName(t *testing.T) {
	set := NewSet([]userunit.DropIn{own(`app-patest\x2ddesk@.service.d`, "vpn")}, []string{"vpn"})
	got := Find(set, []Unit{{`app-new-patest\x2ddesk-1.scope`, "app.slice"}, {"app-new-patest-desk-1.scope", "app.slice"}}, []string{"vpn"})
	if len(got) != 1 || got[0].ID != `patest\x2ddesk` || got[0].Prefix != `app-new-patest\x2ddesk-.scope` {
		t.Fatalf("Find = %+v", got)
	}
}

func TestKeyAndOfUserDoNotMixUIDsWithCommonPrefix(t *testing.T) {
	m := Memory{Key(100, "a.scope"): true, Key(1000, "b.scope"): true, Key(1000, "c.scope"): true}
	got := m.OfUser(1000)
	slices.Sort(got)
	if !slices.Equal(got, []string{"1000/b.scope", "1000/c.scope"}) {
		t.Fatalf("OfUser = %v", got)
	}
}

func TestMemoryRoundTripAtomicMode0600AndCreatesDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", MemoryFile)
	m := Memory{Key(1000, "b.scope"): true, Key(1000, "a.scope"): true}
	if err := SaveMemory(path, m); err != nil {
		t.Fatal(err)
	}
	got := LoadMemory(path)
	if len(got) != 2 || !got["1000/a.scope"] || !got["1000/b.scope"] {
		t.Fatalf("Load = %v", got)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v, %v", fi, err)
	}
	b, _ := os.ReadFile(path) // #nosec G304 -- временный каталог теста
	if !strings.Contains(string(b), `"units":["1000/a.scope","1000/b.scope"]`) {
		t.Fatalf("порядок не стабилен: %s", b)
	}
	ents, _ := os.ReadDir(filepath.Dir(path))
	if len(ents) != 1 {
		t.Fatalf("остались временные файлы: %v", ents)
	}
}

func TestLoadMemoryEmptyOnMissingCorruptForeignVersionOrOversize(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, p := range map[string]string{
		"нет файла":  filepath.Join(dir, "none"),
		"мусор":      write("junk", []byte("{не json")),
		"версия":     write("ver", []byte(`{"version":2,"units":["1/a.scope"]}`)),
		"без версии": write("nover", []byte(`{"units":["1/a.scope"]}`)),
		"большой":    write("big", append([]byte(`{"version":1,"units":["`), make([]byte, maxMemory+1)...)),
		"каталог":    dir,
	} {
		got := LoadMemory(p)
		if got == nil || len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
	if got := LoadMemory(write("ok", []byte(`{"version":1,"units":["1/a.scope"]}`))); !got["1/a.scope"] {
		t.Fatalf("корректный файл не прочитан: %v", got)
	}
}

func TestSaveMemoryFailsWhenDirectoryCannotBeCreated(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveMemory(filepath.Join(blocker, "run", MemoryFile), Memory{}); err == nil {
		t.Fatal("запись под файлом удалась")
	}
}

func TestSetCoversAndMatchForOneUnit(t *testing.T) {
	set := NewSet([]userunit.DropIn{own("app-foo-.scope.d", "vpn"), own("app-foo@.service.d", "vpn"), own("app-other-.scope.d", "other")}, []string{"vpn"})
	if !set.Covers("app-foo-1.scope") || !set.Covers("app-foo@x.service") || set.Covers("app-bar-1.scope") || set.Covers("dbus.service.d") || set.Covers("app-foo-1.slice") {
		t.Fatalf("Covers: %+v", set)
	}
	if set.Covers("app-other-1.scope") {
		t.Fatal("каталог чужой группы не входит в набор группы запуска")
	}
	d, ok := set.Match("app-newl-foo-1.scope")
	if !ok || d.ID != "foo" || d.Prefix != "app-newl-foo-.scope" || d.Group != "vpn" {
		t.Fatalf("Match: %+v, %v", d, ok)
	}
	if d, ok := set.Match("x-foo.scope"); !ok || d.Prefix != "" || d.ID != "foo" {
		t.Fatalf("id в конце имени: префикс не выводится, id назван: %+v, %v", d, ok)
	}
	for _, name := range []string{"app-vfoo-1.scope", "app-bar-1.scope", "app-foo-1.slice", "foo", "app-other-1.scope"} {
		if d, ok := set.Match(name); ok {
			t.Errorf("%s: найден %+v", name, d)
		}
	}
}
