package userunit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Flags - флаги «группа открыта» под каталогом Dir (в работе - FlagDir): <Dir>/<uid>/<группа>; пишет root, читает менеджер пользователя.
type Flags struct{ Dir string }

// LiveFlags - флаги настоящей системы: путь тот же, что в AssertPathExists юнита.
func LiveFlags() Flags { return Flags{Dir: FlagDir} }

func mkdir755(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- каталог читает менеджер пользователя
		return err
	}
	return os.Chmod(dir, 0o755) // #nosec G302 -- каталог читает менеджер пользователя; права не зависят от umask
}

// Open ставит флаг группы: после него slice группы может стартовать.
func (f Flags) Open(uid uint32, group string) error {
	dir := filepath.Join(f.Dir, fmt.Sprint(uid))
	for _, d := range []string{filepath.Dir(f.Dir), f.Dir, dir} {
		if err := mkdir755(d); err != nil {
			return fmt.Errorf("флаг группы %s: %w", group, err)
		}
	}
	fl, err := os.OpenFile(filepath.Join(dir, group), os.O_CREATE|os.O_WRONLY, 0o644) // #nosec G302 G304 -- каталог флагов под /run, имя группы проверено конфигом
	if err != nil {
		return fmt.Errorf("флаг группы %s: %w", group, err)
	}
	if err := fl.Chmod(0o644); err != nil { // #nosec G302 -- флаг читает менеджер пользователя
		_ = fl.Close()
		return fmt.Errorf("флаг группы %s: %w", group, err)
	}
	return fl.Close()
}

// Drop снимает флаг одной группы: открытая группа, чей slice не стартовал, снова закрыта; флага нет - не ошибка.
func (f Flags) Drop(uid uint32, group string) error {
	err := os.Remove(filepath.Join(f.Dir, fmt.Sprint(uid), group))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("флаг группы %s: %w", group, err)
	}
	return nil
}

// Close снимает флаги всех групп пользователя uid; флагов нет - не ошибка.
func (f Flags) Close(uid uint32) error {
	if err := os.RemoveAll(filepath.Join(f.Dir, fmt.Sprint(uid))); err != nil {
		return fmt.Errorf("флаги пользователя %d: %w", uid, err)
	}
	return nil
}
