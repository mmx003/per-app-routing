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
	quit    chan struct{} // закрыт, когда во время работы Run пришёл SIGTERM или SIGHUP
	sig     syscall.Signal
}

// hubQuit пересылает SIGTERM или SIGHUP sudo и отмечает, что Run не должен ждать Enter.
func hubQuit(s os.Signal) {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if sg, ok := s.(syscall.Signal); ok && hub.sig == 0 {
		hub.sig = sg
	}
	if hub.proc != nil {
		_ = hub.proc.Signal(s)
	}
	if hub.quit != nil {
		select {
		case <-hub.quit:
		default:
			close(hub.quit)
		}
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

// Run запускает sudo с черновиком на stdin; код выхода, не равный нулю, - не ошибка Run, а Code (убит сигналом N - 128+N). После выхода ждёт Enter, пока терминал уступлен: вывод apply остаётся на экране; SIGTERM и SIGHUP, пришедшие за это время, ожидание снимают.
func (a *applyExec) Run() error {
	cmd := exec.Command(a.argv[0], a.argv[1:]...) // #nosec G204 -- argv собирает интерфейс: /usr/bin/sudo и свой бинарник
	cmd.Stdin = bytes.NewReader(a.stdin)
	cmd.Stdout, cmd.Stderr = a.out, a.errOut
	hub.mu.Lock()
	quit := make(chan struct{})
	hub.quit, hub.sig = quit, 0
	hub.mu.Unlock()
	hub.running.Store(true)
	defer func() {
		hub.running.Store(false)
		hub.mu.Lock()
		hub.quit = nil
		hub.mu.Unlock()
	}()
	if err := cmd.Start(); err != nil {
		a.code = -1
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("sudo не найден (%s)", a.argv[0])
		}
		return err
	}
	hub.mu.Lock()
	hub.proc = cmd.Process
	early := hub.sig
	hub.mu.Unlock()
	if early != 0 { // сигнал пришёл до Start
		_ = cmd.Process.Signal(early)
	}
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
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			a.code = codeSignal0 + int(ws.Signal())
		}
	default:
		a.code = -1
		return err
	}
	if a.out != nil {
		_, _ = fmt.Fprintf(a.out, "\napply завершился с кодом %d. Enter - вернуться в интерфейс\n", a.code)
	}
	if a.in != nil {
		waitEnter(a.in, quit)
	}
	return nil
}

// waitEnter ждёт строку из in; закрытый quit снимает ожидание (чтение остаётся в горутине до конца процесса, который выходит).
func waitEnter(in io.Reader, quit <-chan struct{}) {
	select {
	case <-quit:
		return
	default:
	}
	done := make(chan struct{})
	go func() {
		_, _ = bufio.NewReader(in).ReadString('\n')
		close(done)
	}()
	select {
	case <-done:
	case <-quit:
	}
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
