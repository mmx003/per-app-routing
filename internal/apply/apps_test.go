package apply

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/desktop"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/userunit"
)

// boundCfg - группа vpn пользователя alice с приложениями apps (текст списка YAML).
func boundCfg(apps string) string {
	return oneGroup + "    apps: " + apps + "\n"
}

// dropDirs - каталоги drop-in пользователя в fake, по порядку.
func (f *fake) dropDirs(uid uint32) []string {
	var out []string
	for k := range f.dropins {
		if dir, ok := strings.CutPrefix(k, fmt.Sprintf("%d/", uid)); ok {
			out = append(out, dir)
		}
	}
	slices.Sort(out)
	return out
}

func idDirs(id string) []string {
	var out []string
	for _, u := range appbind.Prefixes(id) {
		out = append(out, u.Dir)
	}
	slices.Sort(out)
	return out
}

func TestAppsWrittenAfterSliceUnitAndBeforeSingleReload(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	f := e.f
	if got, want := f.dropDirs(1000), idDirs("discord"); !slices.Equal(got, want) {
		t.Fatalf("каталоги %v, want %v", got, want)
	}
	for k, data := range f.dropins {
		if !strings.HasPrefix(string(data), "# per-app-routing: ") || !strings.Contains(string(data), "Slice=vpn.slice\n") {
			t.Errorf("%s: %q", k, data)
		}
		want := "[Scope]"
		if strings.Contains(k, "@.service.d") {
			want = "[Service]"
		}
		if !strings.Contains(string(data), "\n"+want+"\n") {
			t.Errorf("%s: секция не %s: %q", k, want, data)
		}
	}
	unit, drop, reload := at(t, f.idx("WriteUnit vpn"), "WriteUnit"), at(t, f.idx("WriteDropIn"), "WriteDropIn"), at(t, f.idx("Reload 1000"), "Reload")
	if unit >= drop || drop >= reload {
		t.Fatalf("порядок: юнит %d, drop-in %d, перечитывание %d: %v", unit, drop, reload, f.log)
	}
	n := 0
	for _, l := range f.log[:at(t, f.idx("Enable vpn.slice"), "Enable")] {
		if l == "Reload 1000" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("перечитываний до включения юнита %d, want 1: %v", n, f.log)
	}
	// Всего за первый apply - ровно два: одно до Enable и одно внутри него (как у настоящего Client.Enable); лишнее после Enable ловится здесь.
	if total := f.count("Reload 1000"); total != 2 {
		t.Fatalf("перечитываний за apply %d, want 2: %v", total, f.log)
	}
}

func TestAppsSecondRunChangesNothingAndDoesNotReload(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	mustCode(t, e, 0)
	f := e.f
	for _, p := range []string{"WriteDropIn", "RemoveDropIn", "Reload", "WriteUnit"} {
		if f.idx(p) >= 0 {
			t.Fatalf("повтор вызвал %s: %v", p, f.log)
		}
	}
	if got := strings.TrimSpace(e.stdout.String()); got != "изменений нет" {
		t.Fatalf("stdout %q", got)
	}
}

func TestAppsChangeOnlyAppsReloadsOnce(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.setConfig(boundCfg("[discord, firefox]"))
	mustCode(t, e, 0)
	if n := e.f.count("Reload 1000"); n != 1 {
		t.Fatalf("перечитываний %d: %v", n, e.f.log)
	}
	if n := e.f.count("WriteDropIn"); n != 4 {
		t.Fatalf("записей %d: %v", n, e.f.log)
	}
}

