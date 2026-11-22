package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/draft"
	"per-app-routing/internal/nm"
)

type rowKind int

const (
	rExit rowKind = iota
	rLAN
	rMode
	rApp
	rAdd
	rPrefix
	rDrop
	rDelete
)

type row struct {
	kind rowKind
	arg  string
	text string
	head string
}

type groupScreen struct {
	name string
	cur  int
}

func (s *groupScreen) keys() []hint {
	return []hint{{"Enter", "выбрать"}, {"Space", "переключить"}, {"x", "убрать"}, {"Esc", "назад"}, {"q", "выход"}}
}

func (m *model) exitNote(g draft.Group) string {
	if m.nmDone && m.nmErr == nil && g.Exit != "" && !slices.ContainsFunc(m.profiles, func(p nm.Profile) bool { return p.Name == g.Exit }) {
		return "  (нет в NetworkManager)"
	}
	return ""
}

func (m *model) appLabel(id string) string {
	if m.idx != nil {
		if e, ok := m.idx.Apps[id]; ok && e.Name != "" {
			return e.Name + " (" + id + ")"
		}
	}
	return id
}

// dropoutRows - выпавшие приложения группы: сообщение и действие «добавить префикс».
func (m *model) dropoutRows(g draft.Group) []row {
	var out []row
	for _, d := range m.drops.Found {
		if d.Group != g.Name {
			continue
		}
		msg := fmt.Sprintf("приложение %s запущено вне группы: юнит %s", appbind.Unescape(d.ID), d.Unit)
		switch {
		case d.Prefix == "":
			out = append(out, row{kind: rDrop, head: msg, text: "префикс не выводится, сообщите о схеме"})
		case slices.Contains(g.Prefixes, d.Prefix):
			out = append(out, row{kind: rDrop, head: msg, text: "префикс добавлен, примените"})
		default:
			out = append(out, row{kind: rDrop, head: msg, arg: d.Prefix, text: "добавить префикс " + d.Prefix})
		}
	}
	return out
}

func (s *groupScreen) rows(m *model, g draft.Group) []row {
	rows := []row{
		{kind: rExit, text: "Выход: " + g.Exit + m.exitNote(g)},
		{kind: rLAN, text: "Локальная сеть: " + checkbox(g.LAN)},
		{kind: rMode, text: "Режим при падении выхода: " + modeName(g.Strict)},
	}
	for i, id := range g.Apps {
		r := row{kind: rApp, arg: id, text: m.appLabel(id)}
		if i == 0 {
			r.head = "Ярлыки:"
		}
		rows = append(rows, r)
	}
	add := row{kind: rAdd, text: "+ добавить ярлык…"}
	if len(g.Apps) == 0 {
		add.head = "Ярлыки:"
	}
	rows = append(rows, add)
	for i, p := range g.Prefixes {
		r := row{kind: rPrefix, arg: p, text: p}
		if i == 0 {
			r.head = "Префиксы:"
		}
		rows = append(rows, r)
	}
	for i, r := range m.dropoutRows(g) {
		if i == 0 {
			r.head = "Выпавшие из группы:\n" + r.head
		}
		rows = append(rows, r)
	}
	return append(rows, row{kind: rDelete, text: "Удалить группу…", head: " "})
}

func checkbox(on bool) string {
	if on {
		return "[x]"
	}
	return "[ ]"
}

// warnings - предупреждения группы (имена приложений, запущенное вне группы, список запущенных).
func (m *model) warnings(g draft.Group) []string {
	var out []string
	for _, id := range m.missingApps(g) {
		out = append(out, "приложение "+id+" удалено - ярлыка нет")
	}
	if m.idx != nil {
		for _, id := range m.plan().Members[g.Name] {
			if e, ok := m.idx.Apps[id]; ok && e.DBusActivatable {
				out = append(out, "приложение "+id+": DBusActivatable=true - на GNOME и KDE 6 запуск через шину D-Bus пройдёт мимо группы, поддержки нет")
			}
		}
	}
	switch {
	case m.runDone && m.runErr != nil:
		out = append(out, "список запущенных не получен")
	default:
		for _, o := range m.running {
			if o.Group == g.Name {
				out = append(out, fmt.Sprintf("закройте %s полностью и запустите заново (после применения): юнит %s работает вне группы", o.App, o.Unit))
			}
		}
	}
	if m.dropDone {
		if m.drops.Cut != "" {
			out = append(out, "поиск неполный ("+m.drops.Cut+")")
		}
		if m.drops.ListErr != nil {
			out = append(out, "drop-in не прочитаны: "+m.drops.ListErr.Error())
		}
	}
	return out
}

