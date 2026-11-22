package grouprun

import (
	"context"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/dropout"
)

// Пределы чтения cgroup юнита: каталоги внутри юнита создаёт сам пользователь (как в обходе поиска выпавших).
const (
	maxCgroupDepth = 4
	maxCgroupDirs  = 256
	maxAncestry    = 128
)

// Hint - что предложить пользователю для ушедшего юнита.
type Hint int

const (
	HintNone    Hint = iota // схема имени не распознана
	HintPrefix              // prefixes: id набора группы стоит в имени юнита целым компонентом
	HintApps                // apps: id выведен из схемы имени запускателя
	HintCovered             // имя юнита уже накрыто привязкой группы, менеджер её не применил
)

// Departure - юнит вне группы, в который ушёл процесс команды.
type Departure struct {
	Unit  string
	Hint  Hint
	Value string // префикс или id по Hint
}

// Lines - сообщение пользователю: уход, строка для конфига, дальнейший шаг; без префикса источника.
func (d Departure) Lines(group string) []string {
	head := fmt.Sprintf("процесс команды ушёл из группы %s в юнит %s", group, d.Unit)
	switch d.Hint {
	case HintPrefix:
		return []string{head, fmt.Sprintf("добавьте в группу %s в конфиге: prefixes: ['%s']", group, d.Value), "затем sudo pa apply и перезапуск приложения"}
	case HintApps:
		return []string{head, fmt.Sprintf("добавьте в группу %s в конфиге: apps: ['%s']", group, d.Value), "затем sudo pa apply и перезапуск приложения"}
	case HintCovered:
		return []string{head, "имя юнита уже накрыто привязкой группы, но менеджер её не применил: выполните systemctl --user daemon-reload и перезапустите приложение"}
	}
	return []string{head, "схема имени не распознана, сообщите о ней"}
}

// ControlGroups - то, что трекеру нужно от менеджера: путь cgroup юнита.
type ControlGroups interface {
	ControlGroup(ctx context.Context, unit string) (string, error)
}

// Tracker решает по юниту, ушёл ли в него процесс команды: помнит названные юниты (каждый один раз).
type Tracker struct {
	Group  string
	UID    uint32
	Self   int      // pid pa run: корень цепочки родителей
	Groups []string // группа запуска и другие группы пользователя: юнит в их slice не уход
	Set    dropout.Set
	Proc   fs.FS // /proc
	Cgroup fs.FS // /sys/fs/cgroup
	Mgr    ControlGroups

	reported map[string]bool
}

// Check проверяет юнит по сигналу менеджера. Сообщается scope или service вне slice групп пользователя, в котором есть потомок команды (цепочка родителей до pa run). Юнит без процессов, без пути cgroup, исчезнувший или уже названный - не уход; ошибки чтения юнита не уход тоже: юнит мог завершиться между сигналом и чтением.
func (t *Tracker) Check(ctx context.Context, unit string) (Departure, bool) {
	if _, typ := appbind.UnitBase(unit); typ == "" || t.reported[unit] {
		return Departure{}, false
	}
	cg, err := t.Mgr.ControlGroup(ctx, unit)
	if err != nil || cg == "" {
		return Departure{}, false
	}
	top, ok := topSlice(cg, t.UID)
	if !ok || dropout.InGroup(top, t.Groups) {
		return Departure{}, false
	}
	if !t.hasDescendant(cg) {
		return Departure{}, false
	}
	if t.reported == nil {
		t.reported = map[string]bool{}
	}
	t.reported[unit] = true
	return t.depart(unit), true
}

func (t *Tracker) depart(unit string) Departure {
	if t.Set.Covers(unit) {
		return Departure{Unit: unit, Hint: HintCovered}
	}
	if m, ok := t.Set.Match(unit); ok && m.Prefix != "" {
		return Departure{Unit: unit, Hint: HintPrefix, Value: m.Prefix}
	}
	if id, ok := appbind.LauncherID(unit); ok {
		return Departure{Unit: unit, Hint: HintApps, Value: id}
	}
	return Departure{Unit: unit, Hint: HintNone}
}

// topSlice - slice верхнего уровня под user@<uid>.service из пути cgroup юнита (пусто - юнит лежит прямо под менеджером); ok=false - юнит не под менеджером этого пользователя.
func topSlice(cg string, uid uint32) (top string, ok bool) {
	rest, ok := strings.CutPrefix(cg, "/"+dropout.CgroupDir(uid)+"/")
	if !ok {
		return "", false
	}
	first, more, _ := strings.Cut(rest, "/")
	if more == "" || !strings.HasSuffix(first, ".slice") {
		return "", true
	}
	return first, true
}

// hasDescendant - в cgroup юнита (и вложенных, в пределах) есть процесс, чья цепочка родителей доходит до pa run.
func (t *Tracker) hasDescendant(cg string) bool {
	dirs := 0
	var walk func(dir string, depth int) bool
	walk = func(dir string, depth int) bool {
		dirs++
		data, err := fs.ReadFile(t.Cgroup, dir+"/cgroup.procs")
		if err == nil {
			for _, f := range strings.Fields(string(data)) {
				if pid, err := strconv.Atoi(f); err == nil && t.descends(pid) {
					return true
				}
			}
		}
		if depth >= maxCgroupDepth {
			return false
		}
		ents, err := fs.ReadDir(t.Cgroup, dir)
		if err != nil {
			return false
		}
		for _, e := range ents {
			if dirs >= maxCgroupDirs {
				return false
			}
			if e.IsDir() && walk(dir+"/"+e.Name(), depth+1) {
				return true
			}
		}
		return false
	}
	return walk(strings.Trim(cg, "/"), 0)
}

// descends - pa run среди предков pid (сам pa run не в счёт: он не в юните ухода).
func (t *Tracker) descends(pid int) bool {
	for i := 0; i < maxAncestry && pid > 1; i++ {
		ppid, ok := parentOf(t.Proc, pid)
		if !ok {
			return false
		}
		if ppid == t.Self {
			return true
		}
		pid = ppid
	}
	return false
}

// parentOf читает ppid из /proc/<pid>/stat: имя процесса в скобках может содержать пробелы и скобки, поэтому поля считаются после последней ")".
func parentOf(proc fs.FS, pid int) (int, bool) {
	data, err := fs.ReadFile(proc, strconv.Itoa(pid)+"/stat")
	if err != nil {
		return 0, false
	}
	s := string(data)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(f[1])
	return ppid, err == nil
}
