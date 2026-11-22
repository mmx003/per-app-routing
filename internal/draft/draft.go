// Package draft - черновик конфига: правки своих групп поверх файла, который читал интерфейс. Чужие группы и строки файла черновик не меняет (render.go); что изменится - changes.go. Только данные: файлов не пишет, системы не касается.
package draft

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sort"

	"per-app-routing/internal/config"
)

// Group - группа пользователя с полями конфига.
type Group struct {
	Name     string
	User     string // логин как в файле (у новой группы - логин пользователя интерфейса)
	Exit     string
	LAN      bool
	Strict   bool
	Apps     []string
	Prefixes []string
}

// Equal - группы равны по значению: Apps и Prefixes как множества (порядок записи не различает).
func (g Group) Equal(o Group) bool {
	return g.Name == o.Name && g.User == o.User && g.Exit == o.Exit && g.LAN == o.LAN && g.Strict == o.Strict &&
		sameSet(g.Apps, o.Apps) && sameSet(g.Prefixes, o.Prefixes)
}

func sameSet(a, b []string) bool {
	a, b = slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b))
	return slices.Equal(a, b)
}

// Clone - копия с собственными срезами.
func (g Group) Clone() Group {
	g.Apps, g.Prefixes = slices.Clone(g.Apps), slices.Clone(g.Prefixes)
	return g
}

func fromConfig(c config.Group) Group {
	return Group{Name: c.Name, User: c.User, Exit: c.Exit, LAN: c.LAN, Strict: c.Strict, Apps: slices.Clone(c.Apps), Prefixes: slices.Clone(c.Prefixes)}
}

// IsOwn - группа принадлежит пользователю с этим uid и логином: user группы даёт uid по /etc/passwd (поиск удался - UID и Home заполнены), при неудачном поиске - совпадение логина (как сверка пользователя в config.md, «Формат»).
func IsOwn(g config.Group, uid uint32, login string) bool {
	if g.UID != 0 || g.Home != "" {
		return g.UID == uid
	}
	return g.User == login
}

// State - состояние группы для главного экрана.
type State int

// Состояния группы: правки относительно файла и код последнего применения этого сеанса.
const (
	Applied State = iota // группа равна файлу, последнее применение прошло без отказов
	Partial              // группа равна файлу, последний apply вернул не 0
	Changed              // группа отличается от файла или её там нет
)

// Draft - файл конфига как его прочёл интерфейс и правки своих групп поверх него.
type Draft struct {
	path   string
	base   []byte // содержимое файла; nil - файла нет
	exists bool
	uid    uint32
	login  string
	lookup config.Lookup

	file    []Group           // свои группы файла, по имени
	foreign map[string]bool   // имена чужих групп файла
	edits   map[string]*Group // правка: значение - группа задана, nil - группа удалена
	order   []string          // порядок создания групп, которых в файле нет
}

// Open читает файл в черновик: data - содержимое (exists=false - файла нет, черновик пуст), разбор - config.Parse с lookup, как у apply; ошибки разбора возвращаются как есть, черновика при них нет.
func Open(path string, data []byte, exists bool, uid uint32, login string, lookup config.Lookup) (*Draft, []error) {
	d := &Draft{path: path, uid: uid, login: login, lookup: lookup, edits: map[string]*Group{}}
	if errs := d.load(data, exists); errs != nil {
		return nil, errs
	}
	return d, nil
}

func (d *Draft) load(data []byte, exists bool) []error {
	d.base, d.exists = nil, false
	d.file, d.foreign = nil, map[string]bool{}
	if !exists {
		return nil
	}
	cfg, errs := config.Parse(d.path, data, d.lookup)
	if len(errs) > 0 {
		return errs
	}
	d.base, d.exists = slices.Clone(data), true
	for _, g := range cfg.Groups {
		if IsOwn(g, d.uid, d.login) {
			d.file = append(d.file, fromConfig(g))
		} else {
			d.foreign[g.Name] = true
		}
	}
	return nil
}

// Path - путь файла конфига.
func (d *Draft) Path() string { return d.path }

// UID и Login - пользователь интерфейса.
func (d *Draft) UID() uint32 { return d.uid }

// Login - логин пользователя интерфейса: его получают новые группы в поле user.
func (d *Draft) Login() string { return d.login }

// Base - содержимое файла на момент чтения (nil - файла нет).
func (d *Draft) Base() []byte { return d.base }

// Expect - значение --expect: sha256 прочитанного файла или none.
func (d *Draft) Expect() string {
	if !d.exists {
		return "none"
	}
	s := sha256.Sum256(d.base)
	return hex.EncodeToString(s[:])
}

