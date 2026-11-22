package nm

import (
	"errors"
	"fmt"
	"testing"

	"github.com/godbus/dbus/v5"
)

const nmPath = "/org/freedesktop/NetworkManager/"

func v(x any) dbus.Variant { return dbus.MakeVariant(x) }

func op(s string) dbus.ObjectPath { return dbus.ObjectPath(nmPath + s) }

// Свойства сняты с NetworkManager 1.46: Wi-Fi MTS_HOME-5_DE90 на wlp3s0 и VPN office-anyconnect на vpn0 (Devices VPN - родительский Wi-Fi).
func fixture() (acs []activeConn, devs []device) {
	vpn := parseActive(map[string]dbus.Variant{
		"Id": v("office-anyconnect"), "State": v(uint32(2)), "Vpn": v(true),
		"Devices":   v([]dbus.ObjectPath{op("Devices/3")}),
		"Ip4Config": v(op("IP4Config/9626")), "Ip6Config": v(op("IP6Config/9626")),
	})
	wifi := parseActive(map[string]dbus.Variant{
		"Id": v("MTS_HOME-5_DE90"), "State": v(uint32(2)), "Vpn": v(false),
		"Devices":   v([]dbus.ObjectPath{op("Devices/3")}),
		"Ip4Config": v(op("IP4Config/3")), "Ip6Config": v(op("IP6Config/3")),
	})
	wlp := parseDevice(op("Devices/3"), map[string]dbus.Variant{
		"Interface": v("wlp3s0"), "IpInterface": v("wlp3s0"), "Ip4Config": v(op("IP4Config/3")), "Ip6Config": v(op("IP6Config/3")),
	})
	tun := parseDevice(op("Devices/9627"), map[string]dbus.Variant{
		"Interface": v("vpn0"), "IpInterface": v("vpn0"), "Ip4Config": v(op("IP4Config/9626")), "Ip6Config": v(op("IP6Config/9626")),
	})
	veth := parseDevice(op("Devices/9123"), map[string]dbus.Variant{
		"Interface": v("veth1051aaf"), "IpInterface": v("veth1051aaf"), "Ip4Config": v(op("IP4Config/9122")), "Ip6Config": v(op("IP6Config/9122")),
	})
	return []activeConn{vpn, wifi}, []device{wlp, veth, tun}
}

func TestPickIfaceVPNFindsTunnelNotParentWifi(t *testing.T) {
	acs, devs := fixture()
	if got := pickIface(acs[0], devs).name(); got != "vpn0" {
		t.Fatalf("VPN: %q, want vpn0 (Devices указывает на wlp3s0)", got)
	}
}

func TestPickIfacePlainConnectionUsesItsDevice(t *testing.T) {
	acs, devs := fixture()
	if got := pickIface(acs[1], devs).name(); got != "wlp3s0" {
		t.Fatalf("Wi-Fi: %q, want wlp3s0", got)
	}
}

func TestPickIfaceFallsBackToFirstDevice(t *testing.T) {
	acs, devs := fixture()
	ac := acs[1]
	ac.Ip4, ac.Ip6 = "/", "/"
	if got := pickIface(ac, devs).name(); got != "wlp3s0" {
		t.Fatalf("без IP-конфигурации: %q, want wlp3s0 по Devices[0]", got)
	}
	ac.Devices = nil
	if got := pickIface(ac, devs).name(); got != "" {
		t.Fatalf("без устройств: %q, want пусто", got)
	}
}

func TestPickIfaceVPNWithoutTunnelIsInactive(t *testing.T) {
	acs, devs := fixture()
	vpn := acs[0]
	vpn.Ip4, vpn.Ip6 = op("IP4Config/1"), "/"
	if got := pickIface(vpn, devs).name(); got != "" {
		t.Fatalf("VPN без совпадения IP-конфигурации: %q, want пусто, а не родительский wlp3s0", got)
	}
	got := resolve([]string{"office-anyconnect"}, []activeConn{vpn}, devs)
	if e := got["office-anyconnect"]; e.Active || e.Err != nil {
		t.Fatalf("office-anyconnect = %+v, want не активно", e)
	}
}

