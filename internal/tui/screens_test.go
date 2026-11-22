package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/draft"
	"per-app-routing/internal/dropout"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/userunit"
)

func TestSmallWindowAsksToEnlargeAndKeepsScreenState(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.press("n")
	f.typ("work")
	f.m.Update(tea.WindowSizeMsg{Width: 70, Height: 30})
	f.mustHave("Увеличьте окно", "70×30")
	f.press("esc", "x")
	if _, ok := f.m.top().(*wizard); !ok {
		t.Fatal("в малом окне состояние экранов не должно меняться")
	}
	f.m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	f.mustHave("Новая группа", "work_")
	for _, sz := range [][2]int{{79, 24}, {80, 23}} {
		f.m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
		f.mustHave("Увеличьте окно")
	}
	f.m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	f.mustNot("Увеличьте окно")
	if cmd := f.press("ctrl+c"); cmd == nil && !f.has("Черновик не применён") {
		t.Fatal("q и Ctrl+C в малом окне работают")
	}
}

func TestBeforeFirstSizeShowsLoadingNotTheEnlargeScreen(t *testing.T) {
	m := newModel(Deps{}, mustDraft(t, "", false))
	if c := m.View().Content; !strings.Contains(c, "загрузка") || strings.Contains(c, "Увеличьте") || !m.View().AltScreen {
		t.Fatalf("%q alt=%v", c, m.View().AltScreen)
	}
}

func mustDraft(t *testing.T, file string, exists bool) *draft.Draft {
	t.Helper()
	dr, errs := draft.Open("c", []byte(file), exists, aliceUID, "alice", lookup)
	if errs != nil {
		t.Fatal(errs)
	}
	return dr
}

func TestEveryScreenEndsWithItsKeyHints(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	check := func(name string, want ...string) {
		t.Helper()
		ll := f.lastLine()
		for _, w := range want {
			if !strings.Contains(ll, w) {
				t.Errorf("%s: последняя строка %q без %q", name, ll, w)
			}
		}
		if ll != renderHints(f.m.top().keys(), f.m.w) {
			t.Errorf("%s: последняя строка не подсказки экрана", name)
		}
	}
	check("главный", "Enter", "n новая", "a применить", "q выход")
	f.press("?")
	check("справка", "Esc назад")
	f.press("esc", "enter")
	check("группа", "Enter", "Esc назад")
	f.press("enter")
	check("выход", "Enter выбрать")
	f.press("esc", "esc", "n")
	for i, want := range []string{"Enter дальше", "Enter дальше", "Space переключить", "Enter дальше", "Space отметить", "Enter создать"} {
		check("мастер", want)
		if i == 0 {
			f.typ("fresh")
		}
		f.press("enter")
	}
	f.press("esc", "a")
	check("что изменится", "Enter применить", "Esc назад")
	f.press("esc", "q")
	f.m.Update(tea.WindowSizeMsg{Width: 70, Height: 30})
	if ll := f.lastLine(); ll != "Enter да  Esc нет" {
		t.Errorf("малое окно с вопросом: последняя строка %q", ll)
	}
	f.press("esc")
	if ll := f.lastLine(); ll != "q выход" {
		t.Errorf("малое окно: последняя строка %q", ll)
	}
}

func TestMainShowsOnlyOwnGroupsWithColumnsAndNavigation(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.mustHave("vpn", "Office VPN", "обычный маршрут", "применено")
	f.mustNot("bobg", "Bob")
	f.press("?")
	f.mustHave("Справка", "snap, Chromium и Electron")
	f.press("esc", "enter")
	f.mustHave("Группа vpn")
	f.press("esc", "n")
	f.mustHave("Новая группа")

	g := newFixture(t, "groups:\n  b:\n    user: bob\n    exit: x\n", true)
	g.mustHave("групп нет: n - новая группа")
	g.mustNot("  b ")
}

func TestMainTruncatesLongExitNameAndListsDeletedGroups(t *testing.T) {
	long := strings.Repeat("Z", 40)
	f := newFixture(t, "groups:\n  vpn:\n    user: alice\n    exit: "+long+"\n  gone:\n    user: alice\n    exit: y\n", true)
	f.mustHave("…")
	f.mustNot(long)
	f.m.dr.Delete("gone")
	f.mustHave("удалено в черновике: gone")
}

