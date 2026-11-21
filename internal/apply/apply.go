package apply

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"per-app-routing/internal/config"
	"per-app-routing/internal/nftmark"
	"per-app-routing/internal/nftmasq"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/route"
	"per-app-routing/internal/state"
	"per-app-routing/internal/userunit"
)

type group struct {
	cfg    config.Group
	num    state.Group
	path   string
	link   int
	iface  string
	failed bool
	stale  []netlink.Rule
}

type snapshot struct {
	families []int
	rules    []netlink.Rule
	main     []netlink.Route
	lo       int
}

type managerSlot struct {
	m   Manager
	err error
}

type run struct {
	ctx      context.Context
	d        Deps
	p        Paths
	code     int
	changes  []string
	snap     snapshot
	foreign  *state.Occupied
	managers map[uint32]managerSlot
}

// Run сводит систему к конфигу; результат - код возврата: 0 - всё применено, 1 - часть не применена, 3 - ошибка конфига, 4 - нет root.
func Run(ctx context.Context, d Deps, p Paths) int {
	r := &run{ctx: ctx, d: d, p: p, managers: map[uint32]managerSlot{}}
	defer r.closeManagers()
	code := r.apply()
	switch {
	case len(r.changes) > 0:
		_, _ = fmt.Fprintln(d.Stdout, "изменения:")
		for _, c := range r.changes {
			_, _ = fmt.Fprintln(d.Stdout, "  "+c)
		}
	case code == CodeOK:
		_, _ = fmt.Fprintln(d.Stdout, "изменений нет")
	}
	return code
}

func (r *run) logf(format string, a ...any) { _, _ = fmt.Fprintf(r.d.Stderr, format+"\n", a...) }

func (r *run) warnf(format string, a ...any) {
	r.logf(format, a...)
	r.code = max(r.code, CodePartial)
}

func (r *run) changed(format string, a ...any) {
	r.changes = append(r.changes, fmt.Sprintf(format, a...))
}

func (r *run) fail(g *group, format string, a ...any) {
	g.failed = true
	r.warnf("группа %s: %s", g.cfg.Name, fmt.Sprintf(format, a...))
}

func (r *run) closeManagers() {
	for _, s := range r.managers {
		if s.m != nil {
			s.m.Close()
		}
	}
}

func (r *run) manager(uid uint32) (Manager, error) {
	if s, ok := r.managers[uid]; ok {
		return s.m, s.err
	}
	m, err := r.d.Managers.Dial(r.ctx, uid)
	r.managers[uid] = managerSlot{m, err}
	return m, err
}

func (r *run) apply() int {
	if r.d.Euid != 0 {
		r.logf("pa apply: нужен root (sudo pa apply)")
		return CodeNotRoot
	}
	cfg, errs := config.Load(r.p.Config, config.Options{OwnerUID: r.d.OwnerUID, Lookup: r.d.Lookup})
	if len(errs) > 0 {
		for _, e := range errs {
			r.logf("%v", e)
		}
		return CodeConfig
	}
	unlock, err := state.Lock(r.p.StateDir)
	if err != nil {
		r.logf("состояние: %v", err)
		return CodePartial
	}
	defer unlock()
	st, err := state.Load(r.p.StateDir)
	if err != nil {
		r.logf("состояние: %v", err)
		return CodePartial
	}
	occ, err := r.snapshot()
	if err != nil {
		r.logf("чтение системы: %v", err)
		return CodePartial
	}
	groups := r.groups(cfg)

	cur := st.Clone()
	r.allocate(groups, occ, &cur)
	if !cur.Equal(st) {
		if err := state.Save(r.p.StateDir, cur); err != nil {
			r.logf("состояние: %v", err)
			return CodePartial
		}
		r.changed("состояние: записаны номера групп")
	}
	saved := cur.Clone()

	r.slices(groups)
	r.syncMasq(groups, true)
	for _, g := range groups {
		if !g.failed {
			r.tables(g)
		}
	}
	marksOK := r.marks(groups)
	if marksOK {
		r.syncMasq(groups, false)
		for _, g := range groups {
			r.dropStale(g)
		}
		r.dropFormer(groups, &cur)
		r.removeGroups(cfg, &cur)
	}
	if !cur.Equal(saved) {
		if err := state.Save(r.p.StateDir, cur); err != nil {
			r.warnf("состояние: %v", err)
		}
	}
	return r.code
}

