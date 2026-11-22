package tui

import (
	"fmt"

	tea "charm.land/bubbletea/v2"

	"per-app-routing/internal/draft"
)

type step int

const (
	stName step = iota
	stExit
	stLAN
	stMode
	stApps
	stSummary
)

var stepTitles = [...]string{"имя", "выход", "локальная сеть", "режим при падении выхода", "приложения", "сводка"}

// wizard - мастер новой группы: свои копии полей, черновик меняется только Enter на сводке.
type wizard struct {
	step step
	name input
	err  string
	g    draft.Group
	exit int
	mode int
	apps appList
}

func newWizard(m *model) *wizard {
	return &wizard{g: draft.Group{User: m.dr.Login(), LAN: true, Strict: true}, apps: appList{multi: true}}
}

func (w *wizard) keys() []hint {
	switch w.step {
	case stName:
		return []hint{{"Enter", "дальше"}, {"Esc", "отмена"}}
	case stSummary:
		return []hint{{"Enter", "создать"}, {"Shift+Tab", "назад"}, {"Esc", "отмена"}}
	case stApps:
		return []hint{{"Space", "отметить"}, {"Enter", "дальше"}, {"Shift+Tab", "назад"}, {"Esc", "отмена"}}
	case stLAN:
		return []hint{{"Space", "переключить"}, {"Enter", "дальше"}, {"Shift+Tab", "назад"}, {"Esc", "отмена"}}
	}
	return []hint{{"Enter", "дальше"}, {"↑↓", "выбор"}, {"Shift+Tab", "назад"}, {"Esc", "отмена"}}
}

var modeItems = [...]string{
	"без сети: при падении выхода трафик группы отклоняется (рекомендуется)",
	"обычный маршрут: при падении выхода трафик идёт мимо выхода",
}

func (w *wizard) view(m *model) ([]string, int) {
	lines := m.header(fmt.Sprintf("Новая группа: шаг %d из %d - %s", int(w.step)+1, len(stepTitles), stepTitles[w.step]))
	lines = append(lines, "")
	cur := -1
	switch w.step {
	case stName:
		lines = append(lines, "Имя группы (строчные латинские буквы, цифры и _, до 32):", "  "+w.name.String()+"_")
		if w.err != "" {
			lines = append(lines, "", w.err)
		}
	case stExit:
		items := m.exitItems("")
		switch {
		case !m.nmDone:
			lines = append(lines, "загрузка…")
		case m.nmErr != nil:
			lines = append(lines, "выбор выхода недоступен: NetworkManager не отвечает")
		default:
			clampCur(&w.exit, len(items))
			cur = len(lines) + w.exit
			lines = append(lines, exitLines(items, w.exit, w.g.Exit)...)
			if w.err != "" {
				lines = append(lines, "", w.err)
			}
		}
	case stLAN:
		lines = append(lines, "Локальная сеть (подсети, подключённые напрямую) доступна группе:", "  "+checkbox(w.g.LAN))
	case stMode:
		cur = len(lines) + w.mode
		for i, s := range modeItems {
			lines = append(lines, cursorLine(i == w.mode, s))
		}
	case stApps:
		ls, c := w.apps.lines(m, "")
		lines = append(lines, "Поиск идёт одним словом: Space отмечает ярлык, а не вводит пробел.")
		cur = len(lines) + c
		lines = append(lines, ls...)
	case stSummary:
		lines = append(lines, "Имя: "+w.g.Name, "Выход: "+w.g.Exit, "Локальная сеть: "+checkbox(w.g.LAN), "Режим при падении выхода: "+modeName(w.g.Strict))
		if len(w.g.Apps) > 0 {
			lines = append(lines, "Ярлыки: "+fmt.Sprint(w.g.Apps))
		}
		lines = append(lines, "", "Запуск из терминала: pa run "+w.g.Name+" -- <команда>")
	}
	return lines, cur
}

// next проверяет текущий шаг и переходит дальше; отказ шага - в err.
func (w *wizard) next(m *model) {
	w.err = ""
	switch w.step {
	case stName:
		if err := m.dr.NameFree(w.name.String()); err != nil {
			w.err = err.Error()
			return
		}
		w.g.Name = w.name.String()
	case stExit:
		items := m.exitItems("")
		switch {
		case m.nmErr != nil || !m.nmDone:
			w.err = "выбор выхода недоступен: NetworkManager не отвечает"
			return
		case w.exit >= len(items) || !items[w.exit].ok:
			w.err = "выберите выход: этот пункт выбрать нельзя"
			return
		}
		w.g.Exit = items[w.exit].name
	case stMode:
		w.g.Strict = w.mode == 0
	case stApps:
		w.g.Apps = w.apps.picked()
	}
	w.step++
}

func (w *wizard) key(m *model, k tea.KeyPressMsg, kn string) tea.Cmd {
	switch kn {
	case "esc":
		m.pop()
		return nil
	case "shift+tab":
		w.step = max(stName, w.step-1)
		w.err = ""
		return nil
	case "tab":
		if w.step != stSummary {
			w.next(m)
		}
		return nil
	}
	switch w.step {
	case stName:
		if kn == "enter" {
			w.next(m)
		} else {
			w.name.handle(k.Text, kn)
		}
	case stExit:
		n := len(m.exitItems(""))
		clampCur(&w.exit, n)
		if !nav(&w.exit, n, kn) && kn == "enter" {
			w.next(m)
		}
	case stLAN:
		switch kn {
		case "space":
			w.g.LAN = !w.g.LAN
		case "enter":
			w.next(m)
		}
	case stMode:
		if !nav(&w.mode, len(modeItems), kn) && kn == "enter" {
			w.next(m)
		}
	case stApps:
		if w.apps.handle(m, "", k, kn) {
			return nil
		}
		if kn == "enter" {
			w.next(m)
		}
	case stSummary:
		if kn == "enter" {
			m.dr.Put(w.g)
			m.pop()
			m.info = "группа " + w.g.Name + " добавлена в черновик: a - применить"
		}
	}
	return nil
}
