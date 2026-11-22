package apply

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/config"
	"per-app-routing/internal/desktop"
	"per-app-routing/internal/state"
	"per-app-routing/internal/userunit"
)

// appsPlan - итог сверки привязки приложений у одного пользователя: нужен после перечитывания менеджера для предупреждения о запущенных приложениях.
type appsPlan struct {
	plan appbind.Plan
	prot map[string]bool
	user string
}

func (r *run) groupsOf(uid uint32) []*group {
	var out []*group
	for _, g := range r.all {
		if g.cfg.UID == uid {
			out = append(out, g)
		}
	}
	return out
}

// syncApps приводит drop-in приложений пользователя к конфигу: пишет набор каждой группы, чей юнит slice записан и чьи выходы известны, и снимает файлы утилиты, которых в желаемом наборе нет; changed - файлы изменились, менеджеру нужен Reload. Группа, которая пропущена, упала или удержана, - защищённая: её файлы не пишутся и не снимаются.
func (r *run) syncApps(uid uint32, m Manager, home string, gid uint32) (bool, *appsPlan) {
	r.walked[uid] = true
	var ga []appbind.GroupApps
	prot := map[string]bool{}
	scan := false
	groups := r.groupsOf(uid)
	for _, g := range groups {
		ga = append(ga, appbind.GroupApps{Name: g.cfg.Name, Apps: g.cfg.Apps, Prefixes: g.cfg.Prefixes})
		switch {
		case g.failed || g.held:
			prot[g.cfg.Name] = true
		case len(g.cfg.Apps) > 0:
			scan = true
		}
	}
	user := groups[0].cfg.User
	var idx *desktop.Index
	scanned := false
	if scan {
		env, envErr := m.Environment(r.ctx)
		if envErr != nil {
			r.warnf("окружение менеджера пользователя %s: %v: каталоги ярлыков по умолчанию", user, envErr)
			env = nil
		}
		idx, scanned = r.scanDesktops(uid, env, home, user)
		if r.syncEnvFile(uid, gid, home, user, envWrite) && envErr == nil && r.envFileUnread(m, uid, home) {
			r.info("пользователь %s: выйдите из сеанса и войдите снова: KDE начнёт запускать приложения службами", user)
		}
	} else {
		r.syncEnvFile(uid, gid, home, user, envHeldOf(groups))
	}
	plan := appbind.ComputeScanned(ga, idx, scanned)
	for _, n := range slices.Compact(slices.Sorted(slices.Values(plan.Notes))) {
		r.info("%s", n)
	}
	r.warnConflicts(user, plan)
	r.warnRejected(user, plan)
	if scanned {
		r.warnApps(groups, plan, idx)
	}
	changed := r.writeApps(uid, gid, home, plan, prot)
	r.wants[uid] = plan.Want
	if r.sweep(uid, home, prot, plan.Want, false, false) > 0 {
		changed = true
	}
	return changed, &appsPlan{plan: plan, prot: prot, user: user}
}

// envFileUnread - файл новее старта менеджера, то есть сеанс его не читал; Environment менеджера не признак: его обновляет daemon-reload. Время неизвестно - true.
func (r *run) envFileUnread(m Manager, uid uint32, home string) bool {
	started, err := m.StartTime(r.ctx)
	if err != nil {
		return true
	}
	written, err := r.d.EnvFiles.ModTime(home, uid)
	return err != nil || written.After(started)
}

// scanDesktops ищет ярлыки по окружению менеджера пользователя (nil - умолчания XDG); scanned=false - поиск не удался, предупреждать об отсутствующем ярлыке нельзя.
func (r *run) scanDesktops(uid uint32, env []string, home, user string) (*desktop.Index, bool) {
	idx, errs := r.d.Desktops.Scan(home, uid, env)
	for _, e := range errs {
		r.warnf("пользователь %s: %v", user, e)
	}
	if idx != nil {
		for _, n := range idx.Notes {
			r.info("%s", n)
		}
	}
	return idx, len(errs) == 0
}

type envWant int

const (
	envKeep   envWant = iota // у пользователя есть группа с apps, а писать файл нельзя (группа защищена или gid неизвестен, как в sweepRest): не пишется и не снимается
	envWrite                 // есть незащищённая группа с apps; единственный источник - вызов syncApps с gid
	envRemove                // групп с apps у пользователя нет
)

