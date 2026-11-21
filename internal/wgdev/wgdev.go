// Package wgdev читает устройство WireGuard ядра по generic netlink: порт и адреса peer. Ядро - единственный источник признака «выход - WireGuard» и порта туннеля.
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

// ErrNotWireGuard - устройство есть, но не WireGuard: исключения underlay ему не нужны. Любая другая ошибка Read - ядро не ответило или устройства нет.
var ErrNotWireGuard = errors.New("устройство не WireGuard")

// Read читает устройство WireGuard по имени; устройство не WireGuard - ErrNotWireGuard, ядро не ответило или устройства нет - иная ошибка.
func Read(iface string) (Device, error) {
	l, err := netlink.LinkByName(iface)
	if err != nil {
		return Device{}, fmt.Errorf("устройство %s: %w", iface, err)
	}
	if l.Type() != "wireguard" {
		return Device{}, fmt.Errorf("%s (%s): %w", iface, l.Type(), ErrNotWireGuard)
	}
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
