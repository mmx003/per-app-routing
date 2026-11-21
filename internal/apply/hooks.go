package apply

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"per-app-routing/internal/hooks"
	"per-app-routing/internal/state"
)

// hookUIDs - пользователи, у которых нужен drop-in: владельцы групп состояния и прежние владельцы недоснятых групп.
func hookUIDs(st state.State) []uint32 {
	set := map[uint32]bool{}
	for _, g := range st.Groups {
		set[g.UID] = true
		for _, o := range g.Former {
			set[o.UID] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// hooks - последняя фаза apply: хуки и таймер стоят, пока в состоянии есть группы, и снимаются после последней.
func (r *run) hooks(cur state.State) {
	uids := hookUIDs(cur)
	if len(uids) == 0 {
		r.removeHooks()
		return
	}
	exe, err := r.d.Exe()
	if err == nil && !hooks.SafePath(exe) {
		err = fmt.Errorf("путь %q небезопасен для юнита и скрипта", exe)
	}
	if err == nil {
		err = r.d.TrustPath(exe)
	}
	if err != nil {
		r.warnf("хуки не изменены: бинарник: %v", err)
		return
	}
	r.installHooks(uids, exe)
}

// putHook пишет файл хука; ok=false - файл чужой или запись не вышла, сообщение уже напечатано.
func (r *run) putHook(path string, data []byte, perm os.FileMode) (changed, ok bool) {
	ch, err := hooks.Put(path, data, perm)
	switch {
	case errors.Is(err, hooks.ErrForeign):
		r.warnf("%s: чужой файл, не тронут", path)
		return false, false
	case err != nil:
		r.warnf("%s: %v", path, err)
		return false, false
	case ch:
		r.changed("записан %s", path)
	}
	return ch, true
}

// dropHook удаляет файл хука; чужой файл не трогается.
func (r *run) dropHook(path string) bool {
	ch, err := hooks.Remove(path)
	switch {
	case errors.Is(err, hooks.ErrForeign):
		r.info("%s: чужой файл, не тронут", path)
		return false
	case err != nil:
		r.warnf("%s: %v", path, err)
		return false
	case ch:
		r.changed("удалён %s", path)
	}
	return ch
}

func (r *run) dispatcherDirOK() bool {
	fi, err := os.Lstat(r.p.DispatcherDir)
	return err == nil && fi.IsDir()
}

// dropStaleDropIns снимает свои drop-in user@<uid> у uid не из keep и пустые каталоги .service.d.
func (r *run) dropStaleDropIns(keep map[string]bool) bool {
	paths, _ := filepath.Glob(filepath.Join(r.p.SystemDir, "user@*.service.d", hooks.DropInName))
	changed := false
	for _, p := range paths {
		if keep[p] {
			continue
		}
		if r.dropHook(p) {
			changed = true
		}
		if err := hooks.RemoveEmptyDir(filepath.Dir(p)); err != nil {
			r.warnf("%s: %v", filepath.Dir(p), err)
		}
	}
	return changed
}

func (r *run) installHooks(uids []uint32, exe string) {
	sys := r.p.SystemDir
	changed := false
	keep := map[string]bool{}
	for _, uid := range uids {
		p := filepath.Join(hooks.DropInDir(sys, uid), hooks.DropInName)
		keep[p] = true
		ch, _ := r.putHook(p, hooks.DropIn(exe, uid), 0o644)
		changed = changed || ch
	}
	_, svcOK := r.putHook(filepath.Join(sys, hooks.ServiceName), hooks.Service(exe), 0o644)
	_, timerOK := r.putHook(filepath.Join(sys, hooks.TimerName), hooks.Timer(), 0o644)
	// изменения юнитов сервиса и таймера учитываются ниже по NeedReload: Put сообщил о записи через changed
	if r.dispatcherDirOK() {
		ch, _ := r.putHook(filepath.Join(r.p.DispatcherDir, hooks.DispatcherName), hooks.Dispatcher(exe), 0o755)
		changed = changed || ch
	} else {
		r.warnf("каталог %s не найден - хук NetworkManager не установлен", r.p.DispatcherDir)
	}
	if r.dropStaleDropIns(keep) {
		changed = true
	}
	changed = changed || r.unitFilesChanged()
	sm, err := r.d.System.Dial(r.ctx)
	if err != nil {
		r.warnf("системный менеджер: %v: юниты не перечитаны, таймер не включён", err)
		return
	}
	defer sm.Close()
	reload := changed
	if !reload {
		units := []string{hooks.TimerName, hooks.ServiceName}
		for _, uid := range uids {
			units = append(units, hooks.UserUnit(uid))
		}
		for _, u := range units {
			if s, err := sm.Status(r.ctx, u); err == nil && s.NeedReload {
				reload = true
			}
		}
	}
	if reload {
		if err := sm.Reload(r.ctx); err != nil {
			r.warnf("системный менеджер: перечитывание: %v", err)
			return
		}
		r.changed("системный менеджер перечитан")
	}
	if !svcOK || !timerOK {
		return
	}
	s, err := sm.Status(r.ctx, hooks.TimerName)
	if err != nil {
		r.warnf("таймер %s: %v", hooks.TimerName, err)
		return
	}
	if !s.Enabled {
		if err := sm.Enable(r.ctx, hooks.TimerName); err != nil {
			r.warnf("включение таймера %s: %v", hooks.TimerName, err)
			return
		}
		r.changed("таймер %s включён", hooks.TimerName)
		// EnableUnitFiles не перечитывает юниты: без этого следующий apply перечитает их впустую
		if err := sm.Reload(r.ctx); err != nil {
			r.warnf("системный менеджер: перечитывание: %v", err)
			return
		}
	}
	if !s.Active {
		if err := sm.Start(r.ctx, hooks.TimerName); err != nil {
			r.warnf("запуск таймера %s: %v", hooks.TimerName, err)
			return
		}
		r.changed("таймер %s запущен", hooks.TimerName)
	}
}

// unitFilesChanged сообщает, что в этом запуске записаны юниты сервиса или таймера (запись уже внесена в r.changes).
func (r *run) unitFilesChanged() bool {
	for _, c := range r.changes {
		if c == "записан "+filepath.Join(r.p.SystemDir, hooks.ServiceName) || c == "записан "+filepath.Join(r.p.SystemDir, hooks.TimerName) {
			return true
		}
	}
	return false
}

func (r *run) removeHooks() {
	sys := r.p.SystemDir
	changed := r.dropStaleDropIns(nil)
	if r.dropHook(filepath.Join(r.p.DispatcherDir, hooks.DispatcherName)) {
		changed = true
	}
	timer, service := filepath.Join(sys, hooks.TimerName), filepath.Join(sys, hooks.ServiceName)
	timerExists, timerOwn, _ := hooks.Owned(timer)
	serviceExists, _, _ := hooks.Owned(service)
	if !changed && !timerExists && !serviceExists {
		return
	}
	var sm Manager
	if timerExists || serviceExists || changed {
		var err error
		if sm, err = r.d.System.Dial(r.ctx); err != nil {
			r.warnf("системный менеджер: %v: таймер и сервис не сняты", err)
			if changed {
				return
			}
			return
		}
		defer sm.Close()
	}
	if timerOwn && !r.stopTimer(sm) {
		return
	}
	for _, p := range []string{timer, service} {
		if r.dropHook(p) {
			changed = true
		}
	}
	if changed {
		if err := sm.Reload(r.ctx); err != nil {
			r.warnf("системный менеджер: перечитывание: %v", err)
			return
		}
		r.changed("системный менеджер перечитан")
	}
}

// stopTimer останавливает и выключает таймер до удаления его файла: Disable у юнита без файла не работает.
func (r *run) stopTimer(sm Manager) bool {
	s, err := sm.Status(r.ctx, hooks.TimerName)
	if err != nil {
		r.warnf("таймер %s: %v", hooks.TimerName, err)
		return false
	}
	if s.Active {
		if err := sm.Stop(r.ctx, hooks.TimerName); err != nil {
			r.warnf("остановка таймера %s: %v", hooks.TimerName, err)
			return false
		}
		r.changed("таймер %s остановлен", hooks.TimerName)
	}
	if s.Enabled {
		if err := sm.Disable(r.ctx, hooks.TimerName); err != nil {
			r.warnf("выключение таймера %s: %v", hooks.TimerName, err)
			return false
		}
		r.changed("таймер %s выключен", hooks.TimerName)
	}
	return true
}