func TestAppsUnbindRemovesOnlyThatIDAndReloads(t *testing.T) {
	e := newEnv(t, boundCfg("[a, b]"))
	mustCode(t, e, 0)
	e.setConfig(boundCfg("[a]"))
	mustCode(t, e, 0)
	f := e.f
	if got, want := f.dropDirs(1000), idDirs("a"); !slices.Equal(got, want) {
		t.Fatalf("каталоги %v, want %v", got, want)
	}
	if f.count("RemoveDropIn") != 4 || f.count("Reload 1000") != 1 {
		t.Fatalf("журнал: %v", f.log)
	}
	e.setConfig(oneGroup)
	mustCode(t, e, 0)
	if len(f.dropins) != 0 {
		t.Fatalf("после снятия поля apps остались файлы: %v", f.dropDirs(1000))
	}
	e.setConfig(boundCfg("[]"))
	mustCode(t, e, 0)
	if !strings.Contains(e.stdout.String(), "изменений нет") {
		t.Fatalf("apps: [] после снятия: %q", e.stdout.String())
	}
}

func TestAppsGroupRemovalDropsFilesBeforeNetworkAndUnit(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.setConfig("groups: {}\n")
	mustCode(t, e, 0)
	f := e.f
	if len(f.dropins) != 0 || len(stateGroups(t, e)) != 0 {
		t.Fatalf("остатки: %v, состояние %v", f.dropDirs(1000), stateGroups(t, e))
	}
	last := f.last("RemoveDropIn")
	if last > f.idx("RuleDel") || last > f.idx("RemoveUnit") {
		t.Fatalf("drop-in снят позже ip rule или юнита: %v", f.log)
	}
}

func TestAppsRemovalFailureDefersGroupRemoval(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.setConfig("groups: {}\n")
	e.f.fail["RemoveDropIn"] = errors.New("диск")
	mustCode(t, e, CodePartial)
	f := e.f
	if f.idx("RuleDel") >= 0 || f.idx("RemoveUnit") >= 0 {
		t.Fatalf("сеть или юнит сняты при неснятых drop-in: %v", f.log)
	}
	if !strings.Contains(e.stderr.String(), "снятие группы отложено") || len(stateGroups(t, e)) != 1 {
		t.Fatalf("stderr %q, состояние %v", e.stderr.String(), stateGroups(t, e))
	}
	delete(f.fail, "RemoveDropIn")
	mustCode(t, e, 0)
	if len(f.dropins) != 0 || len(stateGroups(t, e)) != 0 {
		t.Fatalf("повтор не снял: %v", f.log)
	}
}

func TestAppsListFailureDefersGroupRemoval(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.setConfig("groups: {}\n")
	e.f.fail["ListDropIns"] = errors.New("дом")
	mustCode(t, e, CodePartial)
	if e.f.idx("RuleDel") >= 0 || len(stateGroups(t, e)) != 1 {
		t.Fatalf("группа снята без сверки drop-in: %v", e.f.log)
	}
}

func TestAppsHeldGroupKeepsFilesAndWritesNone(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	e.setConfig(boundCfg("[discord]"))
	e.f.exitsErr = errors.New("нет шины")
	mustCode(t, e, CodePartial)
	if e.f.idx("WriteDropIn") >= 0 || len(e.f.dropins) != 0 {
		t.Fatalf("NetworkManager не ответил, а drop-in записаны: %v", e.f.log)
	}
	e.f.exitsErr = nil
	mustCode(t, e, 0)
	if len(e.f.dropins) != 4 {
		t.Fatalf("после ответа NetworkManager: %v", e.f.dropDirs(1000))
	}
	e.setConfig(oneGroup)
	e.f.exitsErr = errors.New("нет шины")
	mustCode(t, e, CodePartial)
	if len(e.f.dropins) != 4 || e.f.idx("RemoveDropIn") >= 0 {
		t.Fatalf("лежащие drop-in удержанной группы тронуты: %v", e.f.log)
	}
}

func TestAppsSkippedGroupKeepsFiles(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.f.running[1000] = false
	e.setConfig(oneGroup)
	mustCode(t, e, CodePartial)
	if len(e.f.dropins) != 4 || e.f.idx("RemoveDropIn") >= 0 {
		t.Fatalf("пользователь не вошёл, а файлы тронуты: %v", e.f.log)
	}
	e.f.running[1000] = true
	mustCode(t, e, 0)
	if len(e.f.dropins) != 0 {
		t.Fatalf("после входа файлы не сняты: %v", e.f.dropDirs(1000))
	}
}

