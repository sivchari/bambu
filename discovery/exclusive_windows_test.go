package discovery_test

import (
	"errors"
	"net"
	"syscall"
)

// SO_EXCLUSIVEADDRUSE, which winsock2.h defines as ~SO_REUSEADDR.
const soExclusiveAddrUse = ^syscall.SO_REUSEADDR

// exclusive binds a port that no other socket can share. Without the option
// Windows lets a socket with SO_REUSEADDR bind a port that is already bound.
var exclusive = net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
	var optErr error

	err := c.Control(func(fd uintptr) {
		optErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, soExclusiveAddrUse, 1)
	})

	return errors.Join(err, optErr)
}}
