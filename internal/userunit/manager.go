package userunit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"

	sd "github.com/coreos/go-systemd/v22/dbus"
	godbus "github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"per-app-routing/internal/appbind"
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
type Client struct {
	c   *sd.Conn
	bus *godbus.Conn // первое соединение Dial: им go-systemd вызывает методы менеджера; через него читаются свойства, которых нет в go-systemd; у DialSystem нет
}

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
	var bus *godbus.Conn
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
		if bus == nil {
			bus = conn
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
	return &Client{c: c, bus: bus}, nil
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

// Enable включает юнит, как systemctl enable: симлинк в default.target.wants создаёт сам менеджер от пользователя, затем перечитывает юниты.
func (m *Client) Enable(ctx context.Context, unit string) error {
	if err := m.enableFiles(ctx, unit); err != nil {
		return err
	}
	// Без перечитывания UnitFileState остаётся прежним (NeedDaemonReload=yes), и повторный apply включал бы юнит снова.
	return m.Reload(ctx)
}

// enableFiles - вызов EnableUnitFiles в своём пределе времени: перечитывание получает свой, а не остаток.
func (m *Client) enableFiles(ctx context.Context, unit string) error {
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

// escapeExec - аргументы ExecStart без раскрытия переменных: менеджер подставляет $VAR и ${VAR} в argv при запуске, $$ даёт литеральный $; спецификаторы % в транзиентном юните через D-Bus не раскрываются.
func escapeExec(argv []string) []string {
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = strings.ReplaceAll(a, "$", "$$")
	}
	return out
}

// transientProps - свойства транзиентной службы: oneshot, команда без раскрытия $, служба не остаётся в памяти менеджера после завершения.
func transientProps(description string, argv []string) []sd.Property {
	return []sd.Property{
		sd.PropType("oneshot"),
		sd.PropDescription(description),
		sd.PropExecStart(escapeExec(argv), false),
		{Name: "CollectMode", Value: godbus.MakeVariant("inactive-or-failed")},
	}
}

// RunTransient запускает транзиентную службу Type=oneshot с командой argv (argv[0] - абсолютный путь) и ждёт её завершения не дольше callLimit; не done - ошибка. Служба убирается менеджером сразу после завершения, в том числе неудачного.
func (m *Client) RunTransient(ctx context.Context, name, description string, argv []string) error {
	props := transientProps(description, argv)
	return m.job(ctx, "служба", name, func(ctx context.Context, name, mode string, ch chan<- string) (int, error) {
		return m.c.StartTransientUnitContext(ctx, name, mode, props, ch)
	})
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

const (
	systemdDest = "org.freedesktop.systemd1"
	systemdPath = "/org/freedesktop/systemd1"
)

// Environment - переменные окружения менеджера пользователя (свойство Environment): из них юниты получают XDG_DATA_DIRS и подобное.
func (m *Client) Environment(ctx context.Context) ([]string, error) {
	if m.bus == nil {
		return nil, errors.New("соединение с менеджером не хранит шину")
	}
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	var v godbus.Variant
	call := m.bus.Object(systemdDest, systemdPath).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, systemdDest+".Manager", "Environment")
	if err := call.Store(&v); err != nil {
		return nil, err
	}
	return envOf(v)
}

// StartTime - старт менеджера пользователя (UserspaceTimestamp): Environment менеджера обновляет и daemon-reload, поэтому о начале сеанса говорит только он.
func (m *Client) StartTime(ctx context.Context) (time.Time, error) {
	if m.bus == nil {
		return time.Time{}, errors.New("соединение с менеджером не хранит шину")
	}
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	var v godbus.Variant
	call := m.bus.Object(systemdDest, systemdPath).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, systemdDest+".Manager", "UserspaceTimestamp")
	if err := call.Store(&v); err != nil {
		return time.Time{}, err
	}
	return startOf(v)
}

func startOf(v godbus.Variant) (time.Time, error) {
	us, ok := v.Value().(uint64)
	if !ok {
		return time.Time{}, fmt.Errorf("свойство UserspaceTimestamp: тип %T, ожидался uint64", v.Value())
	}
	if us == 0 || us > math.MaxInt64/1000 {
		return time.Time{}, fmt.Errorf("свойство UserspaceTimestamp: значение %d непригодно", us)
	}
	return time.UnixMicro(int64(us)), nil
}

func envOf(v godbus.Variant) ([]string, error) {
	env, ok := v.Value().([]string)
	if !ok {
		return nil, fmt.Errorf("свойство Environment: тип %T, ожидался []string", v.Value())
	}
	return env, nil
}

