package apply

import (
	"errors"
	"slices"
	"testing"

	"per-app-routing/internal/nm"
)

func TestApplyExcludesWireGuardUnderlayBeforeSliceStarts(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn", ListenPort: 51820}
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	guard := at(t, e.f.find("SetMarks ", "guard=vpn", "underlay=[51820]"), "страж с исключением underlay")
	if start := at(t, e.f.idx("Start vpn.slice"), "запуск"); guard > start {
		t.Fatalf("исключение underlay после запуска slice: %v", e.f.log)
	}
	at(t, e.f.find("SetMarks vpn underlay=[51820]"), "метка с исключением underlay")
	if code := e.run(); code != 0 || e.f.idx("SetMarks") >= 0 {
		t.Fatalf("повторный apply: код %d, журнал %v, want без изменений", code, e.f.log)
	}
}

func TestRestoreFollowsNewListenPortAndExitDown(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn", ListenPort: 51820}
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn", ListenPort: 40001}
	mustRestore(t, e, nil, 0)
	if !slices.Equal(e.f.underlay, []uint16{40001}) {
		t.Fatalf("после смены порта: %v, want [40001]; журнал %v", e.f.underlay, e.f.log)
	}
	e.f.exits["Office"] = nm.Exit{}
	mustRestore(t, e, nil, 0)
	if len(e.f.underlay) != 0 || e.f.idx("SetMarks vpn") < 0 {
		t.Fatalf("выход опущен: исключения %v, журнал %v, want сняты", e.f.underlay, e.f.log)
	}
}

// Без ответа NetworkManager порт мог освободиться: оставленное исключение выпустило бы UDP процесса группы с этого порта мимо таблицы группы.
func TestUnderlayDroppedWhenNetworkManagerDoesNotAnswer(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn", ListenPort: 51820}
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	e.f.exitsErr = errors.New("шина недоступна")
	e.run()
	if len(e.f.underlay) != 0 {
		t.Fatalf("NetworkManager молчит: исключения %v, want сняты", e.f.underlay)
	}
}

func TestNonWireGuardExitHasNoUnderlay(t *testing.T) {
	e := newEnv(t, oneGroup)
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	if len(e.f.underlay) != 0 || e.f.find("underlay=") >= 0 {
		t.Fatalf("выход не WireGuard: исключения %v, журнал %v", e.f.underlay, e.f.log)
	}
}

// exitReturnsWithNewPort: группа применена при порте 51820, выход опущен, поднят с портом 40001.
func exitReturnsWithNewPort(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn", ListenPort: 51820}
	mustCode(t, e, 0)
	e.f.exits["Office"] = nm.Exit{}
	mustRestore(t, e, nil, 0)
	e.f.log = nil
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn", ListenPort: 40001}
	return e
}

// Default через туннель до исключения возвращает пакеты самого туннеля в туннель: исключение нового порта идёт раньше маршрутов выхода.
func TestRestoreExcludesNewPortBeforeExitRoutes(t *testing.T) {
	e := exitReturnsWithNewPort(t)
	mustRestore(t, e, nil, 0)
	excl := at(t, e.f.find("SetMarks vpn underlay=[40001]"), "исключение нового порта")
	route := at(t, e.f.idx("RouteAdd table=1000 0.0.0.0/0"), "default через выход")
	if excl > route {
		t.Fatalf("исключение после маршрута выхода: %v", e.f.log)
	}
}

func TestRestoreSkipsExitRoutesWhenUnderlayNotLoaded(t *testing.T) {
	e := exitReturnsWithNewPort(t)
	e.f.fail["SetMarks"] = errors.New("nft отказал")
	e.restore(nil)
	if i := e.f.idx("RouteAdd"); i >= 0 {
		t.Fatalf("маршрут через выход добавлен без исключения underlay: %v", e.f.log)
	}
}
