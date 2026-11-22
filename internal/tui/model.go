package tui

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/config"
	"per-app-routing/internal/desktop"
	"per-app-routing/internal/draft"
	"per-app-routing/internal/dropout"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/userunit"
)

// Минимальный размер окна.
const (
	minW = 80
	minH = 24
)

type hint struct{ key, label string }

// screen - экран: подсказки клавиш, кадр (строки и строка курсора для прокрутки) и обработка клавиши.
type screen interface {
	keys() []hint
	view(m *model) (lines []string, cur int)
	key(m *model, k tea.KeyPressMsg, kn string) tea.Cmd
}

type procCount struct {
	n   int
	cut bool
	err error
}

type model struct {
	d  Deps
	dr *draft.Draft

	w, h  int
	stack []screen
	info  string
	// отказ проверки черновика перед применением (строки), пока он не исправлен
	rejected []string
	lastCode int

	profiles []nm.Profile
	nmErr    error
	nmDone   bool

	idx      *desktop.Index
	apps     []appItem
	scanErrs []error
	scanDone bool

	procs    map[string]procCount
	procList map[string]procListMsg
	running  []userunit.Outside
	runErr   error
	runDone  bool
	drops    dropout.UserSearch
	dropDone bool

	inFlight int
	pending  ApplyExec
	sent     []byte
	sentSum  string
}

type (
	refreshMsg   struct{}
	interruptMsg struct{}
	profilesMsg  struct {
		p   []nm.Profile
		err error
	}
	scanMsg struct {
		idx  *desktop.Index
		errs []error
	}
	procsMsg   map[string]procCount
	runningMsg struct {
		list []userunit.Outside
		err  error
	}
	dropMsg     dropout.UserSearch
	procListMsg struct {
		group string
		items []string
		more  int
		cut   bool
		err   error
		ok    bool
	}
	appliedMsg struct {
		code int
		err  error
	}
)

func newModel(d Deps, dr *draft.Draft) *model {
	m := &model{d: d, dr: dr, procs: map[string]procCount{}, procList: map[string]procListMsg{}}
	m.stack = []screen{&mainScreen{}}
	return m
}

func (m *model) top() screen   { return m.stack[len(m.stack)-1] }
func (m *model) push(s screen) { m.stack = append(m.stack, s) }
func (m *model) pop() {
	if len(m.stack) > 1 {
		m.stack = m.stack[:len(m.stack)-1]
	}
}
func (m *model) popToMain() { m.stack = m.stack[:1] }

func (m *model) small() bool { return m.w > 0 && (m.w < minW || m.h < minH) }

// Init запускает чтение данных и тик обновления: первый кадр данных не ждёт.
func (m *model) Init() tea.Cmd { return tea.Batch(m.refresh(true), m.tick()) }

func (m *model) tick() tea.Cmd {
	d := m.d.Tick
	if d <= 0 {
		d = 2 * time.Second
	}
	return tea.Tick(d, func(time.Time) tea.Msg { return refreshMsg{} })
}

func keyName(k tea.KeyPressMsg) string {
	s := k.String()
	if s == " " {
		return "space"
	}
	return s
}

// Update - единственная точка изменения модели.
func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
	case tea.KeyPressMsg:
		return m, m.handleKey(msg)
	case interruptMsg:
		return m, m.requestQuit()
	case refreshMsg:
		if m.inFlight > 0 {
			return m, m.tick()
		}
		return m, tea.Batch(m.refresh(false), m.tick())
	case profilesMsg:
		m.inFlight--
		m.profiles, m.nmErr, m.nmDone = msg.p, msg.err, true
	case scanMsg:
		m.inFlight--
		m.idx, m.scanErrs, m.scanDone = msg.idx, msg.errs, true
		m.apps = buildApps(msg.idx)
	case procsMsg:
		m.inFlight--
		m.procs = msg
	case runningMsg:
		m.inFlight--
		m.running, m.runErr, m.runDone = msg.list, msg.err, true
	case dropMsg:
		m.inFlight--
		m.drops, m.dropDone = dropout.UserSearch(msg), true
	case procListMsg:
		m.inFlight--
		m.procList[msg.group] = msg
	case appliedMsg:
		return m, m.applied(msg)
	}
	return m, nil
}

