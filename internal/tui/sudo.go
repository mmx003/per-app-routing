package tui

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
)

// hub связывает запущенный sudo с обработчиком сигналов: пока он идёт, SIGINT получает sudo, а SIGTERM и SIGHUP ему пересылаются.
var hub struct {
	running atomic.Bool
	mu      sync.Mutex
	proc    *os.Process
}

func hubSignal(s os.Signal) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if hub.proc != nil {
		_ = hub.proc.Signal(s)
	}
}

type applyExec struct {
	argv   []string
	stdin  []byte
	in     io.Reader
	out    io.Writer
	errOut io.Writer
	code   int
}

func (a *applyExec) SetStdin(r io.Reader)  { a.in = r }
func (a *applyExec) SetStdout(w io.Writer) { a.out = w }
func (a *applyExec) SetStderr(w io.Writer) { a.errOut = w }

// Code - код выхода sudo (apply): 0 - применено; -1 - процесс не запустился.
func (a *applyExec) Code() int { return a.code }

// Run запускает sudo с черновиком на stdin; код выхода, не равный нулю, - не ошибка Run, а Code. После выхода ждёт Enter, пока терминал уступлен: вывод apply остаётся на экране.
func (a *applyExec) Run() error {
	cmd := exec.Command(a.argv[0], a.argv[1:]...) // #nosec G204 -- argv собирает интерфейс: /usr/bin/sudo и свой бинарник
	cmd.Stdin = bytes.NewReader(a.stdin)
	cmd.Stdout, cmd.Stderr = a.out, a.errOut
	hub.running.Store(true)
	defer hub.running.Store(false)
	if err := cmd.Start(); err != nil {
		a.code = -1
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("sudo не найден (%s)", a.argv[0])
		}
		return err
	}
	hub.mu.Lock()
	hub.proc = cmd.Process
	hub.mu.Unlock()
	err := cmd.Wait()
	hub.mu.Lock()
	hub.proc = nil
	hub.mu.Unlock()
	var ee *exec.ExitError
	switch {
	case err == nil:
		a.code = 0
	case errors.As(err, &ee):
		a.code = ee.ExitCode()
	default:
		a.code = -1
		return err
	}
	if a.out != nil {
		_, _ = fmt.Fprintf(a.out, "\napply завершился с кодом %d. Enter - вернуться в интерфейс\n", a.code)
	}
	if a.in != nil {
		_, _ = bufio.NewReader(a.in).ReadString('\n')
	}
	return nil
}

// sameAsRunning: файл бинарника на месте и это тот же файл, что запущен (пакет мог его заменить или удалить).
func sameAsRunning(exe string) error {
	a, err := os.Stat(exe)
	if err != nil {
		return err
	}
	b, err := os.Stat("/proc/self/exe")
	if err != nil {
		return err
	}
	sa, ok1 := a.Sys().(*syscall.Stat_t)
	sb, ok2 := b.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 || sa.Dev != sb.Dev || sa.Ino != sb.Ino {
		return errors.New("другой файл")
	}
	return nil
}

func isNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }
