//go:build !darwin && !linux && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package discovery

import (
	"errors"
	"syscall"
)

// reuseAddress does nothing where ports cannot be shared this way.
func reuseAddress(_, _ string, _ syscall.RawConn) error { return nil }

// portInUse reports whether err says that another program holds the port.
func portInUse(err error) bool { return errors.Is(err, syscall.EADDRINUSE) }
