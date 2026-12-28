//go:build !unix && !windows

package discovery

import "net"

// joinInterface does nothing where multicast cannot be joined this way.
func joinInterface(uintptr, net.Interface) error { return nil }
