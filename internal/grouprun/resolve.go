package grouprun

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Коды возврата, которые pa run берёт у оболочки и env: команда не найдена и найдена, но не исполняется.
const (
	CodeCannotExec = 126
	CodeNotFound   = 127
)

// defaultPath - поиск команды, когда PATH не задан: тот же, что у execvp.
const defaultPath = "/usr/local/bin:/usr/bin:/bin"

// execError - команда не годится к запуску; Code - код возврата оболочки.
type execError struct {
	Code int
	Msg  string
}

func (e *execError) Error() string { return e.Msg }

// resolveCommand ищет команду как это делает execvp (PATH без оболочки) и проверяет, что её можно исполнить: до создания scope, потому что systemd-run при неудаче exec сам отвечает кодом 1, неотличимым от кода команды. Не найдена - 127; нет прав или не обычный файл - 126. Формат файла не проверяется: execvp в systemd-run исполняет файл без заголовка оболочкой, как bash. Возвращённая ошибка всегда *execError.
func resolveCommand(name, pathEnv string) error {
	if strings.Contains(name, "/") {
		switch st := probe(name); st.kind {
		case probeOK:
			return nil
		case probeMissing:
			return &execError{CodeNotFound, fmt.Sprintf("%s: нет такого файла", name)}
		default:
			return &execError{CodeCannotExec, fmt.Sprintf("%s: %s", name, st.why)}
		}
	}
	if pathEnv == "" {
		pathEnv = defaultPath
	}
	var denied *execError
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = "."
		}
		p := filepath.Join(dir, name)
		switch st := probe(p); st.kind {
		case probeOK:
			return nil
		case probeDenied:
			if denied == nil {
				denied = &execError{CodeCannotExec, fmt.Sprintf("%s: %s", p, st.why)}
			}
		}
	}
	if denied != nil {
		return denied
	}
	return &execError{CodeNotFound, fmt.Sprintf("%s: команда не найдена в PATH", name)}
}

type probeKind int

const (
	probeOK probeKind = iota
	probeMissing
	probeDenied
)

type probeResult struct {
	kind probeKind
	why  string
}

func probe(p string) probeResult {
	fi, err := os.Stat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return probeResult{kind: probeMissing}
	case err != nil:
		return probeResult{probeDenied, errReason(err)}
	case fi.IsDir():
		return probeResult{probeDenied, "это каталог"}
	case !fi.Mode().IsRegular():
		return probeResult{probeDenied, "не обычный файл"}
	}
	if err := unix.Access(p, unix.X_OK); err != nil {
		return probeResult{probeDenied, "нет прав на исполнение"}
	}
	return probeResult{}
}

func errReason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