func (d *Draft) fileGroup(name string) (Group, bool) {
	for _, g := range d.file {
		if g.Name == name {
			return g, true
		}
	}
	return Group{}, false
}

// FileOwn - свои группы файла по имени.
func (d *Draft) FileOwn() []Group {
	out := make([]Group, len(d.file))
	for i, g := range d.file {
		out[i] = g.Clone()
	}
	return out
}

// Own - свои группы черновика (файл с правками) по имени.
func (d *Draft) Own() []Group {
	var out []Group
	for _, g := range d.file {
		if e, ok := d.edits[g.Name]; ok {
			if e != nil {
				out = append(out, e.Clone())
			}
			continue
		}
		out = append(out, g.Clone())
	}
	for _, n := range d.order {
		if _, inFile := d.fileGroup(n); inFile {
			continue
		}
		if e := d.edits[n]; e != nil {
			out = append(out, e.Clone())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get - своя группа черновика по имени.
func (d *Draft) Get(name string) (Group, bool) {
	for _, g := range d.Own() {
		if g.Name == name {
			return g, true
		}
	}
	return Group{}, false
}

// Foreign - число чужих групп файла.
func (d *Draft) Foreign() int { return len(d.foreign) }

// FileTotal и Total - число всех групп (своих и чужих) в файле и в черновике.
func (d *Draft) FileTotal() int { return len(d.file) + len(d.foreign) }

// Total - число всех групп черновика.
func (d *Draft) Total() int { return len(d.Own()) + len(d.foreign) }

// Deleted - имена своих групп файла, которых в черновике нет.
func (d *Draft) Deleted() []string {
	var out []string
	for _, g := range d.file {
		if e, ok := d.edits[g.Name]; ok && e == nil {
			out = append(out, g.Name)
		}
	}
	return out
}

// Put записывает группу: новую или правку существующей (имя, освобождённое удалением, - правка той же записи); значение, равное файлу, снимает правку.
func (d *Draft) Put(g Group) {
	g = g.Clone()
	if f, ok := d.fileGroup(g.Name); ok {
		if f.Equal(g) {
			delete(d.edits, g.Name)
			return
		}
		d.edits[g.Name] = &g
		return
	}
	if !slices.Contains(d.order, g.Name) {
		d.order = append(d.order, g.Name)
	}
	d.edits[g.Name] = &g
}

// Delete удаляет свою группу из черновика: группу файла - правкой «удалена», новую - снятием правки.
func (d *Draft) Delete(name string) {
	if _, ok := d.fileGroup(name); ok {
		d.edits[name] = nil
		return
	}
	delete(d.edits, name)
	d.order = slices.DeleteFunc(d.order, func(n string) bool { return n == name })
}

// NameFree - имя можно дать новой группе: форма и резерв (config.CheckGroupName), не занято ни своей группой черновика, ни чужой группой файла; своя, удалённая в этом черновике, - свободна.
func (d *Draft) NameFree(name string) error {
	if err := config.CheckGroupName(name); err != nil {
		return err
	}
	if d.foreign[name] {
		return errForeignName
	}
	if _, ok := d.Get(name); ok {
		return errTakenName
	}
	return nil
}

// Dirty - черновик отличается от файла (Render не равен прочитанному).
func (d *Draft) Dirty() bool {
	out, err := d.Render()
	return err != nil || !bytes.Equal(out, d.base)
}

// State - состояние своей группы: Changed - отличается от файла или её там нет; Partial - равна файлу, а lastCode (код последнего применения этого сеанса) не 0; иначе Applied.
func (d *Draft) State(name string, lastCode int) State {
	f, inFile := d.fileGroup(name)
	if g, ok := d.Get(name); !ok || !inFile || !f.Equal(g) {
		return Changed
	}
	if lastCode != 0 {
		return Partial
	}
	return Applied
}

// Rebase переносит черновик на новое содержимое файла (его изменили после чтения): правки своих групп остаются поверх нового файла, чужие группы берутся из него. Ошибки разбора - как Open; при них черновик прежний.
func (d *Draft) Rebase(data []byte, exists bool) []error {
	next := &Draft{path: d.path, uid: d.uid, login: d.login, lookup: d.lookup, edits: map[string]*Group{}}
	if errs := next.load(data, exists); errs != nil {
		return errs
	}
	// Правка группы, равной новому файлу, лишняя; удаление группы, которой в новом файле нет, - тоже.
	for name, e := range d.edits {
		if e == nil {
			if _, ok := next.fileGroup(name); ok {
				next.edits[name] = nil
			}
			continue
		}
		next.Put(*e)
	}
	for _, n := range d.order {
		if e := next.edits[n]; e != nil && !slices.Contains(next.order, n) {
			next.order = append(next.order, n)
		}
	}
	*d = *next
	return nil
}
