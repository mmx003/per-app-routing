package tui

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	tea "charm.land/bubbletea/v2"

	"per-app-routing/internal/draft"
)

// Коды процесса.
const (
	CodeFailed  = 1
	CodeConfig  = 3
	codeSignal0 = 128
)

// LoadDraft читает конфиг и разбирает его в черновик: файла нет - черновик пуст; файл не читается или не разобран - сообщение в w и код 3, интерфейс не открывается.
func LoadDraft(d Deps, w io.Writer) (*draft.Draft, int) {
	data, exists, err := d.ReadConfig()
	if err != nil {
		msg := err.Error()
		if !errors.Is(err, fs.ErrPermission) {
			_, _ = fmt.Fprintf(w, "pa: %s\n", msg)
			return nil, CodeConfig
		}
		_, _ = fmt.Fprintf(w, "pa: %s\nинтерфейс читает конфиг без root: права 0644 (sudo chmod 644 %s)\n", msg, d.Path)
		return nil, CodeConfig
	}
	dr, errs := draft.Open(d.Path, data, exists, d.UID, d.Login, d.Lookup)
	if errs != nil {
		for _, e := range errs {
			_, _ = fmt.Fprintln(w, e)
		}
		return nil, CodeConfig
	}
	return dr, 0
}

// program - то, что обработчику сигналов нужно от tea.Program.
type program interface {
	Send(tea.Msg)
	Quit()
}

// onSignal разбирает сигнал; code != 0 - выход по сигналу (128+N). Пока идёт sudo, SIGINT получает он, а SIGTERM и SIGHUP ему пересылаются.
func onSignal(s os.Signal, p program) (code int) {
	sig, _ := s.(syscall.Signal)
	switch sig {
	case syscall.SIGINT:
		if !hub.running.Load() {
			p.Send(interruptMsg{})
		}
		return 0
	case syscall.SIGTERM, syscall.SIGHUP:
		if hub.running.Load() {
			hubSignal(s)
		}
		go p.Quit()
		return codeSignal0 + int(sig)
	}
	return 0
}

// Run открывает интерфейс: чтение конфига до экрана, затем программа на весь терминал; код процесса.
func Run(d Deps, stderr io.Writer) int {
	dr, code := LoadDraft(d, stderr)
	if dr == nil {
		return code
	}
	p := tea.NewProgram(newModel(d, dr), tea.WithoutSignalHandler())
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	var exit atomic.Int32
	go func() {
		for {
			select {
			case s := <-sigs:
				if c := onSignal(s, p); c != 0 {
					exit.Store(int32(c)) // #nosec G115 -- код не больше 255
				}
			case <-done:
				return
			}
		}
	}()
	_, err := p.Run()
	signal.Stop(sigs)
	close(done)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "pa: интерфейс: %v\n", err)
		return CodeFailed
	}
	return int(exit.Load())
}
