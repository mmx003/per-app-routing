package userunit

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/unix"

	"per-app-routing/internal/appbind"
)

const (
	configDir = ".config"
	envDir    = "environment.d"
)

// openEnvDir открывает ~/.config/environment.d без симлинков; create - создаёт недостающее 0700 с владельцем пользователя; каталог чужого владельца - ErrForeignDir. Второй результат - дескриптор ~/.config, родителя каталога.
func openEnvDir(home string, uid, gid uint32, create bool) (dirfd, parentfd int, err error) {
	parentfd, err = openHomeDir(home, uid, gid, []string{configDir}, create)
	if err != nil {
		return -1, -1, err
	}
	dirfd, err = openDropInDir(parentfd, envDir, uid, gid, create)
	if err != nil {
		_ = unix.Close(parentfd)
		return -1, -1, err
	}
	return dirfd, parentfd, nil
}

// WriteEnvFile записывает файл окружения менеджера пользователя ~/.config/environment.d/90-per-app-routing.conf; содержимое совпало - файл не трогается (changed=false); файл без маркера - ErrForeign.
func WriteEnvFile(home string, uid, gid uint32, data []byte) (changed bool, err error) {
	dirfd, parentfd, err := openEnvDir(home, uid, gid, true)
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(dirfd); _ = unix.Close(parentfd) }()
	return putOwned(dirfd, envDir, appbind.EnvFile, data, uid, gid)
}

// EnvFileModTime - время изменения файла окружения утилиты; файла нет - ENOENT, симлинк - ErrSymlink.
func EnvFileModTime(home string, uid uint32) (time.Time, error) {
	dirfd, parentfd, err := openEnvDir(home, uid, 0, false)
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = unix.Close(dirfd); _ = unix.Close(parentfd) }()
	fd, err := openat2(dirfd, appbind.EnvFile, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		if isLink(err) {
			return time.Time{}, fmt.Errorf("%s: %w", appbind.EnvFile, ErrSymlink)
		}
		return time.Time{}, fmt.Errorf("%s: %w", appbind.EnvFile, err)
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return time.Time{}, err
	}
	return time.Unix(st.Mtim.Unix()), nil
}

// RemoveEnvFile удаляет файл окружения утилиты и каталог environment.d, если он опустел; файла нет - (false, nil), файл без маркера - ErrForeign.
func RemoveEnvFile(home string, uid uint32) (removed bool, err error) {
	dirfd, parentfd, err := openEnvDir(home, uid, 0, false)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(dirfd); _ = unix.Close(parentfd) }()
	removed, err = unlinkOwn(dirfd, envDir, appbind.EnvFile)
	if !removed {
		return false, err
	}
	if err != nil {
		return true, err
	}
	return true, rmdirIfEmpty(parentfd, envDir)
}
