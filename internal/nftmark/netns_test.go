package nftmark

import (
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"

	"per-app-routing/internal/netnstest"
	"per-app-routing/internal/nfttable"
)

// TestApplyCheckKernelRoundTrip загружает правило в ядро и читает его обратно - в своём user+net namespace, без root.
func TestApplyCheckKernelRoundTrip(t *testing.T) {
	if !netnstest.Run(t, "TestApplyCheckKernelRoundTrip") {
		return
	}
	cg := netnstest.OwnCgroup(t)
	c, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	groups := []Group{{Name: "grp", Path: cg, Mark: 0x64}}
	if err := Apply(c, "pa", CgroupRoot, groups, nil); err != nil {
		t.Fatal(err)
	}
	st, err := Check(c, "pa", CgroupRoot, groups)
	if err != nil {
		t.Fatal(err)
	}
	if len(st) != 1 || st[0].Stale() {
		t.Fatalf("после загрузки: %+v, want не устарело", st)
	}
	parent := cg[:strings.LastIndex(cg, "/")]
	st, err = Check(c, "pa", CgroupRoot, []Group{{Name: "grp", Path: parent, Mark: 0x64}})
	if err != nil {
		t.Fatal(err)
	}
	if !st[0].Stale() {
		t.Fatalf("другой cgroup: %+v, want устарело", st)
	}
}

// TestLoadedAndRemoveKernelRoundTrip читает из ядра id и метку правила и снимает таблицу.
func TestLoadedAndRemoveKernelRoundTrip(t *testing.T) {
	if !netnstest.Run(t, "TestLoadedAndRemoveKernelRoundTrip") {
		return
	}
	cg := netnstest.OwnCgroup(t)
	c, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := Loaded(c, "pa")
	if err != nil || len(got) != 0 {
		t.Fatalf("Loaded без таблицы = %v, %v, want пустая карта", got, err)
	}
	if err := Apply(c, "pa", CgroupRoot, []Group{{Name: "grp", Path: cg, Mark: 0x1234}}, nil); err != nil {
		t.Fatal(err)
	}
	id, err := CgroupID(CgroupRoot, cg)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err = Loaded(c, "pa")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["grp"] != (LoadedRule{ID: id, Mark: 0x1234}) {
		t.Fatalf("Loaded = %v, want grp={%d 0x1234}", got, id)
	}
	if err := Remove(c, "pa"); err != nil {
		t.Fatal(err)
	}
	if err := Remove(c, "pa"); err != nil {
		t.Fatalf("повторное удаление: %v, want не ошибка", err)
	}
	if got, _, err = Loaded(c, "pa"); err != nil || len(got) != 0 {
		t.Fatalf("Loaded после Remove = %v, %v, want пустая карта", got, err)
	}
}

// TestGuardKernelRoundTrip загружает страж и правило группы вместе: ядро принимает цепочку level == / level+1 != и отдаёт страж отдельным именем.
func TestGuardKernelRoundTrip(t *testing.T) {
	if !netnstest.Run(t, "TestGuardKernelRoundTrip") {
		return
	}
	cg := netnstest.OwnCgroup(t)
	parent := cg[:strings.LastIndex(cg, "/")]
	if parent == "" || !strings.Contains(parent, "/") {
		parent = cg
	}
	c, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	groups := []Group{{Name: "grp", Path: cg, Mark: 0x64}}
	if err := Apply(c, "pa", CgroupRoot, groups, nil, Guard{Name: "other", Parent: parent, Mark: 0x65}); err != nil {
		t.Fatal(err)
	}
	got, _, err := Loaded(c, "pa")
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := CgroupID(CgroupRoot, parent)
	id, _ := CgroupID(CgroupRoot, cg)
	if len(got) != 2 || got["grp"] != (LoadedRule{ID: id, Mark: 0x64}) || got[GuardPrefix+"other"] != (LoadedRule{ID: pid, Mark: 0x65}) {
		t.Fatalf("Loaded = %v, want grp и guard:other (id родителя %d)", got, pid)
	}
	if err := Apply(c, "pa", CgroupRoot, groups, nil); err != nil {
		t.Fatal(err)
	}
	if got, _, _ = Loaded(c, "pa"); len(got) != 1 {
		t.Fatalf("после Apply без стража: %v, want только grp", got)
	}
}

// TestUnderlayKernelRoundTrip: ядро принимает исключения underlay перед правилом метки, они читаются обратно, и исключение ловит только поток самого туннеля: с порта туннеля к другому адресу пакет идёт под правило метки.
func TestUnderlayKernelRoundTrip(t *testing.T) {
	if !netnstest.Run(t, "TestUnderlayKernelRoundTrip") {
		return
	}
	cg := netnstest.OwnCgroup(t)
	netnstest.Dummy(t, "pa0", "192.0.2.1/24", "2001:db8::1/64")
	c, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	a := Underlay{Port: 58575, Peer: netip.MustParseAddrPort("192.0.2.50:51820")}
	b := Underlay{Port: 51820, Peer: netip.MustParseAddrPort("[2001:db8::50]:4500")}
	groups := []Group{{Name: "grp", Path: cg, Mark: 0x64}}
	if err := Apply(c, "pa", CgroupRoot, groups, []Underlay{a, b}); err != nil {
		t.Fatal(err)
	}
	got, under, err := Loaded(c, "pa")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := CgroupID(CgroupRoot, cg)
	if len(got) != 1 || got["grp"] != (LoadedRule{ID: id, Mark: 0x64}) || !slices.Equal(under, []Underlay{b, a}) {
		t.Fatalf("Loaded = %v, исключения %v, want grp и [%v %v]", got, under, b, a)
	}
	send(t, a.Port, a.Peer)
	send(t, a.Port, netip.AddrPortFrom(a.Peer.Addr(), 9))
	send(t, a.Port, netip.MustParseAddrPort("192.0.2.51:51820"))
	rules, err := nfttable.Rules(c, "pa", chainName)
	if err != nil {
		t.Fatal(err)
	}
	// meta mark set нетерминален: исключение после метки ничего не исключает, поэтому порядок - исключения, затем метка.
	if len(rules) != 3 || !slices.Equal(Underlays(rules[:2]), []Underlay{b, a}) || Underlays(rules[2:]) != nil || len(LoadedIDs(rules[2:])) != 1 {
		t.Fatalf("правил %d, want два исключения underlay первыми, затем метка группы", len(rules))
	}
	if n := packets(rules[0]); n != 1 {
		t.Errorf("исключение %v поймало %d пакетов, want 1 - только поток туннеля", a, n)
	}
	if n := packets(rules[2]); n != 2 {
		t.Errorf("правило метки поймало %d пакетов, want 2 - с порта туннеля к другому порту и адресу", n)
	}
	if err := Apply(c, "pa", CgroupRoot, groups, nil); err != nil {
		t.Fatal(err)
	}
	if _, under, _ = Loaded(c, "pa"); len(under) != 0 {
		t.Fatalf("после Apply без исключений: %v, want нет", under)
	}
}

func send(t *testing.T, sport uint16, to netip.AddrPort) {
	t.Helper()
	conn, err := net.DialUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(netip.IPv4Unspecified(), sport)), net.UDPAddrFromAddrPort(to))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
}

func packets(r *nftables.Rule) uint64 {
	for _, e := range r.Exprs {
		if c, ok := e.(*expr.Counter); ok {
			return c.Packets
		}
	}
	return 0
}