func (m *model) handleKey(k tea.KeyPressMsg) tea.Cmd {
	kn := keyName(k)
	if kn == "ctrl+c" {
		return m.requestQuit()
	}
	if m.small() {
		// Вопрос (выход, удаление) отвечается и в малом окне: он уже на экране в кадре просьбы.
		if _, ok := m.top().(*confirmScreen); ok {
			return m.top().key(m, k, kn)
		}
		if kn == "q" {
			return m.requestQuit()
		}
		return nil
	}
	return m.top().key(m, k, kn)
}

// requestQuit: чистый черновик - выход сразу, иначе подтверждение.
func (m *model) requestQuit() tea.Cmd {
	if !m.dr.Dirty() {
		return tea.Quit
	}
	if _, ok := m.top().(*confirmScreen); ok {
		return nil
	}
	m.push(&confirmScreen{text: []string{"Черновик не применён и будет потерян. Выйти?"}, yes: func(*model) tea.Cmd { return tea.Quit }})
	return nil
}

// refresh читает данные фоновыми командами: каждая отдаёт своё сообщение, inFlight считает неотданные; scan - ещё и ярлыки.
func (m *model) refresh(scan bool) tea.Cmd {
	var cmds []tea.Cmd
	add := func(c tea.Cmd) {
		m.inFlight++
		cmds = append(cmds, c)
	}
	d := m.d
	if d.Profiles != nil {
		add(func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			p, err := d.Profiles(ctx)
			return profilesMsg{p, err}
		})
	}
	if scan && d.Scan != nil {
		add(func() tea.Msg {
			idx, errs := d.Scan()
			return scanMsg{idx, errs}
		})
	}
	names := m.groupNames()
	if d.Cgroup != nil {
		uid := d.UID
		add(func() tea.Msg { return procsMsg(countProcs(d.Cgroup, uid, names)) })
	}
	if d.Running != nil {
		want := m.plan().Want
		add(func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			l, err := d.Running(ctx, want)
			return runningMsg{l, err}
		})
	}
	if d.Cgroup != nil && d.ListDropIns != nil {
		uid, applied := d.UID, fileNames(m.dr)
		add(func() tea.Msg { return dropMsg(dropout.SearchUser(d.Cgroup, uid, applied, d.ListDropIns)) })
	}
	if g, ok := m.top().(*groupScreen); ok && d.Cgroup != nil && d.Proc != nil {
		name, uid := g.name, d.UID
		add(func() tea.Msg { return listProcs(d.Cgroup, d.Proc, uid, name) })
	}
	return tea.Batch(cmds...)
}

func (m *model) groupNames() []string {
	var out []string
	for _, g := range m.dr.Own() {
		out = append(out, g.Name)
	}
	for _, n := range fileNames(m.dr) {
		if _, ok := m.dr.Get(n); !ok {
			out = append(out, n)
		}
	}
	return out
}

func fileNames(dr *draft.Draft) []string {
	var out []string
	for _, g := range dr.FileOwn() {
		out = append(out, g.Name)
	}
	return out
}

func groupApps(gs []draft.Group) []appbind.GroupApps {
	out := make([]appbind.GroupApps, len(gs))
	for i, g := range gs {
		out[i] = appbind.GroupApps{Name: g.Name, Apps: g.Apps, Prefixes: g.Prefixes}
	}
	return out
}

// plan - набор drop-in своих групп черновика по индексу ярлыков.
func (m *model) plan() appbind.Plan {
	return appbind.ComputeScanned(groupApps(m.dr.Own()), m.idx, m.scanned())
}

func (m *model) scanned() bool { return m.scanDone && len(m.scanErrs) == 0 }

// missingApps - id группы, чьих ярлыков нет в каталогах XDG; при неудавшемся скане - ничего.
func (m *model) missingApps(g draft.Group) []string {
	if !m.scanned() {
		return nil
	}
	var out []string
	for _, id := range g.Apps {
		if _, ok := m.idx.Apps[id]; !ok {
			out = append(out, id)
		}
	}
	return out
}

