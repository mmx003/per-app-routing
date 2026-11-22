package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"per-app-routing/internal/appbind"
)

func lookupOK(name string) (User, error) {
	if name == "ghost" {
		return User{}, errors.New("unknown user")
	}
	return User{UID: 1000, GID: 1000, Home: "/home/" + name}, nil
}

func parse(t *testing.T, src string) (Config, []string) {
	t.Helper()
	cfg, errs := Parse("c.yaml", []byte(src), lookupOK)
	var msgs []string
	for _, e := range errs {
		msgs = append(msgs, e.Error())
	}
	return cfg, msgs
}

func wantErr(t *testing.T, msgs []string, sub string) {
	t.Helper()
	for _, m := range msgs {
		if strings.Contains(m, sub) {
			return
		}
	}
	t.Fatalf("ошибки %q: нет %q", msgs, sub)
}

func TestMinimalGroupGetsDefaults(t *testing.T) {
	cfg, errs := parse(t, "groups:\n  vpn:\n    user: alice\n    exit: office\n")
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	g := cfg.Groups[0]
	if !g.LAN || !g.Strict || g.Name != "vpn" || g.User != "alice" || g.Exit != "office" || g.UID != 1000 || g.Home != "/home/alice" || g.Line != 2 {
		t.Fatalf("group = %+v, want lan=true strict=true и данные пользователя", g)
	}
}

func TestExplicitFlagsAndSortedGroups(t *testing.T) {
	cfg, errs := parse(t, "groups:\n  zed: {user: a, exit: x, lan: false, strict: false}\n  abc: {user: a, exit: y}\n")
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	if cfg.Groups[0].Name != "abc" || cfg.Groups[1].LAN || cfg.Groups[1].Strict {
		t.Fatalf("groups = %+v, want abc первой, у zed lan=false strict=false", cfg.Groups)
	}
}

func TestEmptyGroupsMeansNoGroups(t *testing.T) {
	for _, src := range []string{"groups:\n", "groups: {}\n"} {
		cfg, errs := parse(t, src)
		if len(errs) != 0 || len(cfg.Groups) != 0 {
			t.Errorf("%q: %v %v, want пустой конфиг без ошибок", src, cfg, errs)
		}
	}
}

func TestEmptyFileIsError(t *testing.T) {
	if _, errs := parse(t, ""); len(errs) != 1 {
		t.Fatalf("пустой файл: %v, want ошибка: пустой файл не должен снимать все группы", errs)
	}
}

func TestRoutesFieldRejectedWithLine(t *testing.T) {
	_, errs := parse(t, "groups:\n  vpn:\n    user: a\n    exit: x\n    routes: [1]\n")
	wantErr(t, errs, "c.yaml:5:5: неизвестное поле routes")
}

func TestDuplicateGroupNameReportsSecondLine(t *testing.T) {
	_, errs := parse(t, "groups:\n  vpn: {user: a, exit: x}\n  vpn: {user: a, exit: y}\n")
	wantErr(t, errs, "c.yaml:3:3: повтор группа \"vpn\" (первый раз в строке 2)")
}

func TestDuplicateFieldAndTopLevel(t *testing.T) {
	_, errs := parse(t, "groups:\n  vpn:\n    user: a\n    user: b\n    exit: x\n")
	wantErr(t, errs, "c.yaml:4:5: повтор поле \"user\"")
	_, errs = parse(t, "groups: {}\ngroups: {}\n")
	wantErr(t, errs, "c.yaml:2:1: повтор поле \"groups\"")
}

func TestBoolMustBeTrueOrFalse(t *testing.T) {
	for _, v := range []string{"yes", "1", "\"true\"", "on"} {
		_, errs := parse(t, "groups:\n  vpn: {user: a, exit: x, strict: "+v+"}\n")
		wantErr(t, errs, "нужно true или false")
	}
}

func TestExitRequiredAndNonEmpty(t *testing.T) {
	_, errs := parse(t, "groups:\n  vpn: {user: a}\n")
	wantErr(t, errs, "c.yaml:2:3: у группы vpn нет поля exit")
	_, errs = parse(t, "groups:\n  vpn: {user: a, exit: \"\"}\n")
	wantErr(t, errs, "пустое поле exit")
	_, errs = parse(t, "groups:\n  vpn: {exit: x}\n")
	wantErr(t, errs, "у группы vpn нет поля user")
}