func TestPickIfaceFallsBackToInterfaceWhenNoIpInterface(t *testing.T) {
	d := device{Path: op("Devices/1"), Ip4: op("IP4Config/1"), Iface: "eth0"}
	if got := pickIface(activeConn{Ip4: op("IP4Config/1")}, []device{d}).name(); got != "eth0" {
		t.Fatalf("got %q, want eth0", got)
	}
}

func TestResolveStates(t *testing.T) {
	acs, devs := fixture()
	acs = append(acs,
		activeConn{ID: "twin", State: 2}, activeConn{ID: "twin", State: 2},
		activeConn{ID: "coming", State: 1, Devices: []dbus.ObjectPath{op("Devices/3")}},
		activeConn{ID: "nodev", State: 2},
	)
	got := resolve([]string{"office-anyconnect", "MTS_HOME-5_DE90", "absent", "coming", "twin", "nodev"}, acs, devs)
	if e := got["office-anyconnect"]; !e.Active || e.Iface != "vpn0" {
		t.Errorf("office-anyconnect = %+v", e)
	}
	if e := got["MTS_HOME-5_DE90"]; !e.Active || e.Iface != "wlp3s0" {
		t.Errorf("wifi = %+v", e)
	}
	for _, name := range []string{"absent", "coming", "nodev"} {
		if e := got[name]; e.Active || e.Err != nil {
			t.Errorf("%s = %+v, want не активно без ошибки", name, e)
		}
	}
	if e := got["twin"]; e.Active || e.Err == nil {
		t.Errorf("twin = %+v, want неоднозначно", e)
	}
}

// busFake - ответы GetAll NetworkManager: активный pa-vpn на wg0 (тип 29) и Ethernet; другие интерфейсы объектов шина не знает.
func busFake() getAllFunc {
	props := map[string]map[string]dbus.Variant{
		string(managerObj): {
			"ActiveConnections": v([]dbus.ObjectPath{op("ActiveConnection/1")}),
			"AllDevices":        v([]dbus.ObjectPath{op("Devices/2"), op("Devices/3")}),
		},
		string(op("ActiveConnection/1")): {
			"Id": v("pa-vpn"), "State": v(uint32(2)), "Vpn": v(false),
			"Devices": v([]dbus.ObjectPath{op("Devices/3")}), "Ip4Config": v(op("IP4Config/7")), "Ip6Config": v(noObject),
		},
		string(op("Devices/2")): {"Interface": v("ens18"), "IpInterface": v("ens18"), "Ip4Config": v(op("IP4Config/2")), "DeviceType": v(uint32(1))},
		string(op("Devices/3")): {"Interface": v("wg0"), "IpInterface": v("wg0"), "Ip4Config": v(op("IP4Config/7")), "DeviceType": v(uint32(29))},
	}
	return func(path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
		if iface != ifManager && iface != ifActive && iface != ifDevice {
			return nil, fmt.Errorf("интерфейс %s не читается: признак и порт WireGuard берутся из ядра, не из NetworkManager", iface)
		}
		return props[string(path)], nil
	}
}

// Выход - WireGuard определяет и описывает ядро (wgdev), NetworkManager только называет устройство: свойства Device.WireGuard по шине не читаются.
func TestReadResolvesWireGuardExitWithoutReadingWireGuardInterface(t *testing.T) {
	acs, devs, err := read(busFake())
	if err != nil {
		t.Fatal(err)
	}
	got := resolve([]string{"pa-vpn"}, acs, devs)
	if e := got["pa-vpn"]; !e.Active || e.Iface != "wg0" {
		t.Fatalf("pa-vpn = %+v, want активный wg0", e)
	}
}

func profileSettings(id, uuid string) map[string]map[string]dbus.Variant {
	return map[string]map[string]dbus.Variant{"connection": {"id": v(id), "uuid": v(uuid), "type": v("wireguard")}}
}