func TestProcsColumnShowsCountCutAndUnknown(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.m.Update(procsMsg{"vpn": {n: 3}})
	if !strings.Contains(f.view(), " 3 ") {
		t.Fatalf("%s", f.view())
	}
	f.m.Update(procsMsg{"vpn": {n: 3, cut: true}})
	f.mustHave("≥3")
	f.m.Update(procsMsg{"vpn": {err: fsErr("denied")}})
	f.mustHave("?")
}

type fsErr string

func (e fsErr) Error() string { return string(e) }

func TestCountProcsAndListProcs(t *testing.T) {
	base := "user.slice/user-1000.slice/user@1000.service/vpn.slice"
	cg := cgroupFS(map[string]string{base + "/app-x.scope/cgroup.procs": "10\n11\n", base + "/cgroup.procs": "12\n"})
	got := countProcs(cg, aliceUID, []string{"vpn", "none"})
	if got["vpn"].n != 3 || got["vpn"].err != nil || got["none"].n != 0 || got["none"].err != nil {
		t.Fatalf("%+v", got)
	}
	proc := cgroupFS(map[string]string{"10/cmdline": "curl\x00-s\x00", "11/cmdline": "", "11/comm": "kworker\n"})
	l := listProcs(cg, proc, aliceUID, "vpn")
	if strings.Join(l.items, "|") != "10 curl -s|11 [kworker]" {
		t.Fatalf("%q (12 исчез между чтениями и пропущен)", l.items)
	}
}

func TestRefreshTickIsSkippedWhileReadIsInFlight(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.m.d.Profiles = func(context.Context) ([]nm.Profile, error) { return nil, nil }
	f.m.inFlight = 2
	f.m.Update(refreshMsg{})
	if f.m.inFlight != 2 {
		t.Fatal("тик при незавершённом чтении запустил новое")
	}
	f.m.inFlight = 0
	f.m.Update(refreshMsg{})
	if f.m.inFlight != 1 {
		t.Fatalf("тик не запустил чтение: %d", f.m.inFlight)
	}
}

func TestStateTextChangedPartialApplied(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.mustHave("применено")
	f.m.lastCode = 1
	f.mustHave("применено частично (код 1)")
	g, _ := f.m.dr.Get("vpn")
	g.Exit = "Wi-Fi"
	f.m.dr.Put(g)
	f.mustHave("изменено, не применено")
}

func TestMissingAppLabelAndIncompleteScan(t *testing.T) {
	f := newFixture(t, "groups:\n  vpn:\n    user: alice\n    exit: x\n    apps: [gone, hidden-app]\n", true)
	f.mustHave("приложение удалено: gone")
	f.mustNot("удалено: gone, hidden-app", "hidden-app,")
	f.m.Update(scanMsg{idx: testIndex(), errs: []error{fsErr("каталог недоступен")}})
	f.mustNot("приложение удалено")
	f.mustHave("ярлыки найдены не полностью: каталог недоступен")
}

func TestHeaderShowsProfilesAndNMFailureBlocksExitChoiceOnly(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.mustHave("Office VPN (активно)", "Wi-Fi")
	f.m.Update(profilesMsg{err: fsErr("нет шины")})
	f.mustHave("NetworkManager не отвечает")
	f.press("enter", "enter")
	if _, ok := f.m.top().(*exitScreen); ok {
		t.Fatal("выбор выхода открылся без NM")
	}
	f.mustHave("выбор выхода недоступен")
	f.press("down", "space")
	if g, _ := f.m.dr.Get("vpn"); g.LAN {
		t.Fatal("LAN: правки полей работают без NM")
	}
	f.press("esc", "n")
	f.typ("w")
	f.press("enter", "enter")
	f.mustHave("выбор выхода недоступен")
	if w := f.m.top().(*wizard); w.step != stExit {
		t.Fatal("без NM дальше шага выхода нельзя")
	}
	f.m.Update(profilesMsg{})
	f.mustHave("соединений нет")
}

