//go:build darwin || freebsd || netbsd || openbsd || dragonfly || (linux && !386 && !amd64 && !arm)

package discovery

import "syscall"

const soReusePort = syscall.SO_REUSEPORT