func (r *run) snapshot() (*state.Occupied, error) {
	occ, foreign := state.NewOccupied(), state.NewOccupied()
	r.foreign = foreign
	for _, o := range []*state.Occupied{occ, foreign} {
		if err := o.AddRtTables(r.p.RtTablesRoot); err != nil {
			return nil, err
		}
	}
	r.snap.families = []int{netlink.FAMILY_V4}
	for _, f := range []int{netlink.FAMILY_V4, netlink.FAMILY_V6} {
		rules, err := r.d.Net.Rules(f)
		if errors.Is(err, unix.EAFNOSUPPORT) && f == netlink.FAMILY_V6 {
			r.warnf("IPv6 в ядре отключён: правила только для IPv4")
			continue
		}
		if err != nil {
			return nil, err
		}
		if f == netlink.FAMILY_V6 {
			r.snap.families = append(r.snap.families, f)
		}
		for _, x := range rules {
			occ.AddRule(x.Table, x.Priority, x.Mark, x.Mask)
			if x.Protocol != route.Proto {
				foreign.AddRule(x.Table, x.Priority, x.Mark, x.Mask)
			}
		}
		r.snap.rules = append(r.snap.rules, rules...)
	}
	for _, f := range r.snap.families {
		tables, err := r.d.Net.Tables(f)
		if err != nil {
			return nil, err
		}
		for t := range tables {
			occ.Tables[t] = true
		}
		main, err := r.d.Net.Routes(f, 0)
		if err != nil {
			return nil, err
		}
		r.snap.main = append(r.snap.main, main...)
	}
	lo, err := r.d.Net.LinkIndex("lo")
	if err != nil {
		return nil, err
	}
	r.snap.lo = lo
	return occ, nil
}

func (r *run) groups(cfg config.Config) []*group {
	var names []string
	seen := map[string]bool{}
	for _, c := range cfg.Groups {
		if !seen[c.Exit] {
			seen[c.Exit] = true
			names = append(names, c.Exit)
		}
	}
	exits := map[string]nm.Exit{}
	if len(names) > 0 {
		var err error
		if exits, err = r.d.Exits.Resolve(r.ctx, names); err != nil {
			r.warnf("NetworkManager: %v: выходы групп считаются неактивными", err)
			exits = map[string]nm.Exit{}
		}
	}
	out := make([]*group, 0, len(cfg.Groups))
	for _, c := range cfg.Groups {
		g := &group{cfg: c, path: r.d.SlicePath(c)}
		e := exits[c.Exit]
		switch {
		case e.Err != nil:
			r.warnf("группа %s: выход %q: %v", c.Name, c.Exit, e.Err)
		case e.Active:
			if idx, err := r.d.Net.LinkIndex(e.Iface); err != nil {
				r.warnf("группа %s: устройство выхода %q: %v", c.Name, e.Iface, err)
			} else {
				g.link, g.iface = idx, e.Iface
			}
		default:
			r.logf("группа %s: соединение %q не активно: в таблице группы нет default-маршрута", c.Name, c.Exit)
		}
		out = append(out, g)
	}
	return out
}