func TestWizardCreatesGroupWithDefaultsAndChosenFields(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.press("n")
	f.typ("work")
	f.press("enter")         // имя
	f.press("down", "enter") // выход: Wi-Fi
	f.press("enter")         // lan: по умолчанию отмечена
	f.mustHave("без сети: при падении выхода", "обычный маршрут: при падении выхода")
	f.press("enter") // режим по умолчанию
	f.typ("fire")
	f.press("space", "enter") // firefox занят группой vpn: не выбирается
	f.mustHave("Имя: work", "Выход: Wi-Fi")
	f.mustNot("Ярлыки:")
	f.press("enter")
	g, ok := f.m.dr.Get("work")
	if !ok || g.Exit != "Wi-Fi" || !g.LAN || !g.Strict || g.User != "alice" {
		t.Fatalf("%+v %v", g, ok)
	}
	f.mustHave("добавлена в черновик")
}

func TestWizardAppsStepSelectsAndSummaryShowsRunLine(t *testing.T) {
	f := newFixture(t, "", false)
	f.press("n")
	f.typ("g1")
	f.press("enter", "enter", "space", "enter", "down", "enter") // LAN снята, режим: обычный маршрут
	f.typ("kat")
	f.press("space", "enter")
	f.mustHave("Имя: g1", "Выход: Office VPN", "Локальная сеть: [ ]", "обычный маршрут", "kate", "pa run g1 -- <команда>")
	f.press("enter")
	g, _ := f.m.dr.Get("g1")
	if g.LAN || g.Strict || len(g.Apps) != 1 || g.Apps[0] != "kate" {
		t.Fatalf("%+v", g)
	}
}

func TestWizardEscOnEveryStepLeavesDraftUntouchedAndShiftTabKeepsInput(t *testing.T) {
	reach := [][]string{{"n"}, {"n", "w", "enter"}, {"n", "w", "enter", "enter"}, {"n", "w", "enter", "enter", "enter"},
		{"n", "w", "enter", "enter", "enter", "enter", "k", "a", "t", "space"}, {"n", "w", "enter", "enter", "enter", "enter", "enter"}}
	for step, keys := range reach {
		f := newFixture(t, twoUsers, true)
		f.press(keys...)
		if f.m.top().(*wizard).step != step2(step) {
			t.Fatalf("шаг %d не достигнут: %d", step, f.m.top().(*wizard).step)
		}
		f.press("esc")
		if f.m.dr.Dirty() || len(f.m.stack) != 1 {
			t.Errorf("шаг %d: Esc изменил черновик или не вышел", step)
		}
	}
	f := newFixture(t, twoUsers, true)
	f.press("n")
	f.typ("keep")
	f.press("enter", "shift+tab")
	f.mustHave("keep_")
	f.press("shift+tab")
	if f.m.top().(*wizard).step != stName {
		t.Fatal("Shift+Tab на первом шаге остаётся на нём")
	}
}

func step2(i int) step { return step(i) }

func TestWizardNameStepRejectsBadTakenAndForeignNamesButAcceptsFreedOne(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.press("n")
	for name, want := range map[string]string{"vpn": "уже есть", "bobg": "другого пользователя", "user": "зарезервировано"} {
		f.m.top().(*wizard).name = input{}
		f.typ(name)
		f.press("enter")
		f.mustHave(want)
		if f.m.top().(*wizard).step != stName {
			t.Fatalf("%s: имя принято", name)
		}
	}
	f.press("esc")
	f.m.dr.Delete("vpn")
	f.press("n")
	f.typ("vpn")
	f.press("enter")
	if f.m.top().(*wizard).step != stExit {
		t.Fatal("имя, освобождённое удалением, должно быть свободно")
	}
}

func TestWizardExitStepAmbiguousProfileIsShownButNotSelectable(t *testing.T) {
	f := newFixture(t, "", false)
	f.m.Update(profilesMsg{p: []nm.Profile{{Name: "a"}, {Name: "b"}, {Name: "b"}}})
	f.press("n")
	f.typ("w")
	f.press("enter", "down")
	f.mustHave("два профиля с этим именем", "b")
	f.press("enter")
	if f.m.top().(*wizard).step != stExit {
		t.Fatal("неоднозначное имя выбрано")
	}
	f.press("up", "enter")
	if f.m.top().(*wizard).g.Exit != "a" {
		t.Fatal("a не выбран")
	}
}

