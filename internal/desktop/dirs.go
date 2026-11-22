package desktop

import (
	"path/filepath"
	"strings"
)

// Dir - каталог ярлыков: InHome - лежит в доме пользователя (читается от дома без выхода из него), Snap - каталог ярлыков snapd.
type Dir struct {
	Path   string
	InHome bool
	Snap   bool
}

// Dirs - каталоги поиска по приоритету: первый выигрывает у одноимённых.
type Dirs struct {
	Apps      []Dir // ярлыки приложений
	Autostart []Dir // файлы автозапуска
}

// Каталоги, которые читаются всегда, кроме XDG: ярлыки snap и flatpak.
const (
	SnapApps       = "/var/lib/snapd/desktop/applications"
	FlatpakApps    = "/var/lib/flatpak/exports/share/applications"
	flatpakUserRel = ".local/share/flatpak/exports/share/applications"
)

// DirsFor - каталоги поиска пользователя с домом home по окружению env (строки ИМЯ=значение, из менеджера пользователя): XDG_DATA_HOME, XDG_DATA_DIRS, XDG_CONFIG_HOME, XDG_CONFIG_DIRS; неабсолютные пути отбрасываются, пустое значение - умолчание XDG Base Directory.
func DirsFor(home string, env []string) Dirs {
	home = filepath.Clean(home)
	dataHome := absOr(envValue(env, "XDG_DATA_HOME"), filepath.Join(home, ".local/share"))
	dataDirs := absList(envValue(env, "XDG_DATA_DIRS"), []string{"/usr/local/share", "/usr/share"})
	cfgHome := absOr(envValue(env, "XDG_CONFIG_HOME"), filepath.Join(home, ".config"))
	cfgDirs := absList(envValue(env, "XDG_CONFIG_DIRS"), []string{"/etc/xdg"})

	apps := []string{filepath.Join(dataHome, "applications")}
	for _, d := range dataDirs {
		apps = append(apps, filepath.Join(d, "applications"))
	}
	apps = append(apps, SnapApps, FlatpakApps, filepath.Join(home, flatpakUserRel))
	auto := []string{filepath.Join(cfgHome, "autostart")}
	for _, d := range cfgDirs {
		auto = append(auto, filepath.Join(d, "autostart"))
	}
	mk := func(paths []string) []Dir {
		var out []Dir
		seen := map[string]bool{}
		for _, p := range paths {
			if seen[p] {
				continue
			}
			seen[p] = true
			out = append(out, Dir{Path: p, InHome: under(home, p), Snap: p == SnapApps})
		}
		return out
	}
	return Dirs{Apps: mk(apps), Autostart: mk(auto)}
}

// under сообщает, что очищенный путь p лежит строго внутри каталога home.
func under(home, p string) bool {
	return home != "/" && strings.HasPrefix(p, home+"/")
}

// envValue - последнее значение переменной в списке ИМЯ=значение; нет - пусто.
func envValue(env []string, key string) string {
	v := ""
	for _, e := range env {
		if rest, ok := strings.CutPrefix(e, key+"="); ok {
			v = rest
		}
	}
	return v
}

func absOr(v, def string) string {
	if filepath.IsAbs(v) {
		return filepath.Clean(v)
	}
	return def
}

func absList(v string, def []string) []string {
	var out []string
	for _, p := range strings.Split(v, ":") {
		if filepath.IsAbs(p) {
			out = append(out, filepath.Clean(p))
		}
	}
	if len(out) == 0 {
		return def
	}
	return out
}
