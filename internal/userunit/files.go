package userunit

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"per-app-routing/internal/marker"
	"per-app-routing/internal/safefs"
)

var (
	// ErrSymlink - в пути к каталогу юнита симлинк или выход за каталог.
	ErrSymlink = errors.New("симлинк в пути")
	// ErrForeign - файл юнита не помечен утилитой: чужой файл не перезаписывается и не удаляется.
	ErrForeign = errors.New("файл юнита не от утилиты")
)

const (
	maxUnitFile = 64 << 10
	resolve     = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS
)

var unitDirParts = []string{".config", "systemd", "user"}

func openat2(dirfd int, path string, flags, mode uint64) (int, error) {
	return safefs.Openat2(dirfd, path, flags, mode, resolve)
}

func isLink(err error) bool { return errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EXDEV) }

// openUnitDir открывает ~/.config/systemd/user.
func openUnitDir(home string, uid, gid uint32, create bool) (int, error) {
	return openHomeDir(home, uid, gid, unitDirParts, create)
}

// openHomeDir: дом открывается обычным путём (им распоряжается root) с проверкой владельца, дальше каждый компонент parts идёт через openat2 без симлинков; create - недостающие создаются 0700 с владельцем пользователя.
func openHomeDir(home string, uid, gid uint32, parts []string, create bool) (int, error) {
	fd, err := safefs.OpenHome(home, uid)
	if err != nil {
		return -1, err
	}
	for _, part := range parts {
		next, err := openat2(fd, part, unix.O_DIRECTORY|unix.O_RDONLY, 0)
		if errors.Is(err, unix.ENOENT) && create {
			if err = mkdirOwned(fd, part, uid, gid); err == nil {
				next, err = openat2(fd, part, unix.O_DIRECTORY|unix.O_RDONLY, 0)
			}
		}
		_ = unix.Close(fd)
		if err != nil {
			if isLink(err) {
				return -1, fmt.Errorf("%s/%s: %w", home, part, ErrSymlink)
			}
			return -1, fmt.Errorf("%s/%s: %w", home, part, err)
		}
		fd = next
	}
	return fd, nil
}

// mkdirOwned создаёт каталог 0700 и отдаёт его пользователю только через дескриптор каталога: имя между mkdir и chown не подменить.
func mkdirOwned(dirfd int, name string, uid, gid uint32) error {
	created := true
	if err := unix.Mkdirat(dirfd, name, 0o700); errors.Is(err, unix.EEXIST) {
		created = false
	} else if err != nil {
		return err
	}
	fd, err := openat2(dirfd, name, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	self := uint32(os.Geteuid()) // #nosec G115 -- euid неотрицателен
	if st.Uid != self {
		if created {
			return fmt.Errorf("каталог %s подменён: владелец uid %d, ждали %d", name, st.Uid, self)
		}
		return nil
	}
	if !created && st.Uid == uid {
		return nil
	}
	return unix.Fchown(fd, int(uid), int(gid)) // #nosec G115 -- uid и gid из /etc/passwd
}

// readUnit читает файл юнита через открытый каталог; файла нет - (nil, nil).
func readUnit(dirfd int, name string) ([]byte, error) {
	fd, err := openat2(dirfd, name, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		if isLink(err) {
			return nil, fmt.Errorf("%s: %w", name, ErrSymlink)
		}
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	b, err := safefs.ReadRegular(fd, name, maxUnitFile)
	// Не обычный файл и файл больше предела утилита не пишет: для неё это чужой файл.
	if errors.Is(err, safefs.ErrNotRegular) || errors.Is(err, safefs.ErrTooBig) {
		return nil, fmt.Errorf("%w: %w", ErrForeign, err)
	}
	return b, err
}

// WriteSlice записывает юнит slice группы в каталог пользователя; содержимое совпало - файл не трогается (changed=false).
func WriteSlice(home string, uid, gid uint32, group string) (changed bool, err error) {
	dirfd, err := openUnitDir(home, uid, gid, true)
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	name, data := UnitName(group), SliceUnit(group, uid)
	cur, err := readUnit(dirfd, name)
	if err != nil {
		return false, err
	}
	if cur != nil && bytes.Equal(cur, data) {
		return false, nil
	}
	if cur != nil && !marker.IsOwn(cur) {
		return false, fmt.Errorf("%s/%s/%s: %w", home, strings.Join(unitDirParts, "/"), name, ErrForeign)
	}
	if err := writeFile(dirfd, name, data, uid, gid); err != nil {
		return false, err
	}
	return true, unix.Fsync(dirfd)
}

// putOwned записывает файл name утилиты в открытый каталог dirfd; содержимое совпало - файл не трогается (changed=false); файл без маркера - ErrForeign; label - имя каталога для сообщений.
func putOwned(dirfd int, label, name string, data []byte, uid, gid uint32) (changed bool, err error) {
	cur, err := readUnit(dirfd, name)
	if err != nil {
		return false, err
	}
	if cur != nil && bytes.Equal(cur, data) {
		return false, nil
	}
	if cur != nil && !marker.IsOwn(cur) {
		return false, fmt.Errorf("%s/%s: %w", label, name, ErrForeign)
	}
	if err := writeFile(dirfd, name, data, uid, gid); err != nil {
		return false, err
	}
	return true, unix.Fsync(dirfd)
}

// unlinkOwn удаляет файл name утилиты из открытого каталога dirfd; файла нет - (false, nil), файл без маркера - ErrForeign.
func unlinkOwn(dirfd int, label, name string) (removed bool, err error) {
	cur, err := readUnit(dirfd, name)
	if err != nil || cur == nil {
		return false, err
	}
	if !marker.IsOwn(cur) {
		return false, fmt.Errorf("%s/%s: %w", label, name, ErrForeign)
	}
	if err := unix.Unlinkat(dirfd, name, 0); err != nil {
		return false, fmt.Errorf("удаление %s/%s: %w", label, name, err)
	}
	return true, unix.Fsync(dirfd)
}

// rmdirIfEmpty удаляет каталог dir из parentfd, если он опустел; каталог с чужими файлами (50-oom.conf) не пуст: rmdir откажет, это не ошибка.
func rmdirIfEmpty(parentfd int, dir string) error {
	if err := unix.Unlinkat(parentfd, dir, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOTEMPTY) && !errors.Is(err, unix.EEXIST) && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("удаление каталога %s: %w", dir, err)
	}
	return unix.Fsync(parentfd)
}

// writeFile пишет файл name в открытый каталог через временный файл и rename: файл виден целиком или не виден; владелец - пользователь, права 0644.
func writeFile(dirfd int, name string, data []byte, uid, gid uint32) error {
	tmp := fmt.Sprintf(".%s.tmp-%d", name, os.Getpid())
	fd, err := openat2(dirfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("временный файл %s: %w", name, err)
	}
	f := os.NewFile(uintptr(fd), tmp)
	fail := func(err error) error {
		_ = f.Close()
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return err
	}
	if err := f.Chown(int(uid), int(gid)); err != nil { // #nosec G115 -- uid и gid из /etc/passwd
		return fail(err)
	}
	if _, err := f.Write(data); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return err
	}
	if err := unix.Renameat(dirfd, tmp, dirfd, name); err != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return fmt.Errorf("запись %s: %w", name, err)
	}
	return nil
}