func TestAppPickerFiltersByIdAndNameAndExcludesUnfit(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.press("enter", "end", "up") // экран группы, курсор на «+ добавить ярлык…»
	f.press("enter")
	f.mustHave("Поиск:", "Kate", "Zed")
	f.mustNot("Hidden", "A Link", "gnome", "Gnome")
	f.typ("browser")
	f.mustHave("Firefox Web Browser", "уже в этой группе")
	f.press("backspace", "backspace", "backspace", "backspace", "backspace", "backspace", "backspace")
	f.typ("KAT")
	f.mustHave("Kate")
	f.mustNot("Zed")
	f.press("enter")
	g, _ := f.m.dr.Get("vpn")
	if len(g.Apps) != 2 || g.Apps[1] != "kate" {
		t.Fatalf("%+v", g)
	}
}

func TestAppPickerMarksIdOfAnotherOwnGroupAndDoesNotSelectIt(t *testing.T) {
	f := newFixture(t, twoUsers+"  other:\n    user: alice\n    exit: y\n", true)
	f.press("enter") // other: первая по имени
	f.press("end", "up", "enter")
	f.typ("fire")
	f.mustHave("уже в группе vpn")
	f.press("enter")
	if g, _ := f.m.dr.Get("other"); len(g.Apps) != 0 {
		t.Fatal("занятый ярлык выбран")
	}
}

func TestGroupScreenEditsLanModeExitAndRemovesApp(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.press("enter")
	f.mustHave("Выход: Office VPN", "Локальная сеть: [x]", "обычный маршрут", "Firefox Web Browser (firefox)", "pa run vpn -- <команда>", "snap, Chromium и Electron")
	f.mustNot("показать все маршруты")
	f.press("down", "space")
	if g, _ := f.m.dr.Get("vpn"); g.LAN {
		t.Fatal("Space не снял локальную сеть")
	}
	f.mustHave("изменено, не применено")
	f.press("down", "enter")
	if g, _ := f.m.dr.Get("vpn"); !g.Strict {
		t.Fatal("Enter не переключил режим")
	}
	f.press("down", "x")
	if g, _ := f.m.dr.Get("vpn"); len(g.Apps) != 0 {
		t.Fatal("x не убрал ярлык")
	}
	f.press("up", "up", "up", "enter", "down", "enter")
	if g, _ := f.m.dr.Get("vpn"); g.Exit != "Wi-Fi" {
		t.Fatalf("выход не сменён: %q", g.Exit)
	}
}

func TestGroupScreenMarksExitMissingFromNM(t *testing.T) {
	f := newFixture(t, "groups:\n  vpn:\n    user: alice\n    exit: ghost\n", true)
	f.press("enter")
	f.mustHave("ghost  (нет в NetworkManager)")
	f.press("enter")
	f.mustHave("нет в NetworkManager", "Office VPN")
	f.press("enter")
	if g, _ := f.m.dr.Get("vpn"); g.Exit != "ghost" {
		t.Fatal("выход файла сменился сам")
	}
}

func TestGroupScreenShowsRunningProcessesFromProc(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.press("enter")
	f.mustHave("Запущено сейчас:", "загрузка")
	f.m.Update(procListMsg{group: "vpn", ok: true, items: []string{"10 curl -s"}, more: 3})
	f.mustHave("10 curl -s", "и ещё 3")
	f.m.Update(procListMsg{group: "vpn", ok: true})
	f.mustHave("нет (slice не создан")
}

func TestDeleteGroupConfirmationWarnsAboutProcessesAndOnlyEditsDraft(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.m.Update(procsMsg{"vpn": {n: 2}})
	f.press("enter", "end", "enter")
	f.mustHave("Удалить группу vpn из черновика", "2 процессов останутся в slice до конца сеанса без защиты группы")
	f.press("esc")
	if f.m.dr.Dirty() {
		t.Fatal("Esc изменил черновик")
	}
	f.press("enter", "enter")
	if _, ok := f.m.dr.Get("vpn"); ok || !f.m.dr.Dirty() || len(f.m.stack) != 1 {
		t.Fatal("подтверждение не удалило группу и не вернуло на главный экран")
	}
	if out, _ := f.m.dr.Render(); strings.Contains(string(out), "vpn:") || !strings.Contains(string(out), "bobg:") {
		t.Fatalf("%s", out)
	}
	f.mustHave("удалено в черновике: vpn")
}

