package tui

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/fstest"

	tea "charm.land/bubbletea/v2"

	"per-app-routing/internal/config"
	"per-app-routing/internal/desktop"
	"per-app-routing/internal/draft"
	"per-app-routing/internal/nm"
)

const (
	aliceUID = 1000
	bobUID   = 1001
)

func lookup(name string) (config.User, error) {
	switch name {
	case "alice", "alice2":
		return config.User{UID: aliceUID, GID: aliceUID, Home: "/home/alice", Login: "alice"}, nil
	case "bob":
		return config.User{UID: bobUID, GID: bobUID, Home: "/home/bob", Login: "bob"}, nil
	}
	return config.User{}, errors.New("нет пользователя " + name)
}

type fakeExec struct {
	argv  []string
	stdin []byte
	code  int
}

func (f *fakeExec) Run() error            { return nil }
func (f *fakeExec) SetStdin(r io.Reader)  {}
func (f *fakeExec) SetStdout(w io.Writer) {}
func (f *fakeExec) SetStderr(w io.Writer) {}
func (f *fakeExec) Code() int             { return f.code }

type fixture struct {
	t      *testing.T
	m      *model
	file   string
	exists bool
	execs  []*fakeExec
	exeErr error
}

const twoUsers = "groups:\n  vpn:\n    user: alice\n    exit: Office VPN\n    lan: true\n    strict: false\n    apps: [firefox]\n" +
	"  bobg:\n    user: bob\n    exit: Bob\n"

func testIndex() *desktop.Index {
	return desktop.IndexOf([]desktop.Entry{
		{ID: "firefox", Name: "Firefox Web Browser", Type: "Application", Key: "fx"},
		{ID: "hidden-app", Name: "Hidden", Type: "Application", NoDisplay: true},
		{ID: "link", Name: "A Link", Type: "Link"},
		{ID: "gnome", Name: "Gnome", Type: "Application"},
		{ID: "zed", Name: "Zed", Type: "Application", DBusActivatable: true},
		{ID: "kate", Name: "Kate", Type: "Application"},
	}, nil)
}

func newFixture(t *testing.T, file string, exists bool) *fixture {
	t.Helper()
	f := &fixture{t: t, file: file, exists: exists}
	d := Deps{
		Path: "/etc/per-app-routing/config.yaml", UID: aliceUID, Login: "alice", Home: "/home/alice", Lookup: lookup,
		ReadConfig: func() ([]byte, bool, error) {
			if !f.exists {
				return nil, false, nil
			}
			return []byte(f.file), true, nil
		},
		Exe:      func() (string, error) { return "/usr/bin/pa", nil },
		CheckExe: func(string) error { return f.exeErr },
		NewExec: func(argv []string, stdin []byte) ApplyExec {
			e := &fakeExec{argv: argv, stdin: stdin}
			f.execs = append(f.execs, e)
			return e
		},
	}
	data, ex, _ := d.ReadConfig()
	dr, errs := draft.Open(d.Path, data, ex, aliceUID, "alice", lookup)
	if errs != nil {
		t.Fatal(errs)
	}
	f.m = newModel(d, dr)
	f.m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	f.m.Update(profilesMsg{p: []nm.Profile{{Name: "Office VPN", Active: true}, {Name: "Wi-Fi"}}})
	f.m.Update(scanMsg{idx: testIndex()})
	f.m.inFlight = 0
	return f
}

func kp(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "shift+tab":
		return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "end":
		return tea.KeyPressMsg{Code: tea.KeyEnd}
	case "space":
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	}
	r := []rune(s)
	return tea.KeyPressMsg{Code: r[0], Text: s}
}

// press посылает клавиши по одной; текст из нескольких знаков - набор по буквам.
func (f *fixture) press(keys ...string) tea.Cmd {
	var last tea.Cmd
	for _, k := range keys {
		_, last = f.m.Update(kp(k))
	}
	return last
}

func (f *fixture) typ(s string) {
	for _, r := range s {
		f.press(string(r))
	}
}

func (f *fixture) view() string { return f.m.View().Content }

func (f *fixture) lastLine() string {
	v := strings.Split(f.view(), "\n")
	return v[len(v)-1]
}

func (f *fixture) has(sub string) bool { return strings.Contains(f.view(), sub) }

func (f *fixture) mustHave(subs ...string) {
	f.t.Helper()
	for _, s := range subs {
		if !f.has(s) {
			f.t.Errorf("в кадре нет %q:\n%s", s, f.view())
		}
	}
}

func (f *fixture) mustNot(subs ...string) {
	f.t.Helper()
	for _, s := range subs {
		if f.has(s) {
			f.t.Errorf("в кадре есть %q:\n%s", s, f.view())
		}
	}
}

func cgroupFS(files map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for k, v := range files {
		m[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return m
}
