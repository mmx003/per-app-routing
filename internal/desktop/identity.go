package desktop

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// DefaultPath - PATH, по которому ищется имя исполняемого файла без каталога.
const DefaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/snap/bin"

// DefaultSnapBin - каталог команд snap: /snap/bin/<имя> - симлинк на общий /usr/bin/snap.
const DefaultSnapBin = "/snap/bin"

// Resolver - откуда берётся исполняемый файл команды; нулевое значение - умолчания системы.
type Resolver struct {
	Path    string
	SnapBin string
}

func (r Resolver) path() string {
	if r.Path == "" {
		return DefaultPath
	}
	return r.Path
}

func (r Resolver) snapBin() string {
	if r.SnapBin == "" {
		return DefaultSnapBin
	}
	return r.SnapBin
}

// lookup - первый обычный исполняемый файл с таким именем по PATH; не найден - пусто.
func (r Resolver) lookup(name string) string {
	for _, dir := range strings.Split(r.path(), ":") {
		if !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// real - путь после симлинков; файла нет - очищенный путь.
func (r Resolver) real(p string) string {
	if rp, err := filepath.EvalSymlinks(p); err == nil {
		return rp
	}
	return filepath.Clean(p)
}

// wrappers - общие обёртки и интерпретаторы: по их файлу приложения не узнаются, иначе в группу ушли бы чужие приложения.
var wrappers = regexp.MustCompile(`^(sh|bash|dash|zsh|ksh|mksh|fish|csh|tcsh|busybox|python[0-9.]*|perl[0-9.]*|ruby[0-9.]*|node|nodejs|java|wine(64)?|mono|dotnet|electron[0-9]*|gjs|lua[0-9.]*|php[0-9.]*|xdg-open|gio|gtk-launch|kioclient5?|kde-open5?|exo-open|pkexec|sudo|true|false|env|flatpak|snap)$`)

// flatpakValueOpts - опции flatpak run, чьё значение идёт отдельным аргументом.
var flatpakValueOpts = map[string]bool{"--command": true, "--branch": true, "--arch": true, "--runtime": true, "--runtime-version": true, "--cwd": true}

// Key - ключ тождества приложения по ярлыку: X-Flatpak, иначе Exec; пустой ключ - соседей по исполняемому файлу нет.
func Key(f Fields, r Resolver) string {
	if f.XFlatpak != "" {
		return "flatpak:" + f.XFlatpak
	}
	argv, err := SplitExec(f.Exec)
	if err != nil || len(argv) == 0 {
		return ""
	}
	return Identity(argv, r)
}

// Identity - ключ тождества команды: id flatpak у flatpak run, имя snap у /snap/bin/<имя> и snap run, иначе реальный путь исполняемого файла; общая обёртка, интерпретатор и неразобранная команда - пусто.
func Identity(argv []string, r Resolver) string {
	argv = stripEnv(argv)
	if len(argv) == 0 {
		return ""
	}
	var p string
	if bin := argv[0]; strings.Contains(bin, "/") {
		if !filepath.IsAbs(bin) {
			return ""
		}
		p = filepath.Clean(bin)
	} else if p = r.lookup(bin); p == "" {
		return ""
	}
	if rel, ok := strings.CutPrefix(p, r.snapBin()+"/"); ok {
		return snapKey(rel)
	}
	real := r.real(p)
	args := argv[1:]
	base := filepath.Base(real)
	switch base {
	case "snap":
		if len(args) > 0 && args[0] == "run" {
			for _, a := range args[1:] {
				if !strings.HasPrefix(a, "-") {
					return snapKey(a)
				}
			}
		}
		return ""
	case "flatpak":
		return flatpakKey(args)
	}
	if wrappers.MatchString(base) {
		return ""
	}
	return "exe:" + real
}

func snapKey(n string) string {
	if n == "" || strings.Contains(n, "/") {
		return ""
	}
	snap, app, ok := strings.Cut(n, ".")
	if !ok {
		app = snap
	}
	return "snap:" + snap + "." + app
}

func flatpakKey(args []string) string {
	if len(args) == 0 || args[0] != "run" {
		return ""
	}
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			if i+1 < len(args) {
				return "flatpak:" + args[i+1]
			}
			return ""
		case strings.HasPrefix(a, "-"):
			if !strings.Contains(a, "=") && flatpakValueOpts[a] {
				i++
			}
		default:
			return "flatpak:" + a
		}
	}
	return ""
}

// stripEnv снимает обёртки env: присваивания VAR=x, -i, -, --ignore-environment, -u NAME, --unset=NAME, --; другая опция env - пустая команда.
func stripEnv(argv []string) []string {
	for len(argv) > 0 && filepath.Base(argv[0]) == "env" {
		i := 1
	opts:
		for ; i < len(argv); i++ {
			a := argv[i]
			switch {
			case a == "-i" || a == "-" || a == "--ignore-environment" || a == "--":
			case a == "-u":
				i++
			case strings.HasPrefix(a, "--unset="):
			case strings.HasPrefix(a, "-"):
				return nil
			case strings.Contains(a, "="):
			default:
				break opts
			}
		}
		if i >= len(argv) {
			return nil
		}
		argv = argv[i:]
	}
	return argv
}