func TestAppsNotLoggedInWritesNothing(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	e.f.running[1000] = false
	mustCode(t, e, CodePartial)
	if e.f.idx("WriteDropIn") >= 0 {
		t.Fatalf("drop-in без менеджера: %v", e.f.log)
	}
}

func TestAppsForeignFileIsKeptOthersWritten(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	foreign := dk(1000, "app-discord-.scope.d")
	e.f.dropins[foreign] = []byte("[Scope]\nSlice=custom.slice\n")
	mustCode(t, e, CodePartial)
	if string(e.f.dropins[foreign]) != "[Scope]\nSlice=custom.slice\n" {
		t.Fatalf("чужой файл изменён: %q", e.f.dropins[foreign])
	}
	if len(e.f.dropins) != 4 || !strings.Contains(e.stderr.String(), "чужой файл, не тронут") {
		t.Fatalf("остальные не записаны или нет сообщения: %v; %s", e.f.dropDirs(1000), e.stderr.String())
	}
}

func TestAppsForeignFileIsNeverRemoved(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	foreign := dk(1000, "app-old-.scope.d")
	e.f.dropins[foreign] = []byte("[Scope]\nSlice=custom.slice\n")
	e.setConfig(oneGroup)
	mustCode(t, e, 0)
	if _, ok := e.f.dropins[foreign]; !ok || len(e.f.dropins) != 1 {
		t.Fatalf("файл без маркера снят или файлы утилиты остались: %v", e.f.dropDirs(1000))
	}
}

func TestAppsOrphansWithMarkerAreSweptWithoutState(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	orphan := dk(1000, "app-old-.scope.d")
	e.f.dropins[orphan] = appbind.Content("vpn", "Scope")
	other := dk(1000, "app-lost@.service.d")
	e.f.dropins[other] = appbind.Content("gone", "Service")
	mustCode(t, e, 0)
	if _, ok := e.f.dropins[orphan]; ok {
		t.Fatalf("сирота группы vpn остался: %v", e.f.dropDirs(1000))
	}
	if _, ok := e.f.dropins[other]; ok {
		t.Fatalf("сирота снятой группы остался: %v", e.f.dropDirs(1000))
	}
	if len(e.f.dropins) != 4 {
		t.Fatalf("набор: %v", e.f.dropDirs(1000))
	}
}

func TestAppsOrphansOfStateOnlyUserAreSweptBeforeNetwork(t *testing.T) {
	cfg := "groups:\n  a:\n    user: alice\n    exit: Office\n  b:\n    user: bob\n    exit: Office\n    apps: [discord]\n"
	e := newEnv(t, cfg)
	mustCode(t, e, 0)
	if len(e.f.dropDirs(1001)) != 4 {
		t.Fatalf("у bob: %v", e.f.dropDirs(1001))
	}
	e.setConfig("groups:\n  a:\n    user: alice\n    exit: Office\n")
	mustCode(t, e, 0)
	f := e.f
	if len(f.dropins) != 0 {
		t.Fatalf("остались: %v", f.dropins)
	}
	if f.last("RemoveDropIn uid=1001") > f.idx("RuleDel") || f.idx("Reload 1001") < f.last("RemoveDropIn uid=1001") {
		t.Fatalf("порядок снятия: %v", f.log)
	}
}

func TestAppsUserChangeMovesFilesAfterNewUnitAndBeforeOldUnitRemoval(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.setConfig("groups:\n  vpn:\n    user: bob\n    exit: Office\n    apps: [discord]\n")
	mustCode(t, e, 0)
	f := e.f
	if len(f.dropDirs(1000)) != 0 || len(f.dropDirs(1001)) != 4 {
		t.Fatalf("alice %v, bob %v", f.dropDirs(1000), f.dropDirs(1001))
	}
	if f.idx("WriteUnit vpn uid=1001") > f.idx("WriteDropIn uid=1001") {
		t.Fatalf("drop-in нового владельца раньше его юнита: %v", f.log)
	}
	if f.last("RemoveDropIn uid=1000") > f.idx("RemoveUnit vpn uid=1000") {
		t.Fatalf("drop-in прежнего владельца снят после его юнита: %v", f.log)
	}
}

