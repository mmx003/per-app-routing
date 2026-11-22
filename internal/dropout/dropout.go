// Package dropout ищет приложения групп, выпавшие из своей группы: юнит с id приложения целым компонентом в имени, который лежит вне slice групп пользователя и не накрыт drop-in утилиты. Поиск только читает cgroup и drop-in в доме пользователя (ADR-0001, п. 14).
package dropout

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"strconv"
	"strings"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/userunit"
)

// Пределы обхода дерева cgroup пользователя: каталоги в нём создаёт сам пользователь (как у скана ярлыков, config.md).
const (
	MaxDepth   = 8
	MaxEntries = 10000
)

// CgroupDir - каталог менеджера пользователя в иерархии cgroup v2 от её корня.
func CgroupDir(uid uint32) string {
	return fmt.Sprintf("user.slice/user-%d.slice/user@%d.service", uid, uid)
}

// Unit - юнит приложения в дереве cgroup: имя и slice верхнего уровня (пусто - юнит лежит прямо под менеджером).
type Unit struct{ Name, Top string }

// Tree - итог обхода дерева пользователя.
type Tree struct {
	Units    []Unit
	LoggedIn bool   // каталог user@<uid>.service есть
	Cut      string // обход оборван пределом: причина; найденное до обрыва в Units
	Err      error  // первый сбой чтения; остальные только в ErrCount
	ErrCount int
}

// Complete - дерево обойдено целиком и без сбоев: юнит, которого в нём нет, действительно исчез.
func (t Tree) Complete() bool { return t.Cut == "" && t.Err == nil }

// InGroup - slice верхнего уровня называет группу из списка: юнит в ней не выпавший.
func InGroup(top string, groups []string) bool {
	g, ok := strings.CutSuffix(top, ".slice")
	return ok && slices.Contains(groups, g)
}

type walker struct {
	fsys    fs.FS
	groups  []string
	entries int
	t       *Tree
	stop    bool
}

// Walk обходит дерево cgroup пользователя: внутрь slice заходит, внутрь юнита (*.scope, *.service) нет; slice групп пропускает - лежащее в них выпавшим не бывает и предел не тратит. Каталог исчез между чтениями - не ошибка; пользователь не вошёл (каталога нет) - норма.
func Walk(fsys fs.FS, uid uint32, groups []string) Tree {
	root := CgroupDir(uid)
	var t Tree
	if _, err := fs.Stat(fsys, root); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			t.fail(err)
		}
		return t
	}
	t.LoggedIn = true
	w := &walker{fsys: fsys, groups: groups, t: &t}
	w.dir(root, "", 0)
	return t
}

func (t *Tree) fail(err error) {
	if t.Err == nil {
		t.Err = err
	}
	t.ErrCount++
}

// dir читает каталог глубины depth (корень - 0): его потомки на глубине depth+1.
func (w *walker) dir(path, top string, depth int) {
	ents, err := fs.ReadDir(w.fsys, path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			w.t.fail(err)
		}
		return
	}
	for _, e := range ents {
		if w.stop {
			return
		}
		if !e.IsDir() {
			continue
		}
		if w.entries >= MaxEntries {
			w.t.Cut = fmt.Sprintf("больше %d записей", MaxEntries)
			w.stop = true
			return
		}
		w.entries++
		name := e.Name()
		switch {
		case strings.HasSuffix(name, ".scope"), strings.HasSuffix(name, ".service"):
			w.t.Units = append(w.t.Units, Unit{Name: name, Top: top})
		case strings.HasSuffix(name, ".slice"):
			t := top
			if depth == 0 {
				if InGroup(name, w.groups) {
					continue
				}
				t = name
			}
			if depth+2 > MaxDepth {
				w.t.Cut = fmt.Sprintf("глубина больше %d", MaxDepth)
				continue
			}
			w.dir(path+"/"+name, t, depth+1)
		}
	}
}

