//go:build !windows

package discovery_test

import "net"

// exclusive binds a port that no other socket can share, which is what a socket
// does by default here.
var exclusive net.ListenConfig