// profilesFake - шина с двумя профилями; активное соединение (activated) идёт по первому, по второму соединение ещё поднимается.
func profilesFake(listErr error) (callFunc, getAllFunc) {
	p1, p2 := op("Settings/1"), op("Settings/2")
	call := func(path dbus.ObjectPath, iface, method string, store any) error {
		switch {
		case method == "ListConnections" && iface == ifSettings && path == settingsObj:
			if listErr != nil {
				return listErr
			}
			*store.(*[]dbus.ObjectPath) = []dbus.ObjectPath{p1, p2}
		case method == "GetSettings" && iface == ifProfile && path == p1:
			*store.(*map[string]map[string]dbus.Variant) = profileSettings("pa-vpn", "u1")
		case method == "GetSettings" && iface == ifProfile && path == p2:
			*store.(*map[string]map[string]dbus.Variant) = profileSettings("Office VPN", "u2")
		default:
			return fmt.Errorf("неожиданный вызов %s %s.%s", path, iface, method)
		}
		return nil
	}
	getAll := func(path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
		switch {
		case path == managerObj && iface == ifManager:
			return map[string]dbus.Variant{"ActiveConnections": v([]dbus.ObjectPath{op("ActiveConnection/1"), op("ActiveConnection/2")})}, nil
		case path == op("ActiveConnection/1"):
			return map[string]dbus.Variant{"Id": v("pa-vpn"), "State": v(uint32(2)), "Connection": v(p1)}, nil
		case path == op("ActiveConnection/2"):
			return map[string]dbus.Variant{"Id": v("Office VPN"), "State": v(uint32(1)), "Connection": v(p2)}, nil
		}
		return nil, fmt.Errorf("неожиданное чтение %s %s", path, iface)
	}
	return call, getAll
}

func TestProfilesListsSavedProfilesAndMarksOnlyActivatedByConnectionPath(t *testing.T) {
	got, err := profiles(profilesFake(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := []Profile{{Name: "pa-vpn", UUID: "u1", Path: op("Settings/1"), Active: true}, {Name: "Office VPN", UUID: "u2", Path: op("Settings/2")}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("profiles = %+v, want %+v", got, want)
	}
}

func TestProfilesErrorsAreWholeSnapshotErrorsExceptHiddenProfile(t *testing.T) {
	boom := errors.New("шина молчит")
	if _, err := profiles(profilesFake(boom)); !errors.Is(err, boom) {
		t.Fatalf("ListConnections: %v, want ошибку шины", err)
	}
	call, getAll := profilesFake(nil)
	failOne := func(path dbus.ObjectPath, iface, method string, store any) error {
		if method == "GetSettings" && path == op("Settings/2") {
			return boom
		}
		return call(path, iface, method, store)
	}
	if got, err := profiles(failOne, getAll); !errors.Is(err, boom) || got != nil {
		t.Fatalf("профиль не прочитан: %v %v, want ошибка целиком", got, err)
	}
	for _, name := range []string{"org.freedesktop.NetworkManager.Settings.PermissionDenied", "org.freedesktop.DBus.Error.UnknownMethod", "org.freedesktop.DBus.Error.UnknownObject"} {
		hidden := func(path dbus.ObjectPath, iface, method string, store any) error {
			if method == "GetSettings" && path == op("Settings/2") {
				return dbus.Error{Name: name, Body: []any{"нет доступа"}}
			}
			return call(path, iface, method, store)
		}
		got, err := profiles(hidden, getAll)
		want := []Profile{{Name: "pa-vpn", UUID: "u1", Path: op("Settings/1"), Active: true}}
		if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%s: %+v %v, want профиль пропущен, остальные видны", name, got, err)
		}
	}
	other := func(path dbus.ObjectPath, iface, method string, store any) error {
		if method == "GetSettings" && path == op("Settings/2") {
			return dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply", Body: []any{"молчит"}}
		}
		return call(path, iface, method, store)
	}
	if got, err := profiles(other, getAll); err == nil || got != nil {
		t.Fatalf("NoReply: %v %v, want ошибка целиком", got, err)
	}
	failAll := func(path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) { return nil, boom }
	if _, err := profiles(call, failAll); !errors.Is(err, boom) {
		t.Fatalf("менеджер: %v", err)
	}
}

func TestParseActiveReadsConnectionPath(t *testing.T) {
	ac := parseActive(map[string]dbus.Variant{"Id": v("x"), "Connection": v(op("Settings/7"))})
	if ac.Profile != op("Settings/7") {
		t.Fatalf("Profile = %q", ac.Profile)
	}
}