// UserSearch - итог поиска выпавших у одного пользователя.
type UserSearch struct {
	Found    []Dropout
	Cut      string // обход cgroup оборван пределом: причина
	Err      error  // первый сбой чтения cgroup
	ErrCount int
	ListErr  error // сбой чтения drop-in: выпавших не искали
	LoggedIn bool
	Complete bool // дерево обойдено целиком и drop-in прочитаны: юнита, которого в итоге нет, больше нет
}

// SearchUser ищет выпавших у пользователя: обход cgroup, затем (пользователь вошёл) действующие drop-in утилиты по его группам и сверка юнитов с ними. Только читает; сообщённое и уведомления - дело вызывающего.
func SearchUser(cg fs.FS, uid uint32, groups []string, list func() ([]userunit.DropIn, error)) UserSearch {
	tree := Walk(cg, uid, groups)
	s := UserSearch{Cut: tree.Cut, Err: tree.Err, ErrCount: tree.ErrCount, LoggedIn: tree.LoggedIn, Complete: tree.Complete()}
	if !tree.LoggedIn {
		return s
	}
	dropIns, err := list()
	if err != nil {
		s.ListErr, s.Complete = err, false
		return s
	}
	s.Found = Find(NewSet(dropIns, groups), tree.Units, groups)
	return s
}

// Procs обходит cgroup.procs каталога и вложенных каталогов (глубина не больше maxDepth, каталогов не больше maxDirs) и зовёт visit по каждому pid; false из visit останавливает обход. cut - обход оборван пределом, есть непрочитанные каталоги; err - первый сбой чтения, кроме «каталога нет» (он считается пустым). Только читает.
func Procs(fsys fs.FS, dir string, maxDepth, maxDirs int, visit func(pid int) bool) (cut bool, err error) {
	dirs := 0
	var walk func(dir string, depth int) bool
	walk = func(dir string, depth int) bool {
		dirs++
		data, rerr := fs.ReadFile(fsys, dir+"/cgroup.procs")
		if rerr != nil && !errors.Is(rerr, fs.ErrNotExist) && err == nil {
			err = rerr
		}
		for _, f := range strings.Fields(string(data)) {
			if pid, aerr := strconv.Atoi(f); aerr == nil && !visit(pid) {
				return false
			}
		}
		ents, rerr := fs.ReadDir(fsys, dir)
		if rerr != nil {
			if !errors.Is(rerr, fs.ErrNotExist) && err == nil {
				err = rerr
			}
			return true
		}
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			if depth >= maxDepth || dirs >= maxDirs {
				cut = true
				continue
			}
			if !walk(dir+"/"+e.Name(), depth+1) {
				return false
			}
		}
		return true
	}
	walk(strings.Trim(dir, "/"), 0)
	return cut, err
}

// Set - что утилита привела к группам у пользователя: id наборов по группам и каталоги drop-in, которые действуют.
type Set struct {
	ids  []setID
	dirs map[string]bool
}

type setID struct{ group, id string } // id экранированный, как в имени юнита

// NewSet читает действующие drop-in утилиты: каталог без симлинка и чужого владельца, файл с маркером, чей Slice= называет группу пользователя. Содержимое файла в доме не доверяется дальше этого: чужая группа файл из набора выводит.
func NewSet(dropIns []userunit.DropIn, groups []string) Set {
	s := Set{dirs: map[string]bool{}}
	seen := map[setID]bool{}
	for _, d := range dropIns {
		if !d.Own || d.Err != nil {
			continue
		}
		g, ok := appbind.GroupOf(d.Data)
		if !ok || !slices.Contains(groups, g) {
			continue
		}
		s.dirs[d.Dir] = true
		if id, ok := idOfDir(d.Dir); ok && !seen[setID{g, id}] {
			seen[setID{g, id}] = true
			s.ids = append(s.ids, setID{g, id})
		}
	}
	sort.Slice(s.ids, func(i, j int) bool {
		if s.ids[i].group != s.ids[j].group {
			return s.ids[i].group < s.ids[j].group
		}
		return s.ids[i].id < s.ids[j].id
	})
	return s
}

