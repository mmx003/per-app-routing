// Package nm находит устройство активного соединения NetworkManager по его имени; только чтение свойств по D-Bus.
package nm

import (
	"context"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	dest       = "org.freedesktop.NetworkManager"
	managerObj = dbus.ObjectPath("/org/freedesktop/NetworkManager")
	ifManager  = "org.freedesktop.NetworkManager"
	ifActive   = "org.freedesktop.NetworkManager.Connection.Active"
	ifDevice   = "org.freedesktop.NetworkManager.Device"
	ifWG       = "org.freedesktop.NetworkManager.Device.WireGuard"
	typeWG     = 29 // NM_DEVICE_TYPE_WIREGUARD
	stateUp    = 2  // NM_ACTIVE_CONNECTION_STATE_ACTIVATED
	noObject   = dbus.ObjectPath("/")
	callLimit  = 10 * time.Second
)

// Exit - состояние выхода группы: соединение по имени.
type Exit struct {
	Active bool
	Iface  string // устройство, по которому идёт трафик соединения
	// ListenPort - порт UDP туннеля, когда устройство выхода - WireGuard; 0 - не WireGuard.
	ListenPort uint16
	Err        error // выход нельзя определить однозначно
}

type activeConn struct {
	ID      string
	State   uint32
	Vpn     bool
	Devices []dbus.ObjectPath
	Ip4     dbus.ObjectPath
	Ip6     dbus.ObjectPath
}

type device struct {
	Path    dbus.ObjectPath
	Ip4     dbus.ObjectPath
	Ip6     dbus.ObjectPath
	IPIface string
	Iface   string
	Type    uint32
	Port    uint16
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
	return activeConn{ID: str(p, "Id"), State: st, Vpn: vpn, Devices: devs, Ip4: obj(p, "Ip4Config"), Ip6: obj(p, "Ip6Config")}
}

func parseDevice(path dbus.ObjectPath, p map[string]dbus.Variant) device {
	t, _ := p["DeviceType"].Value().(uint32)
	return device{Path: path, Ip4: obj(p, "Ip4Config"), Ip6: obj(p, "Ip6Config"), IPIface: str(p, "IpInterface"), Iface: str(p, "Interface"), Type: t}
}

// parseWireGuard - ListenPort устройства WireGuard (D-Bus тип q - uint16); свойства нет или тип другой - 0, исключения underlay не будет.
func parseWireGuard(p map[string]dbus.Variant) uint16 {
	port, _ := p["ListenPort"].Value().(uint16)
	return port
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
				out[name] = Exit{Active: true, Iface: d.name(), ListenPort: d.Port}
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
		d := parseDevice(p, props)
		if d.Type == typeWG {
			wg, err := getAll(p, ifWG)
			if err != nil {
				return nil, nil, fmt.Errorf("устройство WireGuard %s: %w", p, err)
			}
			d.Port = parseWireGuard(wg)
		}
		devs = append(devs, d)
	}
	return acs, devs, nil
}
