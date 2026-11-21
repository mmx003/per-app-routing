package userunit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"

	sd "github.com/coreos/go-systemd/v22/dbus"
	godbus "github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// ErrNotRunning - менеджер пользователя не запущен: пользователь не вошёл.
var ErrNotRunning = errors.New("менеджер пользователя не запущен")

const callLimit = 10 * time.Second

// dialLimit - переменная ради теста: молчащий сокет пользователя не должен вешать apply.
var dialLimit = callLimit

// Status - состояние юнита в менеджере пользователя.
type Status struct {
	Enabled bool
	Active  bool
	// NeedReload - файлы юнита на диске новее загруженных (NeedDaemonReload).
	NeedReload bool
}

func statusFrom(props map[string]any) Status {
	state, _ := props["UnitFileState"].(string)
	active, _ := props["ActiveState"].(string)
	reload, _ := props["NeedDaemonReload"].(bool)
	return Status{Enabled: state == "enabled", Active: active == "active", NeedReload: reload}
}

// Client - соединение с менеджером systemd пользователя.
type Client struct{ c *sd.Conn }

// Dial подключается к закрытому сокету менеджера пользователя от root; каталог сокета принадлежит пользователю, поэтому без симлинков и со сверкой SO_PEERCRED.
func Dial(ctx context.Context, runDir string, uid uint32) (*Client, error) {
	sock := fmt.Sprintf("%s/%d/systemd/private", runDir, uid)
	fi, err := os.Lstat(sock)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotRunning
		}
		return nil, err
	}
	if err := checkSocket(sock, fi, uid); err != nil {
		return nil, err
	}
	var ncs []net.Conn
	c, err := sd.NewConnection(func() (*godbus.Conn, error) {
		var d net.Dialer
		nc, err := d.DialContext(ctx, "unix", sock)
		if err != nil {
			return nil, err
		}
		if err := checkPeer(nc, uid); err != nil {
			_ = nc.Close()
			return nil, err
		}
		// NewConnection вызывает AddMatch без контекста: предел держится до её возврата.
		_ = nc.SetDeadline(time.Now().Add(dialLimit))
		ncs = append(ncs, nc)
		conn, err := godbus.NewConn(nc, godbus.WithContext(ctx))
		if err != nil {
			_ = nc.Close()
			return nil, err
		}
		if err := conn.Auth([]godbus.Auth{godbus.AuthExternal(strconv.Itoa(os.Geteuid()))}); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	})
	if err != nil {
		var ne *net.OpError
		if errors.Is(err, unix.ECONNREFUSED) || errors.Is(err, unix.ENOENT) || (errors.As(err, &ne) && errors.Is(ne.Err, unix.ECONNREFUSED)) {
			return nil, ErrNotRunning
		}
		return nil, fmt.Errorf("менеджер пользователя %d: %w", uid, err)
	}
	for _, nc := range ncs {
		_ = nc.SetDeadline(time.Time{})
	}
	return &Client{c: c}, nil
}

func checkSocket(path string, fi os.FileInfo, uid uint32) error {
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s: не сокет (%s)", path, fi.Mode().Type())
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != uid {
		return fmt.Errorf("%s: владелец не uid %d", path, uid)
	}
	return nil
}

func checkPeer(nc net.Conn, uid uint32) error {
	uc, ok := nc.(*net.UnixConn)
	if !ok {
		return errors.New("менеджер пользователя: соединение не unix")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var cred *unix.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) { cred, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	if cred.Uid != uid {
		return fmt.Errorf("менеджер пользователя: собеседник uid %d, ожидался %d", cred.Uid, uid)
	}
	return nil
}

// Close закрывает соединение.
func (m *Client) Close() { m.c.Close() }

// Reload перечитывает юниты менеджера.
func (m *Client) Reload(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	return m.c.ReloadContext(ctx)
}

// Status читает состояние юнита: включён ли и запущен ли.
func (m *Client) Status(ctx context.Context, unit string) (Status, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	props, err := m.c.GetUnitPropertiesContext(ctx, unit)
	if err != nil {
		return Status{}, err
	}
	return statusFrom(props), nil
}

// Enable включает юнит: симлинк в default.target.wants создаёт сам менеджер от пользователя.
func (m *Client) Enable(ctx context.Context, unit string) error {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	_, _, err := m.c.EnableUnitFilesContext(ctx, []string{unit}, false, false)
	return err
}

// Disable выключает юнит.
func (m *Client) Disable(ctx context.Context, unit string) error {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	_, err := m.c.DisableUnitFilesContext(ctx, []string{unit}, false)
	return err
}

// Start запускает юнит и ждёт завершения задания: результат не done - ошибка.
func (m *Client) Start(ctx context.Context, unit string) error {
	return m.job(ctx, "запуск", unit, m.c.StartUnitContext)
}

// Stop останавливает юнит и ждёт завершения задания.
func (m *Client) Stop(ctx context.Context, unit string) error {
	return m.job(ctx, "остановка", unit, m.c.StopUnitContext)
}

type jobFunc func(ctx context.Context, name, mode string, ch chan<- string) (int, error)

func (m *Client) job(ctx context.Context, what, unit string, start jobFunc) error {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	done := make(chan string, 1)
	if _, err := start(ctx, unit, "replace", done); err != nil {
		return err
	}
	select {
	case res := <-done:
		if res != "done" {
			return fmt.Errorf("%s %s: задание завершилось как %s", what, unit, res)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%s %s: %w", what, unit, ctx.Err())
	}
}

// Enqueue ставит запуск юнита в очередь и не ждёт задания; запуск уже стоящего или идущего юнита systemd сливает с ним ("replace").
func (m *Client) Enqueue(ctx context.Context, unit string) error {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	_, err := m.c.StartUnitContext(ctx, unit, "replace", nil)
	return err
}

// DialSystem подключается к системному менеджеру systemd (закрытый сокет /run/systemd/private, от root); вызовы те же, что у менеджера пользователя.
func DialSystem(ctx context.Context) (*Client, error) {
	type res struct {
		c   *sd.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := sd.NewSystemdConnectionContext(ctx)
		ch <- res{c, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, fmt.Errorf("системный менеджер systemd: %w", r.err)
		}
		return &Client{c: r.c}, nil
	case <-time.After(dialLimit):
		go func() {
			if r := <-ch; r.c != nil {
				r.c.Close()
			}
		}()
		return nil, errors.New("системный менеджер systemd: нет ответа")
	}
}
