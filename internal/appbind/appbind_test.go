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

func TestEnvContentIsMarkedAndServiceModeSet(t *testing.T) {
	data := string(EnvContent())
	if !ServiceModeSet([]string{"A=b", "KDE_APPLICATIONS_AS_SERVICE=1"}) || ServiceModeSet([]string{"KDE_APPLICATIONS_AS_SERVICE=0", "KDE_APPLICATIONS_AS_SCOPE=1"}) {
		t.Fatal("ServiceModeSet ошибается")
	}
	first, rest, _ := strings.Cut(data, "\n")
	if !strings.HasPrefix(first, "# per-app-routing: ") || rest != "KDE_APPLICATIONS_AS_SERVICE=1\n" {
		t.Fatalf("содержимое %q", data)
	}
}