func (r *run) allocate(groups []*group, occ *state.Occupied, cur *state.State) {
	for _, g := range groups {
		sg, ok := cur.Groups[g.cfg.Name]
		if ok {
			r.warnTaken(g.cfg.Name, sg)
			if sg.UID != g.cfg.UID {
				sg.Former = addOwner(sg.Former, state.Owner{User: sg.User, UID: sg.UID})
			}
			sg.Former = slices.DeleteFunc(slices.Clone(sg.Former), func(o state.Owner) bool { return o.UID == g.cfg.UID })
			if len(sg.Former) == 0 {
				sg.Former = nil
			}
		} else {
			table, mark, prio, err := state.Allocate(occ, *cur)
			if err != nil {
				r.fail(g, "номера: %v", err)
				continue
			}
			sg = state.Group{Table: table, Mark: mark, Priority: prio}
		}
		sg.User, sg.UID = g.cfg.User, g.cfg.UID
		cur.Groups[g.cfg.Name] = sg
		g.num = sg
	}
}

func addOwner(list []state.Owner, o state.Owner) []state.Owner {
	if slices.Contains(list, o) {
		return list
	}
	return append(slices.Clone(list), o)
}

// warnTaken предупреждает, что номер группы из состояния занят чужим объектом; номер не меняется: смена сломала бы порядок без утечки.
func (r *run) warnTaken(name string, sg state.Group) {
	var what []string
	if r.foreign.Tables[sg.Table] {
		what = append(what, fmt.Sprintf("таблица %d", sg.Table))
	}
	if r.foreign.Prios[sg.Priority] || r.foreign.Prios[sg.Priority+1] {
		what = append(what, fmt.Sprintf("приоритет %d", sg.Priority))
	}
	if r.foreign.MarkTaken(sg.Mark) {
		what = append(what, fmt.Sprintf("метка %#x", sg.Mark))
	}
	if len(what) > 0 {
		r.logf("группа %s: номера из состояния заняты чужими ip rule или rt_tables (%s); номера не меняются", name, strings.Join(what, ", "))
	}
}

func (r *run) slices(groups []*group) {
	byUID := map[uint32][]*group{}
	for _, g := range groups {
		if !g.failed {
			byUID[g.cfg.UID] = append(byUID[g.cfg.UID], g)
		}
	}
	for _, uid := range slices.Sorted(maps.Keys(byUID)) {
		list := byUID[uid]
		m, err := r.manager(uid)
		if err != nil {
			for _, g := range list {
				if errors.Is(err, userunit.ErrNotRunning) {
					r.fail(g, "пропущена - менеджер пользователя %s не запущен (не вошёл)", g.cfg.User)
				} else {
					r.fail(g, "пропущена - менеджер пользователя %s: %v", g.cfg.User, err)
				}
			}
			continue
		}
		reload := false
		for _, g := range list {
			ch, err := r.d.Units.Write(g.cfg.Home, uid, g.cfg.GID, g.cfg.Name)
			if err != nil {
				r.fail(g, "юнит %s: %v", userunit.UnitName(g.cfg.Name), err)
				continue
			}
			if ch {
				reload = true
				r.changed("группа %s: записан юнит %s", g.cfg.Name, userunit.UnitName(g.cfg.Name))
			}
		}
		if reload {
			if err := m.Reload(r.ctx); err != nil {
				for _, g := range list {
					r.fail(g, "перечитывание юнитов: %v", err)
				}
				continue
			}
			r.changed("пользователь %s: юниты перечитаны", list[0].cfg.User)
		}
		for _, g := range list {
			if !g.failed {
				r.bringUp(m, g)
			}
		}
	}
}

func (r *run) bringUp(m Manager, g *group) {
	unit := userunit.UnitName(g.cfg.Name)
	s, err := m.Status(r.ctx, unit)
	if err != nil {
		r.fail(g, "состояние юнита %s: %v", unit, err)
		return
	}
	if !s.Enabled {
		if err := m.Enable(r.ctx, unit); err != nil {
			r.fail(g, "включение юнита %s: %v", unit, err)
			return
		}
		r.changed("группа %s: юнит %s включён", g.cfg.Name, unit)
	}
	if !s.Active {
		if err := m.Start(r.ctx, unit); err != nil {
			r.fail(g, "запуск юнита %s: %v", unit, err)
			return
		}
		r.changed("группа %s: юнит %s запущен", g.cfg.Name, unit)
	}
}

