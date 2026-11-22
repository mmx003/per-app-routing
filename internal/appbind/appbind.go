// Package appbind - привязка приложений к группе: имена каталогов drop-in менеджера пользователя, их содержимое и желаемый набор группы.
package appbind

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"per-app-routing/internal/desktop"
	"per-app-routing/internal/marker"
)

// File - имя файла drop-in утилиты в каталоге юнита.
const File = "90-per-app-routing.conf"

// maxDirName - наибольшая длина имени каталога (имя файла в Linux - 255 байт).
const maxDirName = 255

var (
	idRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)
	snapRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
)

// Reserved - id, чей каталог drop-in systemd применяет ко всем юнитам схемы, а не к одному приложению: app-gnome-.scope.d накрывает каждый app-gnome-<любой id>-<pid>.scope, app-flatpak-.scope.d - каждый flatpak-scope. Такой id не привязывается ни из apps, ни как сосед по исполняемому файлу.
func Reserved(id string) bool {
	return id == "gnome" || id == "flatpak"
}

// ValidID проверяет id приложения из конфига: имя ярлыка без .desktop, ASCII, не зарезервированное слово схем имён и имя самого длинного каталога набора после экранирования умещается в 255 байт.
func ValidID(id string) error {
	switch {
	case id == "":
		return errors.New("пустой id приложения")
	case Reserved(id):
		return fmt.Errorf("id приложения %q зарезервирован: каталог drop-in app-%s-.scope.d накрыл бы все приложения схемы, а не одно", id, id)
	case strings.HasSuffix(id, ".desktop"):
		return fmt.Errorf("id приложения %q: суффикс .desktop не пишется", id)
	case !idRe.MatchString(id):
		return fmt.Errorf("id приложения %q: нужны латинские буквы, цифры и . _ + -, первый символ буква или цифра, не больше 128", id)
	}
	for _, u := range Prefixes(id) {
		if len(u.Dir) > maxDirName {
			return fmt.Errorf("id приложения %q: имя каталога %s после экранирования длиннее %d байт", id, u.Dir[:24]+"...", maxDirName)
		}
	}
	return nil
}

// Escape экранирует id как KIO и libgnome-desktop в имени scope: всё, кроме ASCII-букв, цифр и ":_.", - \xNN.
func Escape(id string) string {
	var b strings.Builder
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == ':', c == '_', c == '.':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, `\x%02x`, c)
		}
	}
	return b.String()
}