// envHeldOf - что делать с файлом режима службы, когда писать его нельзя (syncApps без незащищённой группы, sweepRest без gid пользователя): только envKeep или envRemove, запись - отдельный вызов с envWrite.
func envHeldOf(groups []*group) envWant {
	for _, g := range groups {
		if len(g.cfg.Apps) > 0 {
			return envKeep
		}
	}
	return envRemove
}

// syncEnvFile приводит файл режима службы KDE пользователя к желаемому; результат - файл утилиты на месте (записан или уже лежит). Менеджер он не перечитывает: environment.d читается при старте менеджера.
func (r *run) syncEnvFile(uid, gid uint32, home, who string, want envWant) bool {
	path := filepath.Join(home, ".config/environment.d", appbind.EnvFile)
	switch want {
	case envWrite:
		ch, err := r.d.EnvFiles.Write(home, uid, gid, appbind.EnvContent())
		switch {
		case errors.Is(err, userunit.ErrForeign):
			r.warnf("%s: чужой файл, не тронут: режим службы KDE не включён", path)
			return false
		case err != nil:
			r.warnf("пользователь %s: режим службы KDE, файл %s: %v", who, path, err)
			return false
		case ch:
			r.changed("пользователь %s: записан файл режима службы KDE %s", who, path)
		}
		return true
	case envRemove:
		ch, err := r.d.EnvFiles.Remove(home, uid)
		switch {
		case errors.Is(err, userunit.ErrForeign):
			r.warnf("%s: чужой файл, не тронут", path)
		case err != nil:
			r.warnf("пользователь %s: режим службы KDE, файл %s: %v", who, path, err)
		case ch:
			r.changed("пользователь %s: снят файл режима службы KDE %s", who, path)
		}
	}
	return false
}

func (r *run) warnConflicts(user string, p appbind.Plan) {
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
	for _, key := range slices.Sorted(maps.Keys(by)) {
		s := by[key]
		slices.Sort(s.apps)
		if s.prefix {
			r.warnf("пользователь %s: группы %s претендуют на один каталог drop-in через prefixes или apps (приложения %s): drop-in не записан ни одной группе, каталогов %d", user, s.groups, strings.Join(s.apps, ", "), s.dirs)
			continue
		}
		r.warnf("пользователь %s: группы %s делят исполняемый файл (приложения %s): drop-in не записан ни одной группе, каталогов %d", user, s.groups, strings.Join(s.apps, ", "), s.dirs)
	}
}

// warnRejected - префикс, в имени которого нет целым компонентом ни одного id набора группы, не пишется: каталог вроде app-gnome-.scope.d увёл бы в группу все приложения оболочки. Группа без apps префиксов не получает.
func (r *run) warnRejected(user string, p appbind.Plan) {
	for _, x := range p.Rejected {
		r.warnf("пользователь %s: группа %s: префикс %q не содержит целым компонентом id из apps группы или соседа по исполняемому файлу: drop-in не записан", user, x.Group, x.Prefix)
	}
}

// warnApps - предупреждения о привязанных приложениях; печатаются при каждом apply, пока условие держится, код не меняют.
func (r *run) warnApps(groups []*group, p appbind.Plan, idx *desktop.Index) {
	for _, g := range groups {
		if g.failed || g.held {
			continue
		}
		for _, app := range g.cfg.Apps {
			if _, ok := idx.Apps[app]; !ok {
				r.info("группа %s: приложение %s удалено - ярлыка нет, каталоги по id остаются: установленное позже попадёт в группу", g.cfg.Name, app)
			}
		}
		for _, id := range p.Members[g.cfg.Name] {
			if e, ok := idx.Apps[id]; ok && e.DBusActivatable {
				r.info("группа %s: приложение %s: DBusActivatable=true - на GNOME и KDE 6 запуск через шину D-Bus пройдёт мимо группы, поддержки нет", g.cfg.Name, id)
			}
		}
	}
}

