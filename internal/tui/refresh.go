package tui

import (
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/desktop"
	"per-app-routing/internal/dropout"
	"per-app-routing/internal/userunit"
)

const maxProcLines = 200

func sliceDir(uid uint32, group string) string {
	return dropout.CgroupDir(uid) + "/" + userunit.UnitName(group)
}

// countProcs считает процессы в slice каждой группы: root не нужен, каталога нет - 0.
func countProcs(cg fs.FS, uid uint32, names []string) map[string]procCount {
	out := map[string]procCount{}
	for _, n := range names {
		var c procCount
		c.cut, c.err = dropout.Procs(cg, sliceDir(uid, n), dropout.MaxDepth, dropout.MaxEntries, func(int) bool {
			c.n++
			return true
		})
		out[n] = c
	}
	return out
}

// listProcs - pid и команды процессов slice группы: первые maxProcLines, остальные числом; процесс, ушедший между чтениями, пропускается.
func listProcs(cg, proc fs.FS, uid uint32, group string) procListMsg {
	msg := procListMsg{group: group, ok: true}
	var pids []int
	cut, err := dropout.Procs(cg, sliceDir(uid, group), dropout.MaxDepth, dropout.MaxEntries, func(pid int) bool {
		pids = append(pids, pid)
		return true
	})
	msg.cut, msg.err = cut, err
	for i, pid := range pids {
		if i >= maxProcLines {
			msg.more = len(pids) - maxProcLines
			break
		}
		if c := procCommand(proc, pid); c != "" {
			msg.items = append(msg.items, strconv.Itoa(pid)+" "+c)
		}
	}
	return msg
}

func procCommand(proc fs.FS, pid int) string {
	b, err := fs.ReadFile(proc, fmt.Sprintf("%d/cmdline", pid))
	if err != nil {
		return ""
	}
	if s := strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " ")); s != "" {
		return s
	}
	c, err := fs.ReadFile(proc, fmt.Sprintf("%d/comm", pid))
	if err != nil {
		return ""
	}
	return "[" + strings.TrimSpace(string(c)) + "]"
}

type appItem struct{ id, name, key string }

// buildApps - ярлыки для выбора: приложения, не скрытые из меню, с id, пригодным для привязки; порядок по имени, затем по id.
func buildApps(idx *desktop.Index) []appItem {
	if idx == nil {
		return nil
	}
	var out []appItem
	for id, e := range idx.Apps {
		if e.Type != "Application" || e.NoDisplay || appbind.ValidID(id) != nil {
			continue
		}
		name := e.Name
		if name == "" {
			name = id
		}
		out = append(out, appItem{id: id, name: name, key: strings.ToLower(id + " " + e.Name)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].name != out[j].name {
			return out[i].name < out[j].name
		}
		return out[i].id < out[j].id
	})
	return out
}
