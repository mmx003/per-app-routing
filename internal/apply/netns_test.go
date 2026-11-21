package apply

import (
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/google/nftables"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"per-app-routing/internal/config"
	"per-app-routing/internal/netnstest"
	"per-app-routing/internal/nftmark"
	"per-app-routing/internal/nftmasq"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/route"
	"per-app-routing/internal/state"
)

const kernelCfg = "groups:\n  home:\n    user: alice\n    exit: Home\n  iso:\n    user: alice\n    exit: Home\n    lan: false\n  down:\n    user: alice\n    exit: Down\n"

func nftHandles(t *testing.T, table, chain string) []uint64 {
	t.Helper()
	c, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	rules, err := c.GetRules(&nftables.Table{Family: nftables.TableFamilyINet, Name: table}, &nftables.Chain{Name: chain})
	if err != nil {
		return nil
	}
	var out []uint64
	for _, r := range rules {
		out = append(out, r.Handle)
	}
	return out
}

func sameHandles(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func routeFor(dst string, mark uint32) (netlink.Route, error) {
	rs, err := netlink.RouteGetWithOptions(net.ParseIP(dst), &netlink.RouteGetOptions{Mark: mark})
	if err != nil {
		return netlink.Route{}, err
	}
	if len(rs) == 0 {
		return netlink.Route{}, errors.New("маршрута нет")
	}
	return rs[0], nil
}

func ownRules(t *testing.T, mark uint32) int {
	t.Helper()
	n := 0
	for _, f := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		rs, err := route.Live{}.Rules(f)
		if err != nil {
			t.Fatal(err)
		}
		n += len(route.Own(rs, mark))
	}
	return n
}