// writeApps пишет желаемые каталоги незащищённых групп; результат - записано ли что-то.
func (r *run) writeApps(uid, gid uint32, home string, p appbind.Plan, prot map[string]bool) bool {
	wrote := map[string]int{}
	for _, name := range slices.Sorted(maps.Keys(p.Want)) {
		w := p.Want[name]
		if prot[w.Group] {
			continue
		}
		ch, err := r.d.DropIns.Write(home, uid, gid, name, appbind.Content(w.Group, w.Section))
		switch {
		case errors.Is(err, userunit.ErrForeign):
			r.warnf("%s: чужой файл, не тронут", dropInPath(home, name))
		case err != nil:
			r.warnf("группа %s: drop-in %s: %v", w.Group, name, err)
		case ch:
			wrote[w.Group]++
		}
	}
	for _, g := range slices.Sorted(maps.Keys(wrote)) {
		r.changed("группа %s: drop-in приложений записано %d", g, wrote[g])
	}
	return len(wrote) > 0
}

func dropInPath(home, dir string) string {
	return filepath.Join(home, ".config/systemd/user", dir, appbind.File)
}

// ownedBy - группа есть в конфиге и принадлежит пользователю: её файлы сверяет units.
func (r *run) ownedBy(uid uint32, group string) bool {
	g := r.groupNamed(group)
	return g != nil && g.cfg.UID == uid
}

func (r *run) groupNamed(name string) *group {
	for _, g := range r.all {
		if g.cfg.Name == name {
			return g
		}
	}
	return nil
}

// formerOwner - uid числится прежним владельцем группы, которая осталась в конфиге у другого пользователя: юнит slice у него ещё стоит.
func (r *run) formerOwner(uid uint32, group string) bool {
	g := r.groupNamed(group)
	if g == nil || g.cfg.UID == uid {
		return false
	}
	return slices.ContainsFunc(r.cur.Groups[group].Former, func(o state.Owner) bool { return o.UID == uid })
}

// sweep снимает файлы утилиты вне желаемого набора, кроме защищённых и тех, чей юнит slice ещё стоит; один механизм для проходов units (final=false) и sweepRest (final=true, когда известно, снимутся ли юниты прежних владельцев); не снятое по сбою запоминается в appsLeft.
func (r *run) sweep(uid uint32, home string, prot map[string]bool, want map[string]appbind.Dir, final, marksOK bool) int {
	list, err := r.d.DropIns.List(home, uid)
	if err != nil {
		r.warnf("drop-in приложений uid %d: %v", uid, err)
		r.markLeft(uid)
		return 0
	}
	removed := map[string]int{}
	for _, d := range list {
		if !d.Own {
			continue
		}
		group, _ := appbind.GroupOf(d.Data)
		_, inWant := want[d.Dir]
		switch {
		case r.ownedBy(uid, group):
			if final || inWant || prot[group] {
				continue
			}
		case inWant:
			if !r.holds(uid, group) {
				r.warnf("%s: Slice= называет группу %q, которой пользователь не владеет: файл не тронут, снятие группы не откладывается", dropInPath(home, d.Dir), group)
			}
			r.left(group, uid)
			continue
		case r.formerOwner(uid, group):
			if !final {
				r.deferred[uid] = true
				continue
			}
			if r.groupNamed(group).failed || !marksOK {
				continue
			}
		}
		if d.Err != nil {
			r.warnf("%s: каталог drop-in - симлинк или чужой владелец, файл не тронут", dropInPath(home, d.Dir))
			r.left(group, uid)
			continue
		}
		ch, err := r.d.DropIns.Remove(home, uid, d.Dir)
		switch {
		case err != nil:
			r.warnf("%s: %v", dropInPath(home, d.Dir), err)
			r.left(group, uid)
		case ch:
			removed[group]++
		}
	}
	n := 0
	for _, g := range slices.Sorted(maps.Keys(removed)) {
		r.changed("группа %s: drop-in приложений снято %d", g, removed[g])
		n += removed[g]
	}
	return n
}

// holds - группа числится за пользователем: в конфиге его, либо в состоянии он её владелец или прежний владелец. Имя группы в файле лежит в доме пользователя и записано им самим: чужой группе отсрочку снятия такой файл не даёт.
func (r *run) holds(uid uint32, group string) bool {
	if r.ownedBy(uid, group) {
		return true
	}
	sg, ok := r.cur.Groups[group]
	return ok && (sg.UID == uid || slices.ContainsFunc(sg.Former, func(o state.Owner) bool { return o.UID == uid }))
}

// left откладывает снятие группы, у которой у пользователя остался файл; группе, которой пользователь не владеет, отсрочки нет.
func (r *run) left(group string, uid uint32) {
	if !r.holds(uid, group) {
		return
	}
	if r.appsLeft[group] == nil {
		r.appsLeft[group] = map[uint32]bool{}
	}
	r.appsLeft[group][uid] = true
}

