package nm

import (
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

func TestResolveWireGuardExitCarriesListenPort(t *testing.T) {
	wg := parseDevice(op("Devices/3"), map[string]dbus.Variant{
		"Interface": v("wg0"), "IpInterface": v("wg0"), "Ip4Config": v(op("IP4Config/7")), "DeviceType": v(uint32(typeWG)),
	})
	wg.Port = 58575
	eth := parseDevice(op("Devices/2"), map[string]dbus.Variant{
		"Interface": v("ens18"), "IpInterface": v("ens18"), "Ip4Config": v(op("IP4Config/2")), "DeviceType": v(uint32(1)),
	})
	acs := []activeConn{
		{ID: "pa-vpn", State: 2, Devices: []dbus.ObjectPath{op("Devices/3")}, Ip4: op("IP4Config/7")},
		{ID: "wired", State: 2, Devices: []dbus.ObjectPath{op("Devices/2")}, Ip4: op("IP4Config/2")},
	}
	got := resolve([]string{"pa-vpn", "wired"}, acs, []device{eth, wg})
	if e := got["pa-vpn"]; !e.Active || e.Iface != "wg0" || e.ListenPort != 58575 {
		t.Errorf("pa-vpn = %+v, want wg0 с портом 58575", e)
	}
	if e := got["wired"]; !e.Active || e.Iface != "ens18" || e.ListenPort != 0 {
		t.Errorf("wired = %+v, want ens18 без порта", e)
	}
}
