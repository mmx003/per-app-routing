package nftmasq

import (
	"testing"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
	"github.com/google/nftables/userdata"

	"per-app-routing/internal/netnstest"
)

func ruleOf(group string, mark uint32, iface string) *nftables.Rule {
	return &nftables.Rule{Exprs: Exprs(mark, iface), UserData: userdata.AppendString(nil, userdata.TypeComment, group)}
}

func TestParseReadsGroupMarkAndInterface(t *testing.T) {
	e, ok := parse(ruleOf("vpn", 0x1001, "vpn0"))
	if !ok || e != (Entry{Group: "vpn", Mark: 0x1001, Iface: "vpn0"}) {
		t.Fatalf("parse = %+v %v", e, ok)
	}
}

func TestParseSkipsForeignRules(t *testing.T) {
	noComment := ruleOf("x", 1, "a")
	noComment.UserData = nil
	noMasq := ruleOf("x", 1, "a")
	noMasq.Exprs = noMasq.Exprs[:len(noMasq.Exprs)-1]
	noMark := ruleOf("x", 1, "a")
	noMark.Exprs = noMark.Exprs[2:]
	for name, r := range map[string]*nftables.Rule{"без комментария": noComment, "без masquerade": noMasq, "без метки": noMark} {
		if _, ok := parse(r); ok {
			t.Errorf("%s: правило принято за своё", name)
		}
	}
}

func TestExprsEndWithMasqueradeAndPadIfname(t *testing.T) {
	ex := Exprs(1, "vpn0")
	if _, ok := ex[len(ex)-1].(*expr.Masq); !ok {
		t.Fatalf("последнее выражение %T, want Masq", ex[len(ex)-1])
	}
	if cmp := ex[3].(*expr.Cmp); len(cmp.Data) != 16 || string(cmp.Data[:4]) != "vpn0" || cmp.Data[4] != 0 {
		t.Fatalf("имя устройства в правиле: %q, want 16 байт с нулями", cmp.Data)
	}
}

func TestNormalizeDedupesAndSorts(t *testing.T) {
	got := normalize([]Entry{{"b", 2, "x"}, {"a", 1, "y"}, {"a", 1, "y"}, {"a", 1, "x"}})
	want := []Entry{{"a", 1, "x"}, {"a", 1, "y"}, {"b", 2, "x"}}
	if !equal(got, want) {
		t.Fatalf("normalize = %v, want %v", got, want)
	}
}

// TestSyncKernelRoundTrip грузит masquerade в ядро своего netns, читает обратно и проверяет, что повтор правило не пересоздаёт.
func TestSyncKernelRoundTrip(t *testing.T) {
	if !netnstest.Run(t, "TestSyncKernelRoundTrip") {
		return
	}
	c, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{{Group: "vpn", Mark: 0x1000, Iface: "vpn0"}, {Group: "work", Mark: 0x1001, Iface: "tun1"}}
	if changed, err := Sync(c, "pa_nat", want); err != nil || !changed {
		t.Fatalf("Sync = %v, %v, want changed", changed, err)
	}
	got, err := Loaded(c, "pa_nat")
	if err != nil || !equal(got, want) {
		t.Fatalf("Loaded = %v, %v, want %v", got, err, want)
	}
	handles := ruleHandles(t, c)
	if changed, err := Sync(c, "pa_nat", want); err != nil || changed {
		t.Fatalf("повторный Sync = %v, %v, want без изменений", changed, err)
	}
	for i, h := range ruleHandles(t, c) {
		if h != handles[i] {
			t.Fatalf("handle правила %d изменился: %d -> %d", i, handles[i], h)
		}
	}
	if changed, err := Sync(c, "pa_nat", want[:1]); err != nil || !changed {
		t.Fatalf("снятие одного правила = %v, %v", changed, err)
	}
	if got, _ = Loaded(c, "pa_nat"); len(got) != 1 || got[0].Group != "vpn" {
		t.Fatalf("после снятия: %v", got)
	}
	if changed, err := Sync(c, "pa_nat", nil); err != nil || !changed {
		t.Fatalf("пустое желаемое = %v, %v, want таблица снята", changed, err)
	}
	if got, _ = Loaded(c, "pa_nat"); len(got) != 0 {
		t.Fatalf("после удаления: %v", got)
	}
	if ts, err := c.ListTablesOfFamily(nftables.TableFamilyINet); err != nil || len(ts) != 0 {
		t.Fatalf("после снятия таблицы остались %v, %v", ts, err)
	}
	if changed, err := Sync(c, "pa_nat", nil); err != nil || changed {
		t.Fatalf("пустое желаемое без таблицы = %v, %v, want без изменений", changed, err)
	}
}

func ruleHandles(t *testing.T, c *nftables.Conn) []uint64 {
	t.Helper()
	tb := &nftables.Table{Family: nftables.TableFamilyINet, Name: "pa_nat"}
	rules, err := c.GetRules(tb, &nftables.Chain{Name: chainName, Table: tb})
	if err != nil {
		t.Fatal(err)
	}
	var hs []uint64
	for _, r := range rules {
		hs = append(hs, r.Handle)
	}
	return hs
}
