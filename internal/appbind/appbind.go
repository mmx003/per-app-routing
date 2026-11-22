// Package appbind - привязка приложений к группе: имена каталогов drop-in менеджера пользователя, их содержимое и желаемый набор группы.
package appbind

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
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

// SnapPrefix - каталог drop-in scope snap-приложения; ok=false - имя snap или приложения не подходит для имени юнита.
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

// ServiceModeSet - окружение менеджера уже содержит режим службы KDE.
func ServiceModeSet(env []string) bool {
	return slices.Contains(env, KDEServiceMode)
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
	Name string
	Apps []string
}

// Dir - желаемый каталог drop-in: чья группа, какая секция, чей id (id приложения набора) и из какой записи apps он пришёл.
type Dir struct {
	Name    string
	Section string
	Group   string
	ID      string
	App     string
}

// Conflict - каталог, на который претендуют несколько групп одного пользователя.
type Conflict struct {
	Dir    string
	Groups []string
	Apps   []string
}

// Plan - желаемый набор каталогов drop-in всех групп одного пользователя.
type Plan struct {
	Want      map[string]Dir      // каталог -> владелец; без конфликтных
	Conflicts []Conflict          // каталоги, не записанные ни одной группе
	Members   map[string][]string // группа -> id набора (apps и соседи по исполняемому файлу)
	Notes     []string            // что не вошло в набор и почему
}

// Compute строит набор: для каждого id группы из apps - четыре каталога по id; для найденного в ix ярлыка - ещё его соседи по исполняемому файлу и каталог snap. ix может быть nil: тогда остаются каталоги по самим id. Каталог, нужный двум группам, в Want не входит.
func Compute(groups []GroupApps, ix *desktop.Index) Plan {
	groups = append([]GroupApps(nil), groups...)
	sort.Slice(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
	p := Plan{Want: map[string]Dir{}, Members: map[string][]string{}}
	claims := map[string][]Dir{}
	for _, g := range groups {
		members := map[string]bool{}
		for _, app := range g.Apps {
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
		for _, c := range cs {
			if !owners[c.Group] {
				owners[c.Group] = true
				gs = append(gs, c.Group)
				apps = append(apps, c.App)
			}
		}
		if len(gs) > 1 {
			p.Conflicts = append(p.Conflicts, Conflict{Dir: d, Groups: gs, Apps: apps})
			continue
		}
		p.Want[d] = cs[0]
	}
	return p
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