func TestGroupWarningsRemovedDBusAndRunningOutsideAndSnapNote(t *testing.T) {
	f := newFixture(t, "groups:\n  vpn:\n    user: alice\n    exit: x\n    apps: [zed, gone]\n", true)
	f.m.Update(runningMsg{list: []userunit.Outside{{Group: "vpn", App: "zed", Unit: "app-zed-1.scope"}, {Group: "other", App: "kate", Unit: "k"}}})
	f.press("enter")
	f.mustHave("приложение gone удалено", "DBusActivatable=true", "закройте zed полностью и запустите заново (после применения)", "держит привязка ярлыка")
	f.mustNot("закройте kate")
	f.m.Update(runningMsg{err: fsErr("нет менеджера")})
	f.mustHave("список запущенных не получен")
	f.mustNot("закройте zed")
}

func TestDropoutRowsAddPrefixAndShowCutAndNoPrefixCases(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.m.Update(dropMsg(dropout.UserSearch{Found: []dropout.Dropout{
		{Group: "vpn", ID: "org.x.App", Unit: "app-new-org.x.App-1.scope", Prefix: "app-new-org.x.App-"},
		{Group: "vpn", ID: "weird", Unit: "u.service"},
	}, Cut: "больше 10000 записей", LoggedIn: true}))
	f.press("enter")
	f.mustHave("приложение org.x.App запущено вне группы: юнит app-new-org.x.App-1.scope", "добавить префикс app-new-org.x.App-", "префикс не выводится, сообщите о схеме", "поиск неполный (больше 10000 записей)")
	f.press("end", "up", "up", "enter")
	g, _ := f.m.dr.Get("vpn")
	if len(g.Prefixes) != 1 || g.Prefixes[0] != "app-new-org.x.App-" {
		t.Fatalf("%+v", g)
	}
	f.mustHave("префикс добавлен, примените")
	f.press("up", "up", "up", "up")
	_ = appbind.File
}

func TestApplyRefusedByValidationDoesNotStartSudo(t *testing.T) {
	f := newFixture(t, "groups:\n  a:\n    user: alice\n    exit: x\n    apps: [firefox]\n  b:\n    user: alice\n    exit: y\n", true)
	g, _ := f.m.dr.Get("b")
	g.Apps = []string{"firefox"}
	f.m.dr.Put(g)
	f.press("a")
	f.mustHave("черновик не принят:", "firefox")
	if len(f.execs) != 0 || len(f.m.stack) != 1 {
		t.Fatal("sudo не должен стартовать, экран остаётся главным")
	}
}

func TestChangesScreenShowsDeltaEffectsAndEmptyCase(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.press("a")
	f.mustHave("в конфиге изменений нет", draft.SyncLine)
	f.press("esc")
	g, _ := f.m.dr.Get("vpn")
	g.Exit, g.Apps = "Wi-Fi", []string{"firefox", "kate"}
	f.m.dr.Put(g)
	f.m.dr.Put(draft.Group{Name: "fresh", User: "alice", Exit: "Wi-Fi", LAN: true, Strict: true})
	f.m.Update(tea.WindowSizeMsg{Width: 100, Height: 80})
	f.press("a")
	f.mustHave("добавлена группа fresh", "изменена группа vpn", "exit: Office VPN -> Wi-Fi", "apps: firefox -> firefox, kate", "per_app_routing_nat", "/home/alice/.config/systemd/user/app-kate-.scope.d/90-per-app-routing.conf", draft.SyncLine)
}

func TestApplyBuildsOneSudoCommandWithDraftOnStdinAndExpect(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	g, _ := f.m.dr.Get("vpn")
	g.LAN = false
	f.m.dr.Put(g)
	f.press("a")
	cmd := f.press("enter")
	if cmd == nil || len(f.execs) != 1 {
		t.Fatalf("команда %v, запусков %d", cmd, len(f.execs))
	}
	want, _ := f.m.dr.Render()
	e := f.execs[0]
	sum := f.m.dr.Expect()
	if strings.Join(e.argv, " ") != "/usr/bin/sudo /usr/bin/pa apply --from-stdin --expect "+sum || string(e.stdin) != string(want) || len(sum) != 64 {
		t.Fatalf("argv %q", e.argv)
	}
	n := newFixture(t, "", false)
	n.m.dr.Put(draft.Group{Name: "g", User: "alice", Exit: "x", LAN: true, Strict: true})
	n.press("a", "enter")
	if got := n.execs[0].argv[5]; got != "none" {
		t.Fatalf("expect без файла: %q", got)
	}
}

