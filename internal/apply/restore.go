package apply

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"per-app-routing/internal/hooks"
)

// maxRestoreRounds - сколько раз сервис сверки повторяет сверку, пока приходят события сети.
const maxRestoreRounds = 5

// triggerIgnored - события NetworkManager, после которых маршруты не меняются.
var triggerIgnored = []string{"pre-up", "pre-down", "hostname", "connectivity-change"}

func pendingPath(p Paths) string { return filepath.Join(p.RunDir, "pending") }

// Restore - режим восстановления: для одного uid один проход (хук user@), для всех - поиск выпавших первым шагом и цикл, пока приходят события сети (сервис сверки и таймер).
func Restore(ctx context.Context, d Deps, p Paths, mode Mode) int {
	mode.Restore = true
	if mode.UID != nil {
		return Run(ctx, d, p, mode)
	}
	dropCode := d.restoreDropouts(ctx, p)
	code := CodeOK
	for range maxRestoreRounds {
		_ = os.Remove(pendingPath(p))
		code = Run(ctx, d, p, mode)
		if _, err := os.Lstat(pendingPath(p)); err != nil {
			break
		}
	}
	return max(code, dropCode)
}

// Close закрывает группы пользователя до старта его менеджера: снимает флаги, без блокировки и сети.
func Close(d Deps, uid uint32) int {
	if err := d.Flags.Close(uid); err != nil {
		_, _ = fmt.Fprintln(d.Stderr, err)
		return CodePartial
	}
	return CodeOK
}

// Trigger вызывает хук NetworkManager: ставит признак события и очередь сервиса сверки без ожидания задания; любой сбой - код 0, очередь NetworkManager не держится, подстрахует таймер.
func Trigger(ctx context.Context, d Deps, p Paths, action string) int {
	if slices.Contains(triggerIgnored, action) {
		return CodeOK
	}
	if err := os.MkdirAll(p.RunDir, 0o755); err != nil { // #nosec G301 -- каталог признака читаем всем
		_, _ = fmt.Fprintf(d.Stderr, "событие %q: %v\n", action, err)
		return CodeOK
	}
	f, err := os.OpenFile(pendingPath(p), os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 -- каталог под /run
	if err != nil {
		_, _ = fmt.Fprintf(d.Stderr, "событие %q: %v\n", action, err)
		return CodeOK
	}
	_ = f.Close()
	sm, err := d.System.Dial(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(d.Stderr, "событие %q: %v: сверку сделает таймер\n", action, err)
		return CodeOK
	}
	defer sm.Close()
	if err := sm.Enqueue(ctx, hooks.ServiceName); err != nil {
		_, _ = fmt.Fprintf(d.Stderr, "событие %q: %v: сверку сделает таймер\n", action, err)
	}
	return CodeOK
}