func masqKey(e nftmasq.Entry) string { return fmt.Sprintf("%s|%d|%s", e.Group, e.Mark, e.Iface) }

// syncMasq: пока идёт перестройка (union), masquerade держит желаемое и загруженное вместе, после неё - только желаемое.
func (r *run) syncMasq(groups []*group, union bool) {
	loaded, err := r.d.NFT.Masq()
	if err != nil {
		r.warnf("masquerade: чтение: %v", err)
		return
	}
	var want []nftmasq.Entry
	for _, g := range groups {
		if g.failed {
			for _, e := range loaded {
				if e.Group == g.cfg.Name {
					want = append(want, e)
				}
			}
			continue
		}
		if g.iface != "" {
			want = append(want, nftmasq.Entry{Group: g.cfg.Name, Mark: g.num.Mark, Iface: g.iface})
		}
	}
	if union {
		have := map[string]bool{}
		for _, e := range want {
			have[masqKey(e)] = true
		}
		for _, e := range loaded {
			if !have[masqKey(e)] {
				want = append(want, e)
			}
		}
	}
	ch, err := r.d.NFT.SyncMasq(want)
	if err != nil {
		r.warnf("masquerade: %v", err)
		return
	}
	if ch {
		r.changed("masquerade обновлён")
	}
}

func cleanRule(x netlink.Rule) netlink.Rule {
	n := netlink.NewRule()
	n.Family, n.Priority, n.Mark, n.Protocol = x.Family, x.Priority, x.Mark, x.Protocol
	if route.IsProhibit(x) {
		n.Type = unix.RTN_PROHIBIT
	} else {
		n.Table = x.Table
	}
	return *n
}

func (r *run) tableRoutes(table int) ([]netlink.Route, error) {
	var have []netlink.Route
	for _, f := range r.snap.families {
		rs, err := r.d.Net.Routes(f, table)
		if err != nil {
			return nil, err
		}
		for _, x := range rs {
			if x.Family == f {
				have = append(have, x)
			}
		}
	}
	return have, nil
}

func (r *run) tables(g *group) {
	want, warns := route.Desired(r.snap.main, route.Intent{Table: g.num.Table, ExitLink: g.link, LoLink: r.snap.lo, LAN: g.cfg.LAN})
	for _, w := range warns {
		r.logf("группа %s: %s", g.cfg.Name, w)
	}
	have, err := r.tableRoutes(g.num.Table)
	if err != nil {
		r.fail(g, "маршруты таблицы %d: %v", g.num.Table, err)
		return
	}
	add, del := route.DiffRoutes(want, have)
	for _, x := range add {
		if err := r.d.Net.RouteAdd(x); err != nil {
			r.fail(g, "добавление маршрута %v в таблицу %d: %v", x.Dst, g.num.Table, err)
			return
		}
	}
	for _, x := range del {
		if err := r.d.Net.RouteDel(x); err != nil {
			r.fail(g, "удаление маршрута %v из таблицы %d: %v", x.Dst, g.num.Table, err)
			return
		}
	}
	if len(add)+len(del) > 0 {
		r.changed("группа %s: таблица %d - маршрутов добавлено %d, снято %d", g.cfg.Name, g.num.Table, len(add), len(del))
	}
	wantRules := route.WantedRules(g.num.Table, int(g.num.Mark), g.num.Priority, g.cfg.Strict, r.snap.families)
	addRules, delRules := route.DiffRules(wantRules, route.Own(r.snap.rules, g.num.Mark))
	for _, x := range addRules {
		if err := r.d.Net.RuleAdd(x); err != nil {
			r.fail(g, "ip rule приоритета %d: %v", x.Priority, err)
			return
		}
	}
	g.stale = delRules
	if len(addRules) > 0 {
		r.changed("группа %s: ip rule добавлено %d", g.cfg.Name, len(addRules))
	}
}