// markLeft - у пользователя не удалось даже перечислить drop-in: снятие всех его групп и его самого как прежнего владельца откладывается.
func (r *run) markLeft(uid uint32) {
	for name, sg := range r.cur.Groups {
		if sg.UID == uid || slices.ContainsFunc(sg.Former, func(o state.Owner) bool { return o.UID == uid }) {
			r.left(name, uid)
		}
	}
}

// sweepRest снимает drop-in после converge, когда известно, загружено ли правило метки: у пользователей, которых units не обошёл (прежние владельцы, владельцы снятых групп, пользователи пропущенных групп), и у обойденных, оставивших файлы прежнего владельца на потом. Не пишет ничего: без юнита slice группы drop-in класть нельзя.
func (r *run) sweepRest(marksOK bool) {
	set := map[uint32]bool{}
	for _, g := range r.all {
		set[g.cfg.UID] = true
	}
	for _, sg := range r.cur.Groups {
		set[sg.UID] = true
		for _, o := range sg.Former {
			set[o.UID] = true
		}
	}
	for _, uid := range slices.Sorted(maps.Keys(set)) {
		if r.walked[uid] && !r.deferred[uid] {
			continue
		}
		home, ok := r.homeOf(uid)
		if !ok {
			continue
		}
		prot, want := map[string]bool{}, r.wants[uid]
		if !r.walked[uid] {
			var ga []appbind.GroupApps
			for _, g := range r.groupsOf(uid) {
				prot[g.cfg.Name] = true
				ga = append(ga, appbind.GroupApps{Name: g.cfg.Name, Apps: g.cfg.Apps, Prefixes: g.cfg.Prefixes})
			}
			want = appbind.Compute(ga, nil).Want
		}
		if r.sweep(uid, home, prot, want, true, marksOK) > 0 {
			r.reloadAfterSweep(uid)
		}
		if !r.walked[uid] {
			r.syncEnvFile(uid, 0, home, fmt.Sprintf("uid %d", uid), envHeldOf(r.groupsOf(uid)))
		}
	}
}

// homeOf - дом пользователя: из конфига, иначе по uid из состояния; пользователя нет - снимать нечего.
func (r *run) homeOf(uid uint32) (string, bool) {
	if gs := r.groupsOf(uid); len(gs) > 0 {
		return gs[0].cfg.Home, true
	}
	u, err := r.d.LookupUID(uid)
	switch {
	case errors.Is(err, config.ErrNoUser):
		return "", false
	case err != nil:
		r.warnf("пользователь uid %d: %v: drop-in приложений не сняты", uid, err)
		r.markLeft(uid)
		return "", false
	}
	return u.Home, true
}

func (r *run) reloadAfterSweep(uid uint32) {
	m, err := r.manager(uid)
	switch {
	case errors.Is(err, userunit.ErrNotRunning):
		return
	case err != nil:
		r.warnf("менеджер пользователя uid %d: %v: юниты не перечитаны", uid, err)
		return
	}
	if err := m.Reload(r.ctx); err != nil {
		r.warnf("пользователь uid %d: перечитывание юнитов: %v", uid, err)
		return
	}
	r.changed("пользователь uid %d: юниты перечитаны", uid)
}

// warnRunning: приложение набора уже запущено вне slice группы - drop-in действует только на новые юниты.
func (r *run) warnRunning(m Manager, p *appsPlan) {
	type owner struct{ group, app string }
	owners := map[userunit.UnitPrefix]owner{}
	for _, name := range slices.Sorted(maps.Keys(p.plan.Want)) {
		w := p.plan.Want[name]
		if p.prot[w.Group] {
			continue
		}
		prefix, typ := appbind.UnitPrefix(name)
		owners[userunit.UnitPrefix{Prefix: prefix, Type: typ}] = owner{w.Group, w.App}
	}
	if len(owners) == 0 {
		return
	}
	units, err := m.Units(r.ctx, slices.Collect(maps.Keys(owners)))
	if err != nil {
		r.info("список юнитов пользователя %s: %v", p.user, err)
		return
	}
	for _, u := range units {
		o := owners[u.Prefix]
		if u.Slice != o.group+".slice" {
			r.info("закройте %s полностью и запустите заново: %s работает вне группы %s", o.app, u.Name, o.group)
		}
	}
}