func TestUnknownUserPointsAtUserValue(t *testing.T) {
	_, errs := parse(t, "groups:\n  vpn:\n    user: ghost\n    exit: x\n")
	wantErr(t, errs, "c.yaml:3:11: пользователь \"ghost\" не найден")
}

func TestSystemLookupSeparatesMissingUserFromFailure(t *testing.T) {
	if _, err := SystemLookup("pa-no-such-user-q7"); !errors.Is(err, ErrNoUser) {
		t.Fatalf("err = %v, want ErrNoUser", err)
	}
	if u, err := SystemLookup("root"); err != nil || u.UID != 0 {
		t.Fatalf("root: %+v, %v", u, err)
	}
}

// Неизвестный uid должен быть ErrNoUser: по нему apply снимает запись группы удалённого пользователя.
func TestSystemLookupUIDSeparatesMissingUserFromFailure(t *testing.T) {
	if _, err := SystemLookupUID(4000000000); !errors.Is(err, ErrNoUser) {
		t.Fatalf("err = %v, want ErrNoUser", err)
	}
	u, err := SystemLookupUID(0)
	if err != nil || u.UID != 0 {
		t.Fatalf("uid 0: %+v, %v", u, err)
	}
}

func TestAllErrorsCollected(t *testing.T) {
	_, errs := parse(t, "groups:\n  my-vpn: {user: a, exit: x}\n  other: {user: ghost, exit: x, bogus: 1}\n")
	if len(errs) != 3 {
		t.Fatalf("errs = %q, want три ошибки: имя, пользователь, поле", errs)
	}
	wantErr(t, errs, "c.yaml:2:3: имя группы")
	wantErr(t, errs, "c.yaml:3:")
}

func TestSyntaxErrorHasLine(t *testing.T) {
	_, errs := parse(t, "groups:\n  vpn: [\n")
	if len(errs) != 1 || !strings.HasPrefix(errs[0], "c.yaml:") || !strings.Contains(errs[0], "yaml:") {
		t.Fatalf("errs = %q, want c.yaml:<строка>: yaml: ...", errs)
	}
}

func TestAliasesRejected(t *testing.T) {
	_, errs := parse(t, "groups:\n  a: &x {user: u, exit: e}\n  b: *x\n")
	wantErr(t, errs, "алиасы")
}

func TestGroupNames(t *testing.T) {
	cases := map[string]bool{
		"vpn_2": true, "a": true, "my-vpn": false, "Vpn": false, "app": false, "background": false, "session": false,
		"user": false, "system": false, "machine": false, "init": false, strings.Repeat("a", 32): true, strings.Repeat("a", 33): false, "": false,
	}
	for name, ok := range cases {
		_, errs := parse(t, "groups:\n  \""+name+"\": {user: a, exit: x}\n")
		if (len(errs) == 0) != ok {
			t.Errorf("имя %q: ошибки %q, принято должно быть %v", name, errs, ok)
		}
	}
}

func writeCfg(t *testing.T, mode os.FileMode, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

const okBody = "groups:\n  vpn: {user: a, exit: x}\n"

func TestLoadRejectsWritableByOthers(t *testing.T) {
	for _, mode := range []os.FileMode{0o666, 0o664, 0o602} {
		_, errs := Load(writeCfg(t, mode, okBody), Options{OwnerUID: uint32(os.Getuid()), Lookup: lookupOK}) // #nosec G115 -- uid процесса неотрицателен
		if len(errs) != 1 || !strings.Contains(errs[0].Error(), "запись для группы и остальных запрещена") {
			t.Errorf("mode %o: %v, want отказ по правам", mode, errs)
		}
	}
}

func TestLoadRejectsForeignOwner(t *testing.T) {
	_, errs := Load(writeCfg(t, 0o644, okBody), Options{OwnerUID: uint32(os.Getuid()) + 1, Lookup: lookupOK}) // #nosec G115 -- uid процесса неотрицателен
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "владелец файла") {
		t.Fatalf("errs = %v, want отказ по владельцу", errs)
	}
}

