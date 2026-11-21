package apply

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vishvananda/netlink"

	"per-app-routing/internal/config"
	"per-app-routing/internal/state"
)

func mustCode(t *testing.T, e *env, want int) {
	t.Helper()
	if code := e.run(); code != want {
		t.Fatalf("код %d, want %d; stderr: %s", code, want, e.stderr.String())
	}
}

func stateGroups(t *testing.T, e *env) map[string]state.Group {
	t.Helper()
	st, err := state.Load(e.paths.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	return st.Groups
}

func TestRunMarksFailureLeavesEverythingElseInPlace(t *testing.T) {
	e := newEnv(t, "groups:\n  a:\n    user: alice\n    exit: Office\n  b:\n    user: alice\n    exit: Office\n")
	mustCode(t, e, 0)
	e.setConfig("groups:\n  a:\n    user: alice\n    exit: Office\n    strict: false\n")
	e.f.fail["SetMarks"] = errors.New("nft отказал")
	mustCode(t, e, CodePartial)
	f := e.f
	if f.idx("RuleDel") >= 0 || f.idx("Disable") >= 0 || f.idx("RemoveUnit") >= 0 {
		t.Fatalf("при отказе SetMarks что-то снято: %v", f.log)
	}
	if _, ok := stateGroups(t, e)["b"]; !ok {
		t.Fatal("запись удалённой группы снята при отказе SetMarks")
	}
	if len(f.masq) != 2 {
		t.Fatalf("masquerade сужен до того, как перестроены метки: %v", masqNames(f.masq))
	}
	delete(f.fail, "SetMarks")
	mustCode(t, e, 0)
	if _, ok := stateGroups(t, e)["b"]; ok || f.idx("RuleDel") < 0 {
		t.Fatalf("после снятия сбоя apply не сошёлся: %v", f.log)
	}
}

func TestRunWithoutIPv6AppliesIPv4Only(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.noV6 = true
	mustCode(t, e, CodePartial)
	if !strings.Contains(e.stderr.String(), "IPv6 в ядре отключён") {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
	if n := e.f.count("RuleAdd 2 "); n != 2 || e.f.count("RuleAdd 10 ") != 0 {
		t.Fatalf("правила: %v", e.f.log)
	}
	if e.f.idx("SetMarks vpn") < 0 {
		t.Fatalf("группа с IPv4 не применена: %v", e.f.log)
	}
}

func TestRunStepFailureKeepsGroupOutOfMarks(t *testing.T) {
	for _, tc := range []struct{ op, msg string }{
		{"Reload", "перечитывание юнитов"},
		{"Enable", "включение юнита"},
		{"Start", "запуск юнита"},
		{"RouteAdd", "добавление маршрута"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			e := newEnv(t, oneGroup)
			e.f.fail[tc.op] = errors.New("boom")
			mustCode(t, e, CodePartial)
			if !strings.Contains(e.stderr.String(), "группа vpn: "+tc.msg) {
				t.Fatalf("stderr: %q", e.stderr.String())
			}
			startFailed := tc.op == "Start"
			if len(e.f.marks) != 0 || (!startFailed && (e.f.idx("SetMarks") >= 0 || e.f.idx("RuleAdd") >= 0)) {
				t.Fatalf("метка группы без готового шага загружена: %v", e.f.log)
			}
			if startFailed && len(e.f.flags) != 0 {
				t.Fatalf("флаг группы с несостоявшимся запуском остался открытым: %v", e.f.flags)
			}
			if tc.op != "RouteAdd" && !startFailed && e.f.idx("RouteAdd") >= 0 {
				t.Fatalf("сеть группы строится при сбое юнита: %v", e.f.log)
			}
			delete(e.f.fail, tc.op)
			mustCode(t, e, 0)
			if len(e.f.marks) != 1 {
				t.Fatalf("после снятия сбоя метка не загружена: %v", e.f.log)
			}
		})
	}
}

func TestRunRouteDelFailureStopsGroup(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	e.setConfig("groups:\n  vpn:\n    user: alice\n    exit: Home\n")
	e.f.fail["RouteDel"] = errors.New("boom")
	mustCode(t, e, CodePartial)
	if !strings.Contains(e.stderr.String(), "группа vpn: удаление маршрута") || e.f.idx("RuleAdd") >= 0 || e.f.idx("SetMarks") >= 0 {
		t.Fatalf("stderr %q, журнал %v", e.stderr.String(), e.f.log)
	}
}

func removeAll(e *env) { e.setConfig("groups: {}\n") }

func TestRunRemovedGroupForeignUnitIsNeverDisabled(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.foreign[uk(1000, "vpn")] = true
	mustCode(t, e, CodePartial)
	removeAll(e)
	mustCode(t, e, 0)
	if e.f.idx("Disable") >= 0 || e.f.idx("RemoveUnit") >= 0 {
		t.Fatalf("чужой юнит тронут: %v", e.f.log)
	}
	if !strings.Contains(e.stderr.String(), "не от утилиты") || len(stateGroups(t, e)) != 0 {
		t.Fatalf("stderr %q, состояние %v", e.stderr.String(), stateGroups(t, e))
	}
}

func TestRunRemovedGroupWithoutManagerCleansUnitAndLink(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	removeAll(e)
	e.f.running[1000] = false
	mustCode(t, e, 0)
	f := e.f
	if f.idx("Disable") >= 0 || f.units[uk(1000, "vpn")] || f.status[uk(1000, "vpn.slice")].Enabled {
		t.Fatalf("без менеджера остались файл или ссылка: %v", f.log)
	}
	if len(stateGroups(t, e)) != 0 {
		t.Fatal("запись группы осталась")
	}
	f.running[1000] = true
	mustCode(t, e, 0)
	if len(f.log) != 0 || !strings.Contains(e.stdout.String(), "изменений нет") {
		t.Fatalf("после входа пользователя apply что-то делает: %v", f.log)
	}
}

func TestRunRemovedGroupWithLinkButNoFileIsCleanedAfterLogin(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	removeAll(e)
	delete(e.f.units, uk(1000, "vpn"))
	mustCode(t, e, 0)
	f := e.f
	if f.idx("Disable") >= 0 || f.status[uk(1000, "vpn.slice")].Enabled || len(stateGroups(t, e)) != 0 {
		t.Fatalf("ссылка юнита без файла не снята: %v", f.log)
	}
}

func TestRunRemovedGroupOfUserWhoNeverLoggedInIsDropped(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.running[1000] = false
	mustCode(t, e, CodePartial)
	if _, ok := stateGroups(t, e)["vpn"]; !ok {
		t.Fatal("номера пропущенной группы не сохранены")
	}
	removeAll(e)
	mustCode(t, e, 0)
	if len(stateGroups(t, e)) != 0 || e.f.idx("Disable") >= 0 {
		t.Fatalf("состояние %v, журнал %v", stateGroups(t, e), e.f.log)
	}
	e.f.running[1000] = true
	mustCode(t, e, 0)
}

func TestRunRemovedGroupOfDeletedUserIsDropped(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	delete(e.f.users, "alice")
	removeAll(e)
	mustCode(t, e, 0)
	if len(stateGroups(t, e)) != 0 || !strings.Contains(e.stderr.String(), "пользователя alice больше нет") {
		t.Fatalf("состояние %v, stderr %q", stateGroups(t, e), e.stderr.String())
	}
}

// Владелец из состояния ищется по uid: переименованный логин и логин, занятый другим uid, юнит прежнего uid не прячут.
func TestRunRemovedGroupUnitIsRemovedWhenOwnerLoginChanged(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(e *env)
	}{
		{"renamed", func(e *env) {
			e.f.users["alice2"] = e.f.users["alice"]
			delete(e.f.users, "alice")
		}},
		{"login_taken_by_other_uid", func(e *env) {
			e.f.users["alice_old"] = e.f.users["alice"]
			e.f.users["alice"] = config.User{UID: 2000, GID: 2000, Home: "/home/alice_new"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, oneGroup)
			mustCode(t, e, 0)
			tc.change(e)
			removeAll(e)
			mustCode(t, e, 0)
			f := e.f
			if f.units[uk(1000, "vpn")] || f.status[uk(1000, "vpn.slice")].Enabled || f.idx("Disable vpn.slice") < 0 {
				t.Fatalf("юнит uid 1000 не снят: %v", f.log)
			}
			if len(stateGroups(t, e)) != 0 {
				t.Fatalf("запись группы осталась: %v", stateGroups(t, e))
			}
			if out := e.stdout.String(); !strings.Contains(out, "удалён юнит vpn.slice пользователя alice (uid 1000)") {
				t.Fatalf("сообщение не называет uid владельца юнита: %q", out)
			}
		})
	}
}

