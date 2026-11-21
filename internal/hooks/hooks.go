// Package hooks - файлы, которыми pa apply ставит восстановление: drop-in user@<uid>.service, скрипт dispatcher NetworkManager, сервис и таймер сверки.
package hooks

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"golang.org/x/sys/unix"

	"per-app-routing/internal/atomicfile"
	"per-app-routing/internal/marker"
	"per-app-routing/internal/userunit"
)

// Имена файлов хуков.
const (
	DropInName     = "90-per-app-routing.conf"
	DispatcherName = "90-per-app-routing"
	ServiceName    = "per-app-routing-restore.service"
	TimerName      = "per-app-routing-restore.timer"
)

// ErrForeign - файл по пути хука не помечен утилитой: чужой файл не перезаписывается и не удаляется.
var ErrForeign = errors.New("файл не от утилиты")

const maxFile = 64 << 10

var safePath = regexp.MustCompile(`^/[A-Za-z0-9._/+-]+$`)

// SafePath сообщает, что путь можно писать в ExecStart и в одинарные кавычки sh без экранирования.
func SafePath(p string) bool { return safePath.MatchString(p) }

// UserUnit - имя юнита менеджера пользователя.
func UserUnit(uid uint32) string { return fmt.Sprintf("user@%d.service", uid) }

// DropInDir - каталог drop-in юнита user@<uid>.service под корнем systemd.
func DropInDir(systemDir string, uid uint32) string {
	return filepath.Join(systemDir, UserUnit(uid)+".d")
}

// DropIn - drop-in user@<uid>.service: ExecStartPre закрывает группы (rm, а не утилита: сбой или пропажа бинарника не оставляет slice открытым по флагу прошлого экземпляра), ExecStartPost открывает; "-" - сбой не мешает входу, "+" - полные права.
func DropIn(exe string, uid uint32) []byte {
	return []byte(fmt.Sprintf(marker.Prefix+"drop-in %s; файл ведёт утилита\n[Service]\nExecStartPre=-+rm -rf -- %s\nExecStartPost=-+%s restore --uid %d\n",
		UserUnit(uid), userunit.FlagUserDir(uid), exe, uid))
}

// Service - сервис сверки: пересобирает таблицы и правила по снимку последнего применённого.
func Service(exe string) []byte {
	return []byte(fmt.Sprintf(marker.Prefix+"сверка групп; файл ведёт утилита\n[Unit]\nDescription=per-app-routing: restore groups\nStartLimitIntervalSec=0\n"+
		"[Service]\nType=oneshot\nExecStart=%s restore\nTimeoutStartSec=90\nLogLevelMax=notice\n", exe))
}

// Timer - таймер сверки: первая сверка через 10 с после загрузки, дальше каждые 15 с (с запуском - в пределах 30 с, NFR-001).
func Timer() []byte {
	return []byte(marker.Prefix + "таймер сверки групп; файл ведёт утилита\n[Unit]\nDescription=per-app-routing: periodic restore\n" +
		"[Timer]\nOnBootSec=10s\nOnUnitActiveSec=15s\nAccuracySec=1s\nUnit=" + ServiceName + "\n[Install]\nWantedBy=timers.target\n")
}

// Dispatcher - скрипт dispatcher.d NetworkManager: только вызывает бинарник, ни ip, ни nft, ни systemctl.
func Dispatcher(exe string) []byte {
	return []byte(fmt.Sprintf("#!/bin/sh\n"+marker.Prefix+"скрипт NetworkManager; файл ведёт утилита\nexec '%s' restore --trigger \"$2\"\n", exe))
}

// IsOwn сообщает, что файл помечен утилитой: маркер в первой строке, а после shebang - во второй.
func IsOwn(data []byte) bool {
	first, rest, _ := bytes.Cut(data, []byte("\n"))
	if bytes.HasPrefix(first, []byte("#!")) {
		return marker.IsOwn(rest)
	}
	return marker.IsOwn(data)
}

// read читает файл хука без следования по симлинку; файла нет - exists=false; симлинк и не обычный файл - ErrForeign.
func read(path string) (data []byte, mode os.FileMode, exists bool, err error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	if !fi.Mode().IsRegular() {
		return nil, 0, true, fmt.Errorf("%s: %w", path, ErrForeign)
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, 0, true, fmt.Errorf("%s: %w", path, ErrForeign)
		}
		return nil, 0, true, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxFile))
	if err != nil {
		return nil, 0, true, err
	}
	if b == nil {
		b = []byte{}
	}
	return b, fi.Mode().Perm(), true, nil
}

// Put записывает файл хука, если он отличается от want по содержимому или правам; changed - файл записан. Чужой файл - ErrForeign, файл не тронут.
func Put(path string, want []byte, perm os.FileMode) (changed bool, err error) {
	cur, mode, exists, err := read(path)
	if err != nil {
		return false, err
	}
	if exists && !IsOwn(cur) {
		return false, fmt.Errorf("%s: %w", path, ErrForeign)
	}
	if exists && bytes.Equal(cur, want) && mode == perm {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- каталог systemd читаем всем
		return false, err
	}
	return true, atomicfile.Write(path, want, perm)
}

// Remove удаляет файл хука; файла нет - changed=false, чужой - ErrForeign.
func Remove(path string) (changed bool, err error) {
	cur, _, exists, err := read(path)
	if err != nil || !exists {
		return false, err
	}
	if !IsOwn(cur) {
		return false, fmt.Errorf("%s: %w", path, ErrForeign)
	}
	if err := os.Remove(path); err != nil {
		return false, err
	}
	return true, atomicfile.SyncDir(filepath.Dir(path))
}

// Owned сообщает, есть ли файл по пути и помечен ли он утилитой.
func Owned(path string) (exists, own bool, err error) {
	cur, _, exists, err := read(path)
	if err != nil {
		if errors.Is(err, ErrForeign) {
			return true, false, nil
		}
		return false, false, err
	}
	return exists, exists && IsOwn(cur), nil
}

// RemoveEmptyDir снимает каталог, если он пуст; непустой и отсутствующий - не ошибка.
func RemoveEmptyDir(dir string) error {
	err := os.Remove(dir)
	if err == nil || errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTEMPTY) {
		return nil
	}
	return err
}
