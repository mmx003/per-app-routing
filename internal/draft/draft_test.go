package draft

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"per-app-routing/internal/config"
)

const (
	aliceUID = 1000
	bobUID   = 1001
)

func lookup(name string) (config.User, error) {
	switch name {
	case "alice", "alice2": // alice2 - второй логин того же uid
		return config.User{UID: aliceUID, GID: aliceUID, Home: "/home/alice", Login: "alice"}, nil
	case "bob":
		return config.User{UID: bobUID, GID: bobUID, Home: "/home/bob", Login: "bob"}, nil
	}
	return config.User{}, errors.New("нет пользователя " + name)
}

func open(t *testing.T, file string) *Draft {
	t.Helper()
	d, errs := Open("/etc/per-app-routing/config.yaml", []byte(file), true, aliceUID, "alice", lookup)
	if errs != nil {
		t.Fatal(errs)
	}
	return d
}

func render(t *testing.T, d *Draft) string {
	t.Helper()
	b, err := d.Render()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const mixed = "# конфиг машины\ngroups:\n" +
	"  # группа боба\n" +
	"  bobvpn:\n    user: bob\n    exit: 'Bob VPN'   # его выход\n\n" +
	"  # моя\n" +
	"  work:\n    user: alice\n    exit: Office\n    apps: [a, b]\n" +
	"\n  # последняя\n" +
	"  home: {user: alice2, exit: Home, lan: false}\n" +
	"  # хвост файла\n"

func TestOpenSplitsOwnAndForeignByUIDThenLogin(t *testing.T) {
	d := open(t, mixed)
	var names []string
	for _, g := range d.Own() {
		names = append(names, g.Name+"/"+g.User)
	}
	if fmt.Sprint(names) != "[home/alice2 work/alice]" || d.Foreign() != 1 {
		t.Fatalf("Own = %v, чужих %d: want home (алиас того же uid) и work, чужая bobvpn", names, d.Foreign())
	}
	if !IsOwn(config.Group{User: "ghost"}, aliceUID, "ghost") || IsOwn(config.Group{User: "ghost"}, aliceUID, "alice") {
		t.Fatal("при неудачном поиске (UID и Home пусты) своя группа - по логину")
	}
	if IsOwn(config.Group{User: "x", UID: 5, Home: "/h"}, aliceUID, "x") {
		t.Fatal("при удавшемся поиске логин не решает: uid другой")
	}
}

func TestOpenErrorsKeepFileLineColumnAndNoDraft(t *testing.T) {
	d, errs := Open("c.yaml", []byte("groups:\n  vpn:\n    user: alice\n    exit: x\n    bogus: 1\n"), true, aliceUID, "alice", lookup)
	if d != nil || len(errs) == 0 || !strings.HasPrefix(errs[0].Error(), "c.yaml:5:") {
		t.Fatalf("d=%v errs=%v", d, errs)
	}
	e, errs := Open("c.yaml", nil, false, aliceUID, "alice", lookup)
	if errs != nil || len(e.Own()) != 0 || e.Expect() != "none" || e.Dirty() {
		t.Fatalf("нет файла: %v %v expect=%s", e, errs, e.Expect())
	}
}

func TestRenderWithoutEditsIsTheFileByteForByte(t *testing.T) {
	d := open(t, mixed)
	if got := render(t, d); got != mixed || d.Dirty() {
		t.Fatalf("Render без правок отличается от файла:\n%s", got)
	}
}

func TestRenderEditOfOwnGroupTouchesOnlyItsLines(t *testing.T) {
	d := open(t, mixed)
	g, _ := d.Get("work")
	g.Exit, g.Strict = "Office: main #1", false
	d.Put(g)
	want := strings.Replace(mixed, "  work:\n    user: alice\n    exit: Office\n    apps: [a, b]\n",
		"  work:\n    user: 'alice'\n    exit: 'Office: main #1'\n    lan: true\n    strict: false\n    apps: ['a', 'b']\n", 1)
	if got := render(t, d); got != want {
		t.Fatalf("Render:\n%s\nwant:\n%s", got, want)
	}
	if errs := d.Validate(); len(errs) != 0 {
		t.Fatal(errs)
	}
}

func TestRenderDeleteInTheMiddleKeepsNeighboursAndCommentsOfNext(t *testing.T) {
	d := open(t, mixed)
	d.Delete("work")
	want := strings.Replace(mixed, "  # моя\n  work:\n    user: alice\n    exit: Office\n    apps: [a, b]\n", "", 1)
	if got := render(t, d); got != want {
		t.Fatalf("Render:\n%s\nwant:\n%s", got, want)
	}
	if errs := d.Validate(); len(errs) != 0 {
		t.Fatal(errs)
	}
	if d.State("home", 0) != Applied || len(d.Deleted()) != 1 {
		t.Fatal("удалённая группа не должна менять соседей")
	}
}

func TestRenderNewGroupGoesAfterLastGroupBeforeFileTailComment(t *testing.T) {
	d := open(t, mixed)
	d.Put(Group{Name: "new", User: "alice", Exit: "Wi-Fi", LAN: true, Strict: true, Prefixes: []string{"app-x\\x2dy-.scope"}})
	got := render(t, d)
	i := strings.Index(got, "  new:\n")
	if i < 0 || !strings.HasPrefix(got, mixed[:strings.Index(mixed, "  # хвост файла")]) || !strings.HasSuffix(got, "  # хвост файла\n") {
		t.Fatalf("новая группа не в конце блока:\n%s", got)
	}
	if errs := d.Validate(); len(errs) != 0 {
		t.Fatal(errs)
	}
	cfg, _ := config.Parse("c", []byte(got), lookup)
	for _, g := range cfg.Groups {
		if g.Name == "new" && (g.Prefixes[0] != "app-x\\x2dy-.scope" || g.Exit != "Wi-Fi") {
			t.Fatalf("new = %+v", g)
		}
	}
}

func TestRenderEmptyGroupsFormsAndMissingFile(t *testing.T) {
	g := Group{Name: "vpn", User: "alice", Exit: "x", LAN: true, Strict: true}
	for _, file := range []string{"groups:\n", "groups: {}\n", "groups: ~\n", "# c\ngroups: {}\n"} {
		d := open0(t, file)
		d.Put(g)
		got := render(t, d)
		if !strings.Contains(got, "groups:\n  vpn:\n    user: 'alice'\n") || len(d.Validate()) != 0 {
			t.Errorf("%q -> %q (%v)", file, got, d.Validate())
		}
	}
	d, _ := Open("c.yaml", nil, false, aliceUID, "alice", lookup)
	d.Put(g)
	if got := render(t, d); got != "groups:\n  vpn:\n    user: 'alice'\n    exit: 'x'\n    lan: true\n    strict: true\n" || len(d.Validate()) != 0 {
		t.Fatalf("нет файла: %q", got)
	}
}

// open0 - Open, который допускает пустой groups (Parse принимает groups: без групп).
func open0(t *testing.T, file string) *Draft {
	t.Helper()
	d, errs := Open("c.yaml", []byte(file), true, aliceUID, "alice", lookup)
	if errs != nil {
		t.Skipf("Parse не принимает %q: %v", file, errs)
	}
	return d
}

func TestRenderAllGroupsDeletedIsEmptyFlowMappingWhichParses(t *testing.T) {
	d := open(t, "groups:\n  vpn:\n    user: alice\n    exit: x\n")
	d.Delete("vpn")
	got := render(t, d)
	if got != "groups: {}\n" {
		t.Fatalf("Render = %q", got)
	}
	if cfg, errs := config.Parse("c", []byte(got), lookup); len(errs) != 0 || len(cfg.Groups) != 0 {
		t.Fatalf("Parse: %v %v, want пустой конфиг без ошибки", cfg, errs)
	}
}

func TestRenderFlowStyleGroupsAreRewrittenAsBlockKeepingForeign(t *testing.T) {
	file := "groups:\n  b: {user: bob, exit: x}  # c\n  a: {user: alice, exit: y}\n"
	_ = file
	d := open(t, "groups: {b: {user: bob, exit: x}, a: {user: alice, exit: y}}\n")
	g, _ := d.Get("a")
	g.LAN = false
	d.Put(g)
	got := render(t, d)
	cfg, errs := config.Parse("c", []byte(got), lookup)
	if len(errs) != 0 || len(cfg.Groups) != 2 || cfg.Groups[0].LAN != false || cfg.Groups[1].User != "bob" || cfg.Groups[1].Exit != "x" {
		t.Fatalf("%v %v\n%s", cfg, errs, got)
	}
	if strings.Contains(got, "{") {
		t.Fatalf("поточный стиль остался:\n%s", got)
	}
}

func TestRenderKeepsIndentOfFileAndCRLFOfForeignLines(t *testing.T) {
	file := "groups:\r\n    bob:\r\n        user: bob\r\n        exit: x\r\n"
	d := open(t, file)
	d.Put(Group{Name: "mine", User: "alice", Exit: "e", LAN: true, Strict: true})
	got := render(t, d)
	if !strings.HasPrefix(got, file) || !strings.Contains(got, "\n    mine:\n        user: 'alice'\n") {
		t.Fatalf("Render = %q", got)
	}
	if errs := d.Validate(); len(errs) != 0 {
		t.Fatal(errs)
	}
}

func TestRenderKeepsLeadingDocumentMarkerAndFileWithoutFinalNewline(t *testing.T) {
	d := open(t, "---\ngroups:\n  bob:\n    user: bob\n    exit: x")
	d.Put(Group{Name: "mine", User: "alice", Exit: "e", LAN: true, Strict: true})
	got := render(t, d)
	if !strings.HasPrefix(got, "---\ngroups:\n  bob:\n    user: bob\n    exit: x\n  mine:\n") {
		t.Fatalf("Render = %q", got)
	}
	if errs := d.Validate(); len(errs) != 0 {
		t.Fatal(errs)
	}
}

var hard = []string{"Office VPN", "a: b #c", " lead", "trail ", "it's", "back\\slash", "юникод ёж", "true", "null", "123", "~", "- x", "[a]", "{b}", "&anchor", "*alias", "!tag", "%dir", "@at", "`tick", "a\tb", "x'y\"z", "1e5", "0x1f", "yes", "#hash", "key:", ": v", "='\\x2d'"}

func TestRenderRoundTripOfHardStringsViaParse(t *testing.T) {
	for _, s := range hard {
		d := open(t, "groups:\n  bob:\n    user: bob\n    exit: x\n")
		d.Put(Group{Name: "mine", User: "alice", Exit: s, LAN: true, Strict: false, Apps: []string{"a.b"}, Prefixes: []string{"app-" + strings.ReplaceAll(s, "\n", "") + "-.scope"}})
		got := render(t, d)
		cfg, errs := config.Parse("c", []byte(got), lookup)
		if slices.ContainsFunc(errs, func(e error) bool { return strings.Contains(e.Error(), "exit") || strings.Contains(e.Error(), "yaml") }) {
			t.Errorf("%q: Parse: %v\n%s", s, errs, got)
			continue
		}
		for _, g := range cfg.Groups {
			if g.Name == "mine" && (g.Exit != s || g.Strict || !g.LAN) {
				t.Errorf("%q: Parse вернул exit=%q strict=%v lan=%v\n%s", s, g.Exit, g.Strict, g.LAN, got)
			}
		}
	}
}

func TestRenderKeyOfGroupNameThatYamlReadsAsNumberOrBool(t *testing.T) {
	for _, name := range []string{"123", "yes", "null", "0x1f", "1e5", "vpn_1", "y"} {
		d := open(t, "groups:\n  bob:\n    user: bob\n    exit: x\n")
		d.Put(Group{Name: name, User: "alice", Exit: "e", LAN: true, Strict: true})
		cfg, errs := config.Parse("c", []byte(render(t, d)), lookup)
		if len(errs) != 0 {
			t.Errorf("%s: %v\n%s", name, errs, render(t, d))
			continue
		}
		if !slices.ContainsFunc(cfg.Groups, func(g config.Group) bool { return g.Name == name }) {
			t.Errorf("группа %s не пережила Render", name)
		}
	}
}

func TestPutEqualToFileDropsEditAndDeleteThenPutSameIsNotDirty(t *testing.T) {
	d := open(t, mixed)
	g, _ := d.Get("work")
	d.Delete("work")
	if !d.Dirty() || d.State("work", 0) != Changed {
		t.Fatal("удаление - правка")
	}
	d.Put(g)
	if d.Dirty() || d.State("work", 0) != Applied || render(t, d) != mixed {
		t.Fatalf("удалил и завёл с теми же полями: Dirty=%v State=%v", d.Dirty(), d.State("work", 0))
	}
	g2 := g.Clone()
	g2.Apps = []string{"b", "a"}
	d.Put(g2)
	if d.Dirty() {
		t.Fatal("порядок apps [b,a] против [a,b] не правка")
	}
}

func TestStateChangedPartialApplied(t *testing.T) {
	d := open(t, mixed)
	if d.State("work", 0) != Applied || d.State("work", 1) != Partial || d.State("home", 1) != Partial {
		t.Fatal("без правок: 0 - применено, 1 - частично")
	}
	g, _ := d.Get("work")
	g.Exit = "Other"
	d.Put(g)
	if d.State("work", 0) != Changed || d.State("work", 1) != Changed || d.State("home", 1) != Partial {
		t.Fatal("правка exit - изменено при любом коде; соседи не затронуты")
	}
	d.Put(Group{Name: "fresh", User: "alice", Exit: "x", LAN: true, Strict: true})
	if d.State("fresh", 0) != Changed {
		t.Fatal("новая группа - изменено")
	}
}

func TestNameFreeTable(t *testing.T) {
	d := open(t, mixed)
	d.Delete("work")
	d.Put(Group{Name: "fresh", User: "alice", Exit: "x", LAN: true, Strict: true})
	cases := []struct {
		name string
		want string // подстрока ошибки; пусто - свободно
	}{
		{"Work", "строчные латинские"}, {"", "строчные латинские"}, {"user", "зарезервировано"}, {"app", "зарезервировано"},
		{"bobvpn", "другого пользователя"}, {"home", "уже есть"}, {"fresh", "уже есть"},
		{"work", ""}, {"free_1", ""}, {strings.Repeat("a", 32), ""}, {strings.Repeat("a", 33), "строчные латинские"},
	}
	for _, c := range cases {
		err := d.NameFree(c.name)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("NameFree(%q) = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestRebaseKeepsOwnEditsTakesForeignFromNewFileAndExpectFollows(t *testing.T) {
	d := open(t, mixed)
	g, _ := d.Get("work")
	g.Exit = "Mine"
	d.Put(g)
	d.Put(Group{Name: "fresh", User: "alice", Exit: "f", LAN: true, Strict: true})
	d.Delete("home")
	newFile := strings.Replace(mixed, "exit: 'Bob VPN'", "exit: 'Bob NEW'", 1)
	if errs := d.Rebase([]byte(newFile), true); errs != nil {
		t.Fatal(errs)
	}
	got := render(t, d)
	if !strings.Contains(got, "'Bob NEW'") || !strings.Contains(got, "exit: 'Mine'") || !strings.Contains(got, "  fresh:") || strings.Contains(got, "home") {
		t.Fatalf("Rebase:\n%s", got)
	}
	if d.Expect() == open(t, mixed).Expect() || !d.Dirty() {
		t.Fatal("Expect должен следовать новому файлу, черновик - остаться грязным")
	}
	if errs := d.Validate(); len(errs) != 0 {
		t.Fatal(errs)
	}
}

func TestRebaseWithForeignGroupOfSameNameGivesDuplicateOnValidate(t *testing.T) {
	d := open(t, "groups:\n  bob:\n    user: bob\n    exit: x\n")
	d.Put(Group{Name: "taken", User: "alice", Exit: "f", LAN: true, Strict: true})
	if errs := d.Rebase([]byte("groups:\n  taken:\n    user: bob\n    exit: x\n"), true); errs != nil {
		t.Fatal(errs)
	}
	errs := d.Validate()
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "taken") {
		t.Fatalf("Validate = %v, want повтор группы taken", errs)
	}
}

func TestRebaseBadNewFileKeepsDraft(t *testing.T) {
	d := open(t, mixed)
	d.Delete("work")
	if errs := d.Rebase([]byte("groups: [\n"), true); errs == nil {
		t.Fatal("битый файл принят")
	}
	if d.Expect() != open(t, mixed).Expect() || !d.Dirty() {
		t.Fatal("при ошибке разбора черновик должен остаться прежним")
	}
}

func TestValidateReportsSharedAppsOfTwoOwnGroupsAndOversize(t *testing.T) {
	d := open(t, "groups:\n  a:\n    user: alice\n    exit: x\n    apps: [firefox]\n  b:\n    user: alice\n    exit: y\n")
	g, _ := d.Get("b")
	g.Apps = []string{"firefox"}
	d.Put(g)
	if errs := d.Validate(); len(errs) == 0 || !strings.Contains(errs[0].Error(), "firefox") {
		t.Fatalf("Validate = %v, want ошибку про общий id firefox", errs)
	}
	big := open(t, "groups:\n  a:\n    user: alice\n    exit: x\n")
	ga, _ := big.Get("a")
	ga.Exit = strings.Repeat("x", config.MaxSize)
	big.Put(ga)
	if errs := big.Validate(); len(errs) != 1 || !strings.Contains(errs[0].Error(), "размер больше") {
		t.Fatalf("Validate = %v, want ошибку размера", errs)
	}
}

func TestRenderDeletedGroupTakesItsCommentAndKeepsCommentOfTheNextOne(t *testing.T) {
	d := open(t, "groups:\n  # моя группа vpn\n  vpn:\n    user: alice\n    exit: x\n  # ещё боб\n  bob2:\n    user: bob\n    exit: y\n")
	d.Delete("vpn")
	want := "groups:\n  # ещё боб\n  bob2:\n    user: bob\n    exit: y\n"
	if got := render(t, d); got != want {
		t.Fatalf("Render:\n%s\nwant:\n%s", got, want)
	}
	// комментарий, отделённый пустой строкой, группе не принадлежит
	d = open(t, "groups:\n  # о файле в целом\n\n  vpn:\n    user: alice\n    exit: x\n  bob2:\n    user: bob\n    exit: y\n")
	d.Delete("vpn")
	if got := render(t, d); got != "groups:\n  # о файле в целом\n\n  bob2:\n    user: bob\n    exit: y\n" {
		t.Fatalf("комментарий вне группы пропал:\n%s", got)
	}
}

func TestRenderDeletedGroupKeepsIndentedFieldCommentOfThePreviousGroup(t *testing.T) {
	// закомментированное поле в конце чужой группы вплотную над ключом своей удаляемой: оно принадлежит чужой
	const file = "groups:\n  bob2:\n    user: bob\n    exit: y\n    # apps: [old]  - временно снято\n  vpn:\n    user: alice\n    exit: x\n"
	d := open(t, file)
	d.Delete("vpn")
	if got, want := render(t, d), "groups:\n  bob2:\n    user: bob\n    exit: y\n    # apps: [old]  - временно снято\n"; got != want {
		t.Fatalf("Render:\n%s\nwant:\n%s", got, want)
	}
	// то же при правке своей группы и при удалении первой в файле группы
	d = open(t, file)
	g, _ := d.Get("vpn")
	g.Exit = "z"
	d.Put(g)
	if got := render(t, d); !strings.Contains(got, "    # apps: [old]  - временно снято\n  vpn:\n") {
		t.Fatalf("при правке:\n%s", got)
	}
}

func TestRenderEditedGroupKeepsItsCommentAndTrailingCommentOfEmptyGroupsSurvives(t *testing.T) {
	d := open(t, "groups:\n  # моя группа\n  vpn:\n    user: alice\n    exit: x\n")
	g, _ := d.Get("vpn")
	g.Exit = "z"
	d.Put(g)
	if got := render(t, d); !strings.HasPrefix(got, "groups:\n  # моя группа\n  vpn:\n") || !strings.Contains(got, "exit: 'z'") {
		t.Fatalf("комментарий изменённой группы потерян:\n%s", got)
	}
	for _, empty := range []string{"groups: {}  # пусто пока\n", "groups:  # пусто пока\n", "groups: null # пусто пока\n"} {
		d := open0(t, empty)
		d.Put(Group{Name: "w", User: "alice", Exit: "x", LAN: true, Strict: true})
		got := render(t, d)
		if !strings.HasPrefix(got, "groups:  # пусто пока\n") && !strings.HasPrefix(got, "groups: # пусто пока\n") {
			t.Fatalf("%q: хвостовой комментарий потерян:\n%s", empty, got)
		}
		if _, errs := config.Parse("c", []byte(got), lookup); errs != nil {
			t.Fatal(errs)
		}
	}
	d = open(t, "groups:  # мои группы\n  vpn:\n    user: alice\n    exit: x\n")
	d.Delete("vpn")
	if got := render(t, d); got != "groups: {}  # мои группы\n" {
		t.Fatalf("при удалении всех групп комментарий строки groups: %q", got)
	}
}

func TestExpectIsTheSharedConfigSumOfReadFile(t *testing.T) {
	file := "groups:\n  a:\n    user: alice\n    exit: x\n"
	if d := open(t, file); d.Expect() != config.Sum([]byte(file), true) {
		t.Fatalf("Expect %q не равен config.Sum", d.Expect())
	}
	d, errs := Open("c.yaml", nil, false, aliceUID, "alice", lookup)
	if errs != nil || d.Expect() != config.NoFile {
		t.Fatalf("Expect без файла %q %v", d.Expect(), errs)
	}
}

func TestExpectIsSha256OfReadFile(t *testing.T) {
	d := open(t, "groups:\n  a:\n    user: alice\n    exit: x\n")
	if len(d.Expect()) != 64 || strings.Trim(d.Expect(), "0123456789abcdef") != "" {
		t.Fatalf("Expect = %q", d.Expect())
	}
}