// Unescape обращает Escape для показа id: \xNN - байт; неразборчивое остаётся как есть.
func Unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && s[i+1] == 'x' {
			if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// Unit - каталог drop-in и секция файла в нём.
type Unit struct{ Dir, Section string }

func unit(dir string) Unit {
	return Unit{Dir: dir, Section: Section(dir)}
}

// Section - секция drop-in по типу юнита в имени каталога: служба - Service, иначе Scope.
func Section(dir string) string {
	if strings.HasSuffix(dir, ".service.d") {
		return "Service"
	}
	return "Scope"
}

// Prefixes - каталоги drop-in по схемам имён юнитов приложения (ADR-0001, п. 3): GNOME, KDE, автозапуск и службы, flatpak.
func Prefixes(id string) []Unit {
	e := Escape(id)
	return []Unit{
		unit("app-" + e + "-.scope.d"),
		unit("app-" + e + "@.service.d"),
		unit("app-gnome-" + e + "-.scope.d"),
		unit("app-flatpak-" + e + "-.scope.d"),
	}
}

// prefixRe - форма префикса из конфига: имя каталога drop-in без .d, <имя>-.scope, <имя>-.service или <имя>@.service; @ только перед .service, имя начинается с буквы или цифры.
var prefixRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:_.\\-]*(?:-\.scope|-\.service|@\.service)$`)

// ValidPrefix проверяет префикс группы из конфига: форма, символы имени юнита и длина имени каталога вместе с .d; регистр значим.
func ValidPrefix(p string) error {
	switch {
	case p == "":
		return errors.New("пустой префикс")
	case !prefixRe.MatchString(p):
		return fmt.Errorf("префикс %q: нужна форма <имя>-.scope, <имя>-.service или <имя>@.service, имя из букв, цифр и : _ . \\ -, первый символ буква или цифра", p)
	case len(p)+len(".d") > maxDirName:
		return fmt.Errorf("префикс %q: имя каталога вместе с .d длиннее %d байт", p[:24]+"...", maxDirName)
	}
	return nil
}

// UnitBase отделяет суффикс типа юнита: app-x-1.scope -> app-x-1, scope; другое имя - typ пустой.
func UnitBase(name string) (base, typ string) {
	for _, t := range []string{"scope", "service"} {
		if b, ok := strings.CutSuffix(name, "."+t); ok {
			return b, t
		}
	}
	return name, ""
}

func isNameSep(c byte) bool { return c == '-' || c == '.' || c == '@' }

// ComponentEnds - позиции конца вхождений экранированного id целым компонентом в base (имя без суффикса типа): слева начало имени или один из - . @, справа конец имени или такой же символ; code в app-vscode-1 не находится.
func ComponentEnds(base, escaped string) []int {
	if escaped == "" {
		return nil
	}
	var out []int
	for from := 0; from <= len(base)-len(escaped); {
		i := strings.Index(base[from:], escaped)
		if i < 0 {
			break
		}
		i += from
		end := i + len(escaped)
		if (i == 0 || isNameSep(base[i-1])) && (end == len(base) || isNameSep(base[end])) {
			out = append(out, end)
		}
		from = i + 1
	}
	return out
}

// HasComponent - имя юнита или префикса (с суффиксом типа или без) содержит id приложения целым компонентом.
func HasComponent(name, id string) bool {
	base, _ := UnitBase(name)
	return len(ComponentEnds(base, Escape(id))) > 0
}

// SnapPrefix - каталог drop-in scope snap-приложения (накрывает и `<app>-...` того же snap, config.md «Известные ограничения»); ok=false - имя snap или приложения не подходит для имени юнита.
func SnapPrefix(snap, app string) (Unit, bool) {
	if !snapRe.MatchString(snap) || !snapRe.MatchString(app) {
		return Unit{}, false
	}
	u := unit("snap." + snap + "." + app + "-.scope.d")
	return u, len(u.Dir) <= maxDirName
}

// UnitPrefix - префикс имён юнитов и их тип (scope или service), который закрывает каталог drop-in.
func UnitPrefix(dir string) (prefix, typ string) {
	name := strings.TrimSuffix(dir, ".d")
	switch {
	case strings.HasSuffix(name, ".service"):
		return strings.TrimSuffix(name, ".service"), "service"
	default:
		return strings.TrimSuffix(name, ".scope"), "scope"
	}
}

// EnvFile - имя файла утилиты в ~/.config/environment.d: режим службы KDE.
const EnvFile = "90-per-app-routing.conf"

// KDEServiceMode - строка окружения, с которой KIO запускает приложения службой app-<id>@<uuid>.service: процесс рождается внутри юнита, и drop-in действует с первого пакета (в режиме scope процесс рождается до scope).
const KDEServiceMode = "KDE_APPLICATIONS_AS_SERVICE=1"

// EnvContent - файл окружения менеджера пользователя: маркер утилиты первой строкой.
func EnvContent() []byte {
	return []byte(marker.Prefix + "режим службы KDE для привязанных приложений; файл ведёт утилита\n" + KDEServiceMode + "\n")
}

const sliceKey = "Slice="

// Content - файл drop-in: маркер утилиты первой строкой, Slice группы в секции по типу юнита.
func Content(group, section string) []byte {
	return []byte(fmt.Sprintf("%sпривязка приложений к группе %s; файл ведёт утилита\n[%s]\n%s%s.slice\n", marker.Prefix, group, section, sliceKey, group))
}

// GroupOf - группа из строки Slice=<группа>.slice файла drop-in.
func GroupOf(data []byte) (string, bool) {
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, sliceKey); ok {
			if g, ok := strings.CutSuffix(strings.TrimSpace(v), ".slice"); ok && g != "" {
				return g, true
			}
		}
	}
	return "", false
}

// GroupApps - группа пользователя и её приложения из конфига.
type GroupApps struct {
	Name     string
	Apps     []string
	Prefixes []string // префиксы из конфига: имена каталогов drop-in без .d
}

// Dir - желаемый каталог drop-in: чья группа, какая секция, чей id (id приложения набора) и из какой записи apps он пришёл.
type Dir struct {
	Name    string
	Section string
	Group   string
	ID      string
	App     string
	Prefix  bool // каталог пришёл из prefixes группы, а не из набора id
}

// Conflict - каталог, на который претендуют несколько групп одного пользователя.
type Conflict struct {
	Dir    string
	Groups []string
	Apps   []string
	Prefix bool // среди претендентов есть prefixes
}

// Plan - желаемый набор каталогов drop-in всех групп одного пользователя.
type Plan struct {
	Want      map[string]Dir      // каталог -> владелец; без конфликтных
	Conflicts []Conflict          // каталоги, не записанные ни одной группе
	Members   map[string][]string // группа -> id набора (apps и соседи по исполняемому файлу)
	Notes     []string            // что не вошло в набор и почему
	Rejected  []Rejected          // префиксы без id набора группы: не записываются
}

// Warnings - предупреждения плана одного пользователя: каталоги, на которые претендуют несколько групп, и префиксы без id набора; текст общий для apply и интерфейса.
func (p Plan) Warnings(user string) []string {
	type shared struct {
		groups string
		apps   []string
		dirs   int
		prefix bool
	}
	by := map[string]*shared{}
	for _, c := range p.Conflicts {
		key := strings.Join(c.Groups, ", ")
		s := by[key]
		if s == nil {
			s = &shared{groups: key}
			by[key] = s
		}
		s.dirs++
		s.prefix = s.prefix || c.Prefix
		for _, a := range c.Apps {
			if !slices.Contains(s.apps, a) {
				s.apps = append(s.apps, a)
			}
		}
	}
	var out []string
	for _, key := range slices.Sorted(maps.Keys(by)) {
		s := by[key]
		slices.Sort(s.apps)
		if s.prefix {
			out = append(out, fmt.Sprintf("пользователь %s: группы %s претендуют на один каталог drop-in через prefixes или apps (приложения %s): drop-in не записан ни одной группе, каталогов %d", user, s.groups, strings.Join(s.apps, ", "), s.dirs))
			continue
		}
		out = append(out, fmt.Sprintf("пользователь %s: группы %s делят исполняемый файл (приложения %s): drop-in не записан ни одной группе, каталогов %d", user, s.groups, strings.Join(s.apps, ", "), s.dirs))
	}
	for _, x := range p.Rejected {
		out = append(out, fmt.Sprintf("пользователь %s: группа %s: префикс %q не содержит целым компонентом id из apps группы или соседа по исполняемому файлу: drop-in не записан", user, x.Group, x.Prefix))
	}
	return out
}

// Rejected - префикс группы, который не содержит целым компонентом ни одного id набора группы.
type Rejected struct{ Group, Prefix string }

// Compute строит набор: для каждого id группы из apps - четыре каталога по id; для найденного в ix ярлыка - ещё его соседи по исполняемому файлу и каталог snap. ix может быть nil: тогда остаются каталоги по самим id. Каталог, нужный двум группам, в Want не входит.
func Compute(groups []GroupApps, ix *desktop.Index) Plan {
	return ComputeScanned(groups, ix, true)
}

// ComputeScanned - Compute, у которого признак scanned говорит, удался ли поиск ярлыков: при неудаче префикс группы проверяется только по id из apps, соседи по исполняемому файлу в расчёт не идут (сами каталоги соседей строятся как прежде).
func ComputeScanned(groups []GroupApps, ix *desktop.Index, scanned bool) Plan {
	groups = append([]GroupApps(nil), groups...)
	sort.Slice(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
	p := Plan{Want: map[string]Dir{}, Members: map[string][]string{}}
	claims := map[string][]Dir{}
	for _, g := range groups {
		members, own := map[string]bool{}, map[string]bool{}
		for _, app := range g.Apps {
			own[app] = !Reserved(app)
			ids := []string{app}
			if ix != nil {
				ids = append(ids, ix.Neighbors(app)...)
			}
			for _, id := range ids {
				if members[id] {
					continue
				}
				if Reserved(id) {
					p.Notes = append(p.Notes, fmt.Sprintf("ярлык %q: id зарезервирован схемой имён юнитов, в набор группы %s не входит", id, g.Name))
					continue
				}
				members[id] = true
				for _, u := range p.units(id, ix) {
					claims[u.Dir] = append(claims[u.Dir], Dir{Name: u.Dir, Section: u.Section, Group: g.Name, ID: id, App: app})
				}
			}
		}
		ids := make([]string, 0, len(members))
		for id := range members {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		p.Members[g.Name] = ids
		pool := ids
		if !scanned {
			pool = pool[:0:0]
			for _, id := range ids {
				if own[id] {
					pool = append(pool, id)
				}
			}
		}
		for _, pre := range g.Prefixes {
			id, ok := prefixID(pre, pool)
			if !ok {
				p.Rejected = append(p.Rejected, Rejected{Group: g.Name, Prefix: pre})
				continue
			}
			dir := pre + ".d"
			claims[dir] = append(claims[dir], Dir{Name: dir, Section: Section(dir), Group: g.Name, ID: id, App: id, Prefix: true})
		}
	}
	names := make([]string, 0, len(claims))
	for d := range claims {
		names = append(names, d)
	}
	sort.Strings(names)
	for _, d := range names {
		cs := claims[d]
		owners := map[string]bool{}
		var gs, apps []string
		viaPrefix := false
		for _, c := range cs {
			viaPrefix = viaPrefix || c.Prefix
			if !owners[c.Group] {
				owners[c.Group] = true
				gs = append(gs, c.Group)
				apps = append(apps, c.App)
			}
		}
		if len(gs) > 1 {
			p.Conflicts = append(p.Conflicts, Conflict{Dir: d, Groups: gs, Apps: apps, Prefix: viaPrefix})
			continue
		}
		p.Want[d] = cs[0]
	}
	return p
}

// prefixID - первый (по порядку ids) id набора, которого префикс содержит целым компонентом.
func prefixID(prefix string, ids []string) (string, bool) {
	if ValidPrefix(prefix) != nil {
		return "", false
	}
	for _, id := range ids {
		if HasComponent(prefix, id) {
			return id, true
		}
	}
	return "", false
}

// units - каталоги одного id: четыре по схемам имён и, если действующий ярлык id - ярлык snapd, каталог snap.
func (p *Plan) units(id string, ix *desktop.Index) []Unit {
	var out []Unit
	for _, u := range Prefixes(id) {
		if len(u.Dir) <= maxDirName {
			out = append(out, u)
		}
	}
	if ix == nil {
		return out
	}
	e, ok := ix.Apps[id]
	if !ok || !e.Snap {
		return out
	}
	if u, ok := SnapPrefix(e.SnapName, e.SnapApp); ok {
		return append(out, u)
	}
	p.Notes = append(p.Notes, fmt.Sprintf("ярлык %s: имя snap не подходит для имени юнита, каталог snap не записан", e.Path))
	return out
}
