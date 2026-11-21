// Команда pa-applyprobe - проба pa apply и pa restore: тот же apply.Run и apply.Restore, но пути и выходы заданы флагами, без NetworkManager (нужен root).
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"per-app-routing/internal/apply"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/userunit"
)

const usage = "использование: pa-applyprobe [-config Ф] [-state К] [-run К] [-system К] [-dispatcher К] [-exe П] [-exits Ф] [-nosystem] apply | restore [--uid N | --trigger ДЕЙСТВИЕ]"

// fileExits - выходы из файла строк <соединение>=<интерфейс>, читается при каждом вопросе: правкой файла проба опускает и поднимает выход; соединение без интерфейса и отсутствующее в файле не активны.
type fileExits string

func (f fileExits) Resolve(_ context.Context, names []string) (map[string]nm.Exit, error) {
	have := map[string]string{}
	fh, err := os.Open(string(f))
	if err != nil {
		return nil, err
	}
	defer func() { _ = fh.Close() }()
	sc := bufio.NewScanner(fh)
	for sc.Scan() {
		if name, iface, ok := strings.Cut(strings.TrimSpace(sc.Text()), "="); ok {
			have[name] = iface
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]nm.Exit, len(names))
	for _, n := range names {
		if iface := have[n]; iface != "" {
			out[n] = nm.Exit{Active: true, Iface: iface}
		} else {
			out[n] = nm.Exit{}
		}
	}
	return out, nil
}

// noSystem - менеджер системы, который ничего не делает: проба с -nosystem не трогает юниты хоста.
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

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

func run(args []string, stderr io.Writer) int {
	p := apply.DefaultPaths()
	p.SystemDir = "/run/systemd/system"
	fs := flag.NewFlagSet("pa-applyprobe", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&p.Config, "config", p.Config, "")
	fs.StringVar(&p.StateDir, "state", p.StateDir, "")
	fs.StringVar(&p.RunDir, "run", p.RunDir, "")
	fs.StringVar(&p.SystemDir, "system", p.SystemDir, "")
	fs.StringVar(&p.DispatcherDir, "dispatcher", p.DispatcherDir, "")
	exe := fs.String("exe", "", "")
	exits := fs.String("exits", "", "")
	noSys := fs.Bool("nosystem", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() == 0 || *exits == "" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	d := apply.Live(fileExits(*exits))
	if *exe != "" {
		real, err := filepath.EvalSymlinks(*exe)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return 2
		}
		d.Exe = func() (string, error) { return real, nil }
	}
	if *noSys {
		d.System, d.TrustPath = noSystem{}, func(string) error { return nil }
	}
	cmd, rest := fs.Arg(0), fs.Args()[1:]
	switch {
	case cmd == "apply" && len(rest) == 0:
		return apply.Run(context.Background(), d, p, apply.Mode{})
	case cmd == "restore" && len(rest) == 0:
		return apply.Restore(context.Background(), d, p, apply.Mode{})
	case cmd == "restore" && len(rest) == 2 && rest[0] == "--uid":
		n, err := strconv.ParseUint(rest[1], 10, 32)
		if err != nil {
			break
		}
		u := uint32(n)
		return apply.Restore(context.Background(), d, p, apply.Mode{UID: &u})
	case cmd == "restore" && len(rest) == 2 && rest[0] == "--trigger":
		return apply.Trigger(context.Background(), d, p, rest[1])
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}