// idOfDir - id из каталога app-<id>@.service.d (его apply пишет на каждый id набора, схема однозначна) и имя snap из snap.<snap>.<app>-.scope.d; остальные каталоги набора id не называют.
func idOfDir(dir string) (string, bool) {
	if rest, ok := strings.CutPrefix(dir, "app-"); ok {
		if id, ok := strings.CutSuffix(rest, "@.service.d"); ok && id != "" {
			return id, true
		}
	}
	if rest, ok := strings.CutPrefix(dir, "snap."); ok && strings.HasSuffix(dir, "-.scope.d") {
		if snap, _, ok := strings.Cut(rest, "."); ok && snap != "" {
			return snap, true
		}
	}
	return "", false
}

// Covered - имя юнита накрыто каталогом из dirs по правилу поиска drop-in systemd (systemd.unit(5)): полное имя, шаблон x@.service, усечение по дефисам.
func Covered(dirs map[string]bool, base, typ string) bool {
	suffix := "." + typ + ".d"
	if dirs[base+suffix] {
		return true
	}
	if i := strings.IndexByte(base, '@'); typ == "service" && i >= 0 && dirs[base[:i+1]+suffix] {
		return true
	}
	for i := 0; i < len(base); i++ {
		if base[i] == '-' && dirs[base[:i+1]+suffix] {
			return true
		}
	}
	return false
}

// Dropout - выпавший юнит: группа и id, чьим он назван, и готовый префикс; пустой префикс - вывести его нельзя.
type Dropout struct {
	Group  string
	ID     string // как в имени drop-in: экранированный
	Unit   string
	Prefix string
}

// Find выбирает из юнитов выпавшие: не в slice группы пользователя, не накрытые drop-in утилиты, с id набора целым компонентом. Юнит с id двух групп - один раз, группа первая по имени.
func Find(set Set, units []Unit, groups []string) []Dropout {
	var out []Dropout
	for _, u := range units {
		if InGroup(u.Top, groups) {
			continue
		}
		if set.Covers(u.Name) {
			continue
		}
		if d, ok := set.Match(u.Name); ok {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return out[i].Unit < out[j].Unit
	})
	return out
}

// Covers - имя юнита накрыто каталогом drop-in набора (Covered).
func (s Set) Covers(name string) bool {
	base, typ := appbind.UnitBase(name)
	return typ != "" && Covered(s.dirs, base, typ)
}

// Match - первый id набора, который имя юнита содержит целым компонентом, и готовый префикс (пустой - вывести его нельзя, Derive); ok=false - id набора в имени нет или это не scope и не service.
func (s Set) Match(name string) (Dropout, bool) {
	base, typ := appbind.UnitBase(name)
	if typ == "" {
		return Dropout{}, false
	}
	var d Dropout
	for _, x := range s.ids {
		ends := appbind.ComponentEnds(base, x.id)
		if len(ends) == 0 || (d.Group != "" && x.group != d.Group) {
			continue
		}
		if d.Group == "" {
			d = Dropout{Group: x.group, ID: x.id, Unit: name}
		}
		if p, ok := Derive(base, typ, ends); ok {
			d.ID, d.Prefix = x.id, p
			return d, true
		}
	}
	return d, d.Group != ""
}

// Derive выводит готовый префикс по концам вхождений id: за id идёт - (имя режется сразу после него) либо @ у экземпляра шаблона (<имя>@.service); вывод, не проходящий проверку поля prefixes, - не префикс.
func Derive(base, typ string, ends []int) (string, bool) {
	for _, end := range ends {
		var p string
		switch {
		case end < len(base) && base[end] == '-':
			p = base[:end+1] + "." + typ
		case end < len(base) && base[end] == '@' && typ == "service":
			p = base[:end+1] + ".service"
		default:
			continue
		}
		if appbind.ValidPrefix(p) == nil {
			return p, true
		}
	}
	return "", false
}
