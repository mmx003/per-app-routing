package nfttable

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
	"testing"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"

	"per-app-routing/internal/netnstest"
)

func TestMissing(t *testing.T) {
	for name, err := range map[string]error{
		"ENOENT":             syscall.ENOENT,
		"ErrNotExist":        fs.ErrNotExist,
		"обёрнутый ENOENT":   fmt.Errorf("netlink: %w", syscall.ENOENT),
		"обёрнутый NotExist": fmt.Errorf("netlink: %w", fs.ErrNotExist),
	} {
		if !Missing(err) {
			t.Errorf("%s: не признан отсутствием таблицы", name)
		}
	}
	for name, err := range map[string]error{"nil": nil, "EPERM": syscall.EPERM, "прочая": errors.New("boom")} {
		if Missing(err) {
			t.Errorf("%s: принят за отсутствие таблицы", name)
		}
	}
}

// TestRulesAndDropOnKernel: без таблицы и Rules, и Drop - не ошибка; Drop снимает таблицу с правилами.
func TestRulesAndDropOnKernel(t *testing.T) {
	if !netnstest.Run(t, "TestRulesAndDropOnKernel") {
		return
	}
	c, err := nftables.New()
	if err != nil {
		t.Fatal(err)
	}
	if rules, err := Rules(c, "pa_t", "out"); err != nil || len(rules) != 0 {
		t.Fatalf("Rules без таблицы = %v, %v", rules, err)
	}
	if err := Drop(c, "pa_t"); err != nil {
		t.Fatalf("Drop без таблицы: %v", err)
	}
	tb := c.AddTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: "pa_t"})
	ch := c.AddChain(&nftables.Chain{Name: "out", Table: tb, Type: nftables.ChainTypeFilter, Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityFilter})
	c.AddRule(&nftables.Rule{Table: tb, Chain: ch, Exprs: []expr.Any{&expr.Counter{}}})
	if err := c.Flush(); err != nil {
		t.Fatal(err)
	}
	if rules, err := Rules(c, "pa_t", "out"); err != nil || len(rules) != 1 {
		t.Fatalf("Rules = %v, %v, want одно правило", rules, err)
	}
	if err := Drop(c, "pa_t"); err != nil {
		t.Fatal(err)
	}
	if ts, err := c.ListTablesOfFamily(nftables.TableFamilyINet); err != nil || len(ts) != 0 {
		t.Fatalf("после Drop остались %v, %v", ts, err)
	}
}
