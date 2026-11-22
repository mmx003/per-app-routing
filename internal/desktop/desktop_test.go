package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSplitExec(t *testing.T) {
	for in, want := range map[string][]string{
		"app":                        {"app"},
		"app %U":                     {"app"},
		"app --x %f %F %i %c %k":     {"app", "--x"},
		`"/opt/My App/run" -a "b c"`: {"/opt/My App/run", "-a", "b c"},
		`app "a\"b" "c\\d"`:          {"app", `a"b`, `c\d`},
		"app 100%%":                  {"app", "100%"},
		"  app   x  ":                {"app", "x"},
		`app ""`:                     {"app", ""},
		"env A=1 app":                {"env", "A=1", "app"},
	} {
		got, err := SplitExec(in)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("SplitExec(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{`app "x`, "app %z", "app %"} {
		if _, err := SplitExec(in); !errors.Is(err, ErrExec) {
			t.Errorf("SplitExec(%q) err = %v, want ErrExec", in, err)
		}
	}
}

func TestParseEntry(t *testing.T) {
	f := ParseEntry([]byte("# c\n[Other]\nExec=bad\n[Desktop Entry]\nName=x\nExec=/opt/a\\sb/run %U\nExec[ru]=loc\nExec=second\nHidden=true\nDBusActivatable=true\nX-Flatpak=org.x.Y\nX-SnapInstanceName=snp\n[Desktop Action a]\nExec=act\n"))
	if f.Exec != "/opt/a b/run %U" || !f.Hidden || !f.DBusActivatable || f.XFlatpak != "org.x.Y" || f.SnapInstance != "snp" {
		t.Fatalf("Fields = %+v", f)
	}
	if g := ParseEntry([]byte("[Desktop Entry]\r\nExec=run\r\nHidden=false\r\n")); g.Exec != "run" || g.Hidden {
		t.Fatalf("CRLF: %+v", g)
	}
	if g := ParseEntry([]byte("Exec=run\n")); g.Exec != "" {
		t.Fatalf("вне группы: %+v", g)
	}
}

func TestParseEntryNameTypeAndNoDisplay(t *testing.T) {
	f := ParseEntry([]byte("[Desktop Entry]\nName[ru]=Огненная лиса\nName=Firefox Web Browser\nName=second\nType=Application\nNoDisplay=true\nExec=ff\n"))
	if f.Name != "Firefox Web Browser" || f.Type != "Application" || !f.NoDisplay {
		t.Fatalf("Fields = %+v, want Name без локали (первый), Type, NoDisplay", f)
	}
	g := ParseEntry([]byte("[Desktop Entry]\nName[ru]=только локаль\nType=Link\nNoDisplay=false\n"))
	if g.Name != "" || g.Type != "Link" || g.NoDisplay {
		t.Fatalf("Fields = %+v, want пустой Name при одной локали", g)
	}
}

func exe(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil { // #nosec G306 -- исполняемый файл теста
		t.Fatal(err)
	}
	return p
}

func real(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestIdentity(t *testing.T) {
	root := real(t, t.TempDir())
	bin := filepath.Join(root, "bin")
	snapBin := filepath.Join(root, "snap")
	app := exe(t, filepath.Join(bin, "app"))
	exe(t, filepath.Join(bin, "bash"))
	exe(t, filepath.Join(bin, "snap"))
	exe(t, filepath.Join(bin, "flatpak"))
	exe(t, filepath.Join(bin, "env"))
	if err := os.MkdirAll(snapBin, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(bin, "snap"), filepath.Join(snapBin, "discord")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "alias")
	if err := os.Symlink(app, link); err != nil {
		t.Fatal(err)
	}
	r := Resolver{Path: bin + ":/nonexistent:relative", SnapBin: snapBin}
	for name, c := range map[string]struct {
		argv []string
		want string
	}{
		"имя по PATH":            {[]string{"app", "-x"}, "exe:" + app},
		"абсолютный путь":        {[]string{app}, "exe:" + app},
		"симлинк на тот же файл": {[]string{link}, "exe:" + app},
		"нет в PATH":             {[]string{"nope"}, ""},
		"относительный путь":     {[]string{"./app"}, ""},
		"интерпретатор":          {[]string{"bash", "-c", "app"}, ""},
		"env с присваиванием":    {[]string{"env", "A=1", "app"}, "exe:" + app},
		"env -u":                 {[]string{"env", "-u", "X", "app"}, "exe:" + app},
		"env -S":                 {[]string{"env", "-S", "app"}, ""},
		"env без команды":        {[]string{"env", "A=1"}, ""},
		"snap-команда":           {[]string{filepath.Join(snapBin, "discord")}, "snap:discord.discord"},
		"snap run":               {[]string{"snap", "run", "--shell", "discord.chat"}, "snap:discord.chat"},
		"snap без run":           {[]string{"snap", "list"}, ""},
		"flatpak run":            {[]string{"flatpak", "run", "--branch=stable", "--command", "x", "org.a.B", "arg"}, "flatpak:org.a.B"},
		"flatpak run --":         {[]string{"flatpak", "run", "--", "org.a.B"}, "flatpak:org.a.B"},
		"flatpak не run":         {[]string{"flatpak", "list"}, ""},
		"пусто":                  {nil, ""},
	} {
		if got := Identity(c.argv, r); got != c.want {
			t.Errorf("%s: Identity(%q) = %q, want %q", name, c.argv, got, c.want)
		}
	}
}

func TestKeyPrefersXFlatpakAndSurvivesBadExec(t *testing.T) {
	root := real(t, t.TempDir())
	app := exe(t, filepath.Join(root, "app"))
	if got := Key(Fields{XFlatpak: "org.a.B", Exec: app}, Resolver{}); got != "flatpak:org.a.B" {
		t.Fatalf("Key = %q", got)
	}
	if got := Key(Fields{Exec: app + " %U"}, Resolver{}); got != "exe:"+app {
		t.Fatalf("Key = %q", got)
	}
	for _, e := range []string{"", `app "x`, "app %z"} {
		if got := Key(Fields{Exec: e}, Resolver{Path: root}); got != "" {
			t.Errorf("Key(%q) = %q", e, got)
		}
	}
}

func TestDirsFor(t *testing.T) {
	d := DirsFor("/home/u", nil)
	var apps []string
	for _, x := range d.Apps {
		apps = append(apps, x.Path)
	}
	wantApps := []string{"/home/u/.local/share/applications", "/usr/local/share/applications", "/usr/share/applications", SnapApps, FlatpakApps, "/home/u/.local/share/flatpak/exports/share/applications"}
	if !slices.Equal(apps, wantApps) {
		t.Fatalf("apps = %v", apps)
	}
	if !d.Apps[0].InHome || d.Apps[1].InHome || !d.Apps[5].InHome || !d.Apps[3].Snap || d.Apps[4].Snap {
		t.Fatalf("флаги: %+v", d.Apps)
	}
	if len(d.Autostart) != 2 || d.Autostart[0].Path != "/home/u/.config/autostart" || d.Autostart[1].Path != "/etc/xdg/autostart" {
		t.Fatalf("autostart = %+v", d.Autostart)
	}
}

func TestDirsForEnvironment(t *testing.T) {
	env := []string{"XDG_DATA_HOME=/home/u/data", "XDG_DATA_DIRS=/opt/share:rel/x:/usr/share:/usr/share", "XDG_CONFIG_HOME=rel", "XDG_CONFIG_DIRS=/etc/a", "XDG_DATA_HOME=/home/u/second"}
	d := DirsFor("/home/u/", env)
	var apps []string
	for _, x := range d.Apps[:3] {
		apps = append(apps, x.Path)
	}
	if !slices.Equal(apps, []string{"/home/u/second/applications", "/opt/share/applications", "/usr/share/applications"}) {
		t.Fatalf("apps = %v", apps)
	}
	if d.Autostart[0].Path != "/home/u/.config/autostart" || d.Autostart[1].Path != "/etc/a/autostart" {
		t.Fatalf("autostart = %+v", d.Autostart)
	}
	if got := DirsFor("/home/u", []string{"XDG_DATA_DIRS="}); got.Apps[1].Path != "/usr/local/share/applications" {
		t.Fatalf("пустое значение - умолчание: %+v", got.Apps)
	}
}

// --- Scan ---

type tree struct {
	t    *testing.T
	home string
}

func newTree(t *testing.T) *tree {
	t.Helper()
	home := real(t, t.TempDir())
	return &tree{t: t, home: home}
}

func (tr *tree) put(rel, content string) string {
	tr.t.Helper()
	p := filepath.Join(tr.home, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil { // #nosec G306 -- файл теста
		tr.t.Fatal(err)
	}
	return p
}

func (tr *tree) dirs(rel ...string) Dirs {
	var d Dirs
	for _, r := range rel {
		d.Apps = append(d.Apps, Dir{Path: filepath.Join(tr.home, r), InHome: true})
	}
	return d
}

func uid() uint32 { return uint32(os.Getuid()) } // #nosec G115 -- тест

func scan(tr *tree, d Dirs) (*Index, []error) {
	return Scan(tr.home, uid(), d, Resolver{})
}

func TestScanReadsEntriesWithKeysAndNeighbors(t *testing.T) {
	tr := newTree(t)
	app := exe(t, filepath.Join(tr.home, "bin", "chrome"))
	tr.put("apps/chrome.desktop", "[Desktop Entry]\nExec="+app+" %U\n")
	tr.put("apps/chrome-new.desktop", "[Desktop Entry]\nExec="+app+" --new\nDBusActivatable=true\n")
	tr.put("apps/shell.desktop", "[Desktop Entry]\nExec=bash -c x\n")
	tr.put("apps/readme.txt", "x")
	d := tr.dirs("apps")
	d.Autostart = []Dir{{Path: filepath.Join(tr.home, "auto"), InHome: true}}
	tr.put("auto/chrome-boot.desktop", "[Desktop Entry]\nExec="+app+" --boot\n")
	ix, errs := scan(tr, d)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if len(ix.Apps) != 3 || ix.Apps["chrome"].Key != "exe:"+app || !ix.Apps["chrome-new"].DBusActivatable || ix.Apps["shell"].Key != "" {
		t.Fatalf("Apps = %+v", ix.Apps)
	}
	if got := ix.Neighbors("chrome"); !slices.Equal(got, []string{"chrome-boot", "chrome-new"}) {
		t.Fatalf("Neighbors = %v", got)
	}
	if got := ix.Neighbors("shell"); len(got) != 0 {
		t.Fatalf("у обёртки соседи: %v", got)
	}
	if _, ok := ix.Autostart["chrome-boot"]; !ok {
		t.Fatal("автозапуск не прочитан")
	}
}

func TestScanKeepsNameTypeAndNoDisplayInEntry(t *testing.T) {
	tr := newTree(t)
	tr.put("apps/fox.desktop", "[Desktop Entry]\nName=Fox\nType=Application\nExec=fox\n")
	tr.put("apps/helper.desktop", "[Desktop Entry]\nName=Helper\nType=Application\nNoDisplay=true\nExec=h\n")
	ix, errs := scan(tr, tr.dirs("apps"))
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if e := ix.Apps["fox"]; e.Name != "Fox" || e.Type != "Application" || e.NoDisplay {
		t.Fatalf("fox = %+v", e)
	}
	if e := ix.Apps["helper"]; e.Name != "Helper" || !e.NoDisplay {
		t.Fatalf("helper = %+v: NoDisplay-ярлык установлен, но скрыт", e)
	}
}

func TestScanSymlinkInsideHomeIsReadOutsideIsNot(t *testing.T) {
	tr := newTree(t)
	outside := real(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(outside, "out.desktop"), []byte("[Desktop Entry]\nExec=/x\n"), 0o644); err != nil { // #nosec G306 -- файл теста
		t.Fatal(err)
	}
	tr.put("share/real/in.desktop", "[Desktop Entry]\nExec=/x\n")
	if err := os.MkdirAll(filepath.Join(tr.home, "apps"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"in.desktop":     "../share/real/in.desktop",
		"abs-in.desktop": filepath.Join(tr.home, "share/real/in.desktop"),
		"out.desktop":    filepath.Join(outside, "out.desktop"),
		"up.desktop":     "../../../../../../../../etc/passwd",
	} {
		if err := os.Symlink(target, filepath.Join(tr.home, "apps", name)); err != nil {
			t.Fatal(err)
		}
	}
	ix, errs := scan(tr, tr.dirs("apps"))
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if _, ok := ix.Apps["in"]; !ok {
		t.Error("относительный симлинк внутри дома не прочитан")
	}
	for _, id := range []string{"out", "up"} {
		if _, ok := ix.Apps[id]; ok {
			t.Errorf("симлинк %s наружу прочитан", id)
		}
	}
}

func TestScanDirSymlinkedOutsideHomeIsSkipped(t *testing.T) {
	tr := newTree(t)
	outside := real(t, t.TempDir())
	if err := os.WriteFile(filepath.Join(outside, "o.desktop"), []byte("[Desktop Entry]\nExec=/x\n"), 0o644); err != nil { // #nosec G306 -- файл теста
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(tr.home, "apps")); err != nil {
		t.Fatal(err)
	}
	ix, errs := scan(tr, tr.dirs("apps"))
	if len(errs) != 0 || len(ix.Apps) != 0 {
		t.Fatalf("Apps = %v, errs = %v", ix.Apps, errs)
	}
}

func TestScanFIFOAndBigFilesAreIgnoredWithoutBlocking(t *testing.T) {
	tr := newTree(t)
	if err := os.MkdirAll(filepath.Join(tr.home, "apps"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(tr.home, "apps", "fifo.desktop"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr.put("apps/big.desktop", "[Desktop Entry]\nExec=/x\n"+strings.Repeat("#", MaxFile))
	tr.put("apps/ok.desktop", "[Desktop Entry]\nExec=/x\n")
	ix, errs := scan(tr, tr.dirs("apps"))
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if len(ix.Apps) != 1 || ix.Apps["ok"].ID == "" {
		t.Fatalf("Apps = %v", ix.Apps)
	}
}

func TestScanFirstDirWinsAndHiddenMasks(t *testing.T) {
	tr := newTree(t)
	tr.put("a/x.desktop", "[Desktop Entry]\nExec=/first\n")
	tr.put("b/x.desktop", "[Desktop Entry]\nExec=/second\n")
	tr.put("a/gone.desktop", "[Desktop Entry]\nHidden=true\n")
	tr.put("b/gone.desktop", "[Desktop Entry]\nExec=/second\n")
	ix, errs := scan(tr, tr.dirs("a", "b"))
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if ix.Apps["x"].Path != filepath.Join(tr.home, "a/x.desktop") {
		t.Fatalf("x = %+v", ix.Apps["x"])
	}
	if _, ok := ix.Apps["gone"]; ok {
		t.Fatal("Hidden=true не маскирует ярлык следующего каталога")
	}
}

func TestScanSubdirectoryIDsAndDepth(t *testing.T) {
	tr := newTree(t)
	tr.put("apps/kde/org.k.desktop", "[Desktop Entry]\nExec=/x\n")
	tr.put("apps/a/b/c/d/deep.desktop", "[Desktop Entry]\nExec=/x\n")
	tr.put("apps/a/b/c/ok.desktop", "[Desktop Entry]\nExec=/x\n")
	ix, errs := scan(tr, tr.dirs("apps"))
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if _, ok := ix.Apps["kde-org.k"]; !ok {
		t.Fatalf("Apps = %v", ix.Apps)
	}
	if _, ok := ix.Apps["a-b-c-ok"]; !ok {
		t.Fatalf("глубина 3 не читается: %v", ix.Apps)
	}
	if _, ok := ix.Apps["a-b-c-d-deep"]; ok {
		t.Fatal("глубина 4 прочитана")
	}
}

func TestScanAutostartIgnoresSubdirectories(t *testing.T) {
	tr := newTree(t)
	tr.put("auto/a.desktop", "[Desktop Entry]\nExec=/x\n")
	tr.put("auto/sub/b.desktop", "[Desktop Entry]\nExec=/x\n")
	ix, _ := scan(tr, Dirs{Autostart: []Dir{{Path: filepath.Join(tr.home, "auto"), InHome: true}}})
	if len(ix.Autostart) != 1 {
		t.Fatalf("Autostart = %v", ix.Autostart)
	}
}

func TestScanMissingDirsAreSilent(t *testing.T) {
	tr := newTree(t)
	ix, errs := scan(tr, tr.dirs("nope", "a/b"))
	if len(errs) != 0 || len(ix.Apps) != 0 {
		t.Fatalf("errs = %v", errs)
	}
}

func TestScanForeignOwnedHomeIsError(t *testing.T) {
	tr := newTree(t)
	tr.put("apps/x.desktop", "[Desktop Entry]\nExec=/x\n")
	ix, errs := Scan(tr.home, uid()+1, tr.dirs("apps"), Resolver{})
	if len(errs) != 1 || len(ix.Apps) != 0 || !strings.Contains(errs[0].Error(), "принадлежит uid") {
		t.Fatalf("errs = %v, apps = %v", errs, ix.Apps)
	}
}

func TestScanSystemDirRequiresOwnerAndNoGroupOrOtherWrite(t *testing.T) {
	tr := newTree(t)
	sys := real(t, t.TempDir())
	if err := os.Chmod(sys, 0o755); err != nil { // #nosec G302 -- каталог теста; umask 002 дал бы запись группе
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sys, "s.desktop"), []byte("[Desktop Entry]\nExec=/x\n"), 0o644); err != nil { // #nosec G306 -- файл теста
		t.Fatal(err)
	}
	old := systemOwner
	systemOwner = uid()
	t.Cleanup(func() { systemOwner = old })
	d := Dirs{Apps: []Dir{{Path: sys}}}
	if ix, errs := scan(tr, d); len(errs) != 0 || len(ix.Apps) != 1 {
		t.Fatalf("каталог владельца: apps = %v, errs = %v", ix.Apps, errs)
	}
	for _, mode := range []os.FileMode{0o775, 0o757} {
		if err := os.Chmod(sys, mode); err != nil {
			t.Fatal(err)
		}
		ix, errs := scan(tr, d)
		if len(errs) != 0 || len(ix.Apps) != 0 || len(ix.Notes) != 1 {
			t.Fatalf("режим %o: apps = %v, notes = %v, errs = %v", mode, ix.Apps, ix.Notes, errs)
		}
	}
	systemOwner = uid() + 1
	if err := os.Chmod(sys, 0o755); err != nil { // #nosec G302 -- каталог теста
		t.Fatal(err)
	}
	if ix, _ := scan(tr, d); len(ix.Apps) != 0 || len(ix.Notes) != 1 {
		t.Fatalf("чужой владелец: apps = %v, notes = %v", ix.Apps, ix.Notes)
	}
}

func TestScanSnapDirEntriesCarrySnapNames(t *testing.T) {
	tr := newTree(t)
	sys := real(t, t.TempDir())
	if err := os.Chmod(sys, 0o755); err != nil { // #nosec G302 -- каталог теста; umask 002 дал бы запись группе
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sys, "discord_discord.desktop"), []byte("[Desktop Entry]\nExec=/snap/bin/discord\nX-SnapInstanceName=discord\n"), 0o644); err != nil { // #nosec G306 -- файл теста
		t.Fatal(err)
	}
	old := systemOwner
	systemOwner = uid()
	t.Cleanup(func() { systemOwner = old })
	ix, errs := scan(tr, Dirs{Apps: []Dir{{Path: sys, Snap: true}}})
	e := ix.Apps["discord_discord"]
	if len(errs) != 0 || !e.Snap || e.SnapName != "discord" || e.SnapApp != "discord" || e.Key != "snap:discord.discord" {
		t.Fatalf("entry = %+v, errs = %v", e, errs)
	}
}

func TestScanStopsAtFileLimit(t *testing.T) {
	tr := newTree(t)
	dir := filepath.Join(tr.home, "apps")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for i := range MaxFiles + 5 {
		name := filepath.Join(dir, "a"+strings.Repeat("0", 5-len(itoa(i)))+itoa(i)+".desktop")
		if err := os.WriteFile(name, []byte("[Desktop Entry]\n"), 0o644); err != nil { // #nosec G306 -- файл теста
			t.Fatal(err)
		}
	}
	ix, errs := scan(tr, tr.dirs("apps"))
	if len(errs) != 1 || len(ix.Apps) != MaxFiles {
		t.Fatalf("apps = %d, errs = %v", len(ix.Apps), errs)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for ; i > 0; i /= 10 {
		b = append([]byte{byte('0' + i%10)}, b...)
	}
	return string(b)
}

func TestNeighborsOfAutostartOnlyEntry(t *testing.T) {
	ix := IndexOf([]Entry{{ID: "a", Key: "exe:/x"}}, []Entry{{ID: "b", Key: "exe:/x"}, {ID: "c", Key: "exe:/x"}})
	if got := ix.Neighbors("b"); !slices.Equal(got, []string{"a", "c"}) {
		t.Fatalf("Neighbors = %v", got)
	}
	if got := ix.Neighbors("missing"); len(got) != 0 {
		t.Fatalf("Neighbors = %v", got)
	}
}

func TestScanSystemDirEntriesOpenedFromCheckedDirNotByPath(t *testing.T) {
	tr := newTree(t)
	good, bad := real(t, t.TempDir()), real(t, t.TempDir())
	for root, body := range map[string]string{good: "[Desktop Entry]\nExec=/x\n", bad: "[Desktop Entry]\nExec=/x\nHidden=true\n"} {
		if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil { // #nosec G301 -- каталог теста
			t.Fatal(err)
		}
		for _, p := range []string{root, filepath.Join(root, "sub")} {
			if err := os.Chmod(p, 0o755); err != nil { // #nosec G302 -- каталог теста; umask 002 дал бы запись группе
				t.Fatal(err)
			}
		}
		for _, f := range []string{"x.desktop", "sub/y.desktop"} {
			if err := os.WriteFile(filepath.Join(root, f), []byte(body), 0o644); err != nil { // #nosec G306 -- файл теста
				t.Fatal(err)
			}
		}
	}
	link := filepath.Join(t.TempDir(), "x")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	old, oldHook := systemOwner, afterList
	systemOwner = uid()
	afterList = func(string) {
		_ = os.Remove(link)
		_ = os.Symlink(bad, link)
	}
	t.Cleanup(func() { systemOwner, afterList = old, oldHook })
	ix, errs := scan(tr, Dirs{Apps: []Dir{{Path: link}}})
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if _, ok := ix.Apps["x"]; !ok {
		t.Fatalf("файл открыт по подменённому пути: apps = %v", ix.Apps)
	}
	if _, ok := ix.Apps["sub-y"]; !ok {
		t.Fatalf("подкаталог открыт по подменённому пути: apps = %v", ix.Apps)
	}
}

func TestScanSystemSubdirRequiresNoGroupOrOtherWrite(t *testing.T) {
	tr := newTree(t)
	sys := real(t, t.TempDir())
	body := []byte("[Desktop Entry]\nExec=/x\n")
	for sub, mode := range map[string]os.FileMode{"ok": 0o755, "grp": 0o775, "oth": 0o757} {
		dir := filepath.Join(sys, sub)
		if err := os.Mkdir(dir, 0o755); err != nil { // #nosec G301 -- каталог теста
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "y.desktop"), body, 0o644); err != nil { // #nosec G306 -- файл теста
			t.Fatal(err)
		}
		if err := os.Chmod(dir, mode); err != nil { // #nosec G302 -- каталог теста; запись группе и остальным - предмет проверки
			t.Fatal(err)
		}
	}
	if err := os.Chmod(sys, 0o755); err != nil { // #nosec G302 -- каталог теста; umask 002 дал бы запись группе
		t.Fatal(err)
	}
	old := systemOwner
	systemOwner = uid()
	t.Cleanup(func() { systemOwner = old })
	ix, errs := scan(tr, Dirs{Apps: []Dir{{Path: sys}}})
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if _, ok := ix.Apps["ok-y"]; !ok || len(ix.Apps) != 1 {
		t.Fatalf("читается только подкаталог без записи группе и остальным: apps = %v", ix.Apps)
	}
	if len(ix.Notes) != 2 || !strings.Contains(strings.Join(ix.Notes, "\n"), filepath.Join(sys, "grp")) || !strings.Contains(strings.Join(ix.Notes, "\n"), filepath.Join(sys, "oth")) {
		t.Fatalf("notes = %v", ix.Notes)
	}
}
