// Команда pa-applyprobe - проба pa apply и pa restore: тот же apply.Run и apply.Restore, но пути из аргументов и выходы заданы без NetworkManager (нужен root).
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"per-app-routing/internal/apply"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/userunit"
)

const usage = "использование: pa-applyprobe apply|restore [--uid N] <конфиг> <каталог состояния> [<соединение>=<интерфейс>...]"

type staticExits map[string]string

func (s staticExits) Resolve(_ context.Context, names []string) (map[string]nm.Exit, error) {
	out := make(map[string]nm.Exit, len(names))
	for _, n := range names {
		if iface := s[n]; iface != "" {
			out[n] = nm.Exit{Active: true, Iface: iface}
		} else {
			out[n] = nm.Exit{}
		}
	}
	return out, nil
}

// parseExits разбирает соединение=интерфейс; соединение без интерфейса считается неактивным.
func parseExits(args []string) staticExits {
	out := staticExits{}
	for _, a := range args {
		name, iface, _ := strings.Cut(a, "=")
		out[name] = iface
	}
	return out
}

// sibling - каталог рядом с каталогом состояния: хуки пробы пишутся туда, а не в /etc хоста.
func sibling(stateDir, name string) string {
	return filepath.Join(filepath.Dir(filepath.Clean(stateDir)), name)
}

// noSystem - менеджер системы, который ничего не делает: проба не трогает юниты хоста.
type noSystem struct{}

func (noSystem) Dial(context.Context) (apply.Manager, error) { return noManager{}, nil }

type noManager struct{}

func (noManager) Reload(context.Context) error { return nil }
func (noManager) Status(context.Context, string) (userunit.Status, error) {
	return userunit.Status{}, nil
}
func (noManager) Enable(context.Context, string) error  { return nil }
func (noManager) Disable(context.Context, string) error { return nil }
func (noManager) Start(context.Context, string) error   { return nil }
func (noManager) Stop(context.Context, string) error    { return nil }
func (noManager) Enqueue(context.Context, string) error { return nil }
func (noManager) Close()                                {}

func main() {
	if len(os.Args) < 4 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	mode := apply.Mode{}
	if cmd == "restore" && args[0] == "--uid" && len(args) >= 4 {
		n, err := strconv.ParseUint(args[1], 10, 32)
		if err != nil {
			fmt.Fprintln(os.Stderr, usage)
			os.Exit(2)
		}
		u := uint32(n)
		mode.UID, args = &u, args[2:]
	}
	if cmd != "apply" && cmd != "restore" || len(args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	p := apply.DefaultPaths()
	p.Config, p.StateDir = args[0], args[1]
	d := apply.Live(parseExits(args[2:]))
	p.SystemDir, p.DispatcherDir, p.RunDir = sibling(p.StateDir, "system"), sibling(p.StateDir, "dispatcher.d"), sibling(p.StateDir, "run")
	if err := os.MkdirAll(p.DispatcherDir, 0o755); err != nil { // #nosec G301 -- каталог пробы
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	d.System, d.TrustPath = noSystem{}, func(string) error { return nil }
	if cmd == "restore" {
		os.Exit(apply.Restore(context.Background(), d, p, mode))
	}
	os.Exit(apply.Run(context.Background(), d, p, mode))
}
