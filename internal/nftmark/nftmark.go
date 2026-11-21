// Package nftmark загружает правила nftables, которые метят трафик slice группы, и сверяет их с текущими slice.
package nftmark

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"github.com/google/nftables/userdata"
	"golang.org/x/sys/unix"

	"per-app-routing/internal/nfttable"
)

// CgroupRoot - корень иерархии cgroup v2.
const CgroupRoot = "/sys/fs/cgroup"

const chainName = "out"

// Group - slice группы и метка её трафика.
type Group struct {
	Name string // имя группы; хранится в комментарии правила
	Path string // путь slice относительно корня cgroup v2
	Mark uint32
}

// Status - сверка загруженного правила группы с её slice.
type Status struct {
	Group   string
	Loaded  uint64 // id cgroup в загруженном правиле; 0 - правила нет
	Current uint64 // id cgroup slice сейчас; 0 - slice нет
}

// Stale сообщает, что правило не совпадёт с трафиком группы.
func (s Status) Stale() bool { return s.Loaded == 0 || s.Current == 0 || s.Loaded != s.Current }

// Level - глубина пути slice, её ждёт socket cgroupv2 level.
func Level(path string) uint32 {
	n := uint32(1)
	for _, c := range strings.Trim(path, "/") {
		if c == '/' {
			n++
		}
	}
	return n
}

// CgroupID возвращает id cgroup v2: ядро сравнивает с ним socket cgroupv2, и это номер inode каталога cgroup.
func CgroupID(root, path string) (uint64, error) {
	fi, err := os.Stat(filepath.Join(root, path))
	if err != nil {
		return 0, fmt.Errorf("cgroup %s: %w", path, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("cgroup %s: нет данных inode", path)
	}
	return st.Ino, nil
}

// MarkExprs - выражения правила "socket cgroupv2 level <level> <id> counter meta mark set <mark>".
func MarkExprs(level uint32, id uint64, mark uint32) []expr.Any {
	return []expr.Any{
		&expr.Socket{Key: expr.SocketKeyCgroupv2, Level: level, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.NativeEndian.PutUint64(id)},
		&expr.Counter{},
		&expr.Immediate{Register: 1, Data: binaryutil.NativeEndian.PutUint32(mark)},
		&expr.Meta{Key: expr.MetaKeyMARK, SourceRegister: true, Register: 1},
	}
}

// UnderlayPrefix - начало комментария правила исключения underlay: "underlay:<порт>><адрес peer>".
const UnderlayPrefix = "underlay:"

const ipprotoUDP = 17

// Underlay - внешний поток туннеля WireGuard: порт устройства и адрес peer.
type Underlay struct {
	Port uint16
	Peer netip.AddrPort
}

func (u Underlay) String() string { return fmt.Sprintf("udp sport %d -> %s", u.Port, u.Peer) }

// Compare упорядочивает исключения по порту, затем по адресу peer.
func (u Underlay) Compare(v Underlay) int {
	if c := cmp.Compare(u.Port, v.Port); c != 0 {
		return c
	}
	return u.Peer.Compare(v.Peer)
}

// UnderlayExprs - "meta l4proto udp ip daddr <peer> udp sport <port> udp dport <порт peer> counter return": внешний пакет WireGuard несёт сокет процесса группы, без исключения метка вернула бы его в туннель; адрес peer сужает исключение до потока самого туннеля.
func UnderlayExprs(u Underlay) []expr.Any {
	proto, off, n := byte(unix.NFPROTO_IPV4), uint32(16), uint32(4)
	if !u.Peer.Addr().Is4() {
		proto, off, n = unix.NFPROTO_IPV6, 24, 16
	}
	addr := u.Peer.Addr().AsSlice()
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyNFPROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{proto}},
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{ipprotoUDP}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: off, Len: n},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: addr},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 0, Len: 2},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.BigEndian.PutUint16(u.Port)},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseTransportHeader, Offset: 2, Len: 2},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.BigEndian.PutUint16(u.Peer.Port())},
		&expr.Counter{},
		&expr.Verdict{Kind: expr.VerdictReturn},
	}
}

// GuardPrefix - начало комментария правила-стража: имя группы в таблице меток читается как "guard:<группа>".
const GuardPrefix = "guard:"

// maxGuardChildren - предел дочерних cgroup в правиле-страже: ядро ограничивает число выражений в правиле.
const maxGuardChildren = 100

