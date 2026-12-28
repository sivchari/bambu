package discovery

import (
	"net"
	"slices"
	"testing"
)

// Listen ignores what a join returns, so an interface named wrongly would leave
// discovery deaf to multicast without a word. Only the loopback interface is
// joined, so that nothing reaches the network.
func TestJoinInterface_Loopback(t *testing.T) {
	t.Parallel()

	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}

	i := slices.IndexFunc(interfaces, func(ifi net.Interface) bool {
		return ifi.Flags&net.FlagLoopback != 0 && ifi.Flags&net.FlagUp != 0
	})
	if i < 0 {
		t.Fatal("no loopback interface")
	}

	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = conn.Close() }()

	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}

	var joinErr error
	if err := raw.Control(func(fd uintptr) { joinErr = joinInterface(fd, interfaces[i]) }); err != nil {
		t.Fatal(err)
	}

	if joinErr != nil {
		t.Errorf("join %s: %v", interfaces[i].Name, joinErr)
	}
}
