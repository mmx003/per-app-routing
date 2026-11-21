// Команда pa - маршрутизация по приложениям: pa apply приводит систему к группам из конфига.
package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"per-app-routing/internal/apply"
	"per-app-routing/internal/nm"
)

var version = "dev"

const usage = "использование: pa version | pa apply (apply запускается от root: sudo pa apply)"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, func(ctx context.Context) int {
		return apply.Run(ctx, apply.Live(nm.Live{}), apply.DefaultPaths())
	}))
}

func run(args []string, stdout, stderr io.Writer, applyCmd func(context.Context) int) int {
	if len(args) == 1 {
		switch args[0] {
		case "version":
			_, _ = fmt.Fprintln(stdout, version)
			return 0
		case "apply":
			return applyCmd(context.Background())
		}
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}
