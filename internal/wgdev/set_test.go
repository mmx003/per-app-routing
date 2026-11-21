package wgdev

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"syscall"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// Запись устройства WireGuard нужна только тестам ядра: утилита устройство не меняет, Read читает.
const cmdSetDevice = 1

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

// Set задаёт порт и добавляет peer устройству WireGuard.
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
