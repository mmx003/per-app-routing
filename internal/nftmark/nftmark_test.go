package nftmark

import (
	"errors"
	"fmt"
	"io/fs"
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

func TestUnderlayExprsMatchUDPSourcePortAndReturn(t *testing.T) {
	e := UnderlayExprs(51820)
	m, ok := e[0].(*expr.Meta)
	if !ok || m.Key != expr.MetaKeyL4PROTO {
		t.Fatalf("expr[0] = %#v, want meta l4proto", e[0])
	}
	if c := e[1].(*expr.Cmp); c.Op != expr.CmpOpEq || len(c.Data) != 1 || c.Data[0] != 17 {
		t.Errorf("l4proto = %#v, want udp", c)
	}
	p := e[2].(*expr.Payload)
	if p.Base != expr.PayloadBaseTransportHeader || p.Offset != 0 || p.Len != 2 {
		t.Errorf("payload = %#v, want th 0 2 (sport)", p)
	}
	if c := e[3].(*expr.Cmp); binaryutil.BigEndian.Uint16(c.Data) != 51820 {
		t.Errorf("порт = %d, want 51820 в сетевом порядке", binaryutil.BigEndian.Uint16(c.Data))
	}
	if v := e[len(e)-1].(*expr.Verdict); v.Kind != expr.VerdictReturn {
		t.Errorf("вердикт = %v, want return", v.Kind)
	}
}

func TestUnderlayPortsOnlyFromUnderlayRules(t *testing.T) {
	under := func(p uint16) *nftables.Rule {
		return &nftables.Rule{Exprs: UnderlayExprs(p), UserData: userdata.AppendString(nil, userdata.TypeComment, fmt.Sprintf("%s%d", UnderlayPrefix, p))}
	}
	rules := []*nftables.Rule{under(58575), rule("vpn", 11), under(51820)}
	if got := UnderlayPorts(rules); !slices.Equal(got, []uint16{51820, 58575}) {
		t.Errorf("UnderlayPorts = %v, want [51820 58575]", got)
	}
	if got := LoadedIDs(rules); len(got) != 1 || got["vpn"] != 11 {
		t.Errorf("LoadedIDs = %v, want только vpn", got)
	}
}