func (s *groupScreen) view(m *model) ([]string, int) {
	g, ok := m.dr.Get(s.name)
	if !ok {
		return []string{"группы нет"}, -1
	}
	lines := m.header("Группа " + g.Name)
	lines = append(lines, "Состояние: "+m.stateText(g.Name))
	if m.info != "" {
		lines = append(lines, m.info)
	}
	rows := s.rows(m, g)
	s.cur = min(s.cur, len(rows)-1)
	cur := 0
	for i, r := range rows {
		if r.head != "" {
			lines = append(lines, wrapLines(strings.Split(r.head, "\n"), m.w)...)
		}
		if i == s.cur {
			cur = len(lines)
		}
		lines = append(lines, cursorLine(i == s.cur, r.text))
	}
	lines = append(lines, "")
	for _, w := range m.warnings(g) {
		lines = append(lines, wrapLines([]string{"! " + w}, m.w)...)
	}
	lines = append(lines, "Запуск из терминала: pa run "+g.Name+" -- <команда>",
		"snap, Chromium и Electron уходят из pa run в свой юнит; в группе их держит привязка ярлыка")
	lines = append(lines, "", "Запущено сейчас:")
	switch pl, ok := m.procList[g.Name]; {
	case !ok:
		lines = append(lines, "  загрузка…")
	case pl.err != nil:
		lines = append(lines, "  процессы slice не прочитаны: "+pl.err.Error())
	case len(pl.items) == 0:
		lines = append(lines, "  нет (slice не создан или пуст)")
	default:
		for _, it := range pl.items {
			lines = append(lines, "  "+it)
		}
		if pl.more > 0 {
			lines = append(lines, fmt.Sprintf("  и ещё %d", pl.more))
		}
	}
	return lines, cur
}

func (s *groupScreen) key(m *model, k tea.KeyPressMsg, kn string) tea.Cmd {
	g, ok := m.dr.Get(s.name)
	if !ok {
		m.pop()
		return nil
	}
	rows := s.rows(m, g)
	if nav(&s.cur, len(rows), kn) {
		return nil
	}
	r := rows[min(s.cur, len(rows)-1)]
	switch kn {
	case "esc":
		m.pop()
	case "q":
		return m.requestQuit()
	case "space", "enter":
		return s.act(m, g, r, kn)
	case "x", "delete":
		switch r.kind {
		case rApp:
			g.Apps = slices.DeleteFunc(g.Apps, func(a string) bool { return a == r.arg })
		case rPrefix:
			g.Prefixes = slices.DeleteFunc(g.Prefixes, func(p string) bool { return p == r.arg })
		default:
			return nil
		}
		m.dr.Put(g)
	}
	return nil
}

func (s *groupScreen) act(m *model, g draft.Group, r row, kn string) tea.Cmd {
	switch r.kind {
	case rExit:
		if kn == "space" {
			return nil
		}
		if m.nmErr != nil || !m.nmDone {
			m.info = "выбор выхода недоступен: NetworkManager не отвечает"
			return nil
		}
		m.info = ""
		m.push(newExitScreen(m, g))
	case rLAN:
		g.LAN = !g.LAN
		m.dr.Put(g)
	case rMode:
		g.Strict = !g.Strict
		m.dr.Put(g)
	case rAdd:
		if kn == "enter" {
			m.push(&appScreen{group: g.Name})
		}
	case rDrop:
		if r.arg != "" && kn == "enter" {
			g.Prefixes = append(g.Prefixes, r.arg)
			m.dr.Put(g)
		}
	case rDelete:
		if kn == "enter" {
			m.push(deleteConfirm(m, g.Name))
		}
	}
	return nil
}

func deleteConfirm(m *model, name string) *confirmScreen {
	text := []string{"Удалить группу " + name + " из черновика? Применится после «применить»."}
	if c, ok := m.procs[name]; ok && c.err != nil {
		text = append(text, "процессы slice не прочитаны")
	} else if ok && c.n > 0 {
		text = append(text, fmt.Sprintf("%d процессов останутся в slice до конца сеанса без защиты группы", c.n))
	}
	return &confirmScreen{text: text, yes: func(m *model) tea.Cmd {
		m.dr.Delete(name)
		m.popToMain()
		return nil
	}}
}
