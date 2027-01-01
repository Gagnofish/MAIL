package main

import (
	"math/bits"
	"net"
	"net/netip"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func init() { imageTunnel = windowsImageTunnel }

// Do not infer a tunnel from the DNS range or the user-editable adapter
// name. Verify the active Windows route and the layer-3 virtual interface.
func isImageTunnel(row *windows.MibIfRow2) bool {
	const (
		ifTypePropVirtual = 53
		ndisMediumIP      = 19
		hardwareInterface = 1
	)
	return row.InterfaceIndex != 0 && row.OperStatus == windows.IfOperStatusUp &&
		row.InterfaceAndOperStatusFlags&hardwareInterface == 0 &&
		(row.Type == ifTypePropVirtual || row.Type == windows.IF_TYPE_TUNNEL || row.MediaType == ndisMediumIP)
}

func windowsImageTunnel(ip netip.Addr) *net.Dialer {
	if !benchmarkNet.Contains(ip) {
		return nil
	}
	var index uint32
	if windows.GetBestInterfaceEx(&windows.SockaddrInet4{Addr: ip.As4(), Port: 443}, &index) != nil || index == 0 {
		return nil
	}
	row := windows.MibIfRow2{InterfaceIndex: index}
	if windows.GetIfEntry2Ex(windows.MibIfEntryNormal, &row) != nil || !isImageTunnel(&row) {
		return nil
	}
	nic, err := net.InterfaceByIndex(int(index))
	if err != nil {
		return nil
	}
	addrs, err := nic.Addrs()
	if err != nil {
		return nil
	}
	return boundImageTunnel(ip, index, addrs)
}

func boundImageTunnel(ip netip.Addr, index uint32, addrs []net.Addr) *net.Dialer {
	for _, a := range addrs {
		prefix, err := netip.ParsePrefix(a.String())
		if err != nil || !prefix.Addr().Is4() || !benchmarkNet.Contains(prefix.Addr()) ||
			prefix.Addr() == ip || prefix.Bits() < 30 || prefix.Contains(ip) {
			continue
		}
		// The proxy owns a small control subnet in the synthetic pool.
		// Bind both address and outgoing interface, so a route change or
		// stopped tunnel cannot silently fall back to Ethernet or Wi-Fi.
		return tunnelSocket(index, prefix.Addr())
	}
	return nil
}

func tunnelSocket(index uint32, bind netip.Addr) *net.Dialer {
	return &net.Dialer{
		Timeout:   4 * time.Second,
		LocalAddr: &net.TCPAddr{IP: bind.AsSlice()},
		Control: func(_, _ string, c syscall.RawConn) error {
			const ipUnicastIF = 31 // Winsock expects network byte order.
			var optionErr error
			if err := c.Control(func(fd uintptr) {
				optionErr = windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IP, ipUnicastIF, int(bits.ReverseBytes32(index)))
			}); err != nil {
				return err
			}
			return optionErr
		},
	}
}
