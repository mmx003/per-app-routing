package hooks

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Exe - реальный путь запущенного бинарника после разрешения симлинков.
func Exe() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// Trust проверяет бинарник для хуков: файл и все каталоги до корня принадлежат root и не открыты на запись группе и остальным, файловая система без noexec.
func Trust(path string) error { return trust(path, 0, "/", unix.Statfs) }

// TrustFrom - Trust с владельцем owner и верхним каталогом top (включительно): шов для теста на дереве не от root.
func TrustFrom(path string, owner uint32, top string) error {
	return trust(path, owner, top, unix.Statfs)
}

func trust(path string, owner uint32, top string, statfs func(string, *unix.Statfs_t) error) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("путь бинарника %q не абсолютный и не нормализованный", path)
	}
	if !SafePath(path) {
		return fmt.Errorf("путь бинарника %q: допустимы только буквы, цифры и . _ / + -", path)
	}
	if err := checkOwned(path, owner, false); err != nil {
		return err
	}
	var st unix.Statfs_t
	if err := statfs(path, &st); err != nil {
		return fmt.Errorf("файловая система %s: %w", path, err)
	}
	if st.Flags&unix.ST_NOEXEC != 0 {
		return fmt.Errorf("%s: файловая система смонтирована с noexec", path)
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if err := checkOwned(dir, owner, true); err != nil {
			return err
		}
		if dir == top || dir == "/" {
			return nil
		}
	}
}

func checkOwned(path string, owner uint32, dir bool) error {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	kind := st.Mode & unix.S_IFMT
	switch {
	case dir && kind != unix.S_IFDIR:
		return fmt.Errorf("%s: не каталог", path)
	case !dir && kind != unix.S_IFREG:
		return errors.New(path + ": не обычный файл")
	case st.Uid != owner:
		return fmt.Errorf("%s: владелец uid %d, нужен %d", path, st.Uid, owner)
	case st.Mode&0o022 != 0:
		return fmt.Errorf("%s: открыт на запись группе или остальным (права %04o)", path, st.Mode&0o7777)
	}
	return nil
}