func TestAppsUserChangeKeepsFormerOwnerWhenRemovalFails(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.setConfig("groups:\n  vpn:\n    user: bob\n    exit: Office\n    apps: [discord]\n")
	e.f.fail["RemoveDropIn"] = errors.New("диск")
	mustCode(t, e, CodePartial)
	if !e.f.units[uk(1000, "vpn")] || len(stateGroups(t, e)["vpn"].Former) != 1 {
		t.Fatalf("юнит прежнего владельца снят при неснятых drop-in: %v", e.f.log)
	}
	delete(e.f.fail, "RemoveDropIn")
	mustCode(t, e, 0)
	if e.f.units[uk(1000, "vpn")] || len(e.f.dropDirs(1000)) != 0 {
		t.Fatalf("повтор не снял: %v", e.f.log)
	}
}

func TestAppsSharedExecutableOfTwoGroupsWritesNeitherPrefix(t *testing.T) {
	cfg := "groups:\n  a:\n    user: alice\n    exit: Office\n    apps: [chrome1, solo]\n  b:\n    user: alice\n    exit: Office\n    apps: [chrome2]\n"
	e := newEnv(t, cfg)
	e.f.index = desktop.IndexOf([]desktop.Entry{{ID: "chrome1", Key: "exe:/opt/chrome"}, {ID: "chrome2", Key: "exe:/opt/chrome"}}, nil)
	mustCode(t, e, CodePartial)
	if got, want := e.f.dropDirs(1000), idDirs("solo"); !slices.Equal(got, want) {
		t.Fatalf("каталоги %v, want %v", got, want)
	}
	if !strings.Contains(e.stderr.String(), "делят исполняемый файл") {
		t.Fatalf("нет сообщения: %s", e.stderr.String())
	}
}

func TestAppsSetIncludesNeighborsAutostartAndSnap(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	e.f.index = desktop.IndexOf(
		[]desktop.Entry{
			{ID: "discord", Key: "snap:discord.discord"},
			{ID: "discord_discord", Key: "snap:discord.discord", Snap: true, SnapName: "discord", SnapApp: "discord"},
		},
		[]desktop.Entry{{ID: "discord-start", Key: "snap:discord.discord"}})
	mustCode(t, e, 0)
	want := append(append(idDirs("discord"), idDirs("discord_discord")...), idDirs("discord-start")...)
	want = append(want, "snap.discord.discord-.scope.d")
	slices.Sort(want)
	if got := e.f.dropDirs(1000); !slices.Equal(got, want) {
		t.Fatalf("каталоги %v, want %v", got, want)
	}
	if !slices.Contains(e.f.dropDirs(1000), "app-discord\\x2dstart@.service.d") {
		t.Fatalf("нет службы автозапуска: %v", e.f.dropDirs(1000))
	}
}

func TestAppsManagerEnvironmentFeedsScan(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	e.f.envs[1000] = []string{"XDG_DATA_DIRS=/opt/share"}
	mustCode(t, e, 0)
	if len(e.f.scanEnvs) != 1 || !slices.Equal(e.f.scanEnvs[0], []string{"XDG_DATA_DIRS=/opt/share"}) {
		t.Fatalf("поиск ярлыков спрошен с %v", e.f.scanEnvs)
	}
}

func TestAppsEnvironmentFailureFallsBackToDefaultsWithCode1(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	e.f.fail["Environment"] = errors.New("шина")
	mustCode(t, e, CodePartial)
	if len(e.f.scanEnvs) != 1 || e.f.scanEnvs[0] != nil || len(e.f.dropins) != 4 {
		t.Fatalf("scan %v, файлов %d", e.f.scanEnvs, len(e.f.dropins))
	}
	if !strings.Contains(e.stderr.String(), "каталоги ярлыков по умолчанию") {
		t.Fatalf("stderr %s", e.stderr.String())
	}
}

