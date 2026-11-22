package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"per-app-routing/internal/draft"
)

type mainScreen struct{ cur int }

func (s *mainScreen) keys() []hint {
	return []hint{{"Enter", "открыть"}, {"n", "новая"}, {"a", "применить"}, {"r", "обновить"}, {"?", "справка"}, {"q", "выход"}}
}

func modeName(strict bool) string {
	if strict {
		return "без сети"
	}
	return "обычный маршрут"
}

func (m *model) stateText(name string) string {
	switch m.dr.State(name, m.lastCode) {
	case draft.Changed:
		return "изменено, не применено"
	case draft.Partial:
		return fmt.Sprintf("применено частично (код %d)", m.lastCode)
	}
	return "применено"
}

func (m *model) procText(name string) string {
	c, ok := m.procs[name]
	switch {
	case !ok:
		return "…"
	case c.err != nil:
		return "?"
	case c.cut:
		return fmt.Sprintf("≥%d", c.n)
	}
	return fmt.Sprint(c.n)
}

func (m *model) nmLine() string {
	switch {
	case !m.nmDone:
		return "NetworkManager: загрузка…"
	case m.nmErr != nil:
		return "NetworkManager не отвечает"
	case len(m.profiles) == 0:
		return "NetworkManager: соединений нет"
	}
	var act, rest []string
	for _, p := range m.profiles {
		if p.Active {
			act = append(act, p.Name+" (активно)")
		} else {
			rest = append(rest, p.Name)
		}
	}
	all := append(act, rest...)
	const show = 4
	line := "NetworkManager: " + strings.Join(all[:min(show, len(all))], ", ")
	if len(all) > show {
		line += fmt.Sprintf(" и ещё %d", len(all)-show)
	}
	return line
}

func (m *model) header(title string) []string {
	out := []string{styleTitle.Render(title) + "  пользователь " + m.d.Login, m.nmLine()}
	if m.scanDone && len(m.scanErrs) > 0 {
		out = append(out, "ярлыки найдены не полностью: "+m.scanErrs[0].Error())
	}
	return out
}

func (s *mainScreen) view(m *model) ([]string, int) {
	lines := m.header("per-app-routing")
	if del := m.dr.Deleted(); len(del) > 0 {
		lines = append(lines, "удалено в черновике: "+strings.Join(del, ", "))
	}
	if m.info != "" {
		lines = append(lines, m.info)
	}
	if len(m.rejected) > 0 {
		lines = append(lines, "черновик не принят:")
		for _, r := range m.rejected {
			lines = append(lines, "  "+r)
		}
	}
	lines = append(lines, "")
	own := m.dr.Own()
	if len(own) == 0 {
		return append(lines, "групп нет: n - новая группа"), -1
	}
	lines = append(lines, "  "+fit("Имя", 12)+" "+fit("Выход", 16)+" "+fit("Режим", 15)+" "+fit("Ярл.", 4)+" "+fit("Проц.", 5)+" Состояние")
	s.cur = min(s.cur, len(own)-1)
	cur := 0
	for i, g := range own {
		row := fit(g.Name, 12) + " " + fit(g.Exit, 16) + " " + fit(modeName(g.Strict), 15) + " " + fit(fmt.Sprint(len(g.Apps)), 4) + " " + fit(m.procText(g.Name), 5) + " " + m.stateText(g.Name)
		if i == s.cur {
			cur = len(lines)
		}
		lines = append(lines, cursorLine(i == s.cur, row))
		if miss := m.missingApps(g); len(miss) > 0 {
			lines = append(lines, "      приложение удалено: "+strings.Join(miss, ", "))
		}
	}
	return lines, cur
}

func (s *mainScreen) key(m *model, k tea.KeyPressMsg, kn string) tea.Cmd {
	own := m.dr.Own()
	if nav(&s.cur, len(own), kn) {
		return nil
	}
	switch kn {
	case "enter":
		if s.cur < len(own) {
			m.info = ""
			m.push(&groupScreen{name: own[s.cur].Name})
			return m.refresh(false)
		}
	case "n":
		m.info = ""
		m.push(newWizard(m))
	case "a":
		return m.openChanges()
	case "r":
		return m.refresh(true)
	case "?":
		m.push(&helpScreen{})
	case "q":
		return m.requestQuit()
	}
	return nil
}

// openChanges проверяет черновик теми же правилами, что apply; при ошибке sudo не запускается.
func (m *model) openChanges() tea.Cmd {
	m.rejected = nil
	if errs := m.dr.Validate(); len(errs) > 0 {
		for _, e := range errs {
			m.rejected = append(m.rejected, e.Error())
		}
		return nil
	}
	m.info = ""
	in := draft.ChangeInput{
		FileOwn: m.dr.FileOwn(), DraftOwn: m.dr.Own(), FileAll: m.dr.FileTotal(), DraftAll: m.dr.Total(),
		Idx: m.idx, Scanned: m.scanned(), Home: m.d.Home, UID: m.d.UID, Login: m.d.Login,
	}
	m.push(&changesScreen{rep: draft.Changes(in)})
	return nil
}
