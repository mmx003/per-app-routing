package apply

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/config"
	"per-app-routing/internal/nftmark"
	"per-app-routing/internal/nftmasq"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/route"
	"per-app-routing/internal/state"
	"per-app-routing/internal/userunit"
	"per-app-routing/internal/wgdev"
)

type group struct {
	cfg    config.Group
	num    state.Group
	path   string
	link   int
	iface  string
	under  []nftmark.Underlay // исключения underlay, без которых маршрут через выход WireGuard не добавляется
	failed bool
	held   bool // выходы групп не получены от NetworkManager: drop-in приложений не пишутся, лежащие остаются
	active bool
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
	mode     Mode
	code     int
	changes  []string
	snap     snapshot
	foreign  *state.Occupied
	managers map[uint32]managerSlot
	underlay []nftmark.Underlay
	all      []*group                          // группы конфига (или снимка при восстановлении)
	cur      *state.State                      // состояние ручного apply: у кого из пользователей могут лежать drop-in
	walked   map[uint32]bool                   // пользователи, чьи drop-in приложений уже сверены в units
	deferred map[uint32]bool                   // обойдённые в units, у кого файлы прежнего владельца оставлены до sweepRest
	wants    map[uint32]map[string]appbind.Dir // желаемый набор каталогов drop-in пользователя, обойдённого в units
	appsLeft map[string]map[uint32]bool        // группа -> пользователи, у которых её drop-in снять не вышло
}

// Mode - режим запуска: ручной apply (нулевой) либо восстановление по снимку последнего применённого, для всех пользователей или для одного uid.
type Mode struct {
	Restore bool
	UID     *uint32
}

// Run сводит систему к конфигу (apply) или к снимку последнего применённого (Mode.Restore); результат - код возврата: 0 - всё применено, 1 - часть не применена, 3 - ошибка конфига, 4 - нет root.
func Run(ctx context.Context, d Deps, p Paths, mode Mode) int {
	r := newRun(ctx, d, p, mode)
	defer r.closeManagers()
	return r.report(r.execute())
}

func newRun(ctx context.Context, d Deps, p Paths, mode Mode) *run {
	return &run{ctx: ctx, d: d, p: p, mode: mode, managers: map[uint32]managerSlot{}, walked: map[uint32]bool{}, deferred: map[uint32]bool{}, wants: map[uint32]map[string]appbind.Dir{}, appsLeft: map[string]map[uint32]bool{}}
}

// report печатает итог запуска (изменения либо «изменений нет») и возвращает код как есть.
func (r *run) report(code int) int {
	switch {
	case r.mode.Restore:
		for _, c := range r.changes {
			_, _ = fmt.Fprintln(r.d.Stdout, r.prefix(journalNotice)+c)
		}
	case len(r.changes) > 0:
		_, _ = fmt.Fprintln(r.d.Stdout, "изменения:")
		for _, c := range r.changes {
			_, _ = fmt.Fprintln(r.d.Stdout, "  "+c)
		}
	case code == CodeOK:
		_, _ = fmt.Fprintln(r.d.Stdout, "изменений нет")
	}
	return code
}

// Приоритеты журнала: LogLevelMax=notice пропускает <4> и <5>.
const (
	journalWarning = "<4>"
	journalNotice  = "<5>"
)

func (d Deps) levelPrefix(level string) string {
	if d.Journal {
		return level
	}
	return ""
}

func (r *run) prefix(level string) string { return r.d.levelPrefix(level) }

// warn печатает строку уровня warning: в журнале systemd её пропускает LogLevelMax=notice сервиса сверки.
func (d Deps) warn(format string, a ...any) {
	_, _ = fmt.Fprintf(d.Stderr, d.levelPrefix(journalWarning)+format+"\n", a...)
}

func (r *run) logf(format string, a ...any) { r.d.warn(format, a...) }

// info - сообщение для оператора у ручного apply; восстановление из хука и таймера его не печатает: оно повторялось бы каждый период.
func (r *run) info(format string, a ...any) {
	if !r.mode.Restore {
		r.logf(format, a...)
	}
}

func (r *run) warnf(format string, a ...any) {
	r.logf(format, a...)
	r.code = max(r.code, CodePartial)
}

