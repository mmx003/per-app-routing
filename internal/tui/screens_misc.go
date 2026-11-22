package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"

	"per-app-routing/internal/draft"
)

type confirmScreen struct {
	text []string
	yes  func(m *model) tea.Cmd
}

func (s *confirmScreen) keys() []hint { return []hint{{"Enter", "да"}, {"Esc", "нет"}} }

func (s *confirmScreen) view(m *model) ([]string, int) {
	return append(append([]string{}, s.text...), "", "Enter - подтвердить, Esc - отмена"), -1
}

func (s *confirmScreen) key(m *model, k tea.KeyPressMsg, kn string) tea.Cmd {
	switch kn {
	case "enter":
		return s.yes(m)
	case "esc":
		m.pop()
	}
	return nil
}

type changesScreen struct {
	rep    draft.Report
	scroll int
}

func (s *changesScreen) keys() []hint {
	return []hint{{"Enter", "применить"}, {"↑↓", "прокрутка"}, {"Esc", "назад"}}
}

func (s *changesScreen) lines() []string {
	r := s.rep
	var out []string
	if r.Empty {
		out = append(out, "в конфиге изменений нет")
	}
	for _, n := range r.Added {
		out = append(out, "добавлена группа "+n)
	}
	for _, n := range r.Removed {
		out = append(out, "удалена группа "+n)
	}
	for _, c := range r.Changed {
		out = append(out, "изменена группа "+c.Name)
		for _, f := range c.Fields {
			out = append(out, "    "+f.Field+": "+f.From+" -> "+f.To)
		}
	}
	out = append(out, "", "Следствия:")
	for _, e := range r.Effects {
		out = append(out, "  "+e)
	}
	if len(r.Warnings) > 0 {
		out = append(out, "", "Предупреждения:")
		for _, w := range r.Warnings {
			out = append(out, "  ! "+w)
		}
	}
	return out
}

func (s *changesScreen) view(m *model) ([]string, int) {
	lines := append([]string{styleTitle.Render("Что изменится"), "Enter - применить: один запрос sudo", ""}, s.lines()...)
	lines = wrapLines(lines, m.w)
	s.scroll = min(s.scroll, max(0, len(lines)-m.avail()))
	return lines[s.scroll:], -1
}

func (s *changesScreen) key(m *model, k tea.KeyPressMsg, kn string) tea.Cmd {
	switch kn {
	case "esc":
		m.pop()
	case "enter":
		return m.startApply()
	case "up":
		s.scroll = max(0, s.scroll-1)
	case "down":
		s.scroll++
	}
	return nil
}

type helpScreen struct{}

func (s *helpScreen) keys() []hint { return []hint{{"Esc", "назад"}} }

func (s *helpScreen) view(m *model) ([]string, int) {
	return strings.Split(helpText, "\n"), -1
}

func (s *helpScreen) key(m *model, k tea.KeyPressMsg, kn string) tea.Cmd {
	switch kn {
	case "esc", "q", "?":
		m.pop()
	}
	return nil
}

const helpText = `Справка

Главный экран: Enter - открыть группу, n - новая группа, a - применить
изменения, r - обновить, q - выход.

Правки копятся в черновике и ни на что не влияют, пока вы не нажмёте a.
Перед применением показывается, что изменится; затем один запрос sudo.
Применение сверяет систему с конфигом и исправляет расхождения.

Запуск приложения в группе из терминала: pa run <группа> -- <команда>.
snap, Chromium и Electron уходят из pa run в свой юнит; в группе их держит
привязка ярлыка - при любом запуске, в том числе из терминала.

Приложение, уже запущенное вне группы, нужно закрыть полностью и запустить
заново после применения.`
