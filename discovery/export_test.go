package discovery

import (
	"net"
)

// MaxDiscovered is the limit that tests hold the package to.
const MaxDiscovered = maxDiscovered

// Addrs returns the addresses l listens on, for a test to send to.
func (l *Listener) Addrs() []net.Addr {
	addrs := make([]net.Addr, 0, len(l.conns))
	for _, c := range l.conns {
		addrs = append(addrs, c.LocalAddr())
	}

	return addrs
}

// FindOn is Find on addresses of a test, to stay off the ports and the network
// that printers use.
var FindOn = find

// ParseAnnouncement lets a test hand a packet to the parser of announcements.
var ParseAnnouncement = parseAnnouncement
