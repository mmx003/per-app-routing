// Команда pa - маршрутизация по приложениям: pa apply приводит систему к группам из конфига, pa restore восстанавливает их по снимку без конфига.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"per-app-routing/internal/apply"
	"per-app-routing/internal/config"
	"per-app-routing/internal/grouprun"
	"per-app-routing/internal/nm"
	"per-app-routing/internal/tui"
)

var version = "dev"

const usage = "использование: pa (без аргументов, от обычного пользователя в терминале - интерфейс) | pa version | pa run ГРУППА -- КОМАНДА [АРГУМЕНТЫ…] (от обычного пользователя) | pa apply [--from-stdin --expect sha256|none] (от root: sudo pa apply) | pa restore [--uid N | --close --uid N | --trigger ДЕЙСТВИЕ] (вызывают systemd и NetworkManager) | pa uninstall (от root: снять всё, что поставила утилита, конфиг остаётся; вызывает удаление пакета)"

// Сроки запусков из хуков: восстановление укладывается в TimeoutStartSec user@ (90 с), хук NetworkManager не держит его очередь.
const (
	restoreTimeout = 60 * time.Second
	triggerTimeout = 10 * time.Second
)

// commands - исполнители подкоманд; тесты подставляют свои.
type commands struct {
	run       func(ctx context.Context, args []string) int
	apply     func(ctx context.Context) int
	uninstall func(ctx context.Context) int
	ui        func(stderr io.Writer) int

	applyStdin func(ctx context.Context, expect string) int
	restore    func(ctx context.Context, mode apply.Mode) int
	close      func(uid uint32) int
	trigger    func(ctx context.Context, action string) int
}

func live() commands {
	deps := func() apply.Deps { return apply.Live(nm.Live{}) }
	return commands{
		run:       func(ctx context.Context, args []string) int { return grouprun.Run(ctx, grouprun.Live(), args) },
		apply:     func(ctx context.Context) int { return apply.Run(ctx, deps(), apply.DefaultPaths(), apply.Mode{}) },
		uninstall: func(ctx context.Context) int { return apply.Uninstall(ctx, deps(), apply.DefaultPaths()) },
		ui: func(stderr io.Writer) int {
			if code, ok := uiGate(os.Getuid(), isTerminal(0) && isTerminal(1), stderr); !ok {
				return code
			}
			d, err := tui.Live(uint32(os.Getuid())) // #nosec G115 -- uid неотрицателен
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "pa: пользователь uid %d: %v\n", os.Getuid(), err)
				return 2
			}
			return tui.Run(d, stderr)
		},
		applyStdin: func(ctx context.Context, expect string) int {
			return apply.FromStdin(ctx, deps(), apply.DefaultPaths(), os.Stdin, expect)
		},
		restore: func(ctx context.Context, mode apply.Mode) int {
			ctx, cancel := context.WithTimeout(ctx, restoreTimeout)
			defer cancel()
			return apply.Restore(ctx, deps(), apply.DefaultPaths(), mode)
		},
		close: func(uid uint32) int { return apply.Close(deps(), uid) },
		trigger: func(ctx context.Context, action string) int {
			ctx, cancel := context.WithTimeout(ctx, triggerTimeout)
			defer cancel()
			return apply.Trigger(ctx, deps(), apply.DefaultPaths(), action)
		},
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, live()))
}

func run(args []string, stdout, stderr io.Writer, c commands) int {
	if len(args) == 0 {
		return c.ui(stderr)
	}
	if len(args) > 0 && args[0] == "run" {
		return c.run(context.Background(), args[1:])
	}
	if len(args) == 1 {
		switch args[0] {
		case "version":
			_, _ = fmt.Fprintln(stdout, version)
			return 0
		case "apply":
			return c.apply(context.Background())
		case "uninstall":
			return c.uninstall(context.Background())
		}
	}
	if len(args) > 1 && args[0] == "apply" {
		if code, ok := runApplyStdin(args[1:], c); ok {
			return code
		}
	}
	if len(args) > 0 && args[0] == "restore" {
		if code, ok := runRestore(args[1:], c); ok {
			return code
		}
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}

// uiGate: отказ root раньше проверки терминала, ok=false - code выбран.
func uiGate(uid int, tty bool, stderr io.Writer) (code int, ok bool) {
	switch {
	case uid == 0:
		_, _ = fmt.Fprintln(stderr, "pa: запускайте без sudo: права запросятся при применении")
	case !tty:
		_, _ = fmt.Fprintln(stderr, usage)
	default:
		return 0, true
	}
	return 2, false
}

func isTerminal(fd int) bool {
	_, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	return err == nil
}

// runApplyStdin: ok=false - аргументы неверны, stdin не читается.
func runApplyStdin(args []string, c commands) (code int, ok bool) {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fromStdin := fs.Bool("from-stdin", false, "")
	expect := fs.String("expect", "", "")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || !*fromStdin || !config.ValidExpect(*expect) {
		return 0, false
	}
	return c.applyStdin(context.Background(), *expect), true
}

// runRestore разбирает pa restore; ok=false - аргументы неверны.
func runRestore(args []string, c commands) (code int, ok bool) {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	closeFlag := fs.Bool("close", false, "")
	uidFlag := fs.String("uid", "", "")
	trigger := fs.String("trigger", "", "")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return 0, false
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	var uid *uint32
	if set["uid"] {
		n, err := strconv.ParseUint(*uidFlag, 10, 32)
		if err != nil {
			return 0, false
		}
		u := uint32(n)
		uid = &u
	}
	switch {
	case set["trigger"] && !*closeFlag && uid == nil:
		return c.trigger(context.Background(), *trigger), true
	case set["trigger"]:
		return 0, false
	case *closeFlag && uid != nil:
		return c.close(*uid), true
	case *closeFlag:
		return 0, false
	}
	return c.restore(context.Background(), apply.Mode{UID: uid}), true
}
