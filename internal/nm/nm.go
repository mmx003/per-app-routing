// Package nm находит устройство активного соединения NetworkManager по его имени; только чтение свойств по D-Bus.
package nm

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	dest        = "org.freedesktop.NetworkManager"
	managerObj  = dbus.ObjectPath("/org/freedesktop/NetworkManager")
	ifManager   = "org.freedesktop.NetworkManager"
	ifActive    = "org.freedesktop.NetworkManager.Connection.Active"
	ifDevice    = "org.freedesktop.NetworkManager.Device"
	ifSettings  = "org.freedesktop.NetworkManager.Settings"
	ifProfile   = "org.freedesktop.NetworkManager.Settings.Connection"
	settingsObj = dbus.ObjectPath("/org/freedesktop/NetworkManager/Settings")
	stateUp     = 2 // NM_ACTIVE_CONNECTION_STATE_ACTIVATED
	noObject    = dbus.ObjectPath("/")
	callLimit   = 10 * time.Second
)

// Exit - состояние выхода группы: соединение по имени.
type Exit struct {
	Active bool
	Iface  string // устройство, по которому идёт трафик соединения
	Err    error  // выход нельзя определить однозначно
}

type activeConn struct {
	ID      string
	State   uint32
	Vpn     bool
	Devices []dbus.ObjectPath
	Ip4     dbus.ObjectPath
	Ip6     dbus.ObjectPath
	Profile dbus.ObjectPath // сохранённый профиль, по которому поднято соединение
}

type device struct {
	Path    dbus.ObjectPath
	Ip4     dbus.ObjectPath
	Ip6     dbus.ObjectPath
	IPIface string
	Iface   string
}

func str(p map[string]dbus.Variant, k string) string {
	s, _ := p[k].Value().(string)
	return s
}

func obj(p map[string]dbus.Variant, k string) dbus.ObjectPath {
	o, _ := p[k].Value().(dbus.ObjectPath)
	return o
}

func parseActive(p map[string]dbus.Variant) activeConn {
	st, _ := p["State"].Value().(uint32)
	devs, _ := p["Devices"].Value().([]dbus.ObjectPath)
	vpn, _ := p["Vpn"].Value().(bool)
	return activeConn{ID: str(p, "Id"), State: st, Vpn: vpn, Devices: devs, Ip4: obj(p, "Ip4Config"), Ip6: obj(p, "Ip6Config"), Profile: obj(p, "Connection")}
}

func parseDevice(path dbus.ObjectPath, p map[string]dbus.Variant) device {
	return device{Path: path, Ip4: obj(p, "Ip4Config"), Ip6: obj(p, "Ip6Config"), IPIface: str(p, "IpInterface"), Iface: str(p, "Interface")}
}

func (d device) name() string {
	if d.IPIface != "" {
		return d.IPIface
	}
	return d.Iface
}

// pickIface ищет устройство по совпадению конфигурации IP, а не по Devices: у VPN в Devices родительский Wi-Fi, а туннель - отдельное устройство.
func pickIface(ac activeConn, devs []device) device {
	for _, d := range devs {
		if (ac.Ip4 != "" && ac.Ip4 != noObject && d.Ip4 == ac.Ip4) || (ac.Ip6 != "" && ac.Ip6 != noObject && d.Ip6 == ac.Ip6) {
			if d.name() != "" {
				return d
			}
		}
	}
	// У VPN в Devices родительское устройство: подстановка выпустила бы группу мимо туннеля.
	if ac.Vpn || len(ac.Devices) == 0 {
		return device{}
	}
	for _, d := range devs {
		if d.Path == ac.Devices[0] {
			return d
		}
	}
	return device{}
}

// resolve: нет активного соединения или устройства - выход не активен, два активных с одним именем - неоднозначно.
func resolve(names []string, acs []activeConn, devs []device) map[string]Exit {
	out := make(map[string]Exit, len(names))
	for _, name := range names {
		var found []activeConn
		for _, ac := range acs {
			if ac.ID == name && ac.State == stateUp {
				found = append(found, ac)
			}
		}
		switch len(found) {
		case 0:
			out[name] = Exit{}
		case 1:
			if d := pickIface(found[0], devs); d.name() != "" {
				out[name] = Exit{Active: true, Iface: d.name()}
			} else {
				out[name] = Exit{}
			}
		default:
			out[name] = Exit{Err: fmt.Errorf("неоднозначно: активных соединений %q - %d", name, len(found))}
		}
	}
	return out
}

// Live - NetworkManager на системной шине.
type Live struct{}

// Resolve читает состояние выходов; шина или NetworkManager недоступны - ошибка.
func (Live) Resolve(ctx context.Context, names []string) (map[string]Exit, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	conn, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("системная шина: %w", err)
	}
	defer func() { _ = conn.Close() }()
	acs, devs, err := read(func(path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
		var props map[string]dbus.Variant
		err := conn.Object(dest, path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.GetAll", 0, iface).Store(&props)
		return props, err
	})
	if err != nil {
		return nil, err
	}
	return resolve(names, acs, devs), nil
}