// Guard - страж группы на время открытия: пока slice группы не создан, любой новый cgroup под Parent (user@<uid>.service) метится меткой группы.
type Guard struct {
	Name   string // имя группы
	Parent string // путь user@<uid>.service относительно корня cgroup v2
	Mark   uint32
}

// Children - id (inode) дочерних cgroup каталога parent относительно root.
func Children(root, parent string) ([]uint64, error) {
	ents, err := os.ReadDir(filepath.Join(root, parent))
	if err != nil {
		return nil, fmt.Errorf("cgroup %s: %w", parent, err)
	}
	var ids []uint64
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		id, err := CgroupID(root, filepath.Join(parent, e.Name()))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// GuardExprs - правило-страж: socket cgroupv2 level L == parentID, level L+1 != каждый из children, counter, meta mark set mark.
func GuardExprs(level uint32, parentID uint64, children []uint64, mark uint32) []expr.Any {
	out := []expr.Any{
		&expr.Socket{Key: expr.SocketKeyCgroupv2, Level: level, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: binaryutil.NativeEndian.PutUint64(parentID)},
	}
	if len(children) > 0 {
		out = append(out, &expr.Socket{Key: expr.SocketKeyCgroupv2, Level: level + 1, Register: 1})
		for _, id := range children {
			out = append(out, &expr.Cmp{Op: expr.CmpOpNeq, Register: 1, Data: binaryutil.NativeEndian.PutUint64(id)})
		}
	}
	return append(out,
		&expr.Counter{},
		&expr.Immediate{Register: 1, Data: binaryutil.NativeEndian.PutUint32(mark)},
		&expr.Meta{Key: expr.MetaKeyMARK, SourceRegister: true, Register: 1},
	)
}

func guardRule(root string, g Guard) (*nftables.Rule, error) {
	id, err := CgroupID(root, g.Parent)
	if err != nil {
		return nil, err
	}
	children, err := Children(root, g.Parent)
	if err != nil {
		return nil, err
	}
	if len(children) > maxGuardChildren {
		return nil, fmt.Errorf("cgroup %s: дочерних %d, предел стража %d", g.Parent, len(children), maxGuardChildren)
	}
	return &nftables.Rule{
		Exprs:    GuardExprs(Level(g.Parent), id, children, g.Mark),
		UserData: userdata.AppendString(nil, userdata.TypeComment, GuardPrefix+g.Name),
	}, nil
}

// Apply атомарно заменяет содержимое таблицы inet <table>: исключения underlay (до меток), правила меток групп и правила-стражи.
func Apply(c *nftables.Conn, table, root string, groups []Group, underlay []Underlay, guards ...Guard) error {
	rules := make([]*nftables.Rule, 0, len(underlay)+len(groups)+len(guards))
	for _, u := range underlay {
		rules = append(rules, &nftables.Rule{
			Exprs:    UnderlayExprs(u),
			UserData: userdata.AppendString(nil, userdata.TypeComment, fmt.Sprintf("%s%d>%s", UnderlayPrefix, u.Port, u.Peer)),
		})
	}
	for _, g := range groups {
		id, err := CgroupID(root, g.Path)
		if err != nil {
			return err
		}
		rules = append(rules, &nftables.Rule{
			Exprs:    MarkExprs(Level(g.Path), id, g.Mark),
			UserData: userdata.AppendString(nil, userdata.TypeComment, g.Name),
		})
	}
	for _, g := range guards {
		r, err := guardRule(root, g)
		if err != nil {
			return err
		}
		rules = append(rules, r)
	}
	t := c.AddTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: table})
	c.FlushTable(t)
	ch := c.AddChain(&nftables.Chain{
		Name:     chainName,
		Table:    t,
		Type:     nftables.ChainTypeRoute,
		Hooknum:  nftables.ChainHookOutput,
		Priority: nftables.ChainPriorityMangle,
	})
	for _, r := range rules {
		r.Table, r.Chain = t, ch
		c.AddRule(r)
	}
	return c.Flush()
}

// Remove удаляет таблицу меток целиком; таблицы нет - не ошибка.
func Remove(c *nftables.Conn, table string) error { return nfttable.Drop(c, table) }

// LoadedRule - загруженное правило метки группы: id cgroup, с которым оно сверяется, и метка, которую оно ставит.
type LoadedRule struct {
	ID   uint64
	Mark uint32
}

