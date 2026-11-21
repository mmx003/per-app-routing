// Package state хранит выбранные утилитой номера таблиц, меток и приоритетов групп в /var/lib/per-app-routing.
package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"

	"per-app-routing/internal/atomicfile"
)

// Version - версия формата state.json: 2 добавила снимок последнего применённого (Applied); версию 1 Load читает без снимка.
const Version = 2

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

// AppliedGroup - группа последнего применённого конфига, уже прошедшая проверку: по ней восстановление работает без чтения config.yaml.
type AppliedGroup struct {
	Name   string `json:"name"`
	User   string `json:"user"`
	UID    uint32 `json:"uid"`
	GID    uint32 `json:"gid"`
	Home   string `json:"home"`
	Exit   string `json:"exit"`
	LAN    bool   `json:"lan"`
	Strict bool   `json:"strict"`
}

// State - содержимое state.json. Applied - снимок последнего применённого конфига; nil - снимка нет (состояние версии 1).
type State struct {
	Version int              `json:"version"`
	Groups  map[string]Group `json:"groups"`
	Applied []AppliedGroup   `json:"applied"`
}

// New - пустое состояние.
func New() State { return State{Version: Version, Groups: map[string]Group{}} }

// Clone - независимая копия.
func (s State) Clone() State {
	c := New()
	for k, v := range s.Groups {
		c.Groups[k] = v
	}
	c.Applied = slices.Clone(s.Applied)
	return c
}

// Equal сообщает, что состояния совпадают.
func (s State) Equal(o State) bool {
	if len(s.Groups) != len(o.Groups) || (s.Applied == nil) != (o.Applied == nil) || !slices.Equal(s.Applied, o.Applied) {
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
	if s.Version != 1 && s.Version != Version {
		return State{}, fmt.Errorf("состояние %s: неизвестная версия состояния %d", statePath(dir), s.Version)
	}
	if s.Version == 1 {
		s.Applied = nil
	}
	s.Version = Version
	if s.Groups == nil {
		s.Groups = map[string]Group{}
	}
	return s, nil
}

// Save записывает состояние атомарно (atomicfile); каталог создаётся с правами 0755.
func Save(dir string, s State) error {
	if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G301 -- каталог состояния читаем всем, файл 0600
		return fmt.Errorf("каталог состояния: %w", err)
	}
	s.Version = Version
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(statePath(dir), append(b, '\n'), 0o600)
}

// ErrLocked - блокировку держит другой запуск.
var ErrLocked = errors.New("другой pa apply уже работает")

// lockStep - шаг опроса блокировки в LockWait.
const lockStep = 100 * time.Millisecond

// tryLock открывает dir/lock (каталог создаётся с правами 0755) и берёт неблокирующий flock; занято - ErrLocked.
func tryLock(dir string) (func(), error) {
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
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("блокировка: %w", err)
	}
	return func() { _ = f.Close() }, nil
}

// Lock берёт исключительный flock на dir/lock и возвращает функцию снятия; занято - сразу ошибка (так ждёт ручной apply: второй запуск не ждёт первого).
func Lock(dir string) (func(), error) { return tryLock(dir) }

// LockWait берёт ту же блокировку, но ждёт её освобождения не дольше limit или отмены ctx: так берут блокировку запуски из хуков и таймера, чтобы одновременный запуск не потерял восстановление.
func LockWait(ctx context.Context, dir string, limit time.Duration) (func(), error) {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	tick := time.NewTicker(lockStep)
	defer tick.Stop()
	for {
		unlock, err := tryLock(dir)
		if !errors.Is(err, ErrLocked) {
			return unlock, err
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			return nil, fmt.Errorf("блокировка не освободилась за %s: %w", limit, ErrLocked)
		case <-ctx.Done():
			return nil, fmt.Errorf("ожидание блокировки: %w", ctx.Err())
		}
	}
}