// dropStale снимает лишние правила группы уже после правила метки: смена strict добавляет prohibit до перестройки меток, а снимает после.
func (r *run) dropStale(g *group) {
	if g.failed {
		return
	}
	for _, x := range g.stale {
		if err := r.d.Net.RuleDel(cleanRule(x)); err != nil {
			r.fail(g, "снятие ip rule приоритета %d: %v", x.Priority, err)
			return
		}
	}
	if len(g.stale) > 0 {
		r.changed("группа %s: ip rule снято %d", g.cfg.Name, len(g.stale))
	}
}

func (r *run) marks(groups []*group) bool {
	loaded, err := r.d.NFT.Marks()
	if err != nil {
		r.warnf("правила меток: чтение: %v", err)
		return false
	}
	var want []nftmark.Group
	ids := map[string]uint64{}
	for _, g := range groups {
		name := g.cfg.Name
		if g.num.Mark == 0 {
			continue
		}
		if l, ok := loaded[name]; g.failed && (!ok || l.Mark != g.num.Mark) {
			continue
		}
		id, err := r.d.NFT.CgroupID(g.path)
		if err != nil {
			if !g.failed {
				r.warnf("группа %s: slice не найден, правило метки не загружено: %v", name, err)
			}
			continue
		}
		ids[name] = id
		want = append(want, nftmark.Group{Name: name, Path: g.path, Mark: g.num.Mark})
	}
	if sameMarks(loaded, want, ids) {
		return true
	}
	if err := r.d.NFT.SetMarks(want); err != nil {
		r.warnf("правила меток: %v", err)
		return false
	}
	names := make([]string, len(want))
	for i, w := range want {
		names[i] = w.Name
	}
	r.changed("правила меток обновлены: групп %d (%s)", len(want), strings.Join(names, ", "))
	return true
}

func sameMarks(loaded map[string]nftmark.LoadedRule, want []nftmark.Group, ids map[string]uint64) bool {
	if len(loaded) != len(want) {
		return false
	}
	for _, w := range want {
		l, ok := loaded[w.Name]
		if !ok || l.ID != ids[w.Name] || l.Mark != w.Mark {
			return false
		}
	}
	return true
}

func (r *run) removeGroups(cfg config.Config, cur *state.State) {
	keep := map[string]bool{}
	for _, c := range cfg.Groups {
		keep[c.Name] = true
	}
	var gone []string
	for name := range cur.Groups {
		if !keep[name] {
			gone = append(gone, name)
		}
	}
	sort.Strings(gone)
	for _, name := range gone {
		sg := cur.Groups[name]
		if !r.removeNetwork(name, sg) {
			continue
		}
		left := r.removeUnits(name, append([]state.Owner{{User: sg.User, UID: sg.UID}}, sg.Former...))
		if len(left) == 0 {
			delete(cur.Groups, name)
			r.changed("группа %s: снята", name)
			continue
		}
		sg.User, sg.UID, sg.Former = left[0].User, left[0].UID, left[1:]
		cur.Groups[name] = sg
	}
}

// dropFormer снимает юниты прежних владельцев групп, у которых сменили user, когда юнит нового владельца уже работает.
func (r *run) dropFormer(groups []*group, cur *state.State) {
	for _, g := range groups {
		sg, ok := cur.Groups[g.cfg.Name]
		if g.failed || !ok || len(sg.Former) == 0 {
			continue
		}
		sg.Former = r.removeUnits(g.cfg.Name, sg.Former)
		cur.Groups[g.cfg.Name] = sg
	}
}

