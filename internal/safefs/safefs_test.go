package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReadRegularLimits(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, n int) int {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, n), 0o600); err != nil {
			t.Fatal(err)
		}
		fd, err := unix.Open(p, unix.O_RDONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		return fd
	}
	if b, err := ReadRegular(write("ok", 10), "ok", 10); err != nil || len(b) != 10 {
		t.Fatalf("на границе: %d, %v", len(b), err)
	}
	if _, err := ReadRegular(write("big", 11), "big", 10); !errors.Is(err, ErrTooBig) {
		t.Fatalf("err = %v, want ErrTooBig", err)
	}
	if b, err := ReadRegular(write("empty", 0), "empty", 10); err != nil || b == nil {
		t.Fatalf("пустой файл: %v, %v", b, err)
	}
}

func TestReadRegularRejectsFIFOAndDir(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "f")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(fifo, unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegular(fd, "f", 10); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("FIFO: %v", err)
	}
	dfd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRegular(dfd, "d", 10); !errors.Is(err, ErrNotRegular) {
		t.Fatalf("каталог: %v", err)
	}
}

func TestOpenat2Beneath(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "in"), 0o750); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "o")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "in", "abs")); err != nil {
		t.Fatal(err)
	}
	dfd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(dfd) }()
	if _, err := Openat2(dfd, "in/abs", unix.O_RDONLY, 0, unix.RESOLVE_BENEATH); !errors.Is(err, unix.EXDEV) {
		t.Fatalf("абсолютный симлинк: %v, want EXDEV", err)
	}
	if _, err := Openat2(dfd, "in/../../x", unix.O_RDONLY, 0, unix.RESOLVE_BENEATH); !errors.Is(err, unix.EXDEV) {
		t.Fatalf("..: %v, want EXDEV", err)
	}
}

func TestOpenHomeChecksOwner(t *testing.T) {
	home := t.TempDir()
	uid := uint32(os.Getuid()) // #nosec G115 -- uid процесса неотрицателен
	fd, err := OpenHome(home, uid)
	if err != nil {
		t.Fatal(err)
	}
	_ = unix.Close(fd)
	if _, err := OpenHome(home, uid+1); err == nil {
		t.Fatal("дом чужого uid открыт")
	}
	if _, err := OpenHome(filepath.Join(home, "нет"), uid); !errors.Is(err, unix.ENOENT) {
		t.Fatalf("нет каталога: %v", err)
	}
}