func TestLoadAcceptsOwnedFileAndSymlinkToIt(t *testing.T) {
	p := writeCfg(t, 0o644, okBody)
	o := Options{OwnerUID: uint32(os.Getuid()), Lookup: lookupOK} // #nosec G115 -- uid процесса неотрицателен
	if cfg, errs := Load(p, o); len(errs) != 0 || len(cfg.Groups) != 1 {
		t.Fatalf("Load = %v %v", cfg, errs)
	}
	link := filepath.Join(t.TempDir(), "link.yaml")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	if cfg, errs := Load(link, o); len(errs) != 0 || len(cfg.Groups) != 1 {
		t.Fatalf("Load по симлинку = %v %v, want проверка цели", cfg, errs)
	}
}

func TestLoadMissingAndOversizeAndNotRegular(t *testing.T) {
	o := Options{OwnerUID: uint32(os.Getuid()), Lookup: lookupOK} // #nosec G115 -- uid процесса неотрицателен
	if _, errs := Load(filepath.Join(t.TempDir(), "none.yaml"), o); len(errs) != 1 || !strings.HasPrefix(errs[0].Error(), "нет конфига ") {
		t.Fatalf("нет файла: %v", errs)
	}
	big := writeCfg(t, 0o644, okBody+"# "+strings.Repeat("x", MaxSize))
	if _, errs := Load(big, o); len(errs) != 1 || !strings.Contains(errs[0].Error(), "размер больше") {
		t.Fatalf("большой файл: %v", errs)
	}
	if _, errs := Load(t.TempDir(), o); len(errs) != 1 || !strings.Contains(errs[0].Error(), "не обычный файл") {
		t.Fatalf("каталог: %v", errs)
	}
}

func TestReadFileNoFollowRefusesSymlinkLoadFollowsIt(t *testing.T) {
	p := writeCfg(t, 0o644, okBody)
	link := filepath.Join(t.TempDir(), "link.yaml")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Getuid()) // #nosec G115 -- uid процесса неотрицателен
	if _, err := ReadFile(link, ReadOptions{OwnerUID: uid, NoFollow: true}); err == nil || !strings.Contains(err.Error(), "симлинк") {
		t.Fatalf("NoFollow по симлинку: %v, want отказ «симлинк»", err)
	}
	data, err := ReadFile(link, ReadOptions{OwnerUID: uid})
	if err != nil || string(data) != okBody {
		t.Fatalf("без NoFollow: %q %v, want чтение цели", data, err)
	}
	data, err = ReadFile(p, ReadOptions{OwnerUID: uid, NoFollow: true})
	if err != nil || string(data) != okBody {
		t.Fatalf("обычный файл с NoFollow: %q %v", data, err)
	}
}

func TestReadFileMissingIsNotExistAndChecksModeOwnerAndFIFO(t *testing.T) {
	uid := uint32(os.Getuid()) // #nosec G115 -- uid процесса неотрицателен
	for _, nf := range []bool{false, true} {
		o := ReadOptions{OwnerUID: uid, NoFollow: nf}
		if _, err := ReadFile(filepath.Join(t.TempDir(), "none.yaml"), o); !errors.Is(err, fs.ErrNotExist) || !strings.HasPrefix(err.Error(), "нет конфига ") {
			t.Fatalf("нет файла (NoFollow=%v): %v", nf, err)
		}
		if _, err := ReadFile(writeCfg(t, 0o664, okBody), o); err == nil || !strings.Contains(err.Error(), "запись для группы") {
			t.Fatalf("права 0664 (NoFollow=%v): %v", nf, err)
		}
		if _, err := ReadFile(writeCfg(t, 0o644, okBody), ReadOptions{OwnerUID: uid + 1, NoFollow: nf}); err == nil || !strings.Contains(err.Error(), "владелец файла") {
			t.Fatalf("чужой владелец (NoFollow=%v): %v", nf, err)
		}
	}
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(fifo, ReadOptions{OwnerUID: uid, NoFollow: true}); err == nil || !strings.Contains(err.Error(), "не обычный файл") {
		t.Fatalf("FIFO: %v, want отказ без зависания open", err)
	}
}