// softWarnf - предупреждение ручного apply с кодом 1; восстановление его молчит и код не меняет.
func (r *run) softWarnf(format string, a ...any) {
	if !r.mode.Restore {
		r.warnf(format, a...)
	}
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

func (r *run) execute() int {
	if r.d.Euid != 0 {
		if r.mode.Restore {
			r.logf("pa restore: нужен root")
		} else {
			r.logf("pa apply: нужен root (sudo pa apply)")
		}
		return CodeNotRoot
	}
	if r.mode.Restore {
		return r.restore()
	}
	return r.apply()
}

func (r *run) apply() int {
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
	return r.applyConfig(cfg)
}

// applyConfig приводит систему к проверенному конфигу; блокировка состояния уже взята вызывающим и держится до возврата.
func (r *run) applyConfig(cfg config.Config) int {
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
	groups := r.groups(cfg.Groups)

	cur := st.Clone()
	cur.Applied = appliedOf(cfg.Groups)
	r.cur = &cur
	r.allocate(groups, occ, &cur)
	if !cur.Equal(st) {
		if err := state.Save(r.p.StateDir, cur); err != nil {
			r.logf("состояние: %v", err)
			return CodePartial
		}
		r.changed("состояние: записаны номера групп")
	}
	saved := cur.Clone()

	marksOK := r.converge(groups)
	r.sweepRest(marksOK)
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
	r.reportDropouts()
	r.hooks(cur)
	return r.code
}

// converge приводит систему к группам: юниты, masquerade, таблицы и ip rule, открытие slice, правило метки; результат - загружено ли правило метки.
func (r *run) converge(groups []*group) bool {
	r.units(groups)
	r.syncMasq(groups, true)
	r.underlayFirst(groups)
	for _, g := range groups {
		if !g.failed {
			r.tables(g)
		}
	}
	r.open(groups)
	return r.marks(groups)
}

func appliedOf(groups []config.Group) []state.AppliedGroup {
	out := make([]state.AppliedGroup, 0, len(groups))
	for _, c := range groups {
		out = append(out, state.AppliedGroup{Name: c.Name, User: c.User, UID: c.UID, GID: c.GID, Home: c.Home, Exit: c.Exit, LAN: c.LAN, Strict: c.Strict})
	}
	return out
}

func configOf(applied []state.AppliedGroup) []config.Group {
	out := make([]config.Group, 0, len(applied))
	for _, x := range applied {
		out = append(out, config.Group{Name: x.Name, User: x.User, Exit: x.Exit, LAN: x.LAN, Strict: x.Strict, UID: x.UID, GID: x.GID, Home: x.Home})
	}
	return out
}

// restore сводит систему к снимку последнего применённого: config.yaml не читается, номера и группы берутся из состояния.
func (r *run) restore() int {
	unlock, err := r.d.LockWait(r.ctx, r.p.StateDir)
	if err != nil {
		r.warnf("состояние: %v", err)
		return CodePartial
	}
	defer unlock()
	st, err := state.Load(r.p.StateDir)
	if err != nil {
		r.warnf("состояние: %v", err)
		return CodePartial
	}
	if st.Applied == nil {
		if len(st.Groups) > 0 {
			r.warnf("снимка последнего применённого нет - выполните pa apply")
			return CodePartial
		}
		return CodeOK
	}
	if _, err := r.snapshot(); err != nil {
		r.warnf("чтение системы: %v", err)
		return CodePartial
	}
	groups := r.groups(configOf(st.Applied))
	for _, g := range groups {
		sg, ok := st.Groups[g.cfg.Name]
		g.num = sg
		switch {
		case !ok:
			r.fail(g, "номеров нет в состоянии - выполните pa apply")
		case r.mode.UID != nil && g.cfg.UID != *r.mode.UID:
			g.failed = true
		}
	}
	if marksOK := r.converge(groups); marksOK {
		r.syncMasq(groups, false)
		for _, g := range groups {
			r.dropStale(g)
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
			r.softWarnf("IPv6 в ядре отключён: правила только для IPv4")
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

func (r *run) groups(cfgs []config.Group) []*group {
	var names []string
	seen := map[string]bool{}
	for _, c := range cfgs {
		if !seen[c.Exit] {
			seen[c.Exit] = true
			names = append(names, c.Exit)
		}
	}
	exits := map[string]nm.Exit{}
	resolveFailed := false
	if len(names) > 0 {
		var err error
		if exits, err = r.d.Exits.Resolve(r.ctx, names); err != nil {
			r.warnf("NetworkManager: %v: выходы групп считаются неактивными", err)
			exits = map[string]nm.Exit{}
			resolveFailed = true
		}
	}
	under, wgErr := r.wireGuard(exits)
	out := make([]*group, 0, len(cfgs))
	for _, c := range cfgs {
		g := &group{cfg: c, path: r.d.SlicePath(c), held: resolveFailed}
		e := exits[c.Exit]
		switch {
		case e.Err != nil:
			g.held = true
			r.warnf("группа %s: выход %q: %v", c.Name, c.Exit, e.Err)
		case e.Active:
			if idx, err := r.d.Net.LinkIndex(e.Iface); err != nil {
				r.warnf("группа %s: устройство выхода %q: %v", c.Name, e.Iface, err)
			} else if err := wgErr[c.Exit]; err != nil {
				r.warnf("группа %s: адреса peer WireGuard %q: %v: маршрут через выход не добавлен", c.Name, e.Iface, err)
			} else {
				g.link, g.iface, g.under = idx, e.Iface, under[c.Exit]
			}
		default:
			r.info("группа %s: соединение %q не активно: в таблице группы нет default-маршрута", c.Name, c.Exit)
		}
		out = append(out, g)
	}
	r.all = out
	return out
}

// wireGuard: признак WireGuard, порт и адреса peer активных выходов - из ядра; устройство, которое не прочиталось, не считается не-WireGuard (маршрут через выход не добавляется).
func (r *run) wireGuard(exits map[string]nm.Exit) (map[string][]nftmark.Underlay, map[string]error) {
	under, errs := map[string][]nftmark.Underlay{}, map[string]error{}
	for name, e := range exits {
		if !e.Active {
			continue
		}
		dev, err := r.d.WireGuard(e.Iface)
		if errors.Is(err, wgdev.ErrNotWireGuard) {
			continue
		}
		if err == nil && dev.Port == 0 {
			err = errors.New("порт UDP туннеля из ядра не прочитан")
		}
		if err == nil && len(dev.Peers) == 0 {
			err = errors.New("ни у одного peer нет адреса")
		}
		if err != nil {
			errs[name] = err
			continue
		}
		for _, p := range dev.Peers {
			u := nftmark.Underlay{Port: dev.Port, Peer: p}
			under[name] = append(under[name], u)
			if !slices.Contains(r.underlay, u) {
				r.underlay = append(r.underlay, u)
			}
		}
	}
	slices.SortFunc(r.underlay, nftmark.Underlay.Compare)
	return under, errs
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

func (r *run) units(groups []*group) {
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
				switch {
				case errors.Is(err, userunit.ErrNotRunning) && r.mode.Restore:
					g.failed = true
				case errors.Is(err, userunit.ErrNotRunning):
					r.fail(g, "пропущена - менеджер пользователя %s не запущен (не вошёл)", g.cfg.User)
				default:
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
		// Drop-in приложений - после юнита slice своей группы: без юнита systemd создал бы неявный slice без AssertPathExists.
		var bound *appsPlan
		if !r.mode.Restore {
			var ch bool
			ch, bound = r.syncApps(uid, m, list[0].cfg.Home, list[0].cfg.GID)
			reload = reload || ch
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
		if bound != nil {
			r.warnRunning(m, bound)
		}
		for _, g := range list {
			if !g.failed {
				r.enable(m, g)
			}
		}
	}
}

// enable включает юнит slice группы и запоминает, запущен ли он: запуск - в open, когда для slice готовы таблица и правила.
func (r *run) enable(m Manager, g *group) {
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
	g.active = s.Active
}

// open запускает slice групп, которые не запущены: страж метки, затем флаг (без него slice не стартует), затем Start; правило группы встанет на место стража в marks.
func (r *run) open(groups []*group) {
	for _, g := range groups {
		if g.failed || g.active {
			continue
		}
		m, err := r.manager(g.cfg.UID)
		if err != nil {
			r.fail(g, "менеджер пользователя %s: %v", g.cfg.User, err)
			continue
		}
		loaded, _, err := r.d.NFT.Marks()
		if err != nil {
			r.fail(g, "правила меток: чтение: %v", err)
			continue
		}
		want, _ := r.wantMarks(groups, loaded, true)
		guard := nftmark.Guard{Name: g.cfg.Name, Parent: path.Dir(g.path), Mark: g.num.Mark}
		if err := r.d.NFT.SetMarks(want, []nftmark.Guard{guard}, r.underlay); err != nil {
			r.fail(g, "страж метки: %v", err)
			continue
		}
		if err := r.d.Flags.Open(g.cfg.UID, g.cfg.Name); err != nil {
			r.fail(g, "%v", err)
			continue
		}
		unit := userunit.UnitName(g.cfg.Name)
		if err := m.Start(r.ctx, unit); err != nil {
			if derr := r.d.Flags.Drop(g.cfg.UID, g.cfg.Name); derr != nil {
				r.logf("%v", derr)
			}
			r.fail(g, "запуск юнита %s: %v", unit, err)
			continue
		}
		g.active = true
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
		r.info("группа %s: %s", g.cfg.Name, w)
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

// wantMarks - правила меток групп, чей slice сейчас есть; quiet - не предупреждать об отсутствующем slice (группа ещё открывается).
func (r *run) wantMarks(groups []*group, loaded map[string]nftmark.LoadedRule, quiet bool) ([]nftmark.Group, map[string]uint64) {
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
			if !g.failed && !quiet {
				r.warnf("группа %s: slice не найден, правило метки не загружено: %v", name, err)
			}
			continue
		}
		ids[name] = id
		want = append(want, nftmark.Group{Name: name, Path: g.path, Mark: g.num.Mark})
	}
	return want, ids
}

// underlayFirst ставит исключение нового потока туннеля до маршрутов выхода: default через туннель без него возвращает пакеты самого туннеля в туннель.
func (r *run) underlayFirst(groups []*group) {
	var need []*group
	for _, g := range groups {
		if !g.failed && len(g.under) > 0 {
			need = append(need, g)
		}
	}
	if len(need) == 0 {
		return
	}
	loaded, have, err := r.d.NFT.Marks()
	if err != nil {
		r.warnf("правила меток: чтение: %v", err)
		r.failUnderlay(need, have)
		return
	}
	if !slices.ContainsFunc(need, func(g *group) bool { return !covered(g, have) }) {
		return
	}
	// Страж стоит, пока slice открывается: open ставит его вместе с r.underlay, а замена таблицы здесь его сняла бы.
	for name := range loaded {
		if strings.HasPrefix(name, nftmark.GuardPrefix) {
			return
		}
	}
	want, _ := r.wantMarks(groups, loaded, true)
	if len(want) == 0 {
		return
	}
	if r.setMarks(want) != nil {
		r.failUnderlay(need, have)
	}
}

func covered(g *group, have []nftmark.Underlay) bool {
	return !slices.ContainsFunc(g.under, func(u nftmark.Underlay) bool { return !slices.Contains(have, u) })
}

// failUnderlay снимает с обработки группы, чьих исключений нет среди загруженных: без исключения маршрут через выход не добавляется.
func (r *run) failUnderlay(need []*group, have []nftmark.Underlay) {
	for _, g := range need {
		if !covered(g, have) {
			r.fail(g, "исключение underlay %v не загружено, маршрут через выход не добавлен", g.under)
		}
	}
}

func (r *run) marks(groups []*group) bool {
	loaded, have, err := r.d.NFT.Marks()
	if err != nil {
		r.warnf("правила меток: чтение: %v", err)
		return false
	}
	want, ids := r.wantMarks(groups, loaded, false)
	if sameMarks(loaded, want, ids) && (len(want) == 0 || slices.Equal(have, r.underlay)) {
		return true
	}
	return r.setMarks(want) == nil
}

// setMarks заменяет таблицу меток правилами групп с исключениями underlay и записывает изменение.
func (r *run) setMarks(want []nftmark.Group) error {
	underlay := r.underlay
	if err := r.d.NFT.SetMarks(want, nil, underlay); err != nil {
		r.warnf("правила меток: %v", err)
		return err
	}
	names := make([]string, len(want))
	for i, w := range want {
		names[i] = w.Name
	}
	msg := fmt.Sprintf("правила меток обновлены: групп %d (%s)", len(want), strings.Join(names, ", "))
	if len(want) > 0 && len(underlay) > 0 {
		msg += fmt.Sprintf("; исключение underlay WireGuard: %v", underlay)
	}
	r.changed("%s", msg)
	return nil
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
		if len(r.appsLeft[name]) > 0 {
			r.warnf("группа %s: drop-in приложений не сняты - снятие группы отложено", name)
			continue
		}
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
		if r.appsLeft[name][o.UID] || !r.removeUnit(name, o) {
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
	// По uid, а не по логину: логин могли переименовать или отдать другому uid, дом с юнитом остался.
	u, err := r.d.LookupUID(o.UID)
	switch {
	case errors.Is(err, config.ErrNoUser):
		r.logf("группа %s: пользователя %s больше нет (uid %d): юнит %s снимать не с чего", name, o.User, o.UID, unit)
		return true
	case err != nil:
		r.warnf("группа %s: пользователь %s (uid %d): %v: юнит не снят", name, o.User, o.UID, err)
		return false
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
		r.warnf("группа %s: менеджер пользователя %s (uid %d): %v: юнит не снят", name, o.User, o.UID, merr)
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
		r.changed("группа %s: удалён юнит %s пользователя %s (uid %d)", name, unit, o.User, o.UID)
		if merr == nil {
			if err := m.Reload(r.ctx); err != nil {
				r.warnf("группа %s: перечитывание юнитов: %v", name, err)
			}
		}
	}
	return true
}
