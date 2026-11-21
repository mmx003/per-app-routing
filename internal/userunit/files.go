package userunit

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/sys/unix"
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
	for {
		fd, err := unix.Openat2(dirfd, path, &unix.OpenHow{Flags: flags | unix.O_CLOEXEC, Mode: mode, Resolve: resolve})
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return fd, err
	}
}

func isLink(err error) bool { return errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EXDEV) }

// openUnitDir: дом открывается обычным путём (им распоряжается root) с проверкой владельца, дальше каждый компонент идёт через openat2 без симлинков.
func openUnitDir(home string, uid, gid uint32, create bool) (int, error) {
	fd, err := unix.Open(home, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("домашний каталог %s: %w", home, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	if st.Uid != uid {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("домашний каталог %s принадлежит uid %d, а не %d", home, st.Uid, uid)
	}
	for _, part := range unitDirParts {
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

func mkdirOwned(dirfd int, name string, uid, gid uint32) error {
	if err := unix.Mkdirat(dirfd, name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return err
	}
	return unix.Fchownat(dirfd, name, int(uid), int(gid), unix.AT_SYMLINK_NOFOLLOW) // #nosec G115 -- uid и gid из /etc/passwd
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
	f := os.NewFile(uintptr(fd), name)
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", name, ErrForeign)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxUnitFile))
	if err != nil {
		return nil, err
	}
	if b == nil {
		b = []byte{}
	}
	return b, nil
}

// WriteSlice записывает юнит slice группы в каталог пользователя; содержимое совпало - файл не трогается (changed=false).
func WriteSlice(home string, uid, gid uint32, group string) (changed bool, err error) {
	dirfd, err := openUnitDir(home, uid, gid, true)
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	name, data := UnitName(group), SliceUnit(group)
	cur, err := readUnit(dirfd, name)
	if err != nil {
		return false, err
	}
	if cur != nil && bytes.Equal(cur, data) {
		return false, nil
	}
	if cur != nil && !IsOwn(cur) {
		return false, fmt.Errorf("%s/%s/%s: %w", home, strings.Join(unitDirParts, "/"), name, ErrForeign)
	}
	tmp := fmt.Sprintf(".%s.tmp-%d", name, os.Getpid())
	fd, err := openat2(dirfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o644)
	if err != nil {
		return false, fmt.Errorf("временный файл юнита: %w", err)
	}
	f := os.NewFile(uintptr(fd), tmp)
	fail := func(err error) (bool, error) {
		_ = f.Close()
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return false, err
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
		return false, err
	}
	if err := unix.Renameat(dirfd, tmp, dirfd, name); err != nil {
		_ = unix.Unlinkat(dirfd, tmp, 0)
		return false, fmt.Errorf("запись юнита %s: %w", name, err)
	}
	return true, unix.Fsync(dirfd)
}

// RemoveSlice удаляет файл юнита slice группы, если он от утилиты; нет каталога или файла - removed=false.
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
	if err != nil || cur == nil {
		return false, err
	}
	if !IsOwn(cur) {
		return false, fmt.Errorf("%s: %w", name, ErrForeign)
	}
	if err := unix.Unlinkat(dirfd, name, 0); err != nil {
		return false, fmt.Errorf("удаление юнита %s: %w", name, err)
	}
	return true, unix.Fsync(dirfd)
}
