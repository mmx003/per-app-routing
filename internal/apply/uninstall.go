package apply

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"per-app-routing/internal/config"
)

// Uninstall снимает всё, что поставила утилита, как apply пустого конфига; файл конфига не читается и не меняется. Код 0 - снимок состояния удаляется, и повторная установка пакета группы сама не применит.
func Uninstall(ctx context.Context, d Deps, p Paths) int {
	r := newRun(ctx, d, p, Mode{})
	defer r.closeManagers()
	return r.report(r.uninstall())
}

func (r *run) uninstall() int {
	if r.d.Euid != 0 {
		r.logf("pa uninstall: нужен root (sudo pa uninstall)")
		return CodeNotRoot
	}
	if _, err := os.Lstat(r.p.StateDir); errors.Is(err, fs.ErrNotExist) {
		return CodeOK
	}
	// Ждёт, как хуки: при удалении пакета блокировку может держать сверка таймера.
	unlock, err := r.d.LockWait(r.ctx, r.p.StateDir)
	if err != nil {
		r.logf("состояние: %v", err)
		return CodePartial
	}
	defer unlock()
	statePath := filepath.Join(r.p.StateDir, "state.json")
	if _, err := os.Lstat(statePath); errors.Is(err, fs.ErrNotExist) {
		return CodeOK
	}
	if code := r.applyConfig(config.Config{}); code != CodeOK {
		r.logf("снято не всё: снимок состояния %s оставлен", r.p.StateDir)
		return code
	}
	if err := os.Remove(statePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.logf("состояние: %v", err)
		return CodePartial
	}
	return CodeOK
}
