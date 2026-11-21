// Package atomicfile атомарно записывает файл: временный файл рядом, fsync, rename, fsync каталога.
package atomicfile

import (
	"fmt"
	"os"
	"path/filepath"
)

// Write заменяет файл path содержимым data с правами perm; читатель видит либо старый файл, либо новый целиком.
func Write(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return fmt.Errorf("временный файл %s: %w", path, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("запись %s: %w", path, err)
	}
	return SyncDir(dir)
}

// SyncDir сбрасывает на диск запись каталога (rename, unlink).
func SyncDir(dir string) error {
	d, err := os.Open(dir) // #nosec G304 -- каталог задаёт вызывающий
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