func TestSystemLookupUIDFillsLogin(t *testing.T) {
	u, err := SystemLookupUID(0)
	if err != nil || u.Login != "root" {
		t.Fatalf("uid 0: %+v %v, want Login=root", u, err)
	}
}

// --- apps ---

const appsHead = "groups:\n  vpn:\n    user: alice\n    exit: office\n"

func appsOf(t *testing.T, tail string) []string {
	t.Helper()
	cfg, errs := parse(t, appsHead+tail)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	return cfg.Groups[0].Apps
}

func TestAppsAbsentEmptyAndValid(t *testing.T) {
	if got := appsOf(t, ""); got != nil {
		t.Fatalf("без поля apps = %v, want nil", got)
	}
	if got := appsOf(t, "    apps: []\n"); len(got) != 0 {
		t.Fatalf("apps: [] = %v", got)
	}
	got := appsOf(t, "    apps: [discord_discord, org.kde.kate, a+b-c, 0ad, X]\n")
	if strings.Join(got, ",") != "discord_discord,org.kde.kate,a+b-c,0ad,X" {
		t.Fatalf("apps = %v", got)
	}
}

func TestAppsInvalidIDsReportedAtElement(t *testing.T) {
	long := strings.Repeat("a", 129)
	for _, id := range []string{"''", "a.desktop", "a/b", "-a", ".a", "a b", "'a\\x00'", "яндекс", "a@b", "a%", long, "'a\\n'", "gnome", "flatpak"} {
		_, errs := parse(t, appsHead+"    apps: ["+id+"]\n")
		if len(errs) != 1 || !strings.HasPrefix(errs[0], "c.yaml:5:") || !strings.Contains(errs[0], "apps") {
			t.Errorf("id %s: ошибки %q, want одна c.yaml:5:... про apps", id, errs)
		}
	}
}

func TestAppsWrongShapes(t *testing.T) {
	for name, tail := range map[string]string{
		"строка":    "    apps: discord\n",
		"null":      "    apps:\n",
		"словарь":   "    apps: {a: b}\n",
		"число":     "    apps: [1]\n",
		"bool":      "    apps: [true]\n",
		"null-элем": "    apps: [~]\n",
		"вложенный": "    apps: [[a]]\n",
	} {
		_, errs := parse(t, appsHead+tail)
		if len(errs) == 0 {
			t.Errorf("%s: принято", name)
		}
	}
}

func TestAppsDuplicateInGroupPointsAtSecond(t *testing.T) {
	_, errs := parse(t, appsHead+"    apps: [a, b, a]\n")
	if len(errs) != 1 || !strings.Contains(errs[0], "c.yaml:5:") || !strings.Contains(errs[0], "повтор") {
		t.Fatalf("ошибки %q", errs)
	}
}

func lookupByName(name string) (User, error) {
	uids := map[string]uint32{"alice": 1000, "bob": 1001}
	return User{UID: uids[name], GID: uids[name], Home: "/home/" + name}, nil
}

func parseUsers(t *testing.T, src string) []string {
	t.Helper()
	_, errs := Parse("c.yaml", []byte(src), lookupByName)
	var out []string
	for _, e := range errs {
		out = append(out, e.Error())
	}
	return out
}

func TestAppsSameIDInTwoGroupsOfOneUserIsError(t *testing.T) {
	errs := parseUsers(t, "groups:\n  a:\n    user: alice\n    exit: x\n    apps: [chat]\n  b:\n    user: alice\n    exit: y\n    apps: [other, chat]\n")
	if len(errs) != 1 || !strings.Contains(errs[0], "c.yaml:9:") || !strings.Contains(errs[0], "группе a") {
		t.Fatalf("ошибки %q, want одна на строке 9 про группу a", errs)
	}
}

func TestAppsSameIDOfTwoUsersIsAllowed(t *testing.T) {
	if errs := parseUsers(t, "groups:\n  a:\n    user: alice\n    exit: x\n    apps: [chat]\n  b:\n    user: bob\n    exit: y\n    apps: [chat]\n"); len(errs) != 0 {
		t.Fatal(errs)
	}
}

func TestAppsSameIDOfOneUserUnderOneUIDDifferentLoginsIsError(t *testing.T) {
	look := func(name string) (User, error) { return User{UID: 1000, GID: 1000, Home: "/home/x"}, nil }
	_, errs := Parse("c.yaml", []byte("groups:\n  a:\n    user: alice\n    exit: x\n    apps: [chat]\n  b:\n    user: \"1000\"\n    exit: y\n    apps: [chat]\n"), look)
	if len(errs) != 1 {
		t.Fatalf("ошибки %v: один uid - один пользователь", errs)
	}
}

func prefsOf(t *testing.T, tail string) []string {
	t.Helper()
	cfg, errs := parse(t, appsHead+tail)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	return cfg.Groups[0].Prefixes
}

func TestPrefixesAbsentEmptyAndValid(t *testing.T) {
	if got := prefsOf(t, ""); got != nil {
		t.Fatalf("без поля prefixes = %v, want nil", got)
	}
	if got := prefsOf(t, "    prefixes: []\n"); len(got) != 0 {
		t.Fatalf("prefixes: [] = %v", got)
	}
	got := prefsOf(t, "    prefixes: ['app-new-code-.scope', app-new-code-.service, 'app-new-code@.service', \"App-X-.scope\"]\n")
	if strings.Join(got, ",") != "app-new-code-.scope,app-new-code-.service,app-new-code@.service,App-X-.scope" {
		t.Fatalf("prefixes = %v", got)
	}
	cfg, errs := parse(t, appsHead+"    apps: [code]\n    prefixes: [app-new-code-.scope]\n")
	if len(errs) != 0 || len(cfg.Groups[0].Apps) != 1 || len(cfg.Groups[0].Prefixes) != 1 {
		t.Fatalf("apps и prefixes вместе: %+v, %v", cfg.Groups[0], errs)
	}
}

func TestPrefixesInvalidReportedAtElementWithColumn(t *testing.T) {
	for _, p := range []string{"''", "app-x", "app-x.scope", "app-x-.slice", "'app-x@.scope'", "-x-.scope", "'app x-.scope'", "app-я-.scope", "\"app-x-.scope\\n\"", "app-x-.scope.d", "app-x-1.scope"} {
		_, errs := parse(t, appsHead+"    prefixes: ["+p+"]\n")
		if len(errs) != 1 || !strings.HasPrefix(errs[0], "c.yaml:5:16:") || !strings.Contains(errs[0], "prefixes") {
			t.Errorf("префикс %s: ошибки %q, want одна c.yaml:5:16 про prefixes", p, errs)
		}
	}
}

func TestPrefixesWrongShapes(t *testing.T) {
	for name, tail := range map[string]string{
		"строка":    "    prefixes: app-x-.scope\n",
		"null":      "    prefixes:\n",
		"словарь":   "    prefixes: {a: b}\n",
		"число":     "    prefixes: [1]\n",
		"bool":      "    prefixes: [true]\n",
		"null-элем": "    prefixes: [~]\n",
		"вложенный": "    prefixes: [[app-x-.scope]]\n",
		"алиас":     "    prefixes: &a [x]\n    apps: *a\n",
	} {
		_, errs := parse(t, appsHead+tail)
		if len(errs) == 0 {
			t.Errorf("%s: принято", name)
		}
	}
}

// Образец config.yaml из config.md разбирается без ошибок, и его префиксы содержат id своей группы: пользователь, скопировавший образец, не получит отказа.
func TestFormatSampleOfConfigDocIsAccepted(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "03-architecture", "design", "config.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(doc), "## Формат\n\n```yaml\n")
	sample, _, ok2 := strings.Cut(rest, "```")
	if !ok || !ok2 {
		t.Fatal("в config.md нет образца под «## Формат»")
	}
	cfg, errs := parse(t, sample)
	if len(errs) != 0 || len(cfg.Groups) == 0 {
		t.Fatalf("образец: %d групп, ошибки %q", len(cfg.Groups), errs)
	}
	var groups []appbind.GroupApps
	for _, g := range cfg.Groups {
		if len(g.Prefixes) == 0 {
			t.Fatalf("в образце группы %s нет prefixes", g.Name)
		}
		groups = append(groups, appbind.GroupApps{Name: g.Name, Apps: g.Apps, Prefixes: g.Prefixes})
	}
	if p := appbind.Compute(groups, nil); len(p.Rejected) != 0 {
		t.Fatalf("префиксы образца без id группы: %v", p.Rejected)
	}
}

