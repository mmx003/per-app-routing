package appbind

import (
	"regexp"
	"strings"
)

// snapScopeRe - scope snap-приложения: snap.<snap>.<app>-<uuid>.scope; uuid фиксированной формы отделяет приложение, чьё имя тоже может содержать дефисы.
var snapScopeRe = regexp.MustCompile(`^snap\.([A-Za-z0-9][A-Za-z0-9_-]*)\.([A-Za-z0-9][A-Za-z0-9_-]*)-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// LauncherID выводит id приложения из имени юнита по схемам запускателей (ADR-0001, п. 3): app-<id>-<n>.scope, app-gnome-<id>-<n>.scope, app-flatpak-<id>-<n>.scope, app-<id>@<экземпляр>.service и snap.<snap>.<app>-<uuid>.scope (id <snap>_<app>, как у ярлыка snapd). ok=false - схема не распознана или id не годится для apps.
func LauncherID(unit string) (id string, ok bool) {
	base, typ := UnitBase(unit)
	var escaped string
	switch typ {
	case "scope":
		if m := snapScopeRe.FindStringSubmatch(base); m != nil {
			if _, ok := SnapPrefix(m[1], m[2]); !ok {
				return "", false
			}
			id := m[1] + "_" + m[2]
			return id, ValidID(id) == nil
		}
		rest, ok := strings.CutPrefix(base, "app-")
		if !ok {
			return "", false
		}
		for _, launcher := range []string{"gnome-", "flatpak-"} {
			rest = strings.TrimPrefix(rest, launcher)
		}
		// Дефис в id запускатель экранирует (\x2d), поэтому последний дефис отделяет номер запуска.
		i := strings.LastIndexByte(rest, '-')
		if i <= 0 || i == len(rest)-1 {
			return "", false
		}
		escaped = rest[:i]
	case "service":
		rest, ok := strings.CutPrefix(base, "app-")
		if !ok || strings.HasPrefix(rest, "gnome-") || strings.HasPrefix(rest, "flatpak-") {
			return "", false
		}
		i := strings.IndexByte(rest, '@')
		if i <= 0 {
			return "", false
		}
		escaped = rest[:i]
	default:
		return "", false
	}
	id = Unescape(escaped)
	// Дефис в имени без \x2d: запускатель и id слиты, строка для конфига по такому имени была бы догадкой.
	if Escape(id) != escaped || ValidID(id) != nil {
		return "", false
	}
	return id, true
}