func TestRunRemovedGroupKeepsRecordUntilUnitIsGone(t *testing.T) {
	for _, tc := range []struct {
		name   string
		break_ func(e *env) func()
	}{
		{"Lookup", func(e *env) func() {
			e.tweak = func(d *Deps) {
				d.LookupUID = func(uint32) (config.User, error) { return config.User{}, errors.New("nss недоступен") }
			}
			return func() { e.tweak = nil }
		}},
		{"Disable", func(e *env) func() {
			e.f.fail["Disable"] = errors.New("boom")
			return func() { delete(e.f.fail, "Disable") }
		}},
		{"Remove", func(e *env) func() {
			e.f.fail["Remove"] = errors.New("boom")
			return func() { delete(e.f.fail, "Remove") }
		}},
		{"Dial", func(e *env) func() {
			e.f.dialErr[1000] = errors.New("шина занята")
			return func() { delete(e.f.dialErr, 1000) }
		}},
		{"RuleDel", func(e *env) func() {
			e.f.fail["RuleDel"] = errors.New("boom")
			return func() { delete(e.f.fail, "RuleDel") }
		}},
		{"RouteDel", func(e *env) func() {
			e.f.fail["RouteDel"] = errors.New("boom")
			return func() { delete(e.f.fail, "RouteDel") }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, oneGroup)
			mustCode(t, e, 0)
			removeAll(e)
			repair := tc.break_(e)
			mustCode(t, e, CodePartial)
			if _, ok := stateGroups(t, e)["vpn"]; !ok {
				t.Fatal("запись группы снята, хотя снятие не завершено")
			}
			if tc.name == "Dial" && !strings.Contains(e.stderr.String(), "менеджер пользователя alice (uid 1000)") {
				t.Fatalf("сообщение не называет uid владельца: %q", e.stderr.String())
			}
			if tc.name == "Disable" && !e.f.units[uk(1000, "vpn")] {
				t.Fatal("файл удалён до выключения юнита: повторить выключение будет не по чему")
			}
			repair()
			mustCode(t, e, 0)
			f := e.f
			if len(stateGroups(t, e)) != 0 || f.units[uk(1000, "vpn")] || f.status[uk(1000, "vpn.slice")].Enabled || len(f.rules) != 0 || len(f.routes[1000]) != 0 {
				t.Fatalf("после повтора остатки: состояние %v, rules %v, журнал %v", stateGroups(t, e), f.rules, f.log)
			}
		})
	}
}

