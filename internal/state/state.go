// Package state хранит выбранные утилитой номера таблиц, меток и приоритетов групп в /var/lib/per-app-routing.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"
)

// Version - версия формата state.json.
const Version = 1

// Диапазоны номеров, выбираемых утилитой.
const (
	TableMin    = 1000
	TableMax    = 1999
	MarkMin     = 0x1000
	MarkMax     = 0x1FFF
	PriorityMin = 1000
	PriorityMax = 1998
)

// Owner - пользователь, у которого утилита завела юнит slice группы.
type Owner struct {
	User string `json:"user"`
	UID  uint32 `json:"uid"`
}

// Group - номера и владелец одной группы. Former - прежние владельцы (смена user у группы), у которых юнит ещё не снят: запись живёт, пока снятие не завершится.
type Group struct {
	User     string  `json:"user"`
	UID      uint32  `json:"uid"`
	Table    int     `json:"table"`
	Mark     uint32  `json:"mark"`
	Priority int     `json:"priority"`
	Former   []Owner `json:"former,omitempty"`
}

func (g Group) equal(o Group) bool {
	return g.User == o.User && g.UID == o.UID && g.Table == o.Table && g.Mark == o.Mark && g.Priority == o.Priority && slices.Equal(g.Former, o.Former)
}

// State - содержимое state.json.
type State struct {
	Version int              `json:"version"`
	Groups  map[string]Group `json:"groups"`
}

// New - пустое состояние.
func New() State { return State{Version: Version, Groups: map[string]Group{}} }

// Clone - независимая копия.
func (s State) Clone() State {
	c := New()
	for k, v := range s.Groups {
		c.Groups[k] = v
	}
	return c
}

// Equal сообщает, что состояния совпадают.
func (s State) Equal(o State) bool {
	if len(s.Groups) != len(o.Groups) {
		return false
	}
	for k, v := range s.Groups {
		if w, ok := o.Groups[k]; !ok || !w.equal(v) {
			return false
		}
	}
	return true
}

func statePath(dir string) string { return filepath.Join(dir, "state.json") }

// Load читает состояние; файла нет - пустое состояние. Битый JSON и чужая версия - ошибка.
func Load(dir string) (State, error) {
	b, err := os.ReadFile(statePath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return New(), nil
	}
	if err != nil {
		return State{}, fmt.Errorf("состояние: %w", err)
	}
	var s State
	if err := json.Unmarshal(b, &s); err != nil {
		return State{}, fmt.Errorf("состояние %s: %w", statePath(dir), err)
	}
	if s.Version != Version {
		return State{}, fmt.Errorf("состояние %s: версия %d, нужна %d", statePath(dir), s.Version, Version)
	}
	if s.Groups == nil {
		s.Groups = map[string]Group{}
	}
	return s, nil
}

// Save записывает состояние: временный файл, fsync, rename; каталог создаётся с правами 0755.
func Save(dir string, s State) error {
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- каталог состояния читаем всем, файл 0600
		return fmt.Errorf("каталог состояния: %w", err)
	}
	s.Version = Version
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "state-*.tmp")
	if err != nil {
		return fmt.Errorf("временный файл состояния: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), statePath(dir)); err != nil {
		return fmt.Errorf("запись состояния: %w", err)
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir) // #nosec G304 -- каталог состояния
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// Lock берёт исключительный flock на dir/lock и возвращает функцию снятия; каталог создаётся с правами 0755.
func Lock(dir string) (func(), error) {
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- каталог состояния читаем всем
		return nil, fmt.Errorf("каталог состояния: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- каталог состояния
	if err != nil {
		return nil, fmt.Errorf("блокировка: %w", err)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errors.New("другой pa apply уже работает")
		}
		return nil, fmt.Errorf("блокировка: %w", err)
	}
	return func() { _ = f.Close() }, nil
}
