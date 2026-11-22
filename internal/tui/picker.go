package tui

import (
	"slices"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"

	"per-app-routing/internal/draft"
)

type exitItem struct {
	name, note string
	ok         bool
}

// exitItems - выходы для выбора: уникальные имена профилей NetworkManager, активные помечены; имя двух профилей не выбирается; текущий выход, которого в NM нет, оставляется с пометкой.
func (m *model) exitItems(current string) []exitItem {
	count := map[string]int{}
	active := map[string]bool{}
	for _, p := range m.profiles {
		count[p.Name]++
		active[p.Name] = active[p.Name] || p.Active
	}
	var items []exitItem
	for name, n := range count {
		it := exitItem{name: name, ok: n == 1}
		switch {
		case n > 1:
			it.note = "два профиля с этим именем: apply счёл бы выход неоднозначным"
		case active[name]:
			it.note = "активно"
		}
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].name < items[j].name })
	if _, ok := count[current]; current != "" && !ok {
		items = append([]exitItem{{name: current, note: "нет в NetworkManager", ok: true}}, items...)
	}
	return items
}

func exitLines(items []exitItem, cur int, current string) []string {
	var lines []string
	for i, it := range items {
		l := it.name
		if it.name == current {
			l += "  [выбран]"
		}
		if it.note != "" {
			l += "  (" + it.note + ")"
		}
		lines = append(lines, cursorLine(i == cur, l))
	}
	if len(items) == 0 {
		lines = append(lines, "соединений NetworkManager нет")
	}
	return lines
}

type exitScreen struct {
	group string
	cur   int
}

func newExitScreen(m *model, g draft.Group) *exitScreen {
	items := m.exitItems(g.Exit)
	return &exitScreen{group: g.Name, cur: max(0, slices.IndexFunc(items, func(i exitItem) bool { return i.name == g.Exit }))}
}

func (s *exitScreen) keys() []hint {
	return []hint{{"Enter", "выбрать"}, {"Esc", "назад"}, {"↑↓", "выбор"}}
}

func (s *exitScreen) view(m *model) ([]string, int) {
	g, _ := m.dr.Get(s.group)
	items := m.exitItems(g.Exit)
	clampCur(&s.cur, len(items))
	lines := append(m.header("Выход группы "+s.group), "")
	cur := len(lines) + s.cur
	return append(lines, exitLines(items, s.cur, g.Exit)...), cur
}

func (s *exitScreen) key(m *model, k tea.KeyPressMsg, kn string) tea.Cmd {
	g, ok := m.dr.Get(s.group)
	if !ok {
		m.pop()
		return nil
	}
	items := m.exitItems(g.Exit)
	clampCur(&s.cur, len(items))
	if nav(&s.cur, len(items), kn) {
		return nil
	}
	switch kn {
	case "esc":
		m.pop()
	case "enter":
		if s.cur < len(items) && items[s.cur].ok {
			g.Exit = items[s.cur].name
			m.dr.Put(g)
			m.pop()
		}
	}
	return nil
}

// appList - выбор ярлыка: строка поиска, курсор и (при multi) отмеченные.
type appList struct {
	q     input
	cur   int
	sel   map[string]bool
	multi bool
}

type appRow struct {
	appItem
	note string
	ok   bool
}

// rows - ярлыки по вводу (подстрока id и Name без учёта регистра); занятые другой своей группой или этой группой не выбираются.
func (l *appList) rows(m *model, group string) []appRow {
	taken := map[string]string{}
	for _, g := range m.dr.Own() {
		for _, id := range g.Apps {
			taken[id] = g.Name
		}
	}
	q := strings.ToLower(l.q.String())
	var out []appRow
	for _, it := range m.apps {
		if !strings.Contains(it.key, q) {
			continue
		}
		r := appRow{appItem: it, ok: true}
		if g, ok := taken[it.id]; ok {
			r.ok = false
			r.note = "уже в группе " + g
			if g == group {
				r.note = "уже в этой группе"
			}
		}
		out = append(out, r)
	}
	return out
}

func (l *appList) lines(m *model, group string) ([]string, int) {
	lines := []string{"Поиск: " + l.q.String() + "_"}
	if !m.scanDone {
		return append(lines, "загрузка…"), -1
	}
	rows := l.rows(m, group)
	l.cur = min(l.cur, max(len(rows)-1, 0))
	cur := len(lines)
	for i, r := range rows {
		mark := "   "
		if l.multi {
			mark = "[ ]"
			if l.sel[r.id] {
				mark = "[x]"
			}
			mark += " "
		}
		s := mark + r.name
		if r.name != r.id {
			s += " (" + r.id + ")"
		}
		if r.note != "" {
			s += "  (" + r.note + ")"
		}
		lines = append(lines, cursorLine(i == l.cur, s))
		if i == l.cur {
			cur = len(lines) - 1
		}
	}
	if len(rows) == 0 {
		lines = append(lines, "ничего не найдено")
	}
	return lines, cur
}

// handle: поиск, курсор, Space; enter и esc решает владелец. picked - выбранный Enter ярлык (multi=false).
func (l *appList) handle(m *model, group string, k tea.KeyPressMsg, kn string) bool {
	rows := l.rows(m, group)
	if nav(&l.cur, len(rows), kn) {
		return true
	}
	l.q.spaces = !l.multi // при множественном выборе Space отмечает ярлык
	if kn == "space" && l.multi && l.cur < len(rows) && rows[l.cur].ok {
		id := rows[l.cur].id
		if l.sel == nil {
			l.sel = map[string]bool{}
		}
		l.sel[id] = !l.sel[id]
		return true
	}
	if l.q.handle(k.Text, kn) {
		l.cur = 0
		return true
	}
	return false
}

func (l *appList) current(m *model, group string) (appRow, bool) {
	rows := l.rows(m, group)
	if l.cur < len(rows) && rows[l.cur].ok {
		return rows[l.cur], true
	}
	return appRow{}, false
}

func (l *appList) picked() []string {
	var out []string
	for id, on := range l.sel {
		if on {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

type appScreen struct {
	group string
	list  appList
}

func (s *appScreen) keys() []hint {
	return []hint{{"Enter", "добавить"}, {"Esc", "назад"}, {"↑↓", "выбор"}, {"…", "поиск вводом"}}
}

func (s *appScreen) view(m *model) ([]string, int) {
	lines, cur := s.list.lines(m, s.group)
	head := append(m.header("Ярлык для группы "+s.group), "")
	return append(head, lines...), cur + len(head)
}

func (s *appScreen) key(m *model, k tea.KeyPressMsg, kn string) tea.Cmd {
	if s.list.handle(m, s.group, k, kn) {
		return nil
	}
	switch kn {
	case "esc":
		m.pop()
	case "enter":
		if r, ok := s.list.current(m, s.group); ok {
			if g, ok := m.dr.Get(s.group); ok {
				g.Apps = append(g.Apps, r.id)
				m.dr.Put(g)
			}
			m.pop()
		}
	}
	return nil
}
