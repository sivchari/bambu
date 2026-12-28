//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package discovery

import (
	"errors"
	"syscall"
)

// reuseAddress lets the port be shared with other programs that do the same.
func reuseAddress(_, _ string, c syscall.RawConn) error {
	var optErr error

	err := c.Control(func(fd uintptr) {
		optErr = errors.Join(
			syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1),
			syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, soReusePort, 1),
		)
	})

	return errors.Join(err, optErr)
}

// portInUse reports whether err says that another program holds the port.
func portInUse(err error) bool { return errors.Is(err, syscall.EADDRINUSE) }
