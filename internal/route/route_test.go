package route

import (
	"net"
	"sort"
	"strings"
	"testing"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const (
	lo  = 1
	wlp = 2
	vpn = 3
)

func cidr(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

func mainTable() []netlink.Route {
	v4, v6 := netlink.FAMILY_V4, netlink.FAMILY_V6
	return []netlink.Route{
		{Family: v4, LinkIndex: wlp, Gw: net.ParseIP("10.1.0.1"), Priority: 600, Protocol: unix.RTPROT_DHCP, Type: unix.RTN_UNICAST},
		{Family: v4, LinkIndex: vpn, Priority: 50, Protocol: unix.RTPROT_STATIC, Type: unix.RTN_UNICAST, Scope: netlink.SCOPE_LINK},
		{Family: v6, LinkIndex: wlp, Gw: net.ParseIP("fd01::1"), Priority: 600, Protocol: unix.RTPROT_RA, Type: unix.RTN_UNICAST},
		{Family: v6, LinkIndex: vpn, Dst: cidr("::/0"), Priority: 50, Protocol: unix.RTPROT_STATIC, Type: unix.RTN_UNICAST},
		{Family: v4, LinkIndex: wlp, Dst: cidr("10.1.0.0/24"), Src: net.ParseIP("10.1.0.2"), Protocol: unix.RTPROT_KERNEL, Scope: netlink.SCOPE_LINK, Type: unix.RTN_UNICAST, Priority: 600},
		{Family: v4, LinkIndex: vpn, Dst: cidr("10.9.0.0/24"), Protocol: unix.RTPROT_KERNEL, Scope: netlink.SCOPE_LINK, Type: unix.RTN_UNICAST},
		{Family: v6, LinkIndex: vpn, Dst: cidr("fd09::/64"), Protocol: unix.RTPROT_KERNEL, Scope: netlink.SCOPE_UNIVERSE, Type: unix.RTN_UNICAST, Priority: 256},
		{Family: v4, LinkIndex: lo, Dst: cidr("127.0.0.0/8"), Protocol: unix.RTPROT_KERNEL, Scope: netlink.SCOPE_LINK, Type: unix.RTN_UNICAST},
		{Family: v4, LinkIndex: wlp, Dst: cidr("192.168.5.0/24"), Gw: net.ParseIP("10.1.0.9"), Protocol: unix.RTPROT_STATIC, Type: unix.RTN_UNICAST},
	}
}

func keys(rs []netlink.Route) string {
	var out []string
	for _, r := range rs {
		dst := "default"
		if !isDefault(r) {
			dst = r.Dst.String()
		}
		out = append(out, dst+"@"+string(rune('0'+r.LinkIndex))) // #nosec G115 -- индекс устройства из одной цифры
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestDesiredTakesOnlyExitDefaultsBothFamilies(t *testing.T) {
	got, warns := Desired(mainTable(), Intent{Table: 1000, ExitLink: vpn, LoLink: lo})
	if keys(got) != "default@3 default@3" || len(warns) != 0 {
		t.Fatalf("Desired = %s %v, want default VPN для v4 и v6 без default через wlp", keys(got), warns)
	}
	for _, r := range got {
		if r.Table != 1000 || r.Protocol != Proto || r.Type != unix.RTN_UNICAST || r.Dst == nil {
			t.Errorf("route %+v: want table 1000, protocol 0xa5, unicast, явный Dst", r)
		}
	}
	got, _ = Desired(mainTable(), Intent{Table: 1000, ExitLink: wlp, LoLink: lo})
	if keys(got) != "default@2 default@2" {
		t.Fatalf("выход wlp: %s", keys(got))
	}
	if got[0].Gw == nil && got[1].Gw == nil {
		t.Fatal("шлюз default-маршрута потерян")
	}
}

func TestDesiredLANTakesConnectedSubnetsWithoutLoopback(t *testing.T) {
	got, _ := Desired(mainTable(), Intent{Table: 1000, ExitLink: vpn, LoLink: lo, LAN: true})
	want := "10.1.0.0/24@2 10.9.0.0/24@3 default@3 default@3 fd09::/64@3"
	if keys(got) != want {
		t.Fatalf("Desired = %s, want %s (v6 proto kernel scope global входит, lo и static-маршрут через шлюз - нет)", keys(got), want)
	}
	for _, r := range got {
		if r.Dst.String() == "10.1.0.0/24" && (!r.Src.Equal(net.ParseIP("10.1.0.2")) || r.Priority != 600) {
			t.Errorf("у копии подсети потеряны src или metric: %+v", r)
		}
	}
}

func TestDesiredInactiveExitHasNoDefaultButKeepsLAN(t *testing.T) {
	got, _ := Desired(mainTable(), Intent{Table: 1000, ExitLink: 0, LoLink: lo, LAN: true})
	if keys(got) != "10.1.0.0/24@2 10.9.0.0/24@3 fd09::/64@3" {
		t.Fatalf("Desired = %s, want только подсети", keys(got))
	}
	got, _ = Desired(mainTable(), Intent{Table: 1000, ExitLink: 0, LoLink: lo})
	if len(got) != 0 {
		t.Fatalf("Desired = %s, want пусто", keys(got))
	}
}

func TestDesiredLANSkipsKernelUnicastRouteOutsideLinkScope(t *testing.T) {
	odd := netlink.Route{Family: netlink.FAMILY_V4, LinkIndex: vpn, Dst: cidr("10.77.0.0/24"), Protocol: unix.RTPROT_KERNEL, Scope: netlink.SCOPE_UNIVERSE, Type: unix.RTN_UNICAST}
	if got, _ := Desired([]netlink.Route{odd}, Intent{Table: 1000, ExitLink: vpn, LoLink: lo, LAN: true}); len(got) != 0 {
		t.Fatalf("Desired = %s, want пусто: v4 подключённая подсеть - только scope link", keys(got))
	}
}

func TestDesiredSkipsMultipathWithWarning(t *testing.T) {
	mp := []netlink.Route{{Family: netlink.FAMILY_V4, MultiPath: []*netlink.NexthopInfo{{LinkIndex: vpn}, {LinkIndex: wlp}}}}
	got, warns := Desired(mp, Intent{Table: 1, ExitLink: vpn})
	if len(got) != 0 || len(warns) != 1 {
		t.Fatalf("Desired = %v %v, want пусто и одно предупреждение", got, warns)
	}
}

func TestDiffRoutesAddsMissingRemovesOnlyOwnExtras(t *testing.T) {
	want, _ := Desired(mainTable(), Intent{Table: 1000, ExitLink: vpn, LoLink: lo, LAN: true})
	if add, del := DiffRoutes(want, want); len(add)+len(del) != 0 {
		t.Fatalf("то же самое: add=%d del=%d, want 0", len(add), len(del))
	}
	have := append([]netlink.Route{}, want[1:]...)
	stale := clone(mainTable()[0], 1000)
	foreign := mainTable()[0]
	foreign.Table = 1000
	have = append(have, stale, foreign)
	add, del := DiffRoutes(want, have)
	if len(add) != 1 || RouteKey(add[0]) != RouteKey(want[0]) {
		t.Errorf("add = %v, want одна недостающая %v", add, want[0])
	}
	if len(del) != 1 || RouteKey(del[0]) != RouteKey(stale) {
		t.Errorf("del = %v, want только своя лишняя (чужой protocol не трогается)", del)
	}
}

func TestWantedRulesStrictAndNot(t *testing.T) {
	both := []int{netlink.FAMILY_V4, netlink.FAMILY_V6}
	strict := WantedRules(1000, 0x1000, 1000, true, both)
	if len(strict) != 4 {
		t.Fatalf("strict: %d правил, want 4", len(strict))
	}
	for _, r := range strict {
		if r.Protocol != Proto || r.Mark != 0x1000 || r.Flow != -1 || r.Goto != -1 {
			t.Errorf("правило %+v: want protocol 0xa5, метка, NewRule-значения по умолчанию", r)
		}
	}
	if strict[0].Priority != 1000 || strict[0].Table != 1000 || strict[1].Priority != 1001 || strict[1].Type != unix.RTN_PROHIBIT {
		t.Errorf("порядок/приоритеты: %+v %+v, want lookup P затем prohibit P+1", strict[0], strict[1])
	}
	if loose := WantedRules(1000, 0x1000, 1000, false, both); len(loose) != 2 {
		t.Fatalf("без strict: %d правил, want 2 lookup", len(loose))
	}
}

func TestDiffRulesStrictFlipRemovesOnlyProhibit(t *testing.T) {
	both := []int{netlink.FAMILY_V4, netlink.FAMILY_V6}
	have := WantedRules(1000, 0x1000, 1000, true, both)
	for i := range have {
		full := uint32(0xffffffff)
		have[i].Mask = &full
		if have[i].Type == unix.RTN_PROHIBIT {
			have[i].Table = 0 // так ядро отдаёт prohibit
		}
	}
	add, del := DiffRules(WantedRules(1000, 0x1000, 1000, false, both), Own(have, 0x1000))
	if len(add) != 0 || len(del) != 2 {
		t.Fatalf("add=%d del=%d, want снять 2 prohibit", len(add), len(del))
	}
	for _, r := range del {
		if !IsProhibit(r) {
			t.Errorf("снимается не prohibit: %+v", r)
		}
	}
	add, del = DiffRules(WantedRules(1000, 0x1000, 1000, true, both), Own(have, 0x1000))
	if len(add)+len(del) != 0 {
		t.Fatalf("то же самое: add=%d del=%d", len(add), len(del))
	}
}

func TestOwnIgnoresForeignRules(t *testing.T) {
	foreignProto := netlink.NewRule()
	foreignProto.Mark, foreignProto.Table, foreignProto.Protocol = 0x1000, 5, 0
	masked := netlink.NewRule()
	m := uint32(0xf000)
	masked.Mark, masked.Mask, masked.Protocol = 0x1000, &m, Proto
	other := netlink.NewRule()
	other.Mark, other.Protocol = 0x1001, Proto
	if got := Own([]netlink.Rule{*foreignProto, *masked, *other}, 0x1000); len(got) != 0 {
		t.Fatalf("Own = %v, want пусто", got)
	}
}
