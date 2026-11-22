package apply

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"per-app-routing/internal/atomicfile"
	"per-app-routing/internal/config"
	"per-app-routing/internal/state"
)

// NoFile - значение expect у FromStdin: файла конфига не должно быть.
const NoFile = "none"

// FromStdin - `pa apply --from-stdin --expect X`: проверяет конфиг со stdin как файл целиком, под блокировкой состояния сверяет sha256 текущего файла с expect (NoFile - файла нет), пишет его атомарно (root:root 0644) и применяет как обычный apply; файл остаётся при любом коде apply. Коды Run; 3 - конфиг не принят или файл изменён после чтения, 1 - блокировка занята или запись не вышла.
func FromStdin(ctx context.Context, d Deps, p Paths, in io.Reader, expect string) int {
	r := newRun(ctx, d, p, Mode{})
	defer r.closeManagers()
	return r.report(r.fromStdin(in, expect))
}

func (r *run) fromStdin(in io.Reader, expect string) int {
	if r.d.Euid != 0 {
		r.logf("pa apply: нужен root (sudo pa apply)")
		return CodeNotRoot
	}
	data, err := io.ReadAll(io.LimitReader(in, config.MaxSize+1))
	switch {
	case err != nil:
		r.logf("stdin: %v", err)
		return CodeConfig
	case len(data) == 0:
		r.logf("stdin: пустой конфиг")
		return CodeConfig
	case len(data) > config.MaxSize:
		r.logf("stdin: размер больше %d байт", config.MaxSize)
		return CodeConfig
	}
	if _, errs := config.Parse(r.p.Config, data, r.d.Lookup); len(errs) > 0 {
		for _, e := range errs {
			r.logf("%v", e)
		}
		return CodeConfig
	}
	unlock, err := state.Lock(r.p.StateDir)
	if err != nil {
		if errors.Is(err, state.ErrLocked) {
			r.logf("состояние: уже работает другой pa apply")
		} else {
			r.logf("состояние: %v", err)
		}
		return CodePartial
	}
	defer unlock()
	cur, err := config.ReadFile(r.p.Config, config.ReadOptions{OwnerUID: r.d.OwnerUID, NoFollow: true})
	sum := NoFile
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		r.logf("%v", err)
		return CodeConfig
	default:
		s := sha256.Sum256(cur)
		sum = hex.EncodeToString(s[:])
	}
	if !strings.EqualFold(sum, expect) {
		r.logf("конфиг изменён после чтения, откройте интерфейс заново")
		return CodeConfig
	}
	if string(cur) != string(data) {
		if code := r.writeConfig(data); code != CodeOK {
			return code
		}
	}
	cfg, errs := config.Load(r.p.Config, config.Options{OwnerUID: r.d.OwnerUID, Lookup: r.d.Lookup})
	if len(errs) > 0 {
		for _, e := range errs {
			r.logf("%v", e)
		}
		return CodeConfig
	}
	return r.applyConfig(cfg)
}

// writeConfig пишет файл атомарно 0644; каталог создаётся 0755 явным chmod: под sudo umask пользователя иначе сузил бы его, и интерфейс не прочёл бы конфиг.
func (r *run) writeConfig(data []byte) int {
	dir := filepath.Dir(r.p.Config)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) { // #nosec G301 -- каталог конфига читается всеми: интерфейс без root читает его
			r.logf("каталог конфига: %v", err)
			return CodePartial
		}
		if err := os.Chmod(dir, 0o755); err != nil { // #nosec G302 -- см. выше
			r.logf("каталог конфига: %v", err)
			return CodePartial
		}
	}
	if err := atomicfile.Write(r.p.Config, data, 0o644); err != nil { // #nosec G306 -- конфиг читает интерфейс без root
		r.logf("запись конфига: %v", err)
		return CodePartial
	}
	return CodeOK
}
