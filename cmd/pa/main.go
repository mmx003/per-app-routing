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

	"per-app-routing/internal/apply"
	"per-app-routing/internal/grouprun"
	"per-app-routing/internal/nm"
)

var version = "dev"

const usage = "использование: pa version | pa run ГРУППА -- КОМАНДА [АРГУМЕНТЫ…] (от обычного пользователя) | pa apply (от root: sudo pa apply) | pa restore [--uid N | --close --uid N | --trigger ДЕЙСТВИЕ] (вызывают systemd и NetworkManager)"

// Сроки запусков из хуков: восстановление укладывается в TimeoutStartSec user@ (90 с), хук NetworkManager не держит его очередь.
const (
	restoreTimeout = 60 * time.Second
	triggerTimeout = 10 * time.Second
)

// commands - исполнители подкоманд; тесты подставляют свои.
type commands struct {
	run     func(ctx context.Context, args []string) int
	apply   func(ctx context.Context) int
	restore func(ctx context.Context, mode apply.Mode) int
	close   func(uid uint32) int
	trigger func(ctx context.Context, action string) int
}

func live() commands {
	deps := func() apply.Deps { return apply.Live(nm.Live{}) }
	return commands{
		run:   func(ctx context.Context, args []string) int { return grouprun.Run(ctx, grouprun.Live(), args) },
		apply: func(ctx context.Context) int { return apply.Run(ctx, deps(), apply.DefaultPaths(), apply.Mode{}) },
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
