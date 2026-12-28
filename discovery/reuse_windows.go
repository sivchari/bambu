package discovery

import (
	"errors"
	"net"
	"syscall"
)

// WSAEADDRINUSE, which package syscall does not name.
const wsaeaddrinuse = syscall.Errno(10048)

// reuseAddress lets the port be shared with other programs that do the same.
func reuseAddress(_, _ string, c syscall.RawConn) error {
	var optErr error

	err := c.Control(func(fd uintptr) {
		optErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	})

	return errors.Join(err, optErr)
}

// portInUse reports whether err says that another program holds the port. The
// syscall.EADDRINUSE of Windows is not what a socket returns, and a port taken
// with SO_EXCLUSIVEADDRUSE is refused as access denied.
func portInUse(err error) bool {
	return errors.Is(err, wsaeaddrinuse) || errors.Is(err, syscall.WSAEACCES)
}

// joinInterface joins the multicast group on the interface. Winsock takes
// 0.x.x.x in place of an address for the interface of index x.
func joinInterface(fd uintptr, ifi net.Interface) error {
	index := [4]byte{0, byte(ifi.Index >> 16), byte(ifi.Index >> 8), byte(ifi.Index)}

	return syscall.SetsockoptIPMreq(syscall.Handle(fd), syscall.IPPROTO_IP, syscall.IP_ADD_MEMBERSHIP,
		&syscall.IPMreq{Multiaddr: multicastGroup, Interface: index})
}
