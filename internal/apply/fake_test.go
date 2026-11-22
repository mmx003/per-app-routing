package apply

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"per-app-routing/internal/config"
	"per-app-routing/internal/desktop"
	"per-app-routing/internal/dropout"
	"per-app-routing/internal/marker"
	"per-app-routing/internal/nftmark"
	"per-app-routing/internal/nftmasq"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/route"
	"per-app-routing/internal/state"
	"per-app-routing/internal/userunit"
	"per-app-routing/internal/wgdev"
)

const (
	wlpIdx = 2
	vpnIdx = 3
)

// transientCall - запуск транзиентной службы: пользователь, имя и команда.
type transientCall struct {
	uid  uint32
	name string
	argv []string
}

// faultFS - дерево cgroup со сбоем чтения заданных путей.
type faultFS struct {
	fs.FS
	fail map[string]error
}

func (f faultFS) Open(name string) (fs.File, error) {
	if err := f.fail[name]; err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return f.FS.Open(name)
}

// fake - подставная система: помнит свои объекты и пишет журнал изменяющих вызовов.
type fake struct {
	log      []string
	rules    []netlink.Rule
	routes   map[int][]netlink.Route
	links    map[string]int
	exits    map[string]nm.Exit
	exitsErr error
	resolves int // сколько раз спрошены выходы: по нему считаются проходы восстановления
	running  map[uint32]bool
	status   map[string]userunit.Status
	units    map[string]bool
	foreign  map[string]bool
	ids      map[string]uint64
	nextID   uint64
	marks    map[string]nftmark.LoadedRule
	underlay []nftmark.Underlay
	wg       map[string]wgdev.Device // устройство WireGuard по имени; нет - устройство не WireGuard
	wgErr    error
	masq     []nftmasq.Entry
	users    map[string]config.User
	flags    map[string]bool // открытые флаги групп: uid/группа
	dials    map[uint32]int  // сколько раз открывали менеджер пользователя

	envFiles map[uint32][]byte // файл режима службы KDE по uid
	dropErr  map[string]error  // сбой по ключу uid/каталог: симлинк, чужой владелец
	dropins  map[string][]byte // файлы drop-in приложений: uid/каталог
	index    *desktop.Index    // что находит поиск ярлыков; nil - ничего
	scanErrs []error
	listed   map[uint32]int                  // сколько раз перечисляли drop-in пользователя
	scanEnvs [][]string                      // окружения, с которыми спрашивали поиск ярлыков
	envs     map[uint32][]string             // окружение менеджера пользователя
	t0       time.Time                       // старт менеджеров по умолчанию; часы фальшивой файловой системы идут от него
	clock    time.Time                       // время последней записи файла режима службы
	mgrStart map[uint32]time.Time            // старт менеджера пользователя, если не t0
	envMod   map[uint32]time.Time            // время изменения файла режима службы
	live     map[uint32][]userunit.UnitSlice // работающие юниты приложений менеджера пользователя

	cg        fstest.MapFS     // дерево cgroup: каталоги пользователей user@<uid>.service
	cgFail    map[string]error // путь дерева -> сбой Open
	transient []transientCall  // транзиентные службы, запущенные в менеджерах пользователей

	ruleAddErr error
	fail       map[string]error // сбой по имени операции: Reload, Enable, Disable, Start, RuleDel, RouteAdd, RouteDel, SetMarks, Remove
	dialErr    map[uint32]error
	dialHangs  map[uint32]bool // Dial молчит до конца срока контекста, если у контекста есть срок
	noV6       bool
	stateDir   string
	onRuleAdd  func()
}

