package wgdev

import (
	"net/netip"
	"slices"
	"testing"

	"github.com/vishvananda/netlink/nl"
)

func msg(attrs ...*nl.RtAttr) []byte {
	b := (&nl.Genlmsg{Command: cmdGetDevice, Version: version}).Serialize()
	for _, a := range attrs {
		b = append(b, a.Serialize()...)
	}
	return b
}

func peers(eps ...netip.AddrPort) *nl.RtAttr {
	list := nl.NewRtAttr(devPeers|int(nl.NLA_F_NESTED), nil)
	for _, ep := range eps {
		p := list.AddRtAttr(int(nl.NLA_F_NESTED), nil)
		p.AddRtAttr(peerPublicKey, make([]byte, 32))
		if ep.IsValid() {
			p.AddRtAttr(peerEndpoint, encodeSockaddr(ep))
		}
	}
	return list
}

func TestParseCollectsPeersAcrossDumpMessages(t *testing.T) {
	a := netip.MustParseAddrPort("192.168.1.78:51820")
	b := netip.MustParseAddrPort("[2001:db8::1]:443")
	msgs := [][]byte{
		msg(nl.NewRtAttr(devIfname, nl.ZeroTerminated("wg0")), nl.NewRtAttr(devListenPort, nl.Uint16Attr(58575)), peers(a, netip.AddrPort{}, a)),
		msg(nl.NewRtAttr(devIfname, nl.ZeroTerminated("wg0")), peers(b)),
	}
	d, err := parse(msgs)
	if err != nil {
		t.Fatal(err)
	}
	if d.Port != 58575 || !slices.Equal(d.Peers, []netip.AddrPort{a, b}) {
		t.Fatalf("устройство %+v, want порт 58575 и peer [%v %v] без пустого адреса и повтора", d, a, b)
	}
}

func TestParseRejectsShortMessage(t *testing.T) {
	if _, err := parse([][]byte{{1, 2}}); err == nil {
		t.Fatal("короткое сообщение принято")
	}
}

func TestSockaddrRoundTripAndBadInput(t *testing.T) {
	for _, s := range []string{"10.0.0.1:1", "[fe80::1]:65535", "[::ffff:1.2.3.4]:7"} {
		ep := netip.MustParseAddrPort(s)
		got, ok := sockaddr(encodeSockaddr(ep))
		if !ok || got != ep {
			t.Errorf("%s: разобрано %v %v", s, got, ok)
		}
	}
	for _, b := range [][]byte{nil, {2}, {2, 0, 0, 1, 10}, {10, 0, 0, 1, 0, 0, 0, 0, 1}, {99, 0, 0, 0, 0, 0, 0, 0}} {
		if ep, ok := sockaddr(b); ok {
			t.Errorf("%v: разобрано %v, want отказ", b, ep)
		}
	}
}