// UnitPrefix - префикс имён юнитов и их тип (scope или service).
type UnitPrefix struct{ Prefix, Type string }

// UnitSlice - работающий юнит с одним из префиксов и slice его cgroup: свойство Slice после перечитывания drop-in уже новое, а процессы остались в старом.
type UnitSlice struct {
	Name   string
	Slice  string
	Prefix UnitPrefix
}

// activeStates - состояния, в которых у юнита есть процессы.
var activeStates = map[string]bool{"active": true, "activating": true, "reloading": true, "deactivating": true}

// Units перечисляет работающие юниты app-* и snap.* менеджера, чьё имя начинается с одного из префиксов и кончается на .scope или .service по типу, и читает у каждого slice его cgroup.
func (m *Client) Units(ctx context.Context, prefixes []UnitPrefix) ([]UnitSlice, error) {
	lctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	units, err := m.c.ListUnitsByPatternsContext(lctx, nil, []string{"app-*", "snap.*"})
	if err != nil {
		return nil, err
	}
	return withSlices(ctx, matchUnits(units, prefixes), m.cgroupSlice)
}

// withSlices читает slice каждого юнита; юнит с пустым путём cgroup завершился между перечнем и чтением (systemd отдаёт заглушку not-found с пустым ControlGroup) - его в списке нет.
func withSlices(ctx context.Context, units []UnitSlice, slice func(ctx context.Context, unit, typ string) (string, error)) ([]UnitSlice, error) {
	var out []UnitSlice
	for _, u := range units {
		s, err := slice(ctx, u.Name, u.Prefix.Type)
		if err != nil {
			return nil, err
		}
		if s == "" {
			continue
		}
		u.Slice = s
		out = append(out, u)
	}
	return out, nil
}

// matchUnits (префикс, как в drop-in: snap.<snap>.<app>- берёт и <app>-...) оставляет работающие юниты с одним из префиксов и суффиксом .scope или .service по его типу; первый подошедший префикс.
func matchUnits(units []sd.UnitStatus, prefixes []UnitPrefix) []UnitSlice {
	var out []UnitSlice
	for _, u := range units {
		if !activeStates[u.ActiveState] {
			continue
		}
		for _, p := range prefixes {
			if strings.HasPrefix(u.Name, p.Prefix) && strings.HasSuffix(u.Name, "."+p.Type) {
				out = append(out, UnitSlice{Name: u.Name, Prefix: p})
				break
			}
		}
	}
	return out
}

func (m *Client) cgroupSlice(ctx context.Context, unit, typ string) (string, error) {
	cg, err := m.controlGroup(ctx, unit, typ)
	if err != nil {
		return "", err
	}
	return sliceOfCgroup(cg), nil
}

func (m *Client) controlGroup(ctx context.Context, unit, typ string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	prop, err := m.c.GetUnitTypePropertyContext(ctx, unit, strings.ToUpper(typ[:1])+typ[1:], "ControlGroup")
	if err != nil {
		return "", fmt.Errorf("юнит %s: %w", unit, err)
	}
	cg, _ := prop.Value.Value().(string)
	return cg, nil
}

// ControlGroup - путь cgroup юнита scope или service от корня иерархии (свойство ControlGroup); пустой - юнит не запущен.
func (m *Client) ControlGroup(ctx context.Context, unit string) (string, error) {
	_, typ := appbind.UnitBase(unit)
	if typ == "" {
		return "", fmt.Errorf("юнит %s: не scope и не service", unit)
	}
	return m.controlGroup(ctx, unit, typ)
}

// LoadInfo - как менеджер загрузил юнит: LoadState и файл, из которого (FragmentPath).
type LoadInfo struct{ LoadState, Fragment string }

// LoadInfo читает у менеджера LoadState и FragmentPath юнита; юнита нет - LoadState not-found.
func (m *Client) LoadInfo(ctx context.Context, unit string) (LoadInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	props, err := m.c.GetUnitPropertiesContext(ctx, unit)
	if err != nil {
		return LoadInfo{}, err
	}
	state, _ := props["LoadState"].(string)
	frag, _ := props["FragmentPath"].(string)
	return LoadInfo{LoadState: state, Fragment: frag}, nil
}

// sliceOfCgroup - имя slice из пути cgroup юнита (.../app.slice/app-x.scope -> app.slice); пустой путь - пустое имя.
func sliceOfCgroup(cg string) string {
	if cg == "" {
		return ""
	}
	return path.Base(path.Dir(cg))
}