func newFake() *fake {
	f := &fake{
		routes:    map[int][]netlink.Route{},
		links:     map[string]int{"lo": 1, "wlp": wlpIdx, "vpn": vpnIdx},
		fail:      map[string]error{},
		dialErr:   map[uint32]error{},
		dialHangs: map[uint32]bool{},
		cg:        fstest.MapFS{},
		cgFail:    map[string]error{},
		exits:     map[string]nm.Exit{"Office": {Active: true, Iface: "vpn"}, "Home": {Active: true, Iface: "wlp"}},
		running:   map[uint32]bool{1000: true, 1001: true},
		status:    map[string]userunit.Status{},
		units:     map[string]bool{},
		foreign:   map[string]bool{},
		ids:       map[string]uint64{},
		nextID:    100,
		marks:     map[string]nftmark.LoadedRule{},
		flags:     map[string]bool{},
		dials:     map[uint32]int{},
		dropins:   map[string][]byte{},
		envFiles:  map[uint32][]byte{},
		listed:    map[uint32]int{},
		dropErr:   map[string]error{},
		envs:      map[uint32][]string{},
		mgrStart:  map[uint32]time.Time{},
		envMod:    map[uint32]time.Time{},
		live:      map[uint32][]userunit.UnitSlice{},
		users: map[string]config.User{
			"alice": {UID: 1000, GID: 1000, Home: "/home/alice"},
			"bob":   {UID: 1001, GID: 1001, Home: "/home/bob"},
		},
	}
	f.routes[0] = mainRoutes()
	f.t0 = time.Unix(1_700_000_000, 0)
	f.clock = f.t0
	return f
}

func mainRoutes() []netlink.Route {
	_, v4, _ := net.ParseCIDR("0.0.0.0/0")
	_, v6, _ := net.ParseCIDR("::/0")
	_, lan, _ := net.ParseCIDR("10.2.0.0/24")
	_, lan6, _ := net.ParseCIDR("fd02::/64")
	gw := net.ParseIP
	return []netlink.Route{
		{Family: netlink.FAMILY_V4, LinkIndex: wlpIdx, Gw: gw("10.1.0.1"), Dst: v4, Priority: 600, Protocol: unix.RTPROT_DHCP, Type: unix.RTN_UNICAST},
		{Family: netlink.FAMILY_V4, LinkIndex: vpnIdx, Gw: gw("10.2.0.1"), Dst: v4, Priority: 50, Protocol: unix.RTPROT_STATIC, Type: unix.RTN_UNICAST},
		{Family: netlink.FAMILY_V6, LinkIndex: vpnIdx, Gw: gw("fd02::1"), Dst: v6, Priority: 50, Protocol: unix.RTPROT_STATIC, Type: unix.RTN_UNICAST},
		{Family: netlink.FAMILY_V4, LinkIndex: vpnIdx, Dst: lan, Scope: netlink.SCOPE_LINK, Protocol: unix.RTPROT_KERNEL, Type: unix.RTN_UNICAST},
		{Family: netlink.FAMILY_V6, LinkIndex: vpnIdx, Dst: lan6, Protocol: unix.RTPROT_KERNEL, Type: unix.RTN_UNICAST},
	}
}

// uk - ключ юнита и его состояния: у каждого пользователя свои файлы и менеджер.
func uk(uid uint32, name string) string { return fmt.Sprintf("%d/%s", uid, name) }

func (f *fake) logf(format string, a ...any) { f.log = append(f.log, fmt.Sprintf(format, a...)) }

// idx - номер первой записи журнала с этим префиксом, -1 если нет; last - последней.
func (f *fake) idx(prefix string) int {
	return slices.IndexFunc(f.log, func(s string) bool { return strings.HasPrefix(s, prefix) })
}

func (f *fake) last(prefix string) int {
	for i := len(f.log) - 1; i >= 0; i-- {
		if strings.HasPrefix(f.log[i], prefix) {
			return i
		}
	}
	return -1
}