// startApply: проверка бинарника и один процесс sudo; терминал уступается на время его работы.
func (m *model) startApply() tea.Cmd {
	exe, err := m.d.Exe()
	if err == nil {
		err = m.d.CheckExe(exe)
	}
	if err != nil {
		m.popToMain()
		m.info = "бинарник удалён или заменён после запуска: перезапустите pa"
		return nil
	}
	data, rerr := m.dr.Render()
	if rerr != nil {
		m.popToMain()
		m.info = "черновик не записывается: " + rerr.Error()
		return nil
	}
	ex := m.d.NewExec([]string{sudoPath, exe, "apply", "--from-stdin", "--expect", m.dr.Expect()}, data)
	m.pending, m.sent, m.sentSum = ex, data, m.dr.Expect()
	m.popToMain()
	return tea.Exec(ex, func(err error) tea.Msg { return appliedMsg{code: ex.Code(), err: err} })
}

// applied судит исход по файлу, а не по выводу: код sudo и код apply неразличимы.
func (m *model) applied(msg appliedMsg) tea.Cmd {
	m.popToMain()
	if msg.err != nil {
		m.info = "sudo не запустился: " + msg.err.Error()
		return m.refresh(true)
	}
	data, exists, err := m.d.ReadConfig()
	if err != nil {
		m.info = "конфиг после применения не прочитан: " + err.Error()
		return nil
	}
	switch {
	case exists && bytes.Equal(data, m.sent):
		if errs := m.dr.Rebase(data, exists); errs != nil {
			m.info = "конфиг после применения не разобран: " + errs[0].Error()
			return nil
		}
		m.lastCode = msg.code
		m.info = fmt.Sprintf("применено (код %d)", msg.code)
		if msg.code != 0 {
			// файл мог совпасть с черновиком и до запуска: тогда код - возможно отказ sudo
			m.info = fmt.Sprintf("файл равен черновику, код %d: код apply или отказ sudo, см. вывод", msg.code)
		}
	case config.Sum(data, exists) != m.sentSum:
		if errs := m.dr.Rebase(data, exists); errs != nil {
			m.info = "конфиг изменён после чтения и не разобран: " + errs[0].Error()
			return nil
		}
		m.info = "конфиг изменён после чтения: черновик перенесён на новый файл, проверьте «что изменится»"
	case msg.code == 1:
		m.info = "sudo отказал или apply не применил (код 1), см. вывод выше"
	case msg.code == 3:
		m.info = "конфиг не принят (код 3), см. вывод выше"
	default:
		m.info = fmt.Sprintf("apply завершился с кодом %d", msg.code)
	}
	return m.refresh(true)
}

// View рисует кадр: экран, до последней строки, и подсказки клавиш в последней.
func (m *model) View() tea.View {
	v := tea.NewView(m.frame())
	v.AltScreen = true
	return v
}

func (m *model) avail() int {
	if m.h < 2 {
		return 1
	}
	return m.h - 1
}

func (m *model) frame() string {
	if m.w == 0 {
		return "загрузка…"
	}
	if m.small() {
		lines := []string{fmt.Sprintf("Увеличьте окно: нужно не меньше %d×%d, сейчас %d×%d", minW, minH, m.w, m.h)}
		keys := []hint{{"q", "выход"}}
		if c, ok := m.top().(*confirmScreen); ok {
			body, _ := c.view(m)
			lines, keys = append(append(lines, ""), body...), c.keys()
		}
		return m.compose(lines, -1, keys)
	}
	lines, cur := m.top().view(m)
	return m.compose(lines, cur, m.top().keys())
}

// compose - кадр: окно высотой avail вокруг курсора (cur за концом списка зажимается), строки по ширине, подсказки последней строкой.
func (m *model) compose(lines []string, cur int, keys []hint) string {
	n := m.avail()
	if len(lines) > n {
		start := 0
		if cur >= n {
			start = min(cur-n+1, len(lines)-n)
		}
		lines = lines[start : start+n]
	}
	for i, l := range lines {
		lines[i] = ansi.Truncate(l, m.w, "…")
	}
	for len(lines) < n {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n") + "\n" + renderHints(keys, m.w)
}

// renderHints - подсказки одной строкой; не влезшие срезаются с «…».
func renderHints(keys []hint, width int) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k.key + " " + k.label
	}
	return ansi.Truncate(strings.Join(parts, "  "), width, "…")
}
