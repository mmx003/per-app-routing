package wgdev

import (
	"errors"
	"net/netip"
	"slices"
	"testing"

	"github.com/vishvananda/netlink"

	"per-app-routing/internal/netnstest"
)

// TestReadKernelDevice: устройство WireGuard в своём netns, порт и peer задаются через generic netlink и читаются обратно.
func TestReadKernelDevice(t *testing.T) {
	if !netnstest.Run(t, "TestReadKernelDevice") {
		return
	}
	if _, err := netlink.GenlFamilyGet(family); err != nil {
		t.Skipf("семейства generic netlink %q нет (модуль wireguard не загружен): %v", family, err)
	}
	l := &netlink.Wireguard{LinkAttrs: netlink.LinkAttrs{Name: "wgt0"}}
	if err := netlink.LinkAdd(l); err != nil {
		t.Fatal(err)
	}
	a := netip.MustParseAddrPort("192.0.2.7:51820")
	b := netip.MustParseAddrPort("[2001:db8::7]:4500")
	var k1, k2 [32]byte
	k1[0], k2[0] = 1, 2
	if err := Set("wgt0", 40123, []Peer{{PublicKey: k1, Endpoint: b}, {PublicKey: k2, Endpoint: a}}); err != nil {
		t.Fatal(err)
	}
	d, err := Read("wgt0")
	if err != nil {
		t.Fatal(err)
	}
	if d.Port != 40123 || !slices.Equal(d.Peers, []netip.AddrPort{a, b}) {
		t.Fatalf("прочитано %+v, want порт 40123 и peer [%v %v]", d, a, b)
	}
	if err := netlink.LinkAdd(&netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "plain0"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Read("plain0"); !errors.Is(err, ErrNotWireGuard) {
		t.Fatalf("устройство не WireGuard: err = %v, want ErrNotWireGuard", err)
	}
	if _, err := Read("absent0"); err == nil || errors.Is(err, ErrNotWireGuard) {
		t.Fatalf("нет устройства: err = %v, want ошибка чтения, не ErrNotWireGuard (устройство, которое не прочиталось, не считается не-WireGuard)", err)
	}
}
