// Package desktop читает ярлыки .desktop (Desktop Entry Specification) и находит приложения, запускающие один и тот же исполняемый файл.
package desktop

import (
	"errors"
	"strings"
)

// Fields - ключи группы [Desktop Entry], нужные привязке.
type Fields struct {
	Exec            string // значение после снятия escape-последовательностей строки; пусто - ключа нет
	Hidden          bool
	Name            string // ключ Name без локали (Name[ru] не заменяет); пусто - ключа нет
	Type            string
	NoDisplay       bool
	DBusActivatable bool
	XFlatpak        string
	SnapInstance    string // X-SnapInstanceName
}

// ParseEntry разбирает группу [Desktop Entry]: ключи с локалью и прочие группы пропускаются, повтор ключа не заменяет первое значение.
func ParseEntry(data []byte) Fields {
	var f Fields
	in := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.HasPrefix(t, "[") {
			if in {
				break
			}
			in = t == "[Desktop Entry]"
			continue
		}
		if !in {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "Exec":
			if f.Exec == "" {
				f.Exec = unescape(v)
			}
		case "Hidden":
			f.Hidden = v == "true"
		case "NoDisplay":
			f.NoDisplay = v == "true"
		case "Name":
			if f.Name == "" {
				f.Name = unescape(v)
			}
		case "Type":
			if f.Type == "" {
				f.Type = v
			}
		case "DBusActivatable":
			f.DBusActivatable = v == "true"
		case "X-Flatpak":
			if f.XFlatpak == "" {
				f.XFlatpak = unescape(v)
			}
		case "X-SnapInstanceName":
			if f.SnapInstance == "" {
				f.SnapInstance = unescape(v)
			}
		}
	}
	return f
}

// unescape снимает escape-последовательности значения типа string: \s, \n, \t, \r, \\; прочие остаются как есть.
func unescape(v string) string {
	if !strings.Contains(v, "\\") {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] != '\\' || i+1 == len(v) {
			b.WriteByte(v[i])
			continue
		}
		switch v[i+1] {
		case 's':
			b.WriteByte(' ')
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case '\\':
			b.WriteByte('\\')
		default:
			b.WriteByte('\\')
			continue
		}
		i++
	}
	return b.String()
}

// ErrExec - значение Exec нарушает спецификацию: незакрытая кавычка или неизвестный код поля.
var ErrExec = errors.New("неверный Exec")

// SplitExec делит значение Exec на аргументы по спецификации: пробел вне кавычек разделяет, в двойных кавычках \" \` \$ \\ снимают экранирование, коды полей (%f %F %u %U %i %c %k и устаревшие %d %D %n %N %v %m) убираются, %% - знак процента; другой код делает строку неверной.
func SplitExec(s string) ([]string, error) {
	var args []string
	var cur strings.Builder
	has, inQuote := false, false
	flush := func() {
		if has {
			args = append(args, cur.String())
		}
		cur.Reset()
		has = false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '%':
			if i+1 == len(s) {
				return nil, ErrExec
			}
			i++
			switch n := s[i]; {
			case n == '%':
				cur.WriteByte('%')
				has = true
			case strings.IndexByte("fFuUikcdDnNvm", n) >= 0:
			default:
				return nil, ErrExec
			}
		case inQuote && c == '"':
			inQuote = false
		case inQuote && c == '\\' && i+1 < len(s) && strings.IndexByte("\"`$\\", s[i+1]) >= 0:
			i++
			cur.WriteByte(s[i])
		case inQuote:
			cur.WriteByte(c)
		case c == '"':
			inQuote, has = true, true
		case c == ' ' || c == '\t':
			flush()
		default:
			cur.WriteByte(c)
			has = true
		}
	}
	if inQuote {
		return nil, ErrExec
	}
	flush()
	return args, nil
}
