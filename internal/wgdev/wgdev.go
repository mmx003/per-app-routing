// Package wgdev читает устройство WireGuard ядра по generic netlink: порт и адреса peer.
package wgdev

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"syscall"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// Атрибуты и команды семейства "wireguard" (include/uapi/linux/wireguard.h).
const (
	family        = "wireguard"
	version       = 1
	cmdGetDevice  = 0
	cmdSetDevice  = 1
	devIfname     = 2
	devListenPort = 6
	devPeers      = 8
	peerPublicKey = 1
	peerEndpoint  = 4
)

// Device - порт UDP туннеля и адреса peer, на которые ядро шлёт внешние пакеты.
type Device struct {
	Port  uint16
	Peers []netip.AddrPort
}

var errShort = errors.New("короткое сообщение generic netlink")

// Read читает устройство WireGuard по имени; устройство не WireGuard или ядро не ответило - ошибка.
func Read(iface string) (Device, error) {
	f, err := netlink.GenlFamilyGet(family)
	if err != nil {
		return Device{}, fmt.Errorf("семейство %s: %w", family, err)
	}
	req := nl.NewNetlinkRequest(int(f.ID), unix.NLM_F_DUMP)
	req.AddData(&nl.Genlmsg{Command: cmdGetDevice, Version: version})
	req.AddData(nl.NewRtAttr(devIfname, nl.ZeroTerminated(iface)))
	msgs, err := req.Execute(unix.NETLINK_GENERIC, 0)
	if err != nil {
		return Device{}, fmt.Errorf("устройство WireGuard %s: %w", iface, err)
	}
	return parse(msgs)
}

// parse собирает устройство из ответа дампа: peer одного устройства ядро раскладывает по нескольким сообщениям.
func parse(msgs [][]byte) (Device, error) {
	var d Device
	for _, m := range msgs {
		if len(m) < nl.SizeofGenlmsg {
			return Device{}, errShort
		}
		attrs, err := nl.ParseRouteAttr(m[nl.SizeofGenlmsg:])
		if err != nil {
			return Device{}, err
		}
		for _, a := range attrs {
			switch a.Attr.Type & nl.NLA_TYPE_MASK {
			case devListenPort:
				if len(a.Value) == 2 {
					d.Port = nl.NativeEndian().Uint16(a.Value)
				}
			case devPeers:
				peers, err := endpoints(a.Value)
				if err != nil {
					return Device{}, err
				}
				d.Peers = append(d.Peers, peers...)
			}
		}
	}
	slices.SortFunc(d.Peers, netip.AddrPort.Compare)
	d.Peers = slices.Compact(d.Peers)
	return d, nil
}

func endpoints(b []byte) ([]netip.AddrPort, error) {
	peers, err := nl.ParseRouteAttr(b)
	if err != nil {
		return nil, err
	}
	var out []netip.AddrPort
	for _, p := range peers {
		attrs, err := nl.ParseRouteAttr(p.Value)
		if err != nil {
			return nil, err
		}
		for _, a := range attrs {
			if a.Attr.Type&nl.NLA_TYPE_MASK != peerEndpoint {
				continue
			}
			if ep, ok := sockaddr(a.Value); ok {
				out = append(out, ep)
			}
		}
	}
	return out, nil
}

// sockaddr разбирает sockaddr_in и sockaddr_in6: семейство в порядке хоста, порт и адрес - в сетевом.
func sockaddr(b []byte) (netip.AddrPort, bool) {
	if len(b) < 2 {
		return netip.AddrPort{}, false
	}
	port := func() uint16 { return binary.BigEndian.Uint16(b[2:4]) }
	switch nl.NativeEndian().Uint16(b) {
	case syscall.AF_INET:
		if len(b) < 8 {
			return netip.AddrPort{}, false
		}
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte(b[4:8])), port()), true
	case syscall.AF_INET6:
		if len(b) < 24 {
			return netip.AddrPort{}, false
		}
		return netip.AddrPortFrom(netip.AddrFrom16([16]byte(b[8:24])), port()), true
	}
	return netip.AddrPort{}, false
}

// encodeSockaddr - обратное к sockaddr, для настройки устройства.
func encodeSockaddr(ep netip.AddrPort) []byte {
	a := ep.Addr()
	var b []byte
	if a.Is4() {
		b = make([]byte, 16)
		nl.NativeEndian().PutUint16(b, syscall.AF_INET)
		a4 := a.As4()
		copy(b[4:8], a4[:])
	} else {
		b = make([]byte, 28)
		nl.NativeEndian().PutUint16(b, syscall.AF_INET6)
		a16 := a.As16()
		copy(b[8:24], a16[:])
	}
	binary.BigEndian.PutUint16(b[2:4], ep.Port())
	return b
}

// Peer - ключ и адрес peer для Set.
type Peer struct {
	PublicKey [32]byte
	Endpoint  netip.AddrPort
}

// Set задаёт порт и добавляет peer устройству WireGuard; нужна только пробам и тестам, утилита устройство не меняет.
func Set(iface string, port uint16, peers []Peer) error {
	f, err := netlink.GenlFamilyGet(family)
	if err != nil {
		return fmt.Errorf("семейство %s: %w", family, err)
	}
	req := nl.NewNetlinkRequest(int(f.ID), unix.NLM_F_ACK)
	req.AddData(&nl.Genlmsg{Command: cmdSetDevice, Version: version})
	req.AddData(nl.NewRtAttr(devIfname, nl.ZeroTerminated(iface)))
	req.AddData(nl.NewRtAttr(devListenPort, nl.Uint16Attr(port)))
	list := nl.NewRtAttr(devPeers|int(nl.NLA_F_NESTED), nil)
	for _, p := range peers {
		pa := list.AddRtAttr(int(nl.NLA_F_NESTED), nil)
		pa.AddRtAttr(peerPublicKey, p.PublicKey[:])
		pa.AddRtAttr(peerEndpoint, encodeSockaddr(p.Endpoint))
	}
	req.AddData(list)
	_, err = req.Execute(unix.NETLINK_GENERIC, 0)
	return err
}