// CheckSlice сообщает, есть ли файл юнита slice группы; файл без маркера утилиты - ErrForeign.
func CheckSlice(home string, uid uint32, group string) (present bool, err error) {
	dirfd, err := openUnitDir(home, uid, 0, false)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	cur, err := readUnit(dirfd, UnitName(group))
	if err != nil || cur == nil {
		return false, err
	}
	if !marker.IsOwn(cur) {
		return false, fmt.Errorf("%s: %w", UnitName(group), ErrForeign)
	}
	return true, nil
}

// ListSlices перечисляет группы пользователя по файлам юнитов slice утилиты (*.slice с меткой) в ~/.config/systemd/user; симлинк, чужой и нечитаемый файл пропускаются: это не группы утилиты.
func ListSlices(home string, uid uint32) ([]string, error) {
	dirfd, err := openUnitDir(home, uid, 0, false)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	ents, err := readDirSorted(dirfd)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		group, ok := strings.CutSuffix(e.Name(), ".slice")
		if !ok || group == "" {
			continue
		}
		if cur, err := readUnit(dirfd, e.Name()); err == nil && cur != nil && marker.IsOwn(cur) {
			out = append(out, group)
		}
	}
	return out, nil
}

// RemoveSlice удаляет файл юнита slice группы и симлинк на него в default.target.wants (Disable у юнита без файла не работает); чужой файл - ErrForeign; removed - что-то снято.
func RemoveSlice(home string, uid uint32, group string) (removed bool, err error) {
	dirfd, err := openUnitDir(home, uid, 0, false)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	name := UnitName(group)
	cur, err := readUnit(dirfd, name)
	if err != nil {
		return false, err
	}
	if cur != nil && !marker.IsOwn(cur) {
		return false, fmt.Errorf("%s: %w", name, ErrForeign)
	}
	if cur != nil {
		if err := unix.Unlinkat(dirfd, name, 0); err != nil {
			return false, fmt.Errorf("удаление юнита %s: %w", name, err)
		}
		removed = true
	}
	link, err := removeWantsLink(dirfd, home, name)
	if err != nil {
		return removed, err
	}
	if removed || link {
		return true, unix.Fsync(dirfd)
	}
	return false, nil
}

const wantsDir = "default.target.wants"

// ownLinkTarget сообщает, что цель ссылки из default.target.wants - файл утилиты <дом>/.config/systemd/user/<name>: абсолютная цель (так пишет systemctl enable) или относительная от каталога wants.
func ownLinkTarget(dirfd int, home, name, target string) bool {
	unitDirs := []string{filepath.Join(append([]string{home}, unitDirParts...)...)}
	if real, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", dirfd)); err == nil { // дом может лежать за симлинком
		unitDirs = append(unitDirs, real)
	}
	for _, dir := range unitDirs {
		resolved := target
		if !filepath.IsAbs(resolved) {
			resolved = filepath.Join(dir, wantsDir, resolved)
		}
		if filepath.Clean(resolved) == filepath.Join(dir, name) {
			return true
		}
	}
	return false
}

// removeWantsLink снимает симлинк юнита в default.target.wants, если он ведёт на файл утилиты; обычный файл и ссылка на чужой одноимённый юнит не трогаются.
func removeWantsLink(dirfd int, home, name string) (bool, error) {
	fd, err := openat2(dirfd, wantsDir, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		if isLink(err) {
			return false, fmt.Errorf("%s: %w", wantsDir, ErrSymlink)
		}
		return false, fmt.Errorf("%s: %w", wantsDir, err)
	}
	defer func() { _ = unix.Close(fd) }()
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(fd, name, buf)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EINVAL) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%s/%s: %w", wantsDir, name, err)
	}
	if !ownLinkTarget(dirfd, home, name, string(buf[:n])) {
		return false, nil
	}
	if err := unix.Unlinkat(fd, name, 0); err != nil {
		return false, fmt.Errorf("%s/%s: %w", wantsDir, name, err)
	}
	return true, unix.Fsync(fd)
}
