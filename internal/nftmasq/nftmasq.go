// Package nftmasq держит masquerade групп: правила meta mark <метка> oifname <выход> masquerade в таблице inet.
package nftmasq

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"syscall"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"github.com/google/nftables/userdata"
)

const chainName = "post"

const ifNameSize = 16

// Entry - masquerade пакетов группы с меткой Mark, уходящих в устройство Iface.
type Entry struct {
	Group string
	Mark  uint32
	Iface string
}

func (e Entry) less(o Entry) bool {
	if e.Group != o.Group {
		return e.Group < o.Group
	}
	if e.Iface != o.Iface {
		return e.Iface < o.Iface
	}
	return e.Mark < o.Mark
}

func ifname(name string) []byte {
	b := make([]byte, ifNameSize)
	copy(b, name)
	return b
}

// Exprs - выражения правила "meta mark <метка> oifname <выход> counter masquerade".
func Exprs(mark uint32, iface string) []expr.Any {
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyMARK, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.NativeEndian.PutUint32(mark)},
		&expr.Meta{Key: expr.MetaKeyOIFNAME, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: ifname(iface)},
		&expr.Counter{},
		&expr.Masq{},
	}
}

// parse разбирает правило, прочитанное из ядра; не наше правило - ok=false.
func parse(r *nftables.Rule) (Entry, bool) {
	name, ok := userdata.GetString(r.UserData, userdata.TypeComment)
	if !ok {
		return Entry{}, false
	}
	e := Entry{Group: name}
	var haveMark, haveIface, masq bool
	var key expr.MetaKey
	for _, x := range r.Exprs {
		switch v := x.(type) {
		case *expr.Meta:
			key = v.Key
		case *expr.Cmp:
			switch {
			case key == expr.MetaKeyMARK && len(v.Data) == 4:
				e.Mark, haveMark = binaryutil.NativeEndian.Uint32(v.Data), true
			case key == expr.MetaKeyOIFNAME && len(v.Data) == ifNameSize:
				e.Iface, haveIface = string(bytes.TrimRight(v.Data, "\x00")), true
			}
		case *expr.Masq:
			masq = true
		}
	}
	return e, haveMark && haveIface && masq
}

func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOENT)
}

// Loaded читает загруженные правила masquerade таблицы; таблицы нет - пусто.
func Loaded(c *nftables.Conn, table string) ([]Entry, error) {
	t := &nftables.Table{Family: nftables.TableFamilyINet, Name: table}
	rules, err := c.GetRules(t, &nftables.Chain{Name: chainName, Table: t})
	if err != nil && !isMissing(err) {
		return nil, fmt.Errorf("правила таблицы %s: %w", table, err)
	}
	var out []Entry
	for _, r := range rules {
		if e, ok := parse(r); ok {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].less(out[j]) })
	return out, nil
}

// Sync приводит таблицу к желаемым записям одним пакетом nft, если они расходятся с загруженными; пустое желаемое снимает таблицу. Результат - менялась ли система.
func Sync(c *nftables.Conn, table string, want []Entry) (bool, error) {
	want = normalize(want)
	have, err := Loaded(c, table)
	if err != nil {
		return false, err
	}
	if equal(want, have) {
		return false, nil
	}
	if len(want) == 0 {
		c.DelTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: table})
		if err := c.Flush(); err != nil && !isMissing(err) {
			return false, fmt.Errorf("удаление таблицы %s: %w", table, err)
		}
		return true, nil
	}
	t := c.AddTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: table})
	c.FlushTable(t)
	ch := c.AddChain(&nftables.Chain{
		Name:     chainName,
		Table:    t,
		Type:     nftables.ChainTypeNAT,
		Hooknum:  nftables.ChainHookPostrouting,
		Priority: nftables.ChainPriorityNATSource,
	})
	for _, e := range want {
		c.AddRule(&nftables.Rule{
			Table:    t,
			Chain:    ch,
			Exprs:    Exprs(e.Mark, e.Iface),
			UserData: userdata.AppendString(nil, userdata.TypeComment, e.Group),
		})
	}
	if err := c.Flush(); err != nil {
		return false, fmt.Errorf("загрузка таблицы %s: %w", table, err)
	}
	return true, nil
}

func normalize(in []Entry) []Entry {
	seen := map[Entry]bool{}
	var out []Entry
	for _, e := range in {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].less(out[j]) })
	return out
}

func equal(a, b []Entry) bool {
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
