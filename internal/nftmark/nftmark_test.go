package nftmark

import (
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"github.com/google/nftables/userdata"
)

func TestLevel(t *testing.T) {
	cases := map[string]uint32{
		"user.slice/user-1000.slice/user@1000.service/g.slice":  4,
		"/user.slice/user-1000.slice/user@1000.service/g.slice": 4,
		"user.slice": 1,
	}
	for path, want := range cases {
		if got := Level(path); got != want {
			t.Errorf("Level(%q) = %d, want %d", path, got, want)
		}
	}
}

func TestCgroupIDIsDirectoryInode(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a.slice", "g.slice"), 0o750); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(root, "a.slice", "g.slice"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := CgroupID(root, "a.slice/g.slice")
	if err != nil {
		t.Fatal(err)
	}
	if want := fi.Sys().(*syscall.Stat_t).Ino; got != want {
		t.Errorf("CgroupID = %d, want inode %d", got, want)
	}
}

func TestCgroupIDMissingSlice(t *testing.T) {
	_, err := CgroupID(t.TempDir(), "none.slice")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want ErrNotExist", err)
	}
}

func TestMarkExprsEncodesIDAndMark(t *testing.T) {
	e := MarkExprs(4, 0x2ab9, 0x64)
	s, ok := e[0].(*expr.Socket)
	if !ok || s.Key != expr.SocketKeyCgroupv2 || s.Level != 4 {
		t.Fatalf("expr[0] = %#v, want socket cgroupv2 level 4", e[0])
	}
	cmp := e[1].(*expr.Cmp)
	if got := binaryutil.NativeEndian.Uint64(cmp.Data); cmp.Op != expr.CmpOpEq || got != 0x2ab9 {
		t.Errorf("cmp = %v %#x, want eq 0x2ab9", cmp.Op, got)
	}
	imm := e[3].(*expr.Immediate)
	meta := e[4].(*expr.Meta)
	if got := binaryutil.NativeEndian.Uint32(imm.Data); got != 0x64 || meta.Key != expr.MetaKeyMARK || !meta.SourceRegister {
		t.Errorf("mark = %#x, meta = %#v, want meta mark set 0x64", got, meta)
	}
}

func rule(name string, id uint64) *nftables.Rule {
	return &nftables.Rule{Exprs: MarkExprs(4, id, 0x64), UserData: userdata.AppendString(nil, userdata.TypeComment, name)}
}

func TestLoadedIDsReadsGroupFromComment(t *testing.T) {
	got := LoadedIDs([]*nftables.Rule{rule("vpn", 11), rule("work", 22), {Exprs: MarkExprs(4, 33, 1)}})
	if len(got) != 2 || got["vpn"] != 11 || got["work"] != 22 {
		t.Errorf("LoadedIDs = %v, want vpn=11 work=22", got)
	}
}

func TestLoadedIDsWithoutSocketExpr(t *testing.T) {
	r := rule("vpn", 0x2ab9)
	r.Exprs = r.Exprs[1:] // так правило приходит из ядра через GetRules
	if got := LoadedIDs([]*nftables.Rule{r}); got["vpn"] != 0x2ab9 {
		t.Errorf("LoadedIDs = %v, want vpn=0x2ab9", got)
	}
}

func TestCompareFindsStaleRules(t *testing.T) {
	groups := []Group{{Name: "same", Path: "s"}, {Name: "recreated", Path: "r"}, {Name: "gone", Path: "g"}, {Name: "unloaded", Path: "u"}}
	current := map[string]uint64{"s": 1, "r": 3, "u": 4}
	got, err := compare(map[string]uint64{"same": 1, "recreated": 2, "gone": 5}, groups, func(p string) (uint64, error) {
		if id, ok := current[p]; ok {
			return id, nil
		}
		return 0, fs.ErrNotExist
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"same": false, "recreated": true, "gone": true, "unloaded": true}
	for _, s := range got {
		if s.Stale() != want[s.Group] {
			t.Errorf("%s: Stale() = %v, want %v (%+v)", s.Group, s.Stale(), want[s.Group], s)
		}
	}
}

func TestLoadedRulesReadIDAndMark(t *testing.T) {
	r := rule("vpn", 0x2ab9)
	r.Exprs = r.Exprs[1:] // так правило приходит из ядра через GetRules
	r.Exprs[len(r.Exprs)-2] = &expr.Immediate{Register: 1, Data: binaryutil.NativeEndian.PutUint32(0x1001)}
	got := loadedRules([]*nftables.Rule{r, rule("other", 5), {Exprs: MarkExprs(4, 33, 1)}})
	if len(got) != 2 || got["vpn"] != (LoadedRule{ID: 0x2ab9, Mark: 0x1001}) || got["other"] != (LoadedRule{ID: 5, Mark: 0x64}) {
		t.Errorf("loadedRules = %v, want vpn={0x2ab9 0x1001} other={5 0x64} без правила без комментария", got)
	}
}

func TestGuardExprsMatchOnlyNewCgroupsUnderParent(t *testing.T) {
	e := GuardExprs(3, 0x77, []uint64{10, 11}, 0x64)
	var levels []uint32
	var ops []expr.CmpOp
	for _, x := range e {
		switch v := x.(type) {
		case *expr.Socket:
			levels = append(levels, v.Level)
		case *expr.Cmp:
			ops = append(ops, v.Op)
		}
	}
	if len(levels) != 2 || levels[0] != 3 || levels[1] != 4 {
		t.Fatalf("уровни socket: %v, want [3 4]", levels)
	}
	if len(ops) != 3 || ops[0] != expr.CmpOpEq || ops[1] != expr.CmpOpNeq || ops[2] != expr.CmpOpNeq {
		t.Fatalf("сравнения: %v, want eq, neq, neq", ops)
	}
	if imm := e[len(e)-2].(*expr.Immediate); binaryutil.NativeEndian.Uint32(imm.Data) != 0x64 {
		t.Fatalf("метка стража: %v", imm.Data)
	}
}

func TestGuardExprsWithoutChildrenHasNoLevelBelow(t *testing.T) {
	for _, x := range GuardExprs(3, 1, nil, 5) {
		if s, ok := x.(*expr.Socket); ok && s.Level != 3 {
			t.Fatalf("socket level %d без дочерних, want только 3", s.Level)
		}
	}
}

func TestChildrenListsOnlyDirectoriesAsInodes(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"p/a.slice", "p/b.service/deep"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "p/cgroup.procs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Children(root, "p")
	if err != nil || len(got) != 2 {
		t.Fatalf("Children = %v, %v, want 2 каталога (файл и вложенный не считаются)", got, err)
	}
	a, _ := CgroupID(root, "p/a.slice")
	b, _ := CgroupID(root, "p/b.service")
	slices.Sort(got)
	if want := []uint64{a, b}; !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("Children = %v, want %d и %d", got, a, b)
	}
	if _, err := Children(root, "нет"); err == nil {
		t.Fatal("несуществующий каталог принят")
	}
}

