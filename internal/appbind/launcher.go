package appbind

import (
	"regexp"
	"strings"
)

// snapScopeRe - scope snap-приложения: snap.<snap>.<app>-<uuid>.scope; uuid фиксированной формы отделяет приложение, чьё имя тоже может содержать дефисы.
var snapScopeRe = regexp.MustCompile(`^snap\.([A-Za-z0-9][A-Za-z0-9_-]*)\.([A-Za-z0-9][A-Za-z0-9_-]*)-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// schemeProbe - id-заглушка: по каталогам Prefixes(schemeProbe) видно, что стоит в имени юнита до id и после него.
const schemeProbe = "ID"

// scheme - схема имени юнита запускателя: голова до id и один разделитель после (дефис перед номером запуска или @ перед экземпляром).
type scheme struct {
	head string
	sep  byte
	typ  string
}

// launcherSchemes берёт схемы из Prefixes, единственного места, где они записаны: новая схема в Prefixes распознаётся без правки этого файла.
func launcherSchemes() []scheme {
	var out []scheme
	for _, u := range Prefixes(schemeProbe) {
		prefix, typ := UnitPrefix(u.Dir)
		i := strings.Index(prefix, schemeProbe)
		if i < 0 || len(prefix)-i-len(schemeProbe) != 1 {
			continue
		}
		out = append(out, scheme{head: prefix[:i], sep: prefix[len(prefix)-1], typ: typ})
	}
	return out
}

// covers - каталог из units накрывает имя юнита (base - имя без суффикса типа).
func covers(units []Unit, base, typ string) bool {
	for _, u := range units {
		if prefix, t := UnitPrefix(u.Dir); t == typ && strings.HasPrefix(base, prefix) {
			return true
		}
	}
	return false
}

// LauncherID выводит id приложения из имени юнита по схемам запускателей (ADR-0001, п. 3), записанным в Prefixes, и snap.<snap>.<app>-<uuid>.scope (id <snap>_<app>, как у ярлыка snapd). Выбирается схема с самой длинной головой; id принимается, только если каталоги Prefixes (SnapPrefix) этого id накрывают имя. ok=false - схема не распознана или id не годится для apps.
func LauncherID(unit string) (id string, ok bool) {
	base, typ := UnitBase(unit)
	if typ == "scope" {
		if m := snapScopeRe.FindStringSubmatch(base); m != nil {
			u, ok := SnapPrefix(m[1], m[2])
			id := m[1] + "_" + m[2]
			if !ok || ValidID(id) != nil || !covers([]Unit{u}, base, typ) {
				return "", false
			}
			return id, true
		}
	}
	var best *scheme
	for _, s := range launcherSchemes() {
		if s.typ == typ && strings.HasPrefix(base, s.head) && (best == nil || len(s.head) > len(best.head)) {
			best = &s
		}
	}
	if best == nil {
		return "", false
	}
	rest := base[len(best.head):]
	var i int
	if best.sep == '@' {
		i = strings.IndexByte(rest, '@')
	} else {
		// Дефис в id запускатель экранирует (\x2d), поэтому последний дефис отделяет номер запуска.
		i = strings.LastIndexByte(rest, best.sep)
		if i == len(rest)-1 {
			return "", false
		}
	}
	if i <= 0 {
		return "", false
	}
	escaped := rest[:i]
	id = Unescape(escaped)
	// Дефис в имени без \x2d: запускатель и id слиты, строка для конфига по такому имени была бы догадкой.
	if Escape(id) != escaped || ValidID(id) != nil || !covers(Prefixes(id), base, typ) {
		return "", false
	}
	return id, true
}
