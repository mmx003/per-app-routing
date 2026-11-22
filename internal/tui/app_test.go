package tui

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"per-app-routing/internal/config"
)

func TestApplyExecRunsCommandWithStdinReportsCodeAndWaitsForEnter(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "got")
	var term bytes.Buffer
	a := &applyExec{argv: []string{"/bin/sh", "-c", "cat > " + out + "; echo из-sudo; exit 3"}, stdin: []byte("groups: {}\n"), in: strings.NewReader("\n"), out: &term, errOut: &term}
	if err := a.Run(); err != nil || a.Code() != 3 {
		t.Fatalf("err=%v code=%d", err, a.Code())
	}
	if b, _ := os.ReadFile(out); /* #nosec G304 -- временный каталог теста */ string(b) != "groups: {}\n" {
		t.Fatalf("stdin процесса: %q", b)
	}
	if s := term.String(); !strings.Contains(s, "из-sudo") || !strings.Contains(s, "apply завершился с кодом 3. Enter - вернуться в интерфейс") {
		t.Fatalf("вывод терминала: %q", s)
	}
}

func TestApplyExecMissingSudoIsAnErrorNotACode(t *testing.T) {
	a := &applyExec{argv: []string{"/nonexistent/sudo", "x"}}
	err := a.Run()
	if err == nil || !strings.Contains(err.Error(), "sudo не найден") || a.Code() != -1 {
		t.Fatalf("err=%v code=%d", err, a.Code())
	}
	if hub.running.Load() {
		t.Fatal("флаг работающего sudo остался")
	}
}

func TestSameAsRunningComparesInodeOfExecutable(t *testing.T) {
	self, _ := os.Executable()
	if err := sameAsRunning(self); err != nil {
		t.Fatal(err)
	}
	if sameAsRunning("/bin/sh") == nil || sameAsRunning("/нет/такого") == nil {
		t.Fatal("чужой и отсутствующий файл должны отвергаться")
	}
	cp := filepath.Join(t.TempDir(), "copy")
	b, _ := os.ReadFile(self)                          // #nosec G304 -- свой бинарник теста
	if err := os.WriteFile(cp, b, 0o755); err != nil { // #nosec G306 G703 -- исполняемая копия во временном каталоге теста
		t.Fatal(err)
	}
	if sameAsRunning(cp) == nil {
		t.Fatal("копия с другим inode принята за запущенный бинарник")
	}
}

type fakeProgram struct {
	sent []tea.Msg
	quit chan struct{}
}

func (p *fakeProgram) Send(m tea.Msg) { p.sent = append(p.sent, m) }
func (p *fakeProgram) Quit()          { close(p.quit) }

func TestSignalsTermAndHupQuitWithCode128PlusNInterruptActsLikeCtrlC(t *testing.T) {
	for sig, want := range map[syscall.Signal]int{syscall.SIGTERM: 143, syscall.SIGHUP: 129} {
		p := &fakeProgram{quit: make(chan struct{})}
		if got := onSignal(sig, p); got != want {
			t.Errorf("%v: код %d, want %d", sig, got, want)
		}
		<-p.quit
	}
	p := &fakeProgram{quit: make(chan struct{})}
	if onSignal(syscall.SIGINT, p) != 0 || len(p.sent) != 1 {
		t.Fatalf("SIGINT без sudo: %v", p.sent)
	}
	if _, ok := p.sent[0].(interruptMsg); !ok {
		t.Fatalf("%T", p.sent[0])
	}
	hub.running.Store(true)
	defer hub.running.Store(false)
	p = &fakeProgram{quit: make(chan struct{})}
	if onSignal(syscall.SIGINT, p) != 0 || len(p.sent) != 0 {
		t.Fatal("SIGINT при работающем sudo должен достаться sudo, интерфейс его игнорирует")
	}
}

func TestSignalTermIsForwardedToRunningSudo(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	hub.mu.Lock()
	hub.proc = cmd.Process
	hub.mu.Unlock()
	hub.running.Store(true)
	defer func() {
		hub.running.Store(false)
		hub.mu.Lock()
		hub.proc = nil
		hub.mu.Unlock()
	}()
	p := &fakeProgram{quit: make(chan struct{})}
	onSignal(syscall.SIGTERM, p)
	guard := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
	defer guard.Stop()
	err := cmd.Wait()
	if err == nil || !strings.Contains(err.Error(), "terminated") {
		t.Fatalf("sudo не получил SIGTERM: %v", err)
	}
}

func TestLoadDraftMissingFileIsEmptyDraft(t *testing.T) {
	f := newFixture(t, "", false)
	var w bytes.Buffer
	dr, code := LoadDraft(f.m.d, &w)
	if dr == nil || code != 0 || len(dr.Own()) != 0 || dr.Expect() != "none" {
		t.Fatalf("%v %d %q", dr, code, w.String())
	}
}

func TestLoadDraftReportsReadAndParseFailuresWithCode3(t *testing.T) {
	f := newFixture(t, "", false)
	d := f.m.d
	var w bytes.Buffer
	if os.Geteuid() != 0 {
		d.Path = filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(d.Path, []byte("groups: {}\n"), 0o000); err != nil {
			t.Fatal(err)
		}
		d.ReadConfig = func() ([]byte, bool, error) {
			data, err := config.ReadFile(d.Path, config.ReadOptions{OwnerUID: d.UID, NoFollow: true})
			return data, err == nil, err
		}
		d.UID = uint32(os.Getuid()) // #nosec G115 -- uid неотрицателен
		if dr, code := LoadDraft(d, &w); dr != nil || code != 3 || !strings.Contains(w.String(), d.Path) || !strings.Contains(w.String(), "sudo chmod 644 "+d.Path) {
			t.Fatalf("EACCES: %d %q", code, w.String())
		}
		w.Reset()
	}
	d.ReadConfig = func() ([]byte, bool, error) { return nil, false, fsErr("ошибка ввода-вывода") }
	if dr, code := LoadDraft(d, &w); dr != nil || code != 3 || !strings.Contains(w.String(), "ошибка ввода-вывода") || strings.Contains(w.String(), "chmod") {
		t.Fatalf("EIO: %d %q", code, w.String())
	}
	w.Reset()
	d.ReadConfig = func() ([]byte, bool, error) {
		return []byte("groups:\n  vpn:\n    user: alice\n    exit: x\n    bogus: 1\n"), true, nil
	}
	if dr, code := LoadDraft(d, &w); dr != nil || code != 3 || !strings.HasPrefix(w.String(), d.Path+":5:") {
		t.Fatalf("разбор: %d %q", code, w.String())
	}
}
