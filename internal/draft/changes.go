package draft

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/desktop"
	"per-app-routing/internal/hooks"
)

// Каталоги хуков по умолчанию, как у apply (DefaultPaths).
const (
	systemDir     = "/etc/systemd/system"
	dispatcherDir = "/etc/NetworkManager/dispatcher.d"
)

// SyncLine - последняя строка каждого отчёта: согласие дано на конфиг, а система сверяется с ним при любом apply.
const SyncLine = "apply также сверяет систему с конфигом и исправляет расхождения"

// ChangeInput - вход Changes: свои группы файла и черновика, число всех групп (с чужими) в обоих, индекс ярлыков, дом и uid пользователя.
type ChangeInput struct {
	FileOwn, DraftOwn []Group
	FileAll, DraftAll int
	Idx               *desktop.Index
	Scanned           bool
	Home              string
	UID               uint32
	Login             string
}

// FieldDiff - изменённое поле группы.
type FieldDiff struct{ Field, From, To string }

// GroupDiff - изменённая группа и её поля.
type GroupDiff struct {
	Name   string
	Fields []FieldDiff
}

// Report - что изменится при применении черновика: дельта своих групп и её следствия; Empty - дельты нет.
type Report struct {
	Added, Removed []string
	Changed        []GroupDiff
	Effects        []string
	Warnings       []string
	Empty          bool
}

func modeText(strict bool) string {
	if strict {
		return "без сети"
	}
	return "обычный маршрут"
}

func yesNo(b bool) string {
	if b {
		return "да"
	}
	return "нет"
}

func (g Group) summary() string {
	s := fmt.Sprintf("выход %s, локальная сеть %s, режим %s", g.Exit, yesNo(g.LAN), modeText(g.Strict))
	if len(g.Apps) > 0 {
		s += ", приложения " + strings.Join(slices.Sorted(slices.Values(g.Apps)), ", ")
	}
	if len(g.Prefixes) > 0 {
		s += ", префиксы " + strings.Join(slices.Sorted(slices.Values(g.Prefixes)), ", ")
	}
	return s
}

func setText(a []string) string {
	if len(a) == 0 {
		return "нет"
	}
	return strings.Join(slices.Sorted(slices.Values(a)), ", ")
}

func diffGroup(f, d Group) []FieldDiff {
	var out []FieldDiff
	if f.Exit != d.Exit {
		out = append(out, FieldDiff{"exit", f.Exit, d.Exit})
	}
	if f.LAN != d.LAN {
		out = append(out, FieldDiff{"lan", yesNo(f.LAN), yesNo(d.LAN)})
	}
	if f.Strict != d.Strict {
		out = append(out, FieldDiff{"strict", modeText(f.Strict), modeText(d.Strict)})
	}
	if !sameSet(f.Apps, d.Apps) {
		out = append(out, FieldDiff{"apps", setText(f.Apps), setText(d.Apps)})
	}
	if !sameSet(f.Prefixes, d.Prefixes) {
		out = append(out, FieldDiff{"prefixes", setText(f.Prefixes), setText(d.Prefixes)})
	}
	return out
}

func groupApps(gs []Group) []appbind.GroupApps {
	out := make([]appbind.GroupApps, len(gs))
	for i, g := range gs {
		out[i] = appbind.GroupApps{Name: g.Name, Apps: g.Apps, Prefixes: g.Prefixes}
	}
	return out
}

func hasApps(gs []Group) bool {
	return slices.ContainsFunc(gs, func(g Group) bool { return len(g.Apps) > 0 })
}

