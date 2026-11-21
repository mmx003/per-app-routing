// Package nftmark загружает правила nftables, которые метят трафик slice группы, и сверяет их с текущими slice.
package nftmark

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"github.com/google/nftables/userdata"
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

// Apply атомарно заменяет содержимое таблицы inet <table> правилами меток групп.
func Apply(c *nftables.Conn, table, root string, groups []Group) error {
	rules := make([]*nftables.Rule, 0, len(groups))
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
func Remove(c *nftables.Conn, table string) error {
	c.DelTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: table})
	if err := c.Flush(); err != nil && !isMissing(err) {
		return fmt.Errorf("удаление таблицы %s: %w", table, err)
	}
	return nil
}

// LoadedRule - загруженное правило метки группы: id cgroup, с которым оно сверяется, и метка, которую оно ставит.
type LoadedRule struct {
	ID   uint64
	Mark uint32
}

// Loaded читает правила меток таблицы по имени группы из комментария правила; таблицы нет - пустая карта.
func Loaded(c *nftables.Conn, table string) (map[string]LoadedRule, error) {
	t := &nftables.Table{Family: nftables.TableFamilyINet, Name: table}
	rules, err := c.GetRules(t, &nftables.Chain{Name: chainName, Table: t})
	if err != nil && !isMissing(err) {
		return nil, fmt.Errorf("правила таблицы %s: %w", table, err)
	}
	return loadedRules(rules), nil
}

func isMissing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOENT)
}

// Check сверяет загруженные правила таблицы с текущими slice групп.
func Check(c *nftables.Conn, table, root string, groups []Group) ([]Status, error) {
	loaded, err := Loaded(c, table)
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