func TestRunUserChangeRemovesPreviousUsersUnit(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	e.setConfig("groups:\n  vpn:\n    user: bob\n    exit: Office\n")
	mustCode(t, e, 0)
	f := e.f
	if f.units[uk(1000, "vpn")] || f.status[uk(1000, "vpn.slice")].Enabled || f.idx("Disable vpn.slice") < 0 {
		t.Fatalf("у прежнего пользователя остались файл или ссылка: %v", f.log)
	}
	if !f.units[uk(1001, "vpn")] || !f.status[uk(1001, "vpn.slice")].Enabled || !f.status[uk(1001, "vpn.slice")].Active {
		t.Fatalf("у нового пользователя юнит не записан, включён и запущен: %v", f.log)
	}
	if g := stateGroups(t, e)["vpn"]; g.User != "bob" || g.UID != 1001 || len(g.Former) != 0 {
		t.Fatalf("состояние: %+v", g)
	}
	if f.idx("RemoveUnit vpn uid=1000") < f.idx("SetMarks") {
		t.Fatalf("юнит прежнего пользователя снят раньше, чем загружено правило метки нового: %v", f.log)
	}
	if len(f.rules) != 4 || len(f.marks) != 1 {
		t.Fatalf("сеть группы изменилась: rules %v", f.rules)
	}
}

