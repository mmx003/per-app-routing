package tui

import (
	"io"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"per-app-routing/internal/nm"
)

func dirty(f *fixture) {
	g, _ := f.m.dr.Get("vpn")
	g.Exit = "Mine"
	f.m.dr.Put(g)
}

func TestQuitQuestionIsAnswerableInSmallWindow(t *testing.T) {
	for _, quit := range []string{"q", "ctrl+c"} {
		f := newFixture(t, twoUsers, true)
		dirty(f)
		f.m.Update(tea.WindowSizeMsg{Width: 70, Height: 20})
		if cmd := f.press(quit); cmd != nil {
			t.Fatalf("%s: грязный черновик выходит без вопроса", quit)
		}
		f.mustHave("Увеличьте окно", "Черновик не применён")
		if ll := f.lastLine(); !strings.Contains(ll, "Enter") || !strings.Contains(ll, "Esc") {
			t.Fatalf("%s: подсказки вопроса нет в последней строке: %q", quit, ll)
		}
		if cmd := f.press("enter"); cmd == nil || cmd() != tea.Quit() {
			t.Fatalf("%s: Enter на вопросе в малом окне не выходит", quit)
		}
	}
	f := newFixture(t, twoUsers, true)
	dirty(f)
	f.m.Update(tea.WindowSizeMsg{Width: 70, Height: 20})
	f.press("q", "esc")
	f.mustNot("Черновик не применён")
	f.mustHave("Увеличьте окно")
	if f.m.dr.Dirty() == false {
		t.Fatal("отмена вопроса не должна трогать черновик")
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("не дождались: %s", what)
}

func runApplyExec(t *testing.T, argv ...string) (*applyExec, <-chan error, *io.PipeWriter, *syncBuf) {
	t.Helper()
	pr, pw := io.Pipe()
	out := &syncBuf{}
	ae := &applyExec{argv: argv, in: pr, out: out}
	done := make(chan error, 1)
	go func() { done <- ae.Run() }()
	t.Cleanup(func() { _ = pw.Close() })
	return ae, done, pw, out
}

func expectReturns(t *testing.T, done <-chan error, why string) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("Run не вернулся: %s", why)
	}
}

func TestTermDuringSudoReturnsWithoutWaitingForEnterWithSignalCode(t *testing.T) {
	ae, done, _, _ := runApplyExec(t, "/bin/sleep", "30")
	waitFor(t, "sudo запущен", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return hub.proc != nil })
	p := &fakeProgram{quit: make(chan struct{})}
	if got := onSignal(syscall.SIGTERM, p); got != 128+int(syscall.SIGTERM) {
		t.Fatalf("код процесса %d", got)
	}
	expectReturns(t, done, "ждёт Enter после SIGTERM")
	if ae.Code() != 128+int(syscall.SIGTERM) {
		t.Fatalf("код убитого сигналом sudo %d, want 143", ae.Code())
	}
}

func TestTermWhileWaitingForEnterAfterSudoExitedReleasesRun(t *testing.T) {
	_, done, _, out := runApplyExec(t, "/bin/true")
	waitFor(t, "ожидание Enter", func() bool { return strings.Contains(out.String(), "Enter - вернуться") })
	p := &fakeProgram{quit: make(chan struct{})}
	onSignal(syscall.SIGHUP, p)
	expectReturns(t, done, "ждёт Enter после SIGHUP")
}

func TestEnterStillReturnsFromAnOrdinaryRun(t *testing.T) {
	ae, done, pw, out := runApplyExec(t, "/bin/true")
	waitFor(t, "ожидание Enter", func() bool { return strings.Contains(out.String(), "Enter - вернуться") })
	select {
	case err := <-done:
		t.Fatalf("Run вернулся без Enter: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	_, _ = pw.Write([]byte("\n"))
	expectReturns(t, done, "Enter не отпускает")
	if ae.Code() != 0 {
		t.Fatalf("код %d", ae.Code())
	}
}

func TestExitListShrinkingUnderCursorDoesNotPanicInWizardAndGroupScreen(t *testing.T) {
	many := func(n int) []nm.Profile {
		var ps []nm.Profile
		for i := 0; i < n; i++ {
			ps = append(ps, nm.Profile{Name: "net" + string(rune('A'+i/26)) + string(rune('a'+i%26))})
		}
		return ps
	}
	last := func(f *fixture, n int) {
		for i := 0; i < n; i++ {
			f.press("down")
		}
	}
	f := newFixture(t, twoUsers, true)
	f.m.Update(profilesMsg{p: many(40)})
	f.press("n")
	f.typ("work")
	f.press("enter") // шаг выхода
	last(f, 45)
	f.m.Update(profilesMsg{p: many(30)})
	_ = f.view()
	f.mustHave("netBd")
	if w := f.m.top().(*wizard); w.exit != 29 {
		t.Fatalf("курсор мастера %d, want 29", w.exit)
	}
	f.m.Update(profilesMsg{p: many(5)})
	f.press("enter")
	if w := f.m.top().(*wizard); w.step != stLAN || w.g.Exit != "netAe" {
		t.Fatalf("Enter при устаревшем курсоре: шаг %v выход %q", w.step, w.g.Exit)
	}

	g := newFixture(t, twoUsers, true)
	g.m.Update(profilesMsg{p: many(40)})
	g.press("enter", "enter") // экран группы vpn, поле «выход»
	last(g, 45)
	g.m.Update(profilesMsg{p: many(30)})
	_ = g.view()
	if s := g.m.top().(*exitScreen); s.cur != 30 { // «Office VPN» из файла и 30 профилей
		t.Fatalf("курсор экрана выхода %d, want 30", s.cur)
	}
}

func TestRefusedSudoWithEmptyDeltaDoesNotClaimApplied(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	sent, _ := f.m.dr.Render()
	f.applyAndFinish(1, string(sent), true)
	f.mustNot("применено (")
	f.mustHave("отказ sudo")
}

func TestWebBrowserPhraseFindsFirefoxInGroupPickerAndWizardSearchIsOneWord(t *testing.T) {
	f := newFixture(t, twoUsers, true)
	f.press("enter", "end", "up", "enter")
	f.typ("web browser")
	f.mustHave("Firefox Web Browser")
	f.mustNot("Kate")

	w := newFixture(t, twoUsers, true)
	w.press("n")
	w.typ("work")
	w.press("enter", "enter", "enter", "enter") // имя, выход, сеть, режим -> приложения
	w.mustHave("Поиск идёт одним словом")
	w.press("space")
	if q := w.m.top().(*wizard).apps.q.String(); q != "" {
		t.Fatalf("Space при множественном выборе набрал %q вместо отметки", q)
	}
}
