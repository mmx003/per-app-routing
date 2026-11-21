package route

import (
	"errors"
	"net"
	"testing"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"per-app-routing/internal/netnstest"
)

// TestRulesAndTableSteerMarkedTraffic ставит правила и таблицу группы в своём netns и спрашивает у ядра маршрут с меткой и без.
func TestRulesAndTableSteerMarkedTraffic(t *testing.T) {
	if !netnstest.Run(t, "TestRulesAndTableSteerMarkedTraffic") {
		return
	}
	wlpIdx := netnstest.Dummy(t, "wlp", "10.1.0.2/24", "fd01::2/64")
	vpnIdx := netnstest.Dummy(t, "vpn", "10.2.0.2/24", "fd02::2/64")
	loIdx := func() int { l, _ := netlink.LinkByName("lo"); return l.Attrs().Index }()
	for _, r := range []netlink.Route{
		{LinkIndex: wlpIdx, Gw: net.ParseIP("10.1.0.1"), Dst: cidr("0.0.0.0/0"), Priority: 600},
		{LinkIndex: vpnIdx, Gw: net.ParseIP("10.2.0.1"), Dst: cidr("0.0.0.0/0"), Priority: 50},
		{LinkIndex: wlpIdx, Gw: net.ParseIP("fd01::1"), Dst: cidr("::/0"), Priority: 600},
		{LinkIndex: vpnIdx, Gw: net.ParseIP("fd02::1"), Dst: cidr("::/0"), Priority: 50},
	} {
		if err := netlink.RouteAdd(&r); err != nil {
			t.Fatal(err)
		}
	}
	live := Live{}
	var main []netlink.Route
	for _, f := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		rs, err := live.Routes(f, 0)
		if err != nil {
			t.Fatal(err)
		}
		main = append(main, rs...)
	}
	want, _ := Desired(main, Intent{Table: 1000, ExitLink: vpnIdx, LoLink: loIdx, LAN: true})
	for _, r := range want {
		if err := live.RouteAdd(r); err != nil {
			t.Fatalf("RouteAdd %+v: %v", r, err)
		}
	}
	for _, f := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		have, err := live.Routes(f, 1000)
		if err != nil {
			t.Fatal(err)
		}
		var mine []netlink.Route
		for _, r := range have {
			if r.Family == f {
				mine = append(mine, r)
			}
		}
		w, _ := Desired(main, Intent{Table: 1000, ExitLink: vpnIdx, LoLink: loIdx, LAN: true})
		var wf []netlink.Route
		for _, r := range w {
			if r.Family == f {
				wf = append(wf, r)
			}
		}
		if add, del := DiffRoutes(wf, mine); len(add)+len(del) != 0 {
			t.Fatalf("семейство %d: после добавления add=%v del=%v, want ничего: сверка с ядром расходится", f, add, del)
		}
	}
	tables, err := live.Tables(netlink.FAMILY_V4)
	if err != nil || !tables[1000] || !tables[254] {
		t.Fatalf("Tables = %v, %v, want 1000 и 254", tables, err)
	}
	for _, r := range WantedRules(1000, 0x1000, 1000, true, []int{netlink.FAMILY_V4, netlink.FAMILY_V6}) {
		if err := live.RuleAdd(r); err != nil {
			t.Fatalf("RuleAdd %+v: %v", r, err)
		}
	}
	for _, f := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		rules, err := live.Rules(f)
		if err != nil {
			t.Fatal(err)
		}
		own := Own(rules, 0x1000)
		if add, del := DiffRules(WantedRules(1000, 0x1000, 1000, true, []int{f}), own); len(own) != 2 || len(add)+len(del) != 0 {
			t.Fatalf("семейство %d: свои правила %+v add=%v del=%v, want 2 и без расхождений", f, own, add, del)
		}
	}
	dst := net.ParseIP("203.0.113.1")
	rs, err := netlink.RouteGetWithOptions(dst, nil)
	if err != nil || len(rs) == 0 || rs[0].LinkIndex != vpnIdx {
		t.Fatalf("маршрут без метки: %v %v, want default с меньшей метрикой (vpn)", rs, err)
	}
	rs, err = netlink.RouteGetWithOptions(dst, &netlink.RouteGetOptions{Mark: 0x1000})
	if err != nil || len(rs) == 0 || rs[0].LinkIndex != vpnIdx {
		t.Fatalf("с меткой: %v %v, want выход vpn (%d)", rs, err, vpnIdx)
	}
	rs, err = netlink.RouteGetWithOptions(net.ParseIP("2001:db8::1"), &netlink.RouteGetOptions{Mark: 0x1000})
	if err != nil || len(rs) == 0 || rs[0].LinkIndex != vpnIdx {
		t.Fatalf("v6 с меткой: %v %v, want выход vpn", rs, err)
	}
	if _, err := netlink.RouteGetWithOptions(dst, &netlink.RouteGetOptions{Mark: 0x1001}); err != nil {
		t.Fatalf("чужая метка: %v, want маршрут основной таблицы", err)
	}
	if err := live.RouteDel(want[0]); err != nil {
		t.Fatal(err)
	}
	for _, r := range want {
		if r.Family == netlink.FAMILY_V4 && isDefault(r) {
			_ = live.RouteDel(r)
		}
	}
	if _, err := netlink.RouteGetWithOptions(dst, &netlink.RouteGetOptions{Mark: 0x1000}); !errors.Is(err, unix.EACCES) {
		t.Fatalf("выход без default при prohibit: err=%v, want EACCES", err)
	}
}