func TestAppsScanErrorIsPartialButBindsByID(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	e.f.scanErrs = []error{errors.New("дом не читается")}
	mustCode(t, e, CodePartial)
	if len(e.f.dropins) != 4 || strings.Contains(e.stderr.String(), "удалено") {
		t.Fatalf("файлов %d, stderr %s", len(e.f.dropins), e.stderr.String())
	}
}

func TestAppsWarningsEveryRunWithoutChangingCode(t *testing.T) {
	e := newEnv(t, boundCfg("[gone, dbus]"))
	e.f.index = desktop.IndexOf([]desktop.Entry{{ID: "dbus", DBusActivatable: true}}, nil)
	e.f.live[1000] = []userunit.UnitSlice{
		{Name: "app-dbus-123.scope", Slice: "app.slice"},
		{Name: "app-gnome-dbus-9.scope", Slice: "vpn.slice"},
	}
	for i := range 2 {
		mustCode(t, e, 0)
		out := e.stderr.String()
		for _, want := range []string{"приложение gone удалено", "DBusActivatable=true", "закройте dbus полностью и запустите заново: app-dbus-123.scope"} {
			if !strings.Contains(out, want) {
				t.Fatalf("запуск %d: нет %q в %s", i, want, out)
			}
		}
		if strings.Contains(out, "app-gnome-dbus-9.scope") {
			t.Fatalf("юнит в группе назван: %s", out)
		}
	}
	if !strings.Contains(e.stdout.String(), "изменений нет") {
		t.Fatalf("stdout %q", e.stdout.String())
	}
}

func TestAppsUnitsListFailureIsInformational(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	e.f.fail["Units"] = errors.New("шина")
	mustCode(t, e, 0)
	if !strings.Contains(e.stderr.String(), "список юнитов пользователя alice") {
		t.Fatalf("stderr %s", e.stderr.String())
	}
}

func TestAppsReloadFailureKeepsFilesCode1(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	e.f.fail["Reload"] = errors.New("шина")
	mustCode(t, e, CodePartial)
	if len(e.f.dropins) != 4 || !strings.Contains(e.stderr.String(), "перечитывание юнитов") {
		t.Fatalf("файлов %d, stderr %s", len(e.f.dropins), e.stderr.String())
	}
}

func TestAppsSymlinkDirInSetIsReportedNotTouched(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	link := dk(1000, "app-discord-.scope.d")
	e.f.dropErr[link] = userunit.ErrSymlink
	mustCode(t, e, CodePartial)
	if len(e.f.dropins) != 3 {
		t.Fatalf("остальные не записаны: %v", e.f.dropDirs(1000))
	}
}

func TestAppsForeignOwnedDirWithOwnFileOutsideSetBlocksGroupRemoval(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	dir := dk(1000, "app-old-.scope.d")
	e.f.dropins[dir] = appbind.Content("vpn", "Scope")
	e.f.dropErr[dir] = userunit.ErrForeignDir
	e.setConfig("groups: {}\n")
	mustCode(t, e, CodePartial)
	if _, ok := e.f.dropins[dir]; !ok || e.f.idx("RuleDel") >= 0 || len(stateGroups(t, e)) != 1 {
		t.Fatalf("журнал %v", e.f.log)
	}
}

func TestAppsRestoreNeverTouchesDropIns(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	orphan := dk(1000, "app-old-.scope.d")
	e.f.dropins[orphan] = appbind.Content("vpn", "Scope")
	if code := e.restore(nil); code != 0 {
		t.Fatalf("код %d: %s", code, e.stderr.String())
	}
	for _, p := range []string{"WriteDropIn", "RemoveDropIn", "Scan", "Environment", "Units"} {
		if e.f.idx(p) >= 0 {
			t.Fatalf("restore вызвал %s: %v", p, e.f.log)
		}
	}
	if _, ok := e.f.dropins[orphan]; !ok {
		t.Fatal("restore снял файл")
	}
}

