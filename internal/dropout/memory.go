package dropout

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"per-app-routing/internal/atomicfile"
)

// MemoryFile - имя файла памяти сообщённого в каталоге признаков (/run/per-app-routing): tmpfs очищается перезагрузкой вместе с юнитами.
const MemoryFile = "dropout-reported"

const (
	memoryVersion = 1
	maxMemory     = 4 << 20
)

// Memory - выпавшие юниты, о которых уже сказано: ключ - uid и имя юнита.
type Memory map[string]bool

// Key - ключ памяти.
func Key(uid uint32, unit string) string { return fmt.Sprintf("%d/%s", uid, unit) }

// OfUser - ключи пользователя; префикс с uid и / не путает uid 100 и 1000.
func (m Memory) OfUser(uid uint32) []string {
	var out []string
	pre := fmt.Sprintf("%d/", uid)
	for k := range m {
		if strings.HasPrefix(k, pre) {
			out = append(out, k)
		}
	}
	return out
}

type memoryFile struct {
	Version int      `json:"version"`
	Units   []string `json:"units"`
}

// LoadMemory читает память; файла нет, он повреждён или чужой версии - память пуста (сообщения повторятся один раз).
func LoadMemory(path string) Memory {
	m := Memory{}
	f, err := os.Open(path) // #nosec G304 -- каталог под /run, путь задаёт вызывающий
	if err != nil {
		return m
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxMemory+1))
	if err != nil || len(data) > maxMemory {
		return m
	}
	var mf memoryFile
	if json.Unmarshal(data, &mf) != nil || mf.Version != memoryVersion {
		return m
	}
	for _, k := range mf.Units {
		m[k] = true
	}
	return m
}

// SaveMemory записывает память атомарно; каталог создаётся, если его нет.
func SaveMemory(path string, m Memory) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { // #nosec G301 -- каталог признаков читаем всем, файл 0600
		return err
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	data, err := json.Marshal(memoryFile{Version: memoryVersion, Units: keys})
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'), 0o600)
}