func (f *fake) count(prefix string) int {
	n := 0
	for _, s := range f.log {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

func (f *fake) Resolve(_ context.Context, names []string) (map[string]nm.Exit, error) {
	f.resolves++
	if f.exitsErr != nil {
		return nil, f.exitsErr
	}
	out := map[string]nm.Exit{}
	for _, n := range names {
		out[n] = f.exits[n]
	}
	return out, nil
}

func (f *fake) Rules(family int) ([]netlink.Rule, error) {
	if f.noV6 && family == netlink.FAMILY_V6 {
		return nil, unix.EAFNOSUPPORT
	}
	var out []netlink.Rule
	for _, r := range f.rules {
		if r.Family == family {
			out = append(out, r)
		}
	}
	return out, nil
}

func kind(r netlink.Rule) string {
	if r.Type == unix.RTN_PROHIBIT || route.IsProhibit(r) {
		return "prohibit"
	}
	return fmt.Sprintf("lookup %d", r.Table)
}

func (f *fake) RuleAdd(r netlink.Rule) error {
	if f.onRuleAdd != nil {
		f.onRuleAdd()
	}
	if f.ruleAddErr != nil {
		return f.ruleAddErr
	}
	f.logf("RuleAdd %d prio=%d mark=%#x %s", r.Family, r.Priority, r.Mark, kind(r))
	f.rules = append(f.rules, r)
	return nil
}

func (f *fake) RuleDel(r netlink.Rule) error {
	if err := f.fail["RuleDel"]; err != nil {
		return err
	}
	i := slices.IndexFunc(f.rules, func(x netlink.Rule) bool {
		return x.Family == r.Family && x.Priority == r.Priority && x.Mark == r.Mark && kind(x) == kind(r)
	})
	if i < 0 {
		return unix.ENOENT
	}
	f.logf("RuleDel %d prio=%d mark=%#x %s", r.Family, r.Priority, r.Mark, kind(r))
	f.rules = slices.Delete(f.rules, i, i+1)
	return nil
}

func (f *fake) Routes(family, table int) ([]netlink.Route, error) {
	var out []netlink.Route
	for _, r := range f.routes[table] {
		if r.Family == family {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *fake) Tables(family int) (map[int]bool, error) {
	out := map[int]bool{}
	for t, rs := range f.routes {
		for _, r := range rs {
			if r.Family == family {
				out[t] = true
			}
		}
	}
	return out, nil
}

func (f *fake) RouteAdd(r netlink.Route) error {
	if err := f.fail["RouteAdd"]; err != nil {
		return err
	}
	f.logf("RouteAdd table=%d %v dev=%d", r.Table, r.Dst, r.LinkIndex)
	f.routes[r.Table] = append(f.routes[r.Table], r)
	return nil
}

func (f *fake) RouteDel(r netlink.Route) error {
	if err := f.fail["RouteDel"]; err != nil {
		return err
	}
	i := slices.IndexFunc(f.routes[r.Table], func(x netlink.Route) bool { return route.RouteKey(x) == route.RouteKey(r) })
	if i < 0 {
		return unix.ENOENT
	}
	f.logf("RouteDel table=%d %v dev=%d", r.Table, r.Dst, r.LinkIndex)
	f.routes[r.Table] = slices.Delete(f.routes[r.Table], i, i+1)
	return nil
}

var fakePeer = netip.MustParseAddrPort("198.51.100.1:51820")

// ports - порты исключений для журнала: тесты порядка смотрят на порт, адрес peer у всех fakePeer.
func ports(us []nftmark.Underlay) []uint16 {
	out := make([]uint16, len(us))
	for i, u := range us {
		out[i] = u.Port
	}
	return out
}

// setWG - устройство iface в ядре стало WireGuard с портом port и peer fakePeer.
func (f *fake) setWG(iface string, port uint16) {
	if f.wg == nil {
		f.wg = map[string]wgdev.Device{}
	}
	f.wg[iface] = wgdev.Device{Port: port, Peers: []netip.AddrPort{fakePeer}}
}

func (f *fake) WireGuard(iface string) (wgdev.Device, error) {
	if f.wgErr != nil {
		return wgdev.Device{}, f.wgErr
	}
	if d, ok := f.wg[iface]; ok {
		return d, nil
	}
	return wgdev.Device{}, fmt.Errorf("%s: %w", iface, wgdev.ErrNotWireGuard)
}

func (f *fake) LinkIndex(name string) (int, error) {
	if i, ok := f.links[name]; ok {
		return i, nil
	}
	return 0, fmt.Errorf("нет устройства %s", name)
}

func (f *fake) CgroupID(path string) (uint64, error) {
	if id, ok := f.ids[path]; ok {
		return id, nil
	}
	return 0, fmt.Errorf("cgroup %s: нет", path)
}

func (f *fake) Marks() (map[string]nftmark.LoadedRule, []nftmark.Underlay, error) {
	out := map[string]nftmark.LoadedRule{}
	for k, v := range f.marks {
		out[k] = v
	}
	return out, slices.Clone(f.underlay), nil
}

func (f *fake) SetMarks(groups []nftmark.Group, guards []nftmark.Guard, underlay []nftmark.Underlay) error {
	if err := f.fail["SetMarks"]; err != nil {
		return err
	}
	marks := map[string]nftmark.LoadedRule{}
	var names, gnames []string
	for _, g := range groups {
		id, err := f.CgroupID(g.Path)
		if err != nil {
			return err
		}
		marks[g.Name] = nftmark.LoadedRule{ID: id, Mark: g.Mark}
		names = append(names, g.Name)
	}
	for _, g := range guards {
		marks[nftmark.GuardPrefix+g.Name] = nftmark.LoadedRule{Mark: g.Mark}
		gnames = append(gnames, g.Name)
	}
	f.marks = marks
	f.underlay = nil
	under := ""
	if len(groups) > 0 || len(guards) > 0 {
		f.underlay = slices.Clone(underlay)
		if len(underlay) > 0 {
			under = fmt.Sprintf(" underlay=%v", ports(underlay))
		}
	}
	if len(gnames) > 0 {
		f.logf("SetMarks %s guard=%s%s", strings.Join(names, ","), strings.Join(gnames, ","), under)
		return nil
	}
	f.logf("SetMarks %s%s", strings.Join(names, ","), under)
	return nil
}

func (f *fake) Masq() ([]nftmasq.Entry, error) { return slices.Clone(f.masq), nil }

func masqNames(es []nftmasq.Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, fmt.Sprintf("%s/%#x/%s", e.Group, e.Mark, e.Iface))
	}
	sort.Strings(out)
	return out
}

func (f *fake) SyncMasq(want []nftmasq.Entry) (bool, error) {
	if slices.Equal(masqNames(want), masqNames(f.masq)) {
		return false, nil
	}
	f.masq = slices.Clone(want)
	f.logf("SyncMasq %s", strings.Join(masqNames(want), ","))
	return true, nil
}

type fakeMgr struct {
	f      *fake
	uid    uint32
	system bool
}

// key - ключ состояния юнита: у менеджера системы свой набор юнитов.
func (m *fakeMgr) key(unit string) string {
	if m.system {
		return "sys/" + unit
	}
	return uk(m.uid, unit)
}

// pfx - префикс записи журнала: операции менеджера системы отделены от операций менеджера пользователя.
func (m *fakeMgr) pfx() string {
	if m.system {
		return "Sys"
	}
	return ""
}

// fakeSystem - менеджер systemd системы.
type fakeSystem struct{ f *fake }

func (s fakeSystem) Dial(context.Context) (Manager, error) {
	if err := s.f.fail["DialSystem"]; err != nil {
		return nil, err
	}
	return &fakeMgr{f: s.f, system: true}, nil
}

// fakeFlags - флаги открытых групп: Start без флага не проходит, как AssertPathExists в юните.
type fakeFlags struct{ f *fake }

func (l fakeFlags) Open(uid uint32, group string) error {
	if err := l.f.fail["FlagOpen"]; err != nil {
		return err
	}
	l.f.logf("FlagOpen %s uid=%d", group, uid)
	l.f.flags[uk(uid, group)] = true
	return nil
}

func (l fakeFlags) Drop(uid uint32, group string) error {
	l.f.logf("FlagDrop %s uid=%d", group, uid)
	delete(l.f.flags, uk(uid, group))
	return nil
}

func (l fakeFlags) Close(uid uint32) error {
	if err := l.f.fail["FlagClose"]; err != nil {
		return err
	}
	l.f.logf("FlagClose uid=%d", uid)
	for k := range l.f.flags {
		if strings.HasPrefix(k, fmt.Sprintf("%d/", uid)) {
			delete(l.f.flags, k)
		}
	}
	return nil
}

func (f *fake) Dial(ctx context.Context, uid uint32) (Manager, error) {
	f.dials[uid]++
	if _, limited := ctx.Deadline(); limited && f.dialHangs[uid] {
		<-ctx.Done()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.dialErr[uid]; err != nil {
		return nil, err
	}
	if !f.running[uid] {
		return nil, userunit.ErrNotRunning
	}
	return &fakeMgr{f: f, uid: uid}, nil
}

func (m *fakeMgr) Close() {}

func (m *fakeMgr) RunTransient(_ context.Context, name, _ string, argv []string) error {
	if err := m.f.fail["RunTransient"]; err != nil {
		return err
	}
	m.f.logf("RunTransient %d %s", m.uid, name)
	m.f.transient = append(m.f.transient, transientCall{uid: m.uid, name: name, argv: slices.Clone(argv)})
	return nil
}

// cgroupUnit кладёт в дерево cgroup пользователя юнит или slice по пути от user@<uid>.service (app.slice/app-x-1.scope).
func (f *fake) cgroupUnit(uid uint32, rel string) {
	f.cg[dropout.CgroupDir(uid)+"/"+rel] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
}

// cgroupLogin - менеджер пользователя в дереве cgroup есть, юнитов пока нет.
func (f *fake) cgroupLogin(uid uint32) {
	f.cg[dropout.CgroupDir(uid)] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
}

// cgroupStop убирает юнит или slice из дерева.
func (f *fake) cgroupStop(uid uint32, rel string) { delete(f.cg, dropout.CgroupDir(uid)+"/"+rel) }

func (m *fakeMgr) Environment(context.Context) ([]string, error) {
	if err := m.f.fail["Environment"]; err != nil {
		return nil, err
	}
	m.f.logf("Environment %d", m.uid)
	return m.f.envs[m.uid], nil
}

func (m *fakeMgr) Units(_ context.Context, prefixes []userunit.UnitPrefix) ([]userunit.UnitSlice, error) {
	if err := m.f.fail["Units"]; err != nil {
		return nil, err
	}
	m.f.logf("Units %d", m.uid)
	var out []userunit.UnitSlice
	for _, u := range m.f.live[m.uid] {
		for _, p := range prefixes {
			if strings.HasPrefix(u.Name, p.Prefix) && strings.HasSuffix(u.Name, "."+p.Type) {
				u.Prefix = p
				out = append(out, u)
				break
			}
		}
	}
	return out, nil
}

// fakeDropIns - файлы drop-in приложений в памяти; журнал изменяющих вызовов.
type fakeDropIns struct{ f *fake }

func dk(uid uint32, dir string) string { return fmt.Sprintf("%d/%s", uid, dir) }

func (d fakeDropIns) List(_ string, uid uint32) ([]userunit.DropIn, error) {
	d.f.listed[uid]++
	if err := d.f.fail["ListDropIns"]; err != nil {
		return nil, err
	}
	var out []userunit.DropIn
	for _, k := range slices.Sorted(maps.Keys(d.f.dropins)) {
		if dir, ok := strings.CutPrefix(k, fmt.Sprintf("%d/", uid)); ok {
			data := d.f.dropins[k]
			out = append(out, userunit.DropIn{Dir: dir, Data: data, Own: marker.IsOwn(data), Err: d.f.dropErr[k]})
		}
	}
	return out, nil
}

func (d fakeDropIns) Write(_ string, uid, _ uint32, dir string, data []byte) (bool, error) {
	if err := d.f.fail["WriteDropIn"]; err != nil {
		return false, err
	}
	k := dk(uid, dir)
	if err := d.f.dropErr[k]; err != nil {
		return false, err
	}
	if cur, ok := d.f.dropins[k]; ok {
		if bytes.Equal(cur, data) {
			return false, nil
		}
		if !marker.IsOwn(cur) {
			return false, userunit.ErrForeign
		}
	}
	d.f.dropins[k] = data
	d.f.logf("WriteDropIn uid=%d %s", uid, dir)
	return true, nil
}

func (d fakeDropIns) Remove(_ string, uid uint32, dir string) (bool, error) {
	if err := d.f.fail["RemoveDropIn"]; err != nil {
		return false, err
	}
	k := dk(uid, dir)
	cur, ok := d.f.dropins[k]
	if !ok {
		return false, nil
	}
	if !marker.IsOwn(cur) {
		return false, userunit.ErrForeign
	}
	delete(d.f.dropins, k)
	d.f.logf("RemoveDropIn uid=%d %s", uid, dir)
	return true, nil
}

// fakeEnvFiles - файл режима службы KDE пользователя в памяти.
type fakeEnvFiles struct{ f *fake }

func (e fakeEnvFiles) Write(_ string, uid, _ uint32, data []byte) (bool, error) {
	if err := e.f.fail["WriteEnvFile"]; err != nil {
		return false, err
	}
	if cur, ok := e.f.envFiles[uid]; ok {
		if bytes.Equal(cur, data) {
			return false, nil
		}
		if !marker.IsOwn(cur) {
			return false, userunit.ErrForeign
		}
	}
	e.f.envFiles[uid] = data
	e.f.clock = e.f.clock.Add(time.Minute)
	e.f.envMod[uid] = e.f.clock
	e.f.logf("WriteEnvFile uid=%d", uid)
	return true, nil
}

func (e fakeEnvFiles) ModTime(_ string, uid uint32) (time.Time, error) {
	if err := e.f.fail["ModTime"]; err != nil {
		return time.Time{}, err
	}
	if _, ok := e.f.envFiles[uid]; !ok {
		return time.Time{}, os.ErrNotExist
	}
	return e.f.envMod[uid], nil
}

// relogin - менеджер пользователя перезапущен после последней записи файла режима службы (новый вход).
func (f *fake) relogin(uid uint32) {
	f.mgrStart[uid] = f.clock.Add(time.Second)
	f.envs[uid] = append(slices.DeleteFunc(slices.Clone(f.envs[uid]), func(s string) bool { return s == kdeService }), kdeService)
}

func (e fakeEnvFiles) Remove(_ string, uid uint32) (bool, error) {
	if err := e.f.fail["RemoveEnvFile"]; err != nil {
		return false, err
	}
	cur, ok := e.f.envFiles[uid]
	if !ok {
		return false, nil
	}
	if !marker.IsOwn(cur) {
		return false, userunit.ErrForeign
	}
	delete(e.f.envFiles, uid)
	e.f.logf("RemoveEnvFile uid=%d", uid)
	return true, nil
}

// fakeDesktops - поиск ярлыков: готовый индекс и окружение, с которым спросили.
type fakeDesktops struct{ f *fake }

func (d fakeDesktops) Scan(_ string, uid uint32, env []string) (*desktop.Index, []error) {
	d.f.scanEnvs = append(d.f.scanEnvs, env)
	d.f.logf("Scan %d", uid)
	if d.f.index == nil {
		return desktop.IndexOf(nil, nil), d.f.scanErrs
	}
	return d.f.index, d.f.scanErrs
}

func (m *fakeMgr) Reload(context.Context) error {
	if err := m.f.fail["Reload"]; err != nil {
		return err
	}
	if m.system {
		m.f.logf("ReloadSystem")
		return nil
	}
	m.f.logf("Reload %d", m.uid)
	// daemon-reload перечитывает environment.d в окружение менеджера, сеанс пользователя от этого не меняется.
	if cur, ok := m.f.envFiles[m.uid]; ok && marker.IsOwn(cur) && !slices.Contains(m.f.envs[m.uid], kdeService) {
		m.f.envs[m.uid] = append(slices.Clone(m.f.envs[m.uid]), kdeService)
	}
	return nil
}

func (m *fakeMgr) StartTime(context.Context) (time.Time, error) {
	if err := m.f.fail["StartTime"]; err != nil {
		return time.Time{}, err
	}
	if s, ok := m.f.mgrStart[m.uid]; ok {
		return s, nil
	}
	return m.f.t0, nil
}

func (m *fakeMgr) Status(_ context.Context, unit string) (userunit.Status, error) {
	return m.f.status[m.key(unit)], nil
}

func (m *fakeMgr) Stop(_ context.Context, unit string) error {
	if err := m.f.fail["Stop"]; err != nil {
		return err
	}
	m.f.logf("%sStop %s", m.pfx(), unit)
	s := m.f.status[m.key(unit)]
	s.Active = false
	m.f.status[m.key(unit)] = s
	return nil
}

func (m *fakeMgr) Enqueue(_ context.Context, unit string) error {
	if err := m.f.fail["Enqueue"]; err != nil {
		return err
	}
	m.f.logf("%sEnqueue %s", m.pfx(), unit)
	return nil
}

func (m *fakeMgr) Enable(ctx context.Context, unit string) error {
	if err := m.f.fail["Enable"]; err != nil {
		return err
	}
	m.f.logf("%sEnable %s", m.pfx(), unit)
	s := m.f.status[m.key(unit)]
	s.Enabled = true
	m.f.status[m.key(unit)] = s
	return m.Reload(ctx)
}

// Disable отвечает, как systemd 255: юнит без файла - ошибка "does not exist".
func (m *fakeMgr) Disable(_ context.Context, unit string) error {
	if err := m.f.fail["Disable"]; err != nil {
		return err
	}
	if !m.system && !m.f.units[uk(m.uid, strings.TrimSuffix(unit, ".slice"))] {
		return fmt.Errorf("Unit file %s does not exist.", unit)
	}
	m.f.logf("%sDisable %s", m.pfx(), unit)
	s := m.f.status[m.key(unit)]
	s.Enabled = false
	m.f.status[m.key(unit)] = s
	return nil
}

func (m *fakeMgr) Start(_ context.Context, unit string) error {
	if err := m.f.fail["Start"]; err != nil {
		return err
	}
	name := strings.TrimSuffix(unit, ".slice")
	if !m.system && !m.f.flags[uk(m.uid, name)] {
		return fmt.Errorf("unit %s: assertion failed: флаг группы не открыт", unit)
	}
	m.f.logf("%sStart %s", m.pfx(), unit)
	s := m.f.status[m.key(unit)]
	s.Active = true
	m.f.status[m.key(unit)] = s
	if m.system {
		return nil
	}
	path := SlicePath(config.Group{UID: m.uid, Name: strings.TrimSuffix(unit, ".slice")})
	if _, ok := m.f.ids[path]; !ok {
		m.f.nextID++
		m.f.ids[path] = m.f.nextID
	}
	return nil
}

func (f *fake) Write(_ string, uid, _ uint32, group string) (bool, error) {
	if f.foreign[uk(uid, group)] {
		return false, userunit.ErrForeign
	}
	if f.units[uk(uid, group)] {
		return false, nil
	}
	f.units[uk(uid, group)] = true
	f.logf("WriteUnit %s uid=%d", group, uid)
	return true, nil
}

func (f *fake) Check(_ string, uid uint32, group string) (bool, error) {
	if f.foreign[uk(uid, group)] {
		return false, userunit.ErrForeign
	}
	return f.units[uk(uid, group)], nil
}

// Remove снимает файл и ссылку (она же Enabled юнита): по ссылке без файла тоже есть что снять.
func (f *fake) Remove(_ string, uid uint32, group string) (bool, error) {
	if err := f.fail["Remove"]; err != nil {
		return false, err
	}
	if f.foreign[uk(uid, group)] {
		return false, userunit.ErrForeign
	}
	key, unit := uk(uid, group), group+".slice"
	s := f.status[uk(uid, unit)]
	if !f.units[key] && !s.Enabled {
		return false, nil
	}
	delete(f.units, key)
	s.Enabled = false
	f.status[uk(uid, unit)] = s
	f.logf("RemoveUnit %s uid=%d", group, uid)
	return true, nil
}

type env struct {
	t      *testing.T
	f      *fake
	paths  Paths
	stdout bytes.Buffer
	stderr bytes.Buffer
	euid   int
	tweak  func(*Deps)

	exe      string
	exeErr   error
	trustErr error
}

func newEnv(t *testing.T, cfg string) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{t: t, f: newFake(), euid: 0}
	e.exe = "/usr/local/bin/pa"
	e.paths = Paths{
		Config: filepath.Join(dir, "config.yaml"), StateDir: filepath.Join(dir, "state"), RtTablesRoot: filepath.Join(dir, "root"),
		SystemDir: filepath.Join(dir, "system"), DispatcherDir: filepath.Join(dir, "dispatcher.d"), RunDir: filepath.Join(dir, "run"),
	}
	if err := os.MkdirAll(e.paths.DispatcherDir, 0o755); err != nil { // #nosec G301 -- временный каталог теста
		t.Fatal(err)
	}
	e.f.stateDir = e.paths.StateDir
	e.setConfig(cfg)
	return e
}

func (e *env) setRtTables(body string) {
	e.t.Helper()
	dir := filepath.Join(e.paths.RtTablesRoot, "etc/iproute2")
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- временный каталог теста
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rt_tables"), []byte(body), 0o644); err != nil { // #nosec G306 -- временный каталог теста
		e.t.Fatal(err)
	}
}

func (e *env) setConfig(body string) {
	e.t.Helper()
	if err := os.WriteFile(e.paths.Config, []byte(body), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) deps() Deps {
	d := Deps{
		Euid:      e.euid,
		OwnerUID:  uint32(os.Geteuid()), // #nosec G115 -- uid процесса неотрицателен
		Lookup:    func(name string) (config.User, error) { return e.lookup(name) },
		LookupUID: func(uid uint32) (config.User, error) { return e.lookupUID(uid) },
		Exits:     e.f,
		Net:       e.f,
		WireGuard: e.f.WireGuard,
		NFT:       e.f,
		Managers:  e.f,
		Units:     e.f,
		DropIns:   fakeDropIns{e.f},
		EnvFiles:  fakeEnvFiles{e.f},
		Desktops:  fakeDesktops{e.f},
		Cgroup:    faultFS{FS: e.f.cg, fail: e.f.cgFail},
		SlicePath: SlicePath,
		Flags:     fakeFlags{e.f},
		System:    fakeSystem{e.f},
		Exe:       func() (string, error) { return e.exe, e.exeErr },
		TrustPath: func(string) error { return e.trustErr },
		LockWait:  func(ctx context.Context, dir string) (func(), error) { return state.LockWait(ctx, dir, time.Second) },
		Stdout:    &e.stdout,
		Stderr:    &e.stderr,
	}
	if e.tweak != nil {
		e.tweak(&d)
	}
	return d
}

func (e *env) lookup(name string) (config.User, error) {
	if u, ok := e.f.users[name]; ok {
		return u, nil
	}
	return config.User{}, fmt.Errorf("%w: %s", config.ErrNoUser, name)
}

func (e *env) lookupUID(uid uint32) (config.User, error) {
	for _, u := range e.f.users {
		if u.UID == uid {
			return u, nil
		}
	}
	return config.User{}, fmt.Errorf("%w: uid %d", config.ErrNoUser, uid)
}

// run запускает Run с чистыми буферами вывода и журналом.
func (e *env) run() int {
	e.t.Helper()
	e.stdout.Reset()
	e.stderr.Reset()
	e.f.log = nil
	return Run(context.Background(), e.deps(), e.paths, Mode{})
}

// restore запускает режим восстановления с чистыми буферами вывода и журналом.
func (e *env) restore(uid *uint32) int {
	e.t.Helper()
	e.stdout.Reset()
	e.stderr.Reset()
	e.f.log = nil
	return Restore(context.Background(), e.deps(), e.paths, Mode{UID: uid})
}

func (e *env) state() string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.paths.StateDir, "state.json")) // #nosec G304 -- путь во временном каталоге теста
	if err != nil {
		return ""
	}
	return string(b)
}