// Loaded читает правила меток таблицы по имени группы из комментария правила и исключения underlay; таблицы нет - пусто.
func Loaded(c *nftables.Conn, table string) (map[string]LoadedRule, []Underlay, error) {
	rules, err := nfttable.Rules(c, table, chainName)
	if err != nil {
		return nil, nil, err
	}
	return loadedRules(rules), Underlays(rules), nil
}

// Underlays - исключения underlay загруженных правил по выражениям, а не по комментарию; правило, из которого порт и адрес не читаются (формат прежней сборки), даёт нулевой Underlay, чтобы сверка заменила таблицу.
func Underlays(rules []*nftables.Rule) []Underlay {
	var out []Underlay
	for _, r := range rules {
		name, ok := userdata.GetString(r.UserData, userdata.TypeComment)
		if !ok || !strings.HasPrefix(name, UnderlayPrefix) {
			continue
		}
		u, _ := parseUnderlay(r.Exprs)
		out = append(out, u)
	}
	slices.SortFunc(out, Underlay.Compare)
	return out
}

func parseUnderlay(exprs []expr.Any) (Underlay, bool) {
	var (
		last             *expr.Payload
		addr             netip.Addr
		sport, dport     uint16
		hasSport, hasDst bool
	)
	for _, e := range exprs {
		switch x := e.(type) {
		case *expr.Payload:
			last = x
		case *expr.Cmp:
			if last == nil || x.Op != expr.CmpOpEq {
				continue
			}
			switch {
			case last.Base == expr.PayloadBaseNetworkHeader:
				addr, _ = netip.AddrFromSlice(x.Data)
			case last.Base == expr.PayloadBaseTransportHeader && last.Offset == 0 && len(x.Data) == 2:
				sport, hasSport = binaryutil.BigEndian.Uint16(x.Data), true
			case last.Base == expr.PayloadBaseTransportHeader && last.Offset == 2 && len(x.Data) == 2:
				dport, hasDst = binaryutil.BigEndian.Uint16(x.Data), true
			}
			last = nil
		}
	}
	if !addr.IsValid() || !hasSport || !hasDst {
		return Underlay{}, false
	}
	return Underlay{Port: sport, Peer: netip.AddrPortFrom(addr, dport)}, true
}

// Check сверяет загруженные правила таблицы с текущими slice групп.
func Check(c *nftables.Conn, table, root string, groups []Group) ([]Status, error) {
	loaded, _, err := Loaded(c, table)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]uint64, len(loaded))
	for name, r := range loaded {
		ids[name] = r.ID
	}
	return compare(ids, groups, func(p string) (uint64, error) { return CgroupID(root, p) })
}

// LoadedIDs - id cgroup из загруженных правил меток по имени группы.
func LoadedIDs(rules []*nftables.Rule) map[string]uint64 {
	loaded := loadedRules(rules)
	ids := make(map[string]uint64, len(loaded))
	for name, r := range loaded {
		ids[name] = r.ID
	}
	return ids
}

func loadedRules(rules []*nftables.Rule) map[string]LoadedRule {
	out := make(map[string]LoadedRule, len(rules))
	for _, r := range rules {
		name, ok := userdata.GetString(r.UserData, userdata.TypeComment)
		if !ok {
			continue
		}
		var lr LoadedRule
		var haveID bool
		for _, e := range r.Exprs {
			switch x := e.(type) {
			case *expr.Cmp:
				// Выражение socket google/nftables при чтении из ядра теряет (v0.3.0), поэтому id - первое 8-байтовое сравнение правила.
				if !haveID && x.Op == expr.CmpOpEq && len(x.Data) == 8 {
					lr.ID, haveID = binaryutil.NativeEndian.Uint64(x.Data), true
				}
			case *expr.Immediate:
				if len(x.Data) == 4 {
					lr.Mark = binaryutil.NativeEndian.Uint32(x.Data)
				}
			}
		}
		if haveID {
			out[name] = lr
		}
	}
	return out
}

func compare(loaded map[string]uint64, groups []Group, current func(string) (uint64, error)) ([]Status, error) {
	out := make([]Status, 0, len(groups))
	for _, g := range groups {
		id, err := current(g.Path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		out = append(out, Status{Group: g.Name, Loaded: loaded[g.Name], Current: id})
	}
	return out, nil
}
