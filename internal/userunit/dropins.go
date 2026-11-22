package userunit

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/sys/unix"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/marker"
)

// ErrForeignDir - каталог drop-in принадлежит не пользователю группы.
var ErrForeignDir = errors.New("каталог drop-in чужого владельца")

// dropInDirRe - имя каталога drop-in юнита: без /, длиннее имени файла не бывает.
var dropInDirRe = regexp.MustCompile(`^[A-Za-z0-9:_.\\@+-]{1,252}\.(scope|service)\.d$`)

// DropIn - файл drop-in утилиты в каталоге <имя>.d.
type DropIn struct {
	Dir  string
	Data []byte
	Own  bool  // первая строка - маркер утилиты
	Err  error // ErrSymlink или ErrForeignDir: каталог не трогается
}

func checkDir(dir string) error {
	if !dropInDirRe.MatchString(dir) {
		return fmt.Errorf("имя каталога drop-in %q недопустимо", dir)
	}
	return nil
}

// openDropInDir открывает каталог drop-in без симлинков; create - создаёт 0700 с владельцем пользователя; чужой владелец - ErrForeignDir.
func openDropInDir(unitfd int, dir string, uid, gid uint32, create bool) (int, error) {
	fd, err := openat2(unitfd, dir, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if errors.Is(err, unix.ENOENT) && create {
		if err = mkdirOwned(unitfd, dir, uid, gid); err == nil {
			fd, err = openat2(unitfd, dir, unix.O_DIRECTORY|unix.O_RDONLY, 0)
		}
	}
	if err != nil {
		if isLink(err) {
			return -1, fmt.Errorf("%s: %w", dir, ErrSymlink)
		}
		return -1, fmt.Errorf("%s: %w", dir, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	if st.Uid != uid {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("%s: %w (uid %d)", dir, ErrForeignDir, st.Uid)
	}
	return fd, nil
}

// WriteDropIn записывает файл drop-in утилиты в каталог dir ~/.config/systemd/user; содержимое совпало - файл не трогается (changed=false); файл без маркера - ErrForeign.
func WriteDropIn(home string, uid, gid uint32, dir string, data []byte) (changed bool, err error) {
	if err := checkDir(dir); err != nil {
		return false, err
	}
	unitfd, err := openUnitDir(home, uid, gid, true)
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(unitfd) }()
	dirfd, err := openDropInDir(unitfd, dir, uid, gid, true)
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	cur, err := readUnit(dirfd, appbind.File)
	if err != nil {
		return false, err
	}
	if cur != nil && bytes.Equal(cur, data) {
		return false, nil
	}
	if cur != nil && !marker.IsOwn(cur) {
		return false, fmt.Errorf("%s/%s: %w", dir, appbind.File, ErrForeign)
	}
	if err := writeFile(dirfd, appbind.File, data, uid, gid); err != nil {
		return false, err
	}
	return true, unix.Fsync(dirfd)
}

// RemoveDropIn удаляет файл drop-in утилиты и каталог, если он опустел; файл без маркера - ErrForeign; removed - файл снят.
func RemoveDropIn(home string, uid uint32, dir string) (removed bool, err error) {
	if err := checkDir(dir); err != nil {
		return false, err
	}
	unitfd, err := openUnitDir(home, uid, 0, false)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(unitfd) }()
	dirfd, err := openDropInDir(unitfd, dir, uid, 0, false)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(dirfd) }()
	cur, err := readUnit(dirfd, appbind.File)
	if err != nil || cur == nil {
		return false, err
	}
	if !marker.IsOwn(cur) {
		return false, fmt.Errorf("%s/%s: %w", dir, appbind.File, ErrForeign)
	}
	if err := unix.Unlinkat(dirfd, appbind.File, 0); err != nil {
		return false, fmt.Errorf("удаление %s/%s: %w", dir, appbind.File, err)
	}
	if err := unix.Fsync(dirfd); err != nil {
		return true, err
	}
	// Каталог с чужими файлами (50-oom.conf) не пуст: rmdir откажет, это не ошибка.
	if err := unix.Unlinkat(unitfd, dir, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOTEMPTY) && !errors.Is(err, unix.EEXIST) {
		return true, fmt.Errorf("удаление каталога %s: %w", dir, err)
	}
	return true, unix.Fsync(unitfd)
}

// ListDropIns перечисляет каталоги *.scope.d и *.service.d пользователя с файлом drop-in утилиты; каталог без этого файла пропускается, симлинк и чужой владелец - запись с Err.
func ListDropIns(home string, uid uint32) ([]DropIn, error) {
	unitfd, err := openUnitDir(home, uid, 0, false)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(unitfd) }()
	dup, err := unix.Dup(unitfd)
	if err != nil {
		return nil, err
	}
	d := os.NewFile(uintptr(dup), "user") // #nosec G115 -- дескриптор из dup
	ents, err := d.ReadDir(-1)
	_ = d.Close()
	if err != nil {
		return nil, err
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	var out []DropIn
	for _, e := range ents {
		name := e.Name()
		if !strings.HasSuffix(name, ".d") || !dropInDirRe.MatchString(name) {
			continue
		}
		di, ok := listOne(unitfd, name, uid)
		if ok {
			out = append(out, di)
		}
	}
	return out, nil
}

func listOne(unitfd int, dir string, uid uint32) (DropIn, bool) {
	fd, err := openat2(unitfd, dir, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	switch {
	case errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ENOENT):
		return DropIn{}, false
	case isLink(err):
		return DropIn{Dir: dir, Err: ErrSymlink}, true
	case err != nil:
		return DropIn{Dir: dir, Err: err}, true
	}
	defer func() { _ = unix.Close(fd) }()
	var derr error
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return DropIn{Dir: dir, Err: err}, true
	}
	if st.Uid != uid {
		derr = ErrForeignDir
	}
	data, err := readUnit(fd, appbind.File)
	switch {
	case err != nil:
		return DropIn{Dir: dir, Err: err}, true
	case data == nil && derr == nil:
		return DropIn{}, false
	}
	return DropIn{Dir: dir, Data: data, Own: data != nil && marker.IsOwn(data), Err: derr}, true
}
