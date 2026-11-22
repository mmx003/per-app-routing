package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

var (
	styleSel   = lipgloss.NewStyle().Reverse(true)
	styleTitle = lipgloss.NewStyle().Bold(true)
)

// fit обрезает строку до n колонок с «…» и добивает пробелами.
func fit(s string, n int) string {
	s = ansi.Truncate(s, n, "…")
	if w := ansi.StringWidth(s); w < n {
		s += strings.Repeat(" ", n-w)
	}
	return s
}

// cursorLine: строка списка с маркером; выделение не несёт смысла одним цветом, поэтому есть и «>».
func cursorLine(on bool, s string) string {
	if on {
		return styleSel.Render("> " + s)
	}
	return "  " + s
}

// wrapLines переносит длинные строки по ширине окна: пути и тексты следствий не срезаются.
func wrapLines(lines []string, w int) []string {
	var out []string
	for _, l := range lines {
		out = append(out, strings.Split(ansi.Wrap(l, max(w, 20), ""), "\n")...)
	}
	return out
}

// clampCur зажимает курсор в список из n строк: профили NetworkManager обновляются по тику, и список может стать короче.
func clampCur(cur *int, n int) { *cur = max(0, min(*cur, n-1)) }

// nav двигает курсор по списку из n строк; true - клавиша была навигацией.
func nav(cur *int, n int, kn string) bool {
	switch kn {
	case "up":
		*cur = max(0, *cur-1)
	case "down":
		*cur = min(max(n-1, 0), *cur+1)
	case "pgup":
		*cur = max(0, *cur-10)
	case "pgdown":
		*cur = min(max(n-1, 0), *cur+10)
	case "home":
		*cur = 0
	case "end":
		*cur = max(n-1, 0)
	default:
		return false
	}
	return true
}

// input - строка ввода: символы из события, Backspace стирает; пробел набирается, если spaces.
type input struct {
	r      []rune
	spaces bool
}

func (in *input) String() string { return string(in.r) }

func (in *input) handle(text, kn string) bool {
	switch {
	case kn == "backspace":
		if len(in.r) > 0 {
			in.r = in.r[:len(in.r)-1]
		}
		return true
	case text != "" && (kn != "space" || in.spaces):
		in.r = append(in.r, []rune(text)...)
		return true
	}
	return false
}