// Алиас вместо списка prefixes и алиас-элемент отклоняются с местом ошибки.
func TestPrefixesAliasRejectedWithPosition(t *testing.T) {
	for name, tc := range map[string]struct{ tail, pos string }{
		"вместо списка": {"    apps: &a [code]\n    prefixes: *a\n", "c.yaml:6:15:"},
		"элемент":       {"    apps: [&e code]\n    prefixes: [*e]\n", "c.yaml:6:16:"},
	} {
		_, errs := parse(t, appsHead+tc.tail)
		if len(errs) != 1 || !strings.HasPrefix(errs[0], tc.pos) || !strings.Contains(errs[0], "алиасы YAML не поддерживаются") {
			t.Errorf("%s: ошибки %q, want одна %s про алиасы", name, errs, tc.pos)
		}
	}
}

func TestPrefixesDuplicateInGroupPointsAtSecond(t *testing.T) {
	_, errs := parse(t, appsHead+"    prefixes: [app-a-.scope, app-b-.scope, app-a-.scope]\n")
	if len(errs) != 1 || !strings.Contains(errs[0], "c.yaml:5:") || !strings.Contains(errs[0], "повтор префикса") {
		t.Fatalf("ошибки %q", errs)
	}
}

func TestPrefixesSameInTwoGroupsOfOneUserIsError(t *testing.T) {
	errs := parseUsers(t, "groups:\n  a:\n    user: alice\n    exit: x\n    prefixes: [app-n-.scope]\n  b:\n    user: alice\n    exit: y\n    prefixes: [app-o-.scope, app-n-.scope]\n")
	if len(errs) != 1 || !strings.Contains(errs[0], "c.yaml:9:") || !strings.Contains(errs[0], "префикс") || !strings.Contains(errs[0], "группы a") {
		t.Fatalf("ошибки %q, want одна на строке 9 про префикс группы a", errs)
	}
}

func TestPrefixesSameOfTwoUsersAndAppsVersusPrefixesAreAllowed(t *testing.T) {
	if errs := parseUsers(t, "groups:\n  a:\n    user: alice\n    exit: x\n    prefixes: [app-n-.scope]\n  b:\n    user: bob\n    exit: y\n    prefixes: [app-n-.scope]\n"); len(errs) != 0 {
		t.Fatal(errs)
	}
	if errs := parseUsers(t, "groups:\n  a:\n    user: alice\n    exit: x\n    apps: [n]\n  b:\n    user: alice\n    exit: y\n    prefixes: [app-n-.scope]\n"); len(errs) != 0 {
		t.Fatal(errs)
	}
}

func TestCheckGroupName(t *testing.T) {
	for _, ok := range []string{"vpn", "g_1", "a", strings.Repeat("x", 32)} {
		if err := CheckGroupName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for name, want := range map[string]string{
		"": "нужны строчные", "Vpn": "нужны строчные", "a-b": "нужны строчные", strings.Repeat("x", 33): "нужны строчные",
		"app": "зарезервировано", "user": "зарезервировано", "init": "зарезервировано",
	} {
		if err := CheckGroupName(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", name, err, want)
		}
	}
}

func TestReadFileUnreadableKeepsPermissionCause(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root читает любой файл")
	}
	p := writeCfg(t, 0o644, okBody)
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	for _, nf := range []bool{false, true} {
		_, err := ReadFile(p, ReadOptions{OwnerUID: uint32(os.Getuid()), NoFollow: nf}) // #nosec G115 -- uid неотрицателен
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("NoFollow=%v: %v не отдаёт fs.ErrPermission", nf, err)
		}
	}
}