// getAllFunc - Properties.GetAll интерфейса объекта NetworkManager; шов, через который read читает шину.
type getAllFunc func(path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error)

// read собирает активные соединения и устройства NetworkManager; любой отказ чтения - ошибка целиком.
func read(getAll getAllFunc) ([]activeConn, []device, error) {
	mgr, err := getAll(managerObj, ifManager)
	if err != nil {
		return nil, nil, fmt.Errorf("NetworkManager: %w", err)
	}
	var acs []activeConn
	paths, _ := mgr["ActiveConnections"].Value().([]dbus.ObjectPath)
	for _, p := range paths {
		props, err := getAll(p, ifActive)
		if err != nil {
			return nil, nil, fmt.Errorf("соединение %s: %w", p, err)
		}
		acs = append(acs, parseActive(props))
	}
	var devs []device
	devPaths, _ := mgr["AllDevices"].Value().([]dbus.ObjectPath)
	for _, p := range devPaths {
		props, err := getAll(p, ifDevice)
		if err != nil {
			return nil, nil, fmt.Errorf("устройство %s: %w", p, err)
		}
		devs = append(devs, parseDevice(p, props))
	}
	return acs, devs, nil
}

// Profile - сохранённый профиль соединения NetworkManager: то, что группа называет выходом (имя - connection.id).
type Profile struct {
	Name   string
	UUID   string
	Path   dbus.ObjectPath
	Active bool // по профилю поднято соединение в состоянии activated
}

// callFunc - вызов метода объекта NetworkManager с результатом в store (указатель); шов, через который profiles читает шину.
type callFunc func(path dbus.ObjectPath, iface, method string, store any) error

// Profiles читает все сохранённые профили (не только активные); шина или NetworkManager недоступны - ошибка. Профиль, закрытый для пользователя по connection.permissions, или удалённый во время чтения в список не входит.
func (Live) Profiles(ctx context.Context) ([]Profile, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	conn, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, fmt.Errorf("системная шина: %w", err)
	}
	defer func() { _ = conn.Close() }()
	call := func(path dbus.ObjectPath, iface, method string, store any) error {
		return conn.Object(dest, path).CallWithContext(ctx, iface+"."+method, 0).Store(store)
	}
	getAll := func(path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
		var props map[string]dbus.Variant
		err := conn.Object(dest, path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.GetAll", 0, iface).Store(&props)
		return props, err
	}
	return profiles(call, getAll)
}

// profiles собирает профили: список путей, из настроек каждого - id и uuid; активен тот, чей путь назван свойством Connection активного соединения в состоянии activated. Отказ чтения - ошибка целиком, как у read, кроме профиля, который пользователю не виден (hiddenProfile).
func profiles(call callFunc, getAll getAllFunc) ([]Profile, error) {
	var paths []dbus.ObjectPath
	if err := call(settingsObj, ifSettings, "ListConnections", &paths); err != nil {
		return nil, fmt.Errorf("NetworkManager: %w", err)
	}
	mgr, err := getAll(managerObj, ifManager)
	if err != nil {
		return nil, fmt.Errorf("NetworkManager: %w", err)
	}
	active := map[dbus.ObjectPath]bool{}
	acPaths, _ := mgr["ActiveConnections"].Value().([]dbus.ObjectPath)
	for _, p := range acPaths {
		props, err := getAll(p, ifActive)
		if err != nil {
			return nil, fmt.Errorf("соединение %s: %w", p, err)
		}
		if ac := parseActive(props); ac.State == stateUp && ac.Profile != "" {
			active[ac.Profile] = true
		}
	}
	out := make([]Profile, 0, len(paths))
	for _, p := range paths {
		var settings map[string]map[string]dbus.Variant
		if err := call(p, ifProfile, "GetSettings", &settings); err != nil {
			if hiddenProfile(err) {
				continue
			}
			return nil, fmt.Errorf("профиль %s: %w", p, err)
		}
		c := settings["connection"]
		out = append(out, Profile{Name: str(c, "id"), UUID: str(c, "uuid"), Path: p, Active: active[p]})
	}
	return out, nil
}

// hiddenProfile: имена ошибок NetworkManager для закрытого по connection.permissions и удалённого профиля сняты на стенде.
func hiddenProfile(err error) bool {
	var de dbus.Error
	if !errors.As(err, &de) {
		return false
	}
	switch de.Name {
	case "org.freedesktop.NetworkManager.Settings.PermissionDenied", "org.freedesktop.DBus.Error.UnknownMethod", "org.freedesktop.DBus.Error.UnknownObject":
		return true
	}
	return false
}
