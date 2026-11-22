// Package safefs - открытие и чтение файлов root-ом в каталогах, которыми распоряжается пользователь: openat2 с ограничением пути и чтение обычного файла по открытому дескриптору.
package safefs

import (
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

var (
	// ErrNotRegular - открытый объект не обычный файл (FIFO, каталог, устройство).
	ErrNotRegular = errors.New("не обычный файл")
	// ErrTooBig - файл больше предела.
	ErrTooBig = errors.New("файл больше предела")
)

// Openat2 открывает path относительно dirfd с ограничениями resolve (RESOLVE_*); O_CLOEXEC добавляется, EINTR повторяется.
func Openat2(dirfd int, path string, flags, mode, resolve uint64) (int, error) {
	for {
		fd, err := unix.Openat2(dirfd, path, &unix.OpenHow{Flags: flags | unix.O_CLOEXEC, Mode: mode, Resolve: resolve})
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return fd, err
	}
}

// OpenHome открывает дом пользователя обычным путём (им распоряжается root) и проверяет владельца: от этого дескриптора каталоги и файлы идут через Openat2.
func OpenHome(home string, uid uint32) (int, error) {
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
	return fd, nil
}

// ReadRegular читает открытый файл целиком и закрывает дескриптор: только обычный файл (fstat по дескриптору), не больше max байт.
func ReadRegular(fd int, name string, max int64) ([]byte, error) {
	f := os.NewFile(uintptr(fd), name) // #nosec G115 -- дескриптор из open
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", name, ErrNotRegular)
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s: %w (%d байт)", name, ErrTooBig, max)
	}
	if b == nil {
		b = []byte{}
	}
	return b, nil
}
