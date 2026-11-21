package nftmark

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/nftables"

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

// TestUnderlayKernelRoundTrip: ядро принимает исключение underlay перед правилом метки, порт читается обратно, правило метки группы не путается с ним.
func TestUnderlayKernelRoundTrip(t *testing.T) {
	if !netnstest.Run(t, "TestUnderlayKernelRoundTrip") {
		return
	}
	cg := netnstest.OwnCgroup(t)
	c, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	groups := []Group{{Name: "grp", Path: cg, Mark: 0x64}}
	if err := Apply(c, "pa", CgroupRoot, groups, []uint16{58575, 51820}); err != nil {
		t.Fatal(err)
	}
	got, ports, err := Loaded(c, "pa")
	if err != nil {
		t.Fatal(err)
	}
	id, _ := CgroupID(CgroupRoot, cg)
	if len(got) != 1 || got["grp"] != (LoadedRule{ID: id, Mark: 0x64}) || !slices.Equal(ports, []uint16{51820, 58575}) {
		t.Fatalf("Loaded = %v, порты %v, want grp и порты [51820 58575]", got, ports)
	}
	rules, err := nfttable.Rules(c, "pa", chainName)
	if err != nil {
		t.Fatal(err)
	}
	// meta mark set нетерминален: исключение после метки ничего не исключает, поэтому порядок - исключения, затем метка.
	if len(rules) != 3 || !slices.Equal(UnderlayPorts(rules[:2]), []uint16{51820, 58575}) ||
		UnderlayPorts(rules[2:]) != nil || len(LoadedIDs(rules[2:])) != 1 || len(LoadedIDs(rules[:2])) != 0 {
		t.Fatalf("правил %d, want два исключения underlay первыми, затем метка группы", len(rules))
	}
	if err := Apply(c, "pa", CgroupRoot, groups, nil); err != nil {
		t.Fatal(err)
	}
	if _, ports, _ = Loaded(c, "pa"); len(ports) != 0 {
		t.Fatalf("после Apply без исключений: порты %v, want нет", ports)
	}
}
