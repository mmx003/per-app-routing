// Package tui - полноэкранный интерфейс pa: список групп, мастер новой группы, правка групп и применение черновика одним sudo. Интерфейс систему не меняет: изменения идут только через sudo pa apply --from-stdin.
package tui

import (
	"context"
	"io/fs"
	"os"
	"time"

	tea "charm.land/bubbletea/v2"

	"per-app-routing/internal/appbind"
	"per-app-routing/internal/config"
	"per-app-routing/internal/desktop"
	"per-app-routing/internal/hooks"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/userunit"
)

// ApplyExec - запуск sudo pa apply с уступкой терминала.
type ApplyExec interface {
	tea.ExecCommand
	Code() int
}

// Deps - всё, чем интерфейс касается системы; тесты подставляют своё.
type Deps struct {
	Path   string
	UID    uint32
	Login  string
	Home   string
	Lookup config.Lookup

	ReadConfig  func() (data []byte, exists bool, err error)
	Profiles    func(ctx context.Context) ([]nm.Profile, error)
	Scan        func() (*desktop.Index, []error)
	Cgroup      fs.FS
	Proc        fs.FS
	ListDropIns func() ([]userunit.DropIn, error)
	Running     func(ctx context.Context, want map[string]appbind.Dir) ([]userunit.Outside, error)
	Exe         func() (string, error)
	CheckExe    func(exe string) error
	NewExec     func(argv []string, stdin []byte) ApplyExec
	Tick        time.Duration
}

const (
	sudoPath   = "/usr/bin/sudo"
	userRunDir = "/run/user"
)

// Live - зависимости настоящей системы для пользователя uid.
func Live(uid uint32) (Deps, error) {
	u, err := config.SystemLookupUID(uid)
	if err != nil {
		return Deps{}, err
	}
	d := Deps{
		Path: config.DefaultPath, UID: uid, Login: u.Login, Home: u.Home, Lookup: config.SystemLookup,
		Cgroup: os.DirFS("/sys/fs/cgroup"), Proc: os.DirFS("/proc"), Tick: 2 * time.Second,
		Exe: hooks.Exe, CheckExe: sameAsRunning,
	}
	d.ReadConfig = func() ([]byte, bool, error) {
		data, err := config.ReadFile(d.Path, config.ReadOptions{NoFollow: true})
		if err != nil {
			if isNotExist(err) {
				return nil, false, nil
			}
			return nil, false, err
		}
		return data, true, nil
	}
	d.Profiles = func(ctx context.Context) ([]nm.Profile, error) { return nm.Live{}.Profiles(ctx) }
	d.Scan = func() (*desktop.Index, []error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var env []string
		if c, err := userunit.Dial(ctx, userRunDir, uid); err == nil {
			env, _ = c.Environment(ctx)
			c.Close()
		}
		return desktop.Scan(u.Home, uid, desktop.DirsFor(u.Home, env), desktop.Resolver{})
	}
	d.ListDropIns = func() ([]userunit.DropIn, error) { return userunit.ListDropIns(u.Home, uid) }
	d.Running = func(ctx context.Context, want map[string]appbind.Dir) ([]userunit.Outside, error) {
		c, err := userunit.Dial(ctx, userRunDir, uid)
		if err != nil {
			return nil, err
		}
		defer c.Close()
		return userunit.RunningOutside(ctx, c.Units, want, nil)
	}
	d.NewExec = func(argv []string, stdin []byte) ApplyExec {
		return &applyExec{argv: argv, stdin: stdin, in: os.Stdin}
	}
	return d, nil
}
