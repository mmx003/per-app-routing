// Команда pa-applyprobe - проба pa apply: тот же apply.Run, но пути из аргументов и выходы заданы без NetworkManager (нужен root).
package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"per-app-routing/internal/apply"
	"per-app-routing/internal/nm"
)

const usage = "использование: pa-applyprobe <конфиг> <каталог состояния> [<соединение>=<интерфейс>...]"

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

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	p := apply.DefaultPaths()
	p.Config, p.StateDir = os.Args[1], os.Args[2]
	os.Exit(apply.Run(context.Background(), apply.Live(parseExits(os.Args[3:])), p))
}