func TestAppsInvalidIDIsConfigErrorBeforeAnyChange(t *testing.T) {
	e := newEnv(t, boundCfg("[a/b]"))
	if code := e.run(); code != CodeConfig {
		t.Fatalf("код %d", code)
	}
	if len(e.f.log) != 0 {
		t.Fatalf("вызовы: %v", e.f.log)
	}
}

func TestAppsUserWalkedOnceListsDropInsOnce(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	if n := e.f.listed[1000]; n != 1 {
		t.Fatalf("перечислений %d, want 1", n)
	}
}

func TestAppsGroupWithoutAppsDoesNotScanButStillSweeps(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.dropins[dk(1000, "app-old-.scope.d")] = appbind.Content("vpn", "Scope")
	mustCode(t, e, 0)
	for _, p := range []string{"Scan", "Environment", "Units"} {
		if e.f.idx(p) >= 0 {
			t.Fatalf("без apps вызвано %s: %v", p, e.f.log)
		}
	}
	if len(e.f.dropins) != 0 {
		t.Fatalf("сирота не снят: %v", e.f.dropDirs(1000))
	}
}

const userChangeBob = "groups:\n  vpn:\n    user: bob\n    exit: Office\n    apps: [discord]\n"

func TestAppsFormerOwnerKeepsFilesWhileNewOwnerGroupIsDown(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.f.running[1001] = false
	e.setConfig(userChangeBob)
	mustCode(t, e, CodePartial)
	f := e.f
	if len(f.dropDirs(1000)) != 4 || f.idx("RemoveDropIn") >= 0 {
		t.Fatalf("drop-in прежнего владельца сняты при упавшей группе нового: %v", f.log)
	}
	if !f.units[uk(1000, "vpn")] || len(stateGroups(t, e)["vpn"].Former) != 1 {
		t.Fatalf("юнит прежнего владельца снят: %v, Former %v", f.log, stateGroups(t, e)["vpn"].Former)
	}
	f.running[1001] = true
	mustCode(t, e, 0)
	if len(f.dropDirs(1000)) != 0 || len(f.dropDirs(1001)) != 4 || f.units[uk(1000, "vpn")] {
		t.Fatalf("после подъёма менеджера: alice %v, bob %v, юнит %v", f.dropDirs(1000), f.dropDirs(1001), f.units[uk(1000, "vpn")])
	}
	if f.last("RemoveDropIn uid=1000") > f.idx("RemoveUnit vpn uid=1000") {
		t.Fatalf("drop-in снят позже юнита: %v", f.log)
	}
}

// Прежний владелец обойдён проходом units, потому что у него остаётся своя группа с apps: его файлы прежней группы остаются до sweepRest, где известно, снимется ли его юнит slice.
func TestAppsFormerOwnerWalkedByUnitsKeepsFormerGroupFilesWhileNewOwnerIsDown(t *testing.T) {
	before := "groups:\n  g:\n    user: alice\n    exit: Office\n    apps: [discord]\n  own:\n    user: alice\n    exit: Home\n    apps: [mine]\n"
	after := "groups:\n  g:\n    user: bob\n    exit: Office\n    apps: [discord]\n  own:\n    user: alice\n    exit: Home\n    apps: [mine]\n"
	e := newEnv(t, before)
	mustCode(t, e, 0)
	f := e.f
	e.f.running[1001] = false
	e.setConfig(after)
	mustCode(t, e, CodePartial)
	if len(f.dropDirs(1000)) != 8 || f.idx("RemoveDropIn") >= 0 {
		t.Fatalf("файлы прежней группы сняты в проходе units при упавшем новом владельце: %v", f.log)
	}
	if !f.units[uk(1000, "g")] || len(stateGroups(t, e)["g"].Former) != 1 {
		t.Fatalf("юнит прежнего владельца снят: %v", f.log)
	}
	f.running[1001] = true
	mustCode(t, e, 0)
	if len(f.dropDirs(1000)) != 4 || len(f.dropDirs(1001)) != 4 || f.units[uk(1000, "g")] {
		t.Fatalf("после подъёма менеджера: alice %v, bob %v, юнит %v", f.dropDirs(1000), f.dropDirs(1001), f.units[uk(1000, "g")])
	}
	if f.last("RemoveDropIn uid=1000") > f.idx("RemoveUnit g uid=1000") {
		t.Fatalf("файлы сняты позже юнита: %v", f.log)
	}
}

