package apply

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"

	"per-app-routing/internal/config"
	"per-app-routing/internal/nftmark"
	"per-app-routing/internal/nftmasq"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/route"
	"per-app-routing/internal/userunit"
)

const (
	wlpIdx = 2
	vpnIdx = 3
)

// fake - подставная система: помнит свои объекты и пишет журнал изменяющих вызовов.
type fake struct {
	log      []string
	rules    []netlink.Rule
	routes   map[int][]netlink.Route
	links    map[string]int
	exits    map[string]nm.Exit
	exitsErr error
	running  map[uint32]bool
	status   map[string]userunit.Status
	units    map[string]bool
	foreign  map[string]bool
	ids      map[string]uint64
	nextID   uint64
	marks    map[string]nftmark.LoadedRule
	masq     []nftmasq.Entry
	users    map[string]config.User

	ruleAddErr error
	stateDir   string
	onRuleAdd  func()
}

func newFake() *fake {
	f := &fake{
		routes:  map[int][]netlink.Route{},
		links:   map[string]int{"lo": 1, "wlp": wlpIdx, "vpn": vpnIdx},
		exits:   map[string]nm.Exit{"Office": {Active: true, Iface: "vpn"}, "Home": {Active: true, Iface: "wlp"}},
		running: map[uint32]bool{1000: true, 1001: true},
		status:  map[string]userunit.Status{},
		units:   map[string]bool{},
		foreign: map[string]bool{},
		ids:     map[string]uint64{},
		nextID:  100,
		marks:   map[string]nftmark.LoadedRule{},
		users: map[string]config.User{
			"alice": {UID: 1000, GID: 1000, Home: "/home/alice"},
			"bob":   {UID: 1001, GID: 1001, Home: "/home/bob"},
		},
	}
	f.routes[0] = mainRoutes()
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
	f.logf("RouteAdd table=%d %v dev=%d", r.Table, r.Dst, r.LinkIndex)
	f.routes[r.Table] = append(f.routes[r.Table], r)
	return nil
}

func (f *fake) RouteDel(r netlink.Route) error {
	i := slices.IndexFunc(f.routes[r.Table], func(x netlink.Route) bool { return route.RouteKey(x) == route.RouteKey(r) })
	if i < 0 {
		return unix.ENOENT
	}
	f.logf("RouteDel table=%d %v dev=%d", r.Table, r.Dst, r.LinkIndex)
	f.routes[r.Table] = slices.Delete(f.routes[r.Table], i, i+1)
	return nil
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

func (f *fake) Marks() (map[string]nftmark.LoadedRule, error) {
	out := map[string]nftmark.LoadedRule{}
	for k, v := range f.marks {
		out[k] = v
	}
	return out, nil
}

func (f *fake) SetMarks(groups []nftmark.Group) error {
	marks := map[string]nftmark.LoadedRule{}
	var names []string
	for _, g := range groups {
		id, err := f.CgroupID(g.Path)
		if err != nil {
			return err
		}
		marks[g.Name] = nftmark.LoadedRule{ID: id, Mark: g.Mark}
		names = append(names, g.Name)
	}
	f.marks = marks
	f.logf("SetMarks %s", strings.Join(names, ","))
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
	f   *fake
	uid uint32
}

func (f *fake) Dial(_ context.Context, uid uint32) (Manager, error) {
	if !f.running[uid] {
		return nil, userunit.ErrNotRunning
	}
	return &fakeMgr{f: f, uid: uid}, nil
}

func (m *fakeMgr) Close() {}

func (m *fakeMgr) Reload(context.Context) error {
	m.f.logf("Reload %d", m.uid)
	return nil
}

func (m *fakeMgr) Status(_ context.Context, unit string) (userunit.Status, error) {
	return m.f.status[unit], nil
}

func (m *fakeMgr) Enable(_ context.Context, unit string) error {
	m.f.logf("Enable %s", unit)
	s := m.f.status[unit]
	s.Enabled = true
	m.f.status[unit] = s
	return nil
}

func (m *fakeMgr) Disable(_ context.Context, unit string) error {
	m.f.logf("Disable %s", unit)
	s := m.f.status[unit]
	s.Enabled = false
	m.f.status[unit] = s
	return nil
}

func (m *fakeMgr) Start(_ context.Context, unit string) error {
	m.f.logf("Start %s", unit)
	s := m.f.status[unit]
	s.Active = true
	m.f.status[unit] = s
	path := SlicePath(config.Group{UID: m.uid, Name: strings.TrimSuffix(unit, ".slice")})
	if _, ok := m.f.ids[path]; !ok {
		m.f.nextID++
		m.f.ids[path] = m.f.nextID
	}
	return nil
}

func (f *fake) Write(_ string, _, _ uint32, group string) (bool, error) {
	if f.foreign[group] {
		return false, userunit.ErrForeign
	}
	if f.units[group] {
		return false, nil
	}
	f.units[group] = true
	f.logf("WriteUnit %s", group)
	return true, nil
}

func (f *fake) Remove(_ string, _ uint32, group string) (bool, error) {
	if f.foreign[group] {
		return false, userunit.ErrForeign
	}
	if !f.units[group] {
		return false, nil
	}
	delete(f.units, group)
	f.logf("RemoveUnit %s", group)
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
}

func newEnv(t *testing.T, cfg string) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{t: t, f: newFake(), euid: 0}
	e.paths = Paths{Config: filepath.Join(dir, "config.yaml"), StateDir: filepath.Join(dir, "state"), RtTablesRoot: filepath.Join(dir, "root")}
	e.f.stateDir = e.paths.StateDir
	e.setConfig(cfg)
	return e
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
		Exits:     e.f,
		Net:       e.f,
		NFT:       e.f,
		Managers:  e.f,
		Units:     e.f,
		SlicePath: SlicePath,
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
	return config.User{}, fmt.Errorf("пользователь %s не найден", name)
}

// run запускает Run с чистыми буферами вывода и журналом.
func (e *env) run() int {
	e.t.Helper()
	e.stdout.Reset()
	e.stderr.Reset()
	e.f.log = nil
	return Run(context.Background(), e.deps(), e.paths)
}

func (e *env) state() string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.paths.StateDir, "state.json")) // #nosec G304 -- путь во временном каталоге теста
	if err != nil {
		return ""
	}
	return string(b)
}