func TestLoadedIDsReadsGuardUnderItsComment(t *testing.T) {
	if got := LoadedIDs([]*nftables.Rule{{Exprs: GuardExprs(3, 99, []uint64{1}, 7), UserData: userdata.AppendString(nil, userdata.TypeComment, GuardPrefix+"vpn")}}); got[GuardPrefix+"vpn"] != 99 {
		t.Fatalf("страж читается как %v, want guard:vpn=99 (id родителя)", got)
	}
}

func TestUnderlayExprsMatchTunnelFlowOnly(t *testing.T) {
	for _, tc := range []struct {
		peer      string
		proto     byte
		off, alen uint32
	}{
		{"192.168.1.78:51820", 2, 16, 4},
		{"[2001:db8::7]:4500", 10, 24, 16},
	} {
		u := Underlay{Port: 58575, Peer: netip.MustParseAddrPort(tc.peer)}
		e := UnderlayExprs(u)
		if m, ok := e[0].(*expr.Meta); !ok || m.Key != expr.MetaKeyNFPROTO || e[1].(*expr.Cmp).Data[0] != tc.proto {
			t.Errorf("%s: семейство %#v %#v, want nfproto %d", tc.peer, e[0], e[1], tc.proto)
		}
		if m, ok := e[2].(*expr.Meta); !ok || m.Key != expr.MetaKeyL4PROTO || e[3].(*expr.Cmp).Data[0] != 17 {
			t.Errorf("%s: протокол %#v %#v, want udp", tc.peer, e[2], e[3])
		}
		if p := e[4].(*expr.Payload); p.Base != expr.PayloadBaseNetworkHeader || p.Offset != tc.off || p.Len != tc.alen ||
			!slices.Equal(e[5].(*expr.Cmp).Data, u.Peer.Addr().AsSlice()) {
			t.Errorf("%s: адрес назначения %#v %#v", tc.peer, p, e[5])
		}
		if p := e[6].(*expr.Payload); p.Base != expr.PayloadBaseTransportHeader || p.Offset != 0 || binaryutil.BigEndian.Uint16(e[7].(*expr.Cmp).Data) != 58575 {
			t.Errorf("%s: sport %#v %#v, want 58575", tc.peer, p, e[7])
		}
		if p := e[8].(*expr.Payload); p.Base != expr.PayloadBaseTransportHeader || p.Offset != 2 || binaryutil.BigEndian.Uint16(e[9].(*expr.Cmp).Data) != u.Peer.Port() {
			t.Errorf("%s: dport %#v %#v, want %d", tc.peer, p, e[9], u.Peer.Port())
		}
		if v := e[len(e)-1].(*expr.Verdict); v.Kind != expr.VerdictReturn {
			t.Errorf("%s: вердикт %v, want return", tc.peer, v.Kind)
		}
		if got, ok := parseUnderlay(e); !ok || got != u {
			t.Errorf("%s: обратно %v %v, want %v", tc.peer, got, ok, u)
		}
	}
}

func TestUnderlaysOnlyFromWholeUnderlayRules(t *testing.T) {
	under := func(u Underlay, exprs []expr.Any) *nftables.Rule {
		return &nftables.Rule{Exprs: exprs, UserData: userdata.AppendString(nil, userdata.TypeComment, fmt.Sprintf("%s%d>%s", UnderlayPrefix, u.Port, u.Peer))}
	}
	a := Underlay{Port: 58575, Peer: netip.MustParseAddrPort("192.168.1.78:51820")}
	b := Underlay{Port: 51820, Peer: netip.MustParseAddrPort("[2001:db8::7]:4500")}
	c := Underlay{Port: 40000, Peer: netip.MustParseAddrPort("10.0.0.1:1")}
	rules := []*nftables.Rule{under(a, UnderlayExprs(a)), rule("vpn", 11), under(b, UnderlayExprs(b)), under(c, UnderlayExprs(c)[:8])}
	if got := Underlays(rules); !slices.Equal(got, []Underlay{{}, b, a}) {
		t.Errorf("Underlays = %v, want [{} %v %v]: правило без dport - нулевое исключение", got, b, a)
	}
	if got := LoadedIDs(rules); len(got) != 1 || got["vpn"] != 11 {
		t.Errorf("LoadedIDs = %v, want только vpn", got)
	}
}