func TestRunUserChangeWaitsForNewUserBeforeRemovingOld(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	e.f.running[1001] = false
	e.setConfig("groups:\n  vpn:\n    user: bob\n    exit: Office\n")
	mustCode(t, e, CodePartial)
	if !e.f.units[uk(1000, "vpn")] {
		t.Fatal("юнит прежнего пользователя снят, а новый не работает")
	}
	if g := stateGroups(t, e)["vpn"]; !slices.Equal(g.Former, []state.Owner{{User: "alice", UID: 1000}}) {
		t.Fatalf("прежний владелец не записан в состояние: %+v", g)
	}
	e.f.running[1001] = true
	mustCode(t, e, 0)
	if e.f.units[uk(1000, "vpn")] || len(stateGroups(t, e)["vpn"].Former) != 0 {
		t.Fatalf("прежний владелец не снят после входа нового: %v", e.f.log)
	}
}

func TestRunUserChangeBackForgetsFormerOwner(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	e.f.running[1001] = false
	e.setConfig("groups:\n  vpn:\n    user: bob\n    exit: Office\n")
	mustCode(t, e, CodePartial)
	e.setConfig(oneGroup)
	mustCode(t, e, 0)
	if !e.f.units[uk(1000, "vpn")] || len(stateGroups(t, e)["vpn"].Former) != 0 {
		t.Fatalf("вернувшийся владелец потерял юнит: %v", e.f.log)
	}
}

func TestRunWarnsWhenStoredNumbersGetTakenByForeignObjects(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	if e.stderr.Len() != 0 {
		t.Fatalf("свои объекты приняты за чужие: %q", e.stderr.String())
	}
	before := stateGroups(t, e)["vpn"]
	foreign := netlink.NewRule()
	foreign.Family, foreign.Priority, foreign.Table = netlink.FAMILY_V4, 1000, 1000
	e.f.rules = append(e.f.rules, *foreign)
	mustCode(t, e, 0)
	if !strings.Contains(e.stderr.String(), "заняты чужими") || !strings.Contains(e.stderr.String(), "таблица 1000") || !strings.Contains(e.stderr.String(), "приоритет 1000") {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
	if !reflect.DeepEqual(stateGroups(t, e)["vpn"], before) || len(e.f.log) != 0 {
		t.Fatalf("номера изменились или apply что-то изменил: %v", e.f.log)
	}
}

func TestRunWarnsWhenStoredTableIsNamedInRtTables(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	e.setRtTables("1000 corp\n")
	mustCode(t, e, 0)
	if !strings.Contains(e.stderr.String(), "таблица 1000") {
		t.Fatalf("stderr: %q", e.stderr.String())
	}
}

func TestStateHasNoWriteOnlyFields(t *testing.T) {
	e := newEnv(t, oneGroup)
	mustCode(t, e, 0)
	for _, key := range []string{"masq_iface", "unit_pending"} {
		if strings.Contains(e.state(), key) {
			t.Errorf("в state.json поле %s, которое никто не читает", key)
		}
	}
}
