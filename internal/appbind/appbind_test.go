package appbind

import (
	"slices"
	"strings"
	"testing"

	"per-app-routing/internal/desktop"
)

func TestValidID(t *testing.T) {
	for _, id := range []string{"discord", "discord_discord", "org.kde.kate", "a+b", "A-1", "0ad", strings.Repeat("a", 128)[:60]} {
		if err := ValidID(id); err != nil {
			t.Errorf("%q: %v", id, err)
		}
	}
	for _, id := range []string{"", "a.desktop", "-a", "a b", "a/b", "яндекс", strings.Repeat("a", 129), "a\n", "gnome", "flatpak"} {
		if ValidID(id) == nil {
			t.Errorf("%q принят", id)
		}
	}
}

func TestValidIDRejectsIDWhoseDirNameExceedsLimit(t *testing.T) {
	// каждый "+" и "-" экранируется в 4 байта, имя каталога вылезает за 255 при id в пределах 128
	id := strings.Repeat("-", 0) + "a" + strings.Repeat("+", 70)
	if err := ValidID(id); err == nil || !strings.Contains(err.Error(), "255") {
		t.Fatalf("ValidID = %v", err)
	}
}

func TestEscapeMatchesSystemdScopeNames(t *testing.T) {
	for in, want := range map[string]string{
		"discord":         "discord",
		"patest-desk":     `patest\x2ddesk`,
		"org.kde.kate":    "org.kde.kate",
		"a+b":             `a\x2bb`,
		"discord_discord": "discord_discord",
	} {
		if got := Escape(in); got != want {
			t.Errorf("Escape(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPrefixesAreFourSchemesWithSections(t *testing.T) {
	got := Prefixes("patest-desk")
	want := []Unit{
		{`app-patest\x2ddesk-.scope.d`, "Scope"},
		{`app-patest\x2ddesk@.service.d`, "Service"},
		{`app-gnome-patest\x2ddesk-.scope.d`, "Scope"},
		{`app-flatpak-patest\x2ddesk-.scope.d`, "Scope"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Prefixes = %v, want %v", got, want)
	}
}

func TestSnapPrefix(t *testing.T) {
	u, ok := SnapPrefix("discord", "discord")
	if !ok || u.Dir != "snap.discord.discord-.scope.d" || u.Section != "Scope" {
		t.Fatalf("SnapPrefix = %v, %v", u, ok)
	}
	for _, c := range [][2]string{{"", "a"}, {"a", ""}, {"a b", "a"}, {"a", "../x"}, {"a+b", "c"}, {"-a", "b"}} {
		if _, ok := SnapPrefix(c[0], c[1]); ok {
			t.Errorf("SnapPrefix(%q, %q) принят", c[0], c[1])
		}
	}
}

func TestUnitPrefix(t *testing.T) {
	for dir, want := range map[string][2]string{
		"app-x-.scope.d":    {"app-x-", "scope"},
		"app-x@.service.d":  {"app-x@", "service"},
		"snap.a.b-.scope.d": {"snap.a.b-", "scope"},
	} {
		if p, typ := UnitPrefix(dir); p != want[0] || typ != want[1] {
			t.Errorf("UnitPrefix(%q) = %q, %q, want %v", dir, p, typ, want)
		}
	}
}

func TestContentAndGroupOfRoundTrip(t *testing.T) {
	for _, sec := range []string{"Scope", "Service"} {
		data := Content("vpn", sec)
		if !strings.HasPrefix(string(data), "# per-app-routing: ") {
			t.Fatalf("нет маркера: %q", data)
		}
		if !strings.Contains(string(data), "\n["+sec+"]\nSlice=vpn.slice\n") {
			t.Fatalf("содержимое: %q", data)
		}
		if g, ok := GroupOf(data); !ok || g != "vpn" {
			t.Fatalf("GroupOf = %q, %v", g, ok)
		}
	}
	for _, bad := range []string{"", "Slice=.slice\n", "Slice=vpn\n", "# x\n[Scope]\n"} {
		if g, ok := GroupOf([]byte(bad)); ok {
			t.Errorf("GroupOf(%q) = %q", bad, g)
		}
	}
}

func dirsOf(p Plan) []string {
	var out []string
	for d := range p.Want {
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

func idDirs(ids ...string) []string {
	var out []string
	for _, id := range ids {
		for _, u := range Prefixes(id) {
			out = append(out, u.Dir)
		}
	}
	slices.Sort(out)
	return out
}

func TestComputeWithoutIndexGivesFourDirsPerID(t *testing.T) {
	p := Compute([]GroupApps{{Name: "vpn", Apps: []string{"a", "b"}}}, nil)
	if got, want := dirsOf(p), idDirs("a", "b"); !slices.Equal(got, want) {
		t.Fatalf("Want = %v, want %v", got, want)
	}
	if len(p.Conflicts) != 0 || !slices.Equal(p.Members["vpn"], []string{"a", "b"}) {
		t.Fatalf("plan = %+v", p)
	}
	for d, w := range p.Want {
		if w.Group != "vpn" || w.Name != d || w.Section != Section(d) {
			t.Errorf("%s: %+v", d, w)
		}
	}
}

func TestComputeNeverBindsReservedNeighbor(t *testing.T) {
	ix := desktop.IndexOf([]desktop.Entry{{ID: "chrome", Key: "exe:/opt/c"}, {ID: "gnome", Key: "exe:/opt/c"}, {ID: "flatpak", Key: "exe:/opt/c"}}, nil)
	p := Compute([]GroupApps{{Name: "vpn", Apps: []string{"chrome"}}}, ix)
	if got, want := dirsOf(p), idDirs("chrome"); !slices.Equal(got, want) {
		t.Fatalf("Want = %v, want %v", got, want)
	}
	if len(p.Notes) != 2 {
		t.Fatalf("Notes = %v", p.Notes)
	}
}

func TestComputeAddsNeighborsByExecutable(t *testing.T) {
	ix := desktop.IndexOf(
		[]desktop.Entry{{ID: "chrome", Key: "exe:/opt/c"}, {ID: "chrome-incognito", Key: "exe:/opt/c"}, {ID: "other", Key: "exe:/opt/o"}},
		[]desktop.Entry{{ID: "chrome-autostart", Key: "exe:/opt/c"}})
	p := Compute([]GroupApps{{Name: "vpn", Apps: []string{"chrome"}}}, ix)
	if got, want := dirsOf(p), idDirs("chrome", "chrome-incognito", "chrome-autostart"); !slices.Equal(got, want) {
		t.Fatalf("Want = %v, want %v", got, want)
	}
	for _, d := range p.Want {
		if d.App != "chrome" {
			t.Errorf("%s: App = %q", d.Name, d.App)
		}
	}
}

func TestComputeSnapAddsSnapDir(t *testing.T) {
	ix := desktop.IndexOf([]desktop.Entry{{ID: "discord_discord", Key: "snap:discord.discord", Snap: true, SnapName: "discord", SnapApp: "discord"}}, nil)
	p := Compute([]GroupApps{{Name: "vpn", Apps: []string{"discord_discord"}}}, ix)
	if _, ok := p.Want["snap.discord.discord-.scope.d"]; !ok {
		t.Fatalf("нет snap-каталога: %v", dirsOf(p))
	}
}

func TestComputeSnapWithBadNameIsNotedNotWritten(t *testing.T) {
	ix := desktop.IndexOf([]desktop.Entry{{ID: "x_y", Path: "/p/x_y.desktop", Snap: true, SnapName: "a b", SnapApp: "y"}}, nil)
	p := Compute([]GroupApps{{Name: "vpn", Apps: []string{"x_y"}}}, ix)
	if len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "/p/x_y.desktop") {
		t.Fatalf("Notes = %v", p.Notes)
	}
	if got, want := dirsOf(p), idDirs("x_y"); !slices.Equal(got, want) {
		t.Fatalf("Want = %v", got)
	}
}

func TestComputeSharedExecutableOfTwoGroupsIsConflictForBoth(t *testing.T) {
	ix := desktop.IndexOf([]desktop.Entry{{ID: "a", Key: "exe:/x"}, {ID: "b", Key: "exe:/x"}, {ID: "c", Key: "exe:/c"}}, nil)
	p := Compute([]GroupApps{{Name: "g2", Apps: []string{"b", "c"}}, {Name: "g1", Apps: []string{"a"}}}, ix)
	if got, want := dirsOf(p), idDirs("c"); !slices.Equal(got, want) {
		t.Fatalf("Want = %v, want %v", got, want)
	}
	if len(p.Conflicts) != 8 {
		t.Fatalf("конфликтов %d, want 8 (a и b по 4 каталога)", len(p.Conflicts))
	}
	for _, c := range p.Conflicts {
		if !slices.Equal(c.Groups, []string{"g1", "g2"}) {
			t.Errorf("%+v", c)
		}
	}
}

func TestComputeIsOrderIndependent(t *testing.T) {
	ix := desktop.IndexOf([]desktop.Entry{{ID: "a", Key: "exe:/x"}, {ID: "b", Key: "exe:/x"}}, nil)
	one := Compute([]GroupApps{{Name: "g1", Apps: []string{"a"}}, {Name: "g2", Apps: []string{"b"}}}, ix)
	two := Compute([]GroupApps{{Name: "g2", Apps: []string{"b"}}, {Name: "g1", Apps: []string{"a"}}}, ix)
	if len(one.Conflicts) != len(two.Conflicts) || !slices.Equal(dirsOf(one), dirsOf(two)) {
		t.Fatalf("%+v != %+v", one, two)
	}
}

func TestEnvContentIsMarked(t *testing.T) {
	data := string(EnvContent())
	first, rest, _ := strings.Cut(data, "\n")
	if !strings.HasPrefix(first, "# per-app-routing: ") || rest != "KDE_APPLICATIONS_AS_SERVICE=1\n" {
		t.Fatalf("содержимое %q", data)
	}
}

func TestValidPrefix(t *testing.T) {
	for _, p := range []string{"app-vscode-.scope", "app-new-code-.service", "app-new-code@.service", "a-.scope", "0-.scope", "app-org.kde.kate-.scope", "app-a:b_c-.scope", `app-a\x2db-.scope`, "App-X-.scope"} {
		if err := ValidPrefix(p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
	for _, p := range []string{
		"", "app-x", "app-x.scope", "app-x-.slice", "app-x@.scope", "-x-.scope", ".x-.scope", "app x-.scope", "app/x-.scope",
		"app-x-.scope.d", "app-x-1.scope", "app-я-.scope", "app-x-.scope\n", "@.service", "-.scope", "app-x-.desktop",
		"app-" + strings.Repeat("a", 260) + "-.scope",
	} {
		if ValidPrefix(p) == nil {
			t.Errorf("%q принят", p)
		}
	}
	if err := ValidPrefix("app-" + strings.Repeat("a", 251) + "-.scope"); err == nil || !strings.Contains(err.Error(), "255") {
		t.Errorf("длина имени каталога: %v", err)
	}
}

func TestUnitBase(t *testing.T) {
	for in, want := range map[string][2]string{
		"app-x-1.scope":   {"app-x-1", "scope"},
		"app-x@a.service": {"app-x@a", "service"},
		"vpn.slice":       {"vpn.slice", ""},
		"x.scope.d":       {"x.scope.d", ""},
		"":                {"", ""},
	} {
		if b, typ := UnitBase(in); b != want[0] || typ != want[1] {
			t.Errorf("UnitBase(%q) = %q, %q, want %v", in, b, typ, want)
		}
	}
}

func TestComponentEndsTakesOnlyWholeComponents(t *testing.T) {
	for _, c := range []struct {
		base, id string
		want     []int
	}{
		{"app-code-1", "code", []int{8}},
		{"app-vscode-1", "code", nil},
		{"app-codec-1", "code", nil},
		{"code", "code", []int{4}},
		{"code-1", "code", []int{4}},
		{"app-new-code", "code", []int{12}},
		{"app-code@abc", "code", []int{8}},
		{"app-org.kde.kate-1", "kate", []int{16}},
		{"app-org.kde.kate-1", "org.kde.kate", []int{16}},
		{"app-code-code-2", "code", []int{8, 13}},
		{"app-code", "", nil},
		{"app-co", "code", nil},
		{`app-a\x2db-1`, "a-b", nil},
		{`app-a\x2db-1`, `a\x2db`, []int{10}},
	} {
		if got := ComponentEnds(c.base, c.id); !slices.Equal(got, c.want) {
			t.Errorf("ComponentEnds(%q, %q) = %v, want %v", c.base, c.id, got, c.want)
		}
	}
}

func TestHasComponentEscapesIDAndIgnoresUnitSuffix(t *testing.T) {
	for _, c := range []struct {
		name, id string
		want     bool
	}{
		{"app-code-.scope", "code", true},
		{"app-code@.service", "code", true},
		{"app-vscode-.scope", "code", false},
		{"app-patest-desk-1.scope", "patest-desk", false},
		{`app-patest\x2ddesk-1.scope`, "patest-desk", true},
		{"app-new-code.scope", "scope", false},
		{"app-new-code", "code", true},
	} {
		if got := HasComponent(c.name, c.id); got != c.want {
			t.Errorf("HasComponent(%q, %q) = %v", c.name, c.id, got)
		}
	}
}

func TestUnescapeInvertsEscape(t *testing.T) {
	for _, id := range []string{"discord", "patest-desk", "a+b", "org.kde.kate", "a_b:c", "x y"} {
		if got := Unescape(Escape(id)); got != id {
			t.Errorf("Unescape(Escape(%q)) = %q", id, got)
		}
	}
	for in, want := range map[string]string{`a\xZZb`: `a\xZZb`, `a\x2`: `a\x2`, `a\`: `a\`, `\x41`: "A"} {
		if got := Unescape(in); got != want {
			t.Errorf("Unescape(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestComputePrefixClaimsDirectoryOfItsGroup(t *testing.T) {
	p := Compute([]GroupApps{{Name: "vpn", Apps: []string{"code"}, Prefixes: []string{"app-new-code-.scope", "app-new-code@.service"}}}, nil)
	for dir, section := range map[string]string{"app-new-code-.scope.d": "Scope", "app-new-code@.service.d": "Service"} {
		w, ok := p.Want[dir]
		if !ok || w.Group != "vpn" || w.Section != section || !w.Prefix || w.ID != "code" {
			t.Errorf("%s: %+v, %v", dir, w, ok)
		}
	}
	if len(p.Rejected) != 0 || len(p.Want) != 6 {
		t.Fatalf("Want %v, Rejected %v", dirsOf(p), p.Rejected)
	}
}

func TestComputeRejectsPrefixWithoutIDOfGroup(t *testing.T) {
	p := Compute([]GroupApps{
		{Name: "vpn", Apps: []string{"code"}, Prefixes: []string{"app-other-.scope", "app-gnome-.scope", "app-vscode-.scope", "bad", "app-new-code-.scope"}},
		{Name: "bare", Prefixes: []string{"app-new-code-.scope"}},
	}, nil)
	want := []Rejected{{"bare", "app-new-code-.scope"}, {"vpn", "app-other-.scope"}, {"vpn", "app-gnome-.scope"}, {"vpn", "app-vscode-.scope"}, {"vpn", "bad"}}
	if !slices.Equal(p.Rejected, want) {
		t.Fatalf("Rejected = %v, want %v", p.Rejected, want)
	}
	if _, ok := p.Want["app-new-code-.scope.d"]; !ok || len(p.Conflicts) != 0 {
		t.Fatalf("Want %v, Conflicts %v", dirsOf(p), p.Conflicts)
	}
	for d := range p.Want {
		if strings.Contains(d, "other") || strings.Contains(d, "bad") || strings.Contains(d, "app-vscode-.scope.d") {
			t.Errorf("записан %s", d)
		}
	}
}

func TestComputePrefixEqualToSetDirectoryIsNotConflict(t *testing.T) {
	p := Compute([]GroupApps{{Name: "vpn", Apps: []string{"code"}, Prefixes: []string{"app-code-.scope"}}}, nil)
	if got, want := dirsOf(p), idDirs("code"); !slices.Equal(got, want) || len(p.Conflicts) != 0 {
		t.Fatalf("Want %v, Conflicts %v", got, p.Conflicts)
	}
}

func TestComputePrefixOfTwoGroupsIsConflictMarkedPrefix(t *testing.T) {
	p := Compute([]GroupApps{
		{Name: "a", Apps: []string{"code"}, Prefixes: []string{"app-code.x-.scope"}},
		{Name: "b", Apps: []string{"code.x"}},
	}, nil)
	if len(p.Conflicts) != 1 {
		t.Fatalf("Conflicts = %+v", p.Conflicts)
	}
	c := p.Conflicts[0]
	if c.Dir != "app-code.x-.scope.d" || !slices.Equal(c.Groups, []string{"a", "b"}) || !c.Prefix {
		t.Fatalf("Conflict = %+v", c)
	}
	if _, ok := p.Want[c.Dir]; ok {
		t.Fatal("конфликтный каталог в Want")
	}
}

func TestComputePrefixUsesNeighborIDOnlyWhenScanSucceeded(t *testing.T) {
	ix := desktop.IndexOf([]desktop.Entry{{ID: "chrome", Key: "exe:/opt/c"}, {ID: "chrome-incognito", Key: "exe:/opt/c"}}, nil)
	g := []GroupApps{{Name: "vpn", Apps: []string{"chrome"}, Prefixes: []string{"app-new-chrome\\x2dincognito-.scope"}}}
	if p := ComputeScanned(g, ix, true); len(p.Rejected) != 0 {
		t.Fatalf("сосед при удавшемся поиске: Rejected = %v", p.Rejected)
	}
	if p := ComputeScanned(g, ix, false); len(p.Rejected) != 1 {
		t.Fatalf("сосед при неудавшемся поиске принят: Rejected = %v", p.Rejected)
	}
	own := []GroupApps{{Name: "vpn", Apps: []string{"chrome"}, Prefixes: []string{"app-new-chrome-.scope"}}}
	if p := ComputeScanned(own, ix, false); len(p.Rejected) != 0 {
		t.Fatalf("id из apps при неудавшемся поиске отклонён: %v", p.Rejected)
	}
}

func TestPlanWarningsNamesConflictsOncePerGroupSetAndRejectedPrefixes(t *testing.T) {
	p := Plan{
		Conflicts: []Conflict{
			{Dir: "d1", Groups: []string{"a", "b"}, Apps: []string{"x"}},
			{Dir: "d2", Groups: []string{"a", "b"}, Apps: []string{"x", "y"}},
			{Dir: "d3", Groups: []string{"c", "d"}, Apps: []string{"z"}, Prefix: true},
		},
		Rejected: []Rejected{{"vpn", "app-bad-"}},
	}
	got := p.Warnings("alice")
	want := []string{
		"пользователь alice: группы a, b делят исполняемый файл (приложения x, y): drop-in не записан ни одной группе, каталогов 2",
		"пользователь alice: группы c, d претендуют на один каталог drop-in через prefixes или apps (приложения z): drop-in не записан ни одной группе, каталогов 1",
		"пользователь alice: группа vpn: префикс \"app-bad-\" не содержит целым компонентом id из apps группы или соседа по исполняемому файлу: drop-in не записан",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	if len((Plan{}).Warnings("alice")) != 0 {
		t.Fatal("пустой план без предупреждений")
	}
}
