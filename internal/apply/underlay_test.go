package apply

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"per-app-routing/internal/nftmark"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/wgdev"
)

func TestApplyExcludesWireGuardUnderlayBeforeSliceStarts(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn"}
	e.f.setWG("vpn", 51820)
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
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn"}
	e.f.setWG("vpn", 51820)
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn"}
	e.f.setWG("vpn", 40001)
	mustRestore(t, e, nil, 0)
	if !slices.Equal(ports(e.f.underlay), []uint16{40001}) {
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
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn"}
	e.f.setWG("vpn", 51820)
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
	if e.f.idx("RouteAdd table=1000 0.0.0.0/0") < 0 {
		t.Fatalf("устройство не WireGuard (ядро ответило ErrNotWireGuard): маршрут через выход не добавлен, журнал %v", e.f.log)
	}
}

// Признак выхода-WireGuard даёт ядро, а не NetworkManager: порт из ядра - единственный источник, нулевой порт не читается как «не WireGuard».
func TestWireGuardExitWithUnreadPortGetsNoRoute(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn"}
	e.f.setWG("vpn", 0)
	e.run()
	if i := e.f.idx("RouteAdd table=1000 0.0.0.0/0"); i >= 0 || len(e.f.underlay) != 0 {
		t.Fatalf("порт туннеля не прочитан: исключения %v, журнал %v, want маршрута через выход нет", e.f.underlay, e.f.log)
	}
}

// exitReturnsWithNewPort: группа применена при порте 51820, выход опущен, поднят с портом 40001.
func exitReturnsWithNewPort(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn"}
	e.f.setWG("vpn", 51820)
	mustCode(t, e, 0)
	e.f.exits["Office"] = nm.Exit{}
	mustRestore(t, e, nil, 0)
	e.f.log = nil
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn"}
	e.f.setWG("vpn", 40001)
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

// Исключение пропускает только поток туннеля к его peer: с освободившегося порта к другому адресу пакет процесса группы идёт под метку.
func TestUnderlayNarrowedToEveryPeerOfTunnel(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn"}
	e.f.setWG("vpn", 51820)
	a, b := netip.MustParseAddrPort("[2001:db8::7]:4500"), netip.MustParseAddrPort("192.0.2.7:51820")
	e.f.wg = map[string]wgdev.Device{"vpn": {Port: 58575, Peers: []netip.AddrPort{a, b}}}
	mustCode(t, e, 0)
	want := []nftmark.Underlay{{Port: 58575, Peer: b}, {Port: 58575, Peer: a}}
	if !slices.Equal(e.f.underlay, want) {
		t.Fatalf("исключения %v, want %v (порт из ядра, по одному на peer)", e.f.underlay, want)
	}
	e.f.wg["vpn"] = wgdev.Device{Port: 58575, Peers: []netip.AddrPort{b}}
	mustRestore(t, e, nil, 0)
	if want := want[:1]; !slices.Equal(e.f.underlay, want) {
		t.Fatalf("peer сменился: исключения %v, want %v", e.f.underlay, want)
	}
}

// Без адресов peer исключение ставить не на что: маршрута через выход нет, strict держит группу закрытой.
func TestExitRouteSkippedWhenPeersUnreadable(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn"}
	e.f.setWG("vpn", 51820)
	e.f.wgErr = errors.New("семейство wireguard: нет")
	e.run()
	if i := e.f.idx("RouteAdd table=1000 0.0.0.0/0"); i >= 0 || len(e.f.underlay) != 0 {
		t.Fatalf("маршрут через выход без адресов peer: исключения %v, журнал %v", e.f.underlay, e.f.log)
	}
	if !strings.Contains(e.stderr.String(), "адреса peer WireGuard") {
		t.Fatalf("причина не названа: %q", e.stderr.String())
	}
}

func TestWireGuardExitWithoutPeerEndpointGetsNoRoute(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{Active: true, Iface: "vpn"}
	e.f.wg = map[string]wgdev.Device{"vpn": {Port: 51820}}
	e.run()
	if e.f.idx("RouteAdd table=1000 0.0.0.0/0") >= 0 || len(e.f.underlay) != 0 {
		t.Fatalf("маршрут через выход без исключения: исключения %v, журнал %v", e.f.underlay, e.f.log)
	}
	if !strings.Contains(e.stderr.String(), "нет адреса") {
		t.Fatalf("причина не названа: %q", e.stderr.String())
	}
}

// Исключение прежней сборки (только udp sport) не разбирается в Underlay и при опущенном выходе осталось бы загруженным.
func TestUnreadableUnderlayReplacedWhileExitDown(t *testing.T) {
	e := newEnv(t, oneGroup)
	e.f.exits["Office"] = nm.Exit{}
	if code := e.run(); code != 0 {
		t.Fatal(e.stderr.String())
	}
	e.f.underlay = []nftmark.Underlay{{}}
	mustRestore(t, e, nil, 0)
	if e.f.idx("SetMarks vpn") < 0 || len(e.f.underlay) != 0 {
		t.Fatalf("старое исключение осталось: %v, журнал %v", e.f.underlay, e.f.log)
	}
}