// removeUnits снимает юниты группы у владельцев; результат - владельцы, у которых снять не вышло: запись состояния живёт, пока список не пуст.
func (r *run) removeUnits(name string, owners []state.Owner) []state.Owner {
	var left []state.Owner
	for _, o := range owners {
		if !r.removeUnit(name, o) {
			left = append(left, o)
		}
	}
	return left
}

func (r *run) removeNetwork(name string, sg state.Group) bool {
	var lookups, prohibits []netlink.Rule
	for _, x := range route.Own(r.snap.rules, sg.Mark) {
		switch {
		case route.IsProhibit(x):
			prohibits = append(prohibits, x)
		case x.Table == sg.Table:
			lookups = append(lookups, x)
		}
	}
	for _, x := range append(lookups, prohibits...) {
		if err := r.d.Net.RuleDel(cleanRule(x)); err != nil {
			r.warnf("группа %s: снятие ip rule приоритета %d: %v", name, x.Priority, err)
			return false
		}
		r.changed("группа %s: снято ip rule приоритета %d", name, x.Priority)
	}
	routes, err := r.tableRoutes(sg.Table)
	if err != nil {
		r.warnf("группа %s: маршруты таблицы %d: %v", name, sg.Table, err)
		return false
	}
	n := 0
	for _, x := range routes {
		if x.Protocol != route.Proto {
			continue
		}
		if err := r.d.Net.RouteDel(x); err != nil {
			r.warnf("группа %s: удаление маршрута %v из таблицы %d: %v", name, x.Dst, sg.Table, err)
			return false
		}
		n++
	}
	if n > 0 {
		r.changed("группа %s: таблица %d - снято маршрутов %d", name, sg.Table, n)
	}
	return true
}

// removeUnit снимает юнит группы у владельца: Disable в менеджере (есть файл и менеджер), затем файл и ссылка; false - следующий apply повторит.
func (r *run) removeUnit(name string, o state.Owner) bool {
	unit := userunit.UnitName(name)
	u, err := r.d.Lookup(o.User)
	switch {
	case errors.Is(err, config.ErrNoUser):
		r.logf("группа %s: пользователя %s больше нет: юнит %s снимать не с чего", name, o.User, unit)
		return true
	case err != nil:
		r.warnf("группа %s: пользователь %s: %v: юнит не снят", name, o.User, err)
		return false
	case u.UID != o.UID:
		r.logf("группа %s: логин %s теперь принадлежит uid %d, а не %d: юнит %s прежнего пользователя не тронут", name, o.User, u.UID, o.UID, unit)
		return true
	}
	present, err := r.d.Units.Check(u.Home, u.UID, name)
	switch {
	case errors.Is(err, userunit.ErrForeign):
		r.logf("группа %s: файл юнита %s не от утилиты, не тронут", name, unit)
		return true
	case err != nil:
		r.warnf("группа %s: юнит %s: %v", name, unit, err)
		return false
	}
	m, merr := r.manager(u.UID)
	switch {
	case merr == nil && present:
		if err := m.Disable(r.ctx, unit); err != nil {
			r.warnf("группа %s: выключение юнита %s: %v", name, unit, err)
			return false
		}
	case merr != nil && !errors.Is(merr, userunit.ErrNotRunning):
		r.warnf("группа %s: менеджер пользователя %s: %v: юнит не снят", name, o.User, merr)
		return false
	}
	removed, err := r.d.Units.Remove(u.Home, u.UID, name)
	switch {
	case errors.Is(err, userunit.ErrForeign):
		r.logf("группа %s: файл юнита %s не от утилиты, не тронут", name, unit)
		return true
	case err != nil:
		r.warnf("группа %s: удаление юнита %s: %v", name, unit, err)
		return false
	case removed:
		r.changed("группа %s: удалён юнит %s пользователя %s", name, unit, o.User)
		if merr == nil {
			if err := m.Reload(r.ctx); err != nil {
				r.warnf("группа %s: перечитывание юнитов: %v", name, err)
			}
		}
	}
	return true
}
