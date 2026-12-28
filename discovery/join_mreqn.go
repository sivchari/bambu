//go:build linux || freebsd

package discovery

import (
	"net"
	"syscall"
)

// joinInterface joins the multicast group on the interface, named by its index.
func joinInterface(fd uintptr, ifi net.Interface) error {
	return syscall.SetsockoptIPMreqn(int(fd), syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP,
		&syscall.IPMreqn{Multiaddr: multicastGroup, Ifindex: int32(ifi.Index)})
}