func TestApplyInKernelNetns(t *testing.T) {
	if !netnstest.Run(t, "TestApplyInKernelNetns") {
		return
	}
	wlp := netnstest.Dummy(t, "wlp", "10.1.0.2/24", "fd01::2/64")
	vpn := netnstest.Dummy(t, "vpn", "10.2.0.2/24", "fd02::2/64")
	lo, err := netlink.LinkByName("lo")
	if err != nil {
		t.Fatal(err)
	}
	if err := netlink.LinkSetUp(lo); err != nil {
		t.Fatal(err)
	}
	for _, r := range []netlink.Route{
		{LinkIndex: wlp, Gw: net.ParseIP("10.1.0.1"), Dst: &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)}, Priority: 600},
		{LinkIndex: vpn, Gw: net.ParseIP("10.2.0.1"), Dst: &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)}, Priority: 50},
		{LinkIndex: wlp, Gw: net.ParseIP("fd01::1"), Dst: &net.IPNet{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)}, Priority: 600},
		{LinkIndex: vpn, Gw: net.ParseIP("fd02::1"), Dst: &net.IPNet{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)}, Priority: 50},
	} {
		if err := netlink.RouteAdd(&r); err != nil {
			t.Fatal(err)
		}
	}
	foreignRule := netlink.NewRule()
	foreignRule.Family, foreignRule.Priority, foreignRule.Mark, foreignRule.Table = netlink.FAMILY_V4, 500, 0x9, 77
	if err := netlink.RuleAdd(foreignRule); err != nil {
		t.Fatal(err)
	}
	_, foreignNet, _ := net.ParseCIDR("10.9.9.0/24")
	if err := netlink.RouteAdd(&netlink.Route{LinkIndex: vpn, Dst: foreignNet, Table: 77}); err != nil {
		t.Fatal(err)
	}
	nc, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	nc.AddTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: "other"})
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}

	cg := netnstest.OwnCgroup(t)
	e := newEnv(t, kernelCfg)
	e.f.exits = map[string]nm.Exit{"Home": {Active: true, Iface: "wlp"}, "Office": {Active: true, Iface: "vpn"}}
	e.tweak = func(d *Deps) {
		d.Net, d.NFT = route.Live{}, liveNFT{}
		d.SlicePath = func(config.Group) string { return cg }
	}
	if code := e.run(); code != 0 {
		t.Fatalf("первый apply: код %d: %s", code, e.stderr.String())
	}
	st, err := state.Load(e.paths.StateDir)
	if err != nil || len(st.Groups) != 3 {
		t.Fatalf("состояние: %+v, %v", st, err)
	}
	home, iso, down := st.Groups["home"], st.Groups["iso"], st.Groups["down"]
	for name, g := range st.Groups {
		if n := ownRules(t, g.Mark); n != 4 {
			t.Fatalf("у группы %s своих правил %d, want 4 (lookup и prohibit, v4 и v6)", name, n)
		}
	}
	for _, c := range []struct {
		what, dst string
		mark      uint32
		dev       int
	}{
		{"v4 без метки идёт основным default (vpn)", "203.0.113.1", 0, vpn},
		{"v4 группы home идёт в её выход (wlp)", "203.0.113.1", home.Mark, wlp},
		{"v6 группы home идёт в её выход (wlp)", "2001:db8::1", home.Mark, wlp},
		{"v4 группы iso идёт в её выход (wlp)", "203.0.113.1", iso.Mark, wlp},
		{"локальная сеть vpn у home (lan)", "10.2.0.9", home.Mark, vpn},
		{"loopback у strict-группы без выхода", "127.0.0.53", down.Mark, lo.Attrs().Index},
	} {
		r, err := routeFor(c.dst, c.mark)
		if err != nil || r.LinkIndex != c.dev {
			t.Errorf("%s: %+v, %v, want устройство %d", c.what, r, err, c.dev)
		}
	}
	if r, err := routeFor("10.1.0.77", home.Mark); err != nil || r.Gw != nil {
		t.Errorf("lan=true: подсеть wlp напрямую, без шлюза: %+v, %v", r, err)
	}
	if r, err := routeFor("10.1.0.77", iso.Mark); err != nil || !r.Gw.Equal(net.ParseIP("10.1.0.1")) {
		t.Errorf("lan=false: подсеть wlp через шлюз выхода: %+v, %v", r, err)
	}
	if _, err := routeFor("203.0.113.1", down.Mark); !errors.Is(err, unix.EACCES) {
		t.Errorf("strict без выхода: %v, want EACCES (prohibit)", err)
	}
	if _, err := routeFor("203.0.113.1", 0x5555); err != nil {
		t.Errorf("метка не из групп: %v, want обычный маршрут", err)
	}

	c, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	marks, _, err := nftmark.Loaded(c, MarkTable)
	if err != nil || len(marks) != 3 || marks["home"].Mark != home.Mark || marks["down"].Mark != down.Mark {
		t.Fatalf("правила меток: %+v, %v", marks, err)
	}
	masq, err := nftmasq.Loaded(c, NATTable)
	if err != nil || len(masq) != 2 {
		t.Fatalf("masquerade: %+v, %v, want home и iso", masq, err)
	}
	for _, m := range masq {
		if m.Iface != "wlp" || (m.Group != "home" && m.Group != "iso") {
			t.Fatalf("masquerade: %+v", m)
		}
	}

	markH, natH := nftHandles(t, MarkTable, "out"), nftHandles(t, NATTable, "post")
	if code := e.run(); code != 0 || !strings.Contains(e.stdout.String(), "изменений нет") {
		t.Fatalf("второй apply: код %d, вывод %q, stderr %q", code, e.stdout.String(), e.stderr.String())
	}
	if !sameHandles(markH, nftHandles(t, MarkTable, "out")) || !sameHandles(natH, nftHandles(t, NATTable, "post")) {
		t.Fatal("второй apply перезагрузил правила nft")
	}

	e.f.exits["Home"] = nm.Exit{Active: true, Iface: "vpn"}
	if code := e.run(); code != 0 {
		t.Fatalf("смена выхода: код %d: %s", code, e.stderr.String())
	}
	if r, err := routeFor("203.0.113.1", home.Mark); err != nil || r.LinkIndex != vpn {
		t.Errorf("после смены выхода: %+v, %v, want vpn", r, err)
	}
	if masq, _ := nftmasq.Loaded(c, NATTable); len(masq) != 2 || masq[0].Iface != "vpn" || masq[1].Iface != "vpn" {
		t.Errorf("masquerade после смены выхода: %+v", masq)
	}

	e.setConfig("groups:\n  home:\n    user: alice\n    exit: Home\n")
	if code := e.run(); code != 0 {
		t.Fatalf("удаление групп: код %d: %s", code, e.stderr.String())
	}
	for _, g := range []state.Group{iso, down} {
		if ownRules(t, g.Mark) != 0 {
			t.Errorf("у снятой группы остались правила (метка %#x)", g.Mark)
		}
		if rs, _ := (route.Live{}).Routes(netlink.FAMILY_V4, g.Table); len(rs) != 0 {
			t.Errorf("у снятой группы остались маршруты в таблице %d: %v", g.Table, rs)
		}
	}
	if ownRules(t, home.Mark) != 4 {
		t.Errorf("правила оставшейся группы тронуты")
	}
	if marks, _, _ := nftmark.Loaded(c, MarkTable); len(marks) != 1 || marks["home"].Mark != home.Mark {
		t.Errorf("правила меток после снятия: %+v", marks)
	}
	if masq, _ := nftmasq.Loaded(c, NATTable); len(masq) != 1 || masq[0].Group != "home" {
		t.Errorf("masquerade после снятия: %+v", masq)
	}

	e.setConfig("groups: {}\n")
	if code := e.run(); code != 0 {
		t.Fatalf("снятие всех групп: код %d: %s", code, e.stderr.String())
	}
	if ownRules(t, home.Mark) != 0 || len(nftHandles(t, MarkTable, "out")) != 0 || len(nftHandles(t, NATTable, "post")) != 0 {
		t.Error("после снятия всех групп остались правила")
	}
	rs, _ := route.Live{}.Rules(netlink.FAMILY_V4)
	foreignKept := false
	for _, r := range rs {
		if r.Priority == 500 && r.Mark == 0x9 && r.Table == 77 {
			foreignKept = true
		}
	}
	if rs77, _ := (route.Live{}).Routes(netlink.FAMILY_V4, 77); !foreignKept || len(rs77) == 0 {
		t.Errorf("чужие ip rule или маршрут таблицы 77 тронуты: rule=%v routes=%v", foreignKept, rs77)
	}
	tables, err := c.ListTablesOfFamily(nftables.TableFamilyINet)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tb := range tables {
		names = append(names, tb.Name)
	}
	if len(names) != 1 || names[0] != "other" {
		t.Errorf("таблицы nft после снятия всех групп: %v, want только чужая other", names)
	}
}