// Changes сравнивает свои группы черновика с файлом и перечисляет следствия применения; чистая функция, root и чтения системы не нужны.
func Changes(in ChangeInput) Report {
	byName := func(gs []Group) map[string]Group {
		m := map[string]Group{}
		for _, g := range gs {
			m[g.Name] = g
		}
		return m
	}
	file, dr := byName(in.FileOwn), byName(in.DraftOwn)
	var r Report
	var eff []string
	for _, n := range slices.Sorted(maps.Keys(dr)) {
		g := dr[n]
		f, ok := file[n]
		if !ok {
			r.Added = append(r.Added, n)
			eff = append(eff,
				fmt.Sprintf("группа %s: %s", n, g.summary()),
				fmt.Sprintf("группа %s: юнит %s", n, filepath.Join(in.Home, ".config/systemd/user", n+".slice")),
				fmt.Sprintf("группа %s: ip rule группы (lookup таблицы группы%s)", n, map[bool]string{true: ", при падении выхода prohibit", false: ""}[g.Strict]),
				fmt.Sprintf("группа %s: правило метки nft (таблица per_app_routing)", n),
				fmt.Sprintf("группа %s: masquerade через %s (таблица per_app_routing_nat)", n, g.Exit))
			continue
		}
		if fd := diffGroup(f, g); len(fd) > 0 {
			r.Changed = append(r.Changed, GroupDiff{Name: n, Fields: fd})
			for _, x := range fd {
				switch x.Field {
				case "exit":
					eff = append(eff, fmt.Sprintf("группа %s: masquerade и маршрут по умолчанию таблицы группы: %s -> %s", n, x.From, x.To))
				case "lan":
					eff = append(eff, fmt.Sprintf("группа %s: подсети локальной сети в таблице группы %s", n, map[bool]string{true: "добавляются", false: "снимаются"}[g.LAN]))
				case "strict":
					eff = append(eff, fmt.Sprintf("группа %s: ip rule prohibit при падении выхода %s", n, map[bool]string{true: "ставится", false: "снимается"}[g.Strict]))
				}
			}
		}
	}
	for _, n := range slices.Sorted(maps.Keys(file)) {
		if _, ok := dr[n]; !ok {
			r.Removed = append(r.Removed, n)
			eff = append(eff,
				fmt.Sprintf("группа %s: снимаются юнит slice, ip rule, правило метки nft и masquerade", n),
				fmt.Sprintf("группа %s: запущенные процессы останутся в slice до конца сеанса", n))
		}
	}
	r.Empty = len(r.Added)+len(r.Removed)+len(r.Changed) == 0

	pf := appbind.ComputeScanned(groupApps(in.FileOwn), in.Idx, in.Scanned)
	pd := appbind.ComputeScanned(groupApps(in.DraftOwn), in.Idx, in.Scanned)
	path := func(dir string) string { return filepath.Join(in.Home, ".config/systemd/user", dir, appbind.File) }
	for _, dir := range slices.Sorted(maps.Keys(pd.Want)) {
		w := pd.Want[dir]
		if o, ok := pf.Want[dir]; ok && o.Group == w.Group {
			continue
		}
		eff = append(eff, fmt.Sprintf("группа %s: drop-in %s записывается (приложение %s)", w.Group, path(dir), w.App))
	}
	for _, dir := range slices.Sorted(maps.Keys(pf.Want)) {
		w := pf.Want[dir]
		if o, ok := pd.Want[dir]; ok && o.Group == w.Group {
			continue
		}
		eff = append(eff, fmt.Sprintf("группа %s: drop-in %s снимается", w.Group, path(dir)))
	}
	env := filepath.Join(in.Home, ".config/environment.d", appbind.EnvFile)
	switch {
	case !hasApps(in.FileOwn) && hasApps(in.DraftOwn):
		eff = append(eff, fmt.Sprintf("файл режима службы KDE %s записывается", env))
	case hasApps(in.FileOwn) && !hasApps(in.DraftOwn):
		eff = append(eff, fmt.Sprintf("файл режима службы KDE %s снимается", env))
	}
	userHook := filepath.Join(hooks.DropInDir(systemDir, in.UID), hooks.DropInName)
	switch {
	case len(in.FileOwn) == 0 && len(in.DraftOwn) > 0:
		eff = append(eff, fmt.Sprintf("drop-in %s записывается (восстановление при входе)", userHook))
	case len(in.FileOwn) > 0 && len(in.DraftOwn) == 0:
		eff = append(eff, fmt.Sprintf("drop-in %s снимается", userHook))
	}
	svc := fmt.Sprintf("%s, %s и %s", filepath.Join(systemDir, hooks.ServiceName), filepath.Join(systemDir, hooks.TimerName), filepath.Join(dispatcherDir, hooks.DispatcherName))
	switch {
	case in.FileAll == 0 && in.DraftAll > 0:
		eff = append(eff, "хуки восстановления записываются: "+svc)
	case in.FileAll > 0 && in.DraftAll == 0:
		eff = append(eff, "хуки восстановления снимаются: "+svc)
	}
	r.Effects = append(eff, SyncLine)

	r.Warnings = pd.Warnings(in.Login)
	if !in.Scanned {
		r.Warnings = append(r.Warnings, "соседи по исполняемому файлу не найдены: список drop-in неполный")
	}
	return r
}