func TestAppsFormerOwnerKeepsFilesWhenMarksNotLoaded(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.setConfig(userChangeBob)
	e.f.fail["SetMarks"] = errors.New("nft")
	mustCode(t, e, CodePartial)
	if !e.f.units[uk(1000, "vpn")] || len(e.f.dropDirs(1000)) != 4 {
		t.Fatalf("юнит стоит, а drop-in прежнего владельца сняты: %v", e.f.log)
	}
}

func TestAppsFormerOwnerListFailureKeepsItsUnit(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.setConfig(userChangeBob)
	e.f.fail["ListDropIns"] = errors.New("дом")
	mustCode(t, e, CodePartial)
	if !e.f.units[uk(1000, "vpn")] || len(stateGroups(t, e)["vpn"].Former) != 1 {
		t.Fatalf("юнит прежнего владельца снят без сверки его drop-in: %v", e.f.log)
	}
}

const moveBefore = "groups:\n  a:\n    user: alice\n    exit: Office\n    apps: [discord]\n  b:\n    user: alice\n    exit: Home\n"
const moveAfter = "groups:\n  b:\n    user: alice\n    exit: Home\n    apps: [discord]\n"

func TestAppsMoveBetweenGroupsWhileNewGroupProtectedDefersOldGroupRemoval(t *testing.T) {
	for name, tweak := range map[string]func(*fake){
		"выход не получен": func(f *fake) { f.exits["Home"] = nm.Exit{Err: errors.New("нет ответа")} },
		"NM не отвечает":   func(f *fake) { f.exitsErr = errors.New("нет шины") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, moveBefore)
			mustCode(t, e, 0)
			e.setConfig(moveAfter)
			tweak(e.f)
			mustCode(t, e, CodePartial)
			f := e.f
			stale := slices.ContainsFunc(f.dropDirs(1000), func(dir string) bool {
				return strings.Contains(string(f.dropins[dk(1000, dir)]), "Slice=a.slice")
			})
			if stale && (f.idx("RuleDel") >= 0 || f.idx("RemoveUnit a ") >= 0 || stateGroups(t, e)["a"].Table == 0) {
				t.Fatalf("в каталогах приложения Slice=a.slice, а группа a снята: %v", f.log)
			}
			f.exits["Home"] = nm.Exit{Active: true, Iface: "wlp"}
			f.exitsErr = nil
			mustCode(t, e, 0)
			for _, dir := range f.dropDirs(1000) {
				if d := string(f.dropins[dk(1000, dir)]); !strings.Contains(d, "Slice=b.slice") {
					t.Fatalf("%s после повтора: %q", dir, d)
				}
			}
			if _, ok := stateGroups(t, e)["a"]; ok || len(f.dropDirs(1000)) != 4 {
				t.Fatalf("группа a не снята после повтора: %v", f.log)
			}
		})
	}
}

