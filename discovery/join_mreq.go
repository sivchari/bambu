//go:build unix && !linux && !freebsd

package discovery

import (
	"errors"
	"net"
	"runtime"
	"syscall"
)

// joinInterface joins the multicast group on the interface. Without struct
// ip_mreqn an interface is named by an IPv4 address of it, so that one without
// any cannot be joined and of several with the same address only one is. Darwin
// takes 0.x.x.x for the interface of index x, as Windows does, and loses neither.
func joinInterface(fd uintptr, ifi net.Interface) error {
	var address [4]byte

	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		address = [4]byte{0, byte(ifi.Index >> 16), byte(ifi.Index >> 8), byte(ifi.Index)}
	} else {
		addresses, err := ifi.Addrs()
		if err != nil {
			return err
		}

		for _, a := range addresses {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				address = [4]byte(n.IP.To4())

				break
			}
		}

		// 0.0.0.0 would leave the choice of the interface to the system.
		if address == [4]byte{} {
			return errors.New("bambu: interface without an IPv4 address")
		}
	}

	return syscall.SetsockoptIPMreq(int(fd), syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP,
		&syscall.IPMreq{Multiaddr: multicastGroup, Interface: address})
}
