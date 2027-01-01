package main

import (
	"net"
	"net/netip"
	"testing"

	"golang.org/x/sys/windows"
)

func TestImageTunnelRoute(t *testing.T) {
	// Wintun declares IF_TYPE_PROP_VIRTUAL and NdisMediumIP. A similar
	// display name on a physical interface must not affect the decision.
	virtual := windows.MibIfRow2{InterfaceIndex: 8, OperStatus: windows.IfOperStatusUp, Type: 53, MediaType: 19}
	if !isImageTunnel(&virtual) {
		t.Fatal("missing virtual adapter")
	}
	for _, bad := range []windows.MibIfRow2{
		{InterfaceIndex: 8, OperStatus: windows.IfOperStatusUp, Type: 6},
		{InterfaceIndex: 8, OperStatus: windows.IfOperStatusDown, Type: 53},
		{InterfaceIndex: 8, OperStatus: windows.IfOperStatusUp, Type: 53, InterfaceAndOperStatusFlags: 1},
	} {
		if isImageTunnel(&bad) {
			t.Fatal("accepted an inactive or physical adapter")
		}
	}
	for _, tc := range []struct {
		addr string
		ok   bool
	}{
		{"198.18.0.1/30", true}, {"198.18.0.1/16", false}, {"198.18.0.4/30", false},
		{"127.0.0.1/32", false}, {"192.168.0.1/30", false}, {"fe80::1/64", false},
	} {
		ip, subnet, err := net.ParseCIDR(tc.addr)
		if err != nil {
			t.Fatal(err)
		}
		subnet.IP = ip
		d := boundImageTunnel(netip.MustParseAddr("198.18.0.4"), 8, []net.Addr{subnet})
		if (d != nil) != tc.ok || d != nil && (d.Control == nil || d.LocalAddr.String() != "198.18.0.1:0") {
			t.Fatal(tc.addr)
		}
	}
}

func TestImageTunnelSocketBinding(t *testing.T) {
	// Test Winsock's interface pinning on a real Windows socket, without
	// dialing the Internet, installing a driver or changing the routing table.
	server, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	var index uint32
	if err := windows.GetBestInterfaceEx(&windows.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}, &index); err != nil {
		t.Fatal(err)
	}
	d := tunnelSocket(index, netip.MustParseAddr("127.0.0.1"))
	c, err := d.Dial("tcp4", server.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}