func TestApplyRefusesWhenBinaryReplacedAndEmptyDeltaStillAllowsApply(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.exeErr = fsErr("другой файл")
	f.press("a")
	f.mustHave("в конфиге изменений нет")
	f.press("enter")
	if len(f.execs) != 0 {
		t.Fatal("sudo запущен с заменённым бинарником")
	}
	f.mustHave("бинарник удалён или заменён после запуска: перезапустите pa")
	f.exeErr = nil
	f.press("a", "enter")
	if len(f.execs) != 1 {
		t.Fatal("пустая дельта: применение должно быть разрешено (сверка чинит дрейф)")
	}
}

func (f *fixture) applyAndFinish(code int, newFile string, exists bool) {
	f.t.Helper()
	f.press("a", "enter")
	f.file, f.exists = newFile, exists
	f.m.Update(appliedMsg{code: code})
}

func TestAppliedFileEqualsDraftSetsStateByCode(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	g, _ := f.m.dr.Get("vpn")
	g.Exit = "Wi-Fi"
	f.m.dr.Put(g)
	sent, _ := f.m.dr.Render()
	f.applyAndFinish(1, string(sent), true)
	if f.m.dr.Dirty() || f.m.lastCode != 1 {
		t.Fatalf("Dirty=%v code=%d", f.m.dr.Dirty(), f.m.lastCode)
	}
	f.mustHave("применено частично (код 1)", "файл равен черновику, код 1", "или отказ sudo")
	f.mustNot("применено (код 1)")
	f.applyAndFinish(0, string(sent), true)
	f.mustHave("применено (код 0)")
	f.mustNot("частично")
}

func TestAppliedFileChangedByThirdPartyRebasesOwnEdits(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	g, _ := f.m.dr.Get("vpn")
	g.Exit = "Mine"
	f.m.dr.Put(g)
	before := f.m.dr.Expect()
	f.applyAndFinish(3, strings.Replace(twoUsers, "exit: Bob", "exit: BobNew", 1), true)
	out, _ := f.m.dr.Render()
	if !strings.Contains(string(out), "BobNew") || !strings.Contains(string(out), "'Mine'") || f.m.dr.Expect() == before || !f.m.dr.Dirty() {
		t.Fatalf("%s", out)
	}
	f.mustHave("конфиг изменён после чтения: черновик перенесён на новый файл")
}

func TestAppliedFailureKeepsDraftAndBaseAndNamesTheCause(t *testing.T) {
	for code, want := range map[int]string{1: "sudo отказал или apply не применил (код 1)", 3: "конфиг не принят (код 3)", 4: "apply завершился с кодом 4"} {
		f := newFixture(t, twoUsers, true)
		g, _ := f.m.dr.Get("vpn")
		g.Exit = "Mine"
		f.m.dr.Put(g)
		before := f.m.dr.Expect()
		f.applyAndFinish(code, twoUsers, true)
		if f.m.dr.Expect() != before || !f.m.dr.Dirty() || f.m.lastCode != 0 {
			t.Errorf("код %d: черновик или база изменились", code)
		}
		f.mustHave(want)
	}
	f := newFixture(t, twoUsers, true)
	f.press("a", "enter")
	f.m.Update(appliedMsg{code: -1, err: fsErr("sudo не найден (/usr/bin/sudo)")})
	f.mustHave("sudo не запустился: sudo не найден")
}

func TestQuitAsksOnlyWithDirtyDraft(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	if cmd := f.press("q"); cmd == nil || cmd() != tea.Quit() {
		t.Fatal("чистый черновик: выход сразу")
	}
	g, _ := f.m.dr.Get("vpn")
	g.Exit = "Mine"
	f.m.dr.Put(g)
	if cmd := f.press("ctrl+c"); cmd != nil {
		t.Fatal("грязный черновик: выход без вопроса")
	}
	f.mustHave("Черновик не применён и будет потерян. Выйти?")
	f.press("esc")
	f.mustNot("будет потерян")
	f.press("q")
	if cmd := f.press("enter"); cmd == nil || cmd() != tea.Quit() {
		t.Fatal("подтверждение не выходит")
	}
	f.press("esc")
	g.Exit = "Office VPN"
	f.m.dr.Put(g)
	if cmd := f.press("q"); cmd == nil {
		t.Fatal("правки отменены вручную до равенства файлу: выход без вопроса")
	}
}