// Файл в доме пользователя записан им самим: имя чужой группы в Slice= не откладывает её снятие.
func TestAppsForeignGroupInUsersFileDoesNotDeferThatGroupRemoval(t *testing.T) {
	const both = "groups:\n  vpn:\n    user: alice\n    exit: Home\n    apps: [x]\n  vb:\n    user: bob\n    exit: Office\n"
	const onlyAlice = "groups:\n  vpn:\n    user: alice\n    exit: Home\n    apps: [x]\n"
	const noApps = "groups:\n  vpn:\n    user: alice\n    exit: Home\n"
	cases := map[string]struct {
		cfg   string
		tweak func(*fake)
		msg   string
	}{
		"владелец вышел из сеанса": {onlyAlice, func(f *fake) { f.running[1000] = false }, "которой пользователь не владеет"},
		"своя группа удержана":     {onlyAlice, func(f *fake) { f.exits["Home"] = nm.Exit{Err: errors.New("нет ответа")} }, "которой пользователь не владеет"},
		"снять файл не вышло":      {noApps, func(f *fake) { f.fail["RemoveDropIn"] = errors.New("диск") }, "диск"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, both)
			mustCode(t, e, 0)
			f := e.f
			f.dropins[dk(1000, "app-x-.scope.d")] = appbind.Content("vb", "Scope")
			e.setConfig(c.cfg)
			c.tweak(f)
			mustCode(t, e, CodePartial)
			if _, ok := stateGroups(t, e)["vb"]; ok || f.idx("RuleDel") < 0 || f.units[uk(1001, "vb")] {
				t.Fatalf("группа bob не снята в том же apply: %v; stderr %s", f.log, e.stderr.String())
			}
			if strings.Contains(e.stderr.String(), "снятие группы vb отложено") || !strings.Contains(e.stderr.String(), c.msg) {
				t.Fatalf("stderr %s", e.stderr.String())
			}
		})
	}
}

func TestAppsReloadAfterSweepRestFailureIsCode1AndFilesStayRemoved(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.setConfig("groups: {}\n")
	e.f.fail["Reload"] = errors.New("шина")
	mustCode(t, e, CodePartial)
	if !strings.Contains(e.stderr.String(), "пользователь uid 1000: перечитывание юнитов") || len(e.f.dropins) != 0 {
		t.Fatalf("stderr %q, файлов %d", e.stderr.String(), len(e.f.dropins))
	}
}

func TestAppsSweepRestSkipsReloadWhenManagerNotRunning(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.f.running[1000] = false
	e.setConfig("groups: {}\n")
	mustCode(t, e, 0)
	if len(e.f.dropins) != 0 || e.f.idx("Reload 1000") >= 0 || strings.Contains(e.stderr.String(), "перечитыва") {
		t.Fatalf("файлов %d, журнал %v, stderr %q", len(e.f.dropins), e.f.log, e.stderr.String())
	}
}

func TestAppsSweepRestManagerErrorWarnsAndKeepsCode1(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.f.dialErr[1000] = errors.New("сокет")
	e.setConfig("groups: {}\n")
	mustCode(t, e, CodePartial)
	if !strings.Contains(e.stderr.String(), "юниты не перечитаны") || len(e.f.dropins) != 0 {
		t.Fatalf("stderr %q, файлов %d", e.stderr.String(), len(e.f.dropins))
	}
}

func TestAppsSweepRestManagerErrorAloneGivesCode1(t *testing.T) {
	e := newEnv(t, boundCfg("[discord]"))
	mustCode(t, e, 0)
	e.f.dialErr[1000] = errors.New("сокет")
	e.f.foreign[uk(1000, "vpn")] = true
	e.setConfig("groups: {}\n")
	mustCode(t, e, CodePartial)
	if !strings.Contains(e.stderr.String(), "юниты не перечитаны") || len(e.f.dropins) != 0 {
		t.Fatalf("stderr %q, файлов %d", e.stderr.String(), len(e.f.dropins))
	}
}

func TestAppsWarningsSkipHeldGroup(t *testing.T) {
	cfg := "groups:\n  a:\n    user: alice\n    exit: Office\n    apps: [gone1]\n  b:\n    user: alice\n    exit: Home\n    apps: [gone2]\n"
	e := newEnv(t, cfg)
	e.f.exits["Home"] = nm.Exit{Err: errors.New("нет ответа")}
	mustCode(t, e, CodePartial)
	out := e.stderr.String()
	if !strings.Contains(out, "приложение gone1 удалено") || strings.Contains(out, "gone2") {
		t.Fatalf("stderr %s", out)
	}
}
