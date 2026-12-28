// Package discovery finds the Bambu Lab printers that announce themselves on the
// local network.
package discovery

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/sivchari/bambu/internal/conn"
)

const (
	// maxDiscovered is the most printers one collection returns.
	maxDiscovered = 64
	// findTimeout is how long announcements are collected, unless the context
	// has a deadline.
	findTimeout = 10 * time.Second

	maxPacket = 4 << 10
	maxField  = 64
)

// The SSDP multicast group, 239.255.255.250.
var multicastGroup = [4]byte{239, 255, 255, 250}

// Announcement is what a printer says about itself on the network. It is not
// authenticated: a discovered address is only a hint, and the printer's identity
// is checked when connecting.
type Announcement struct {
	Serial string
	Host   string
	Name   string
	// ModelID is the model id, such as "N7".
	ModelID string
	// Connect is the mode the printer is in, "lan" or "cloud".
	Connect  string
	Bind     string
	Firmware string
	Signal   string
}

// parseAnnouncement reads one SSDP packet received from the address from. It
// reports false for anything that is not a Bambu printer's announcement: a
// NOTIFY with the header of a model, or of a notification type of Bambu Lab, and
// a serial number.
func parseAnnouncement(packet []byte, from string) (Announcement, bool) {
	request, headers, _ := strings.Cut(string(packet), "\n")
	if !strings.HasPrefix(request, "NOTIFY ") {
		return Announcement{}, false
	}

	var (
		a    Announcement
		kind string
	)

	for line := range strings.Lines(headers) {
		header, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}

		// Anyone on the network can send this: what could disturb a terminal is
		// dropped. Bidirectional controls reorder the text around them.
		value = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
				return -1
			}

			return r
		}, strings.TrimSpace(value))
		value = strings.ToValidUTF8(value[:min(len(value), maxField)], "")

		switch strings.ToLower(strings.TrimSpace(header)) {
		case "usn":
			a.Serial = value
		case "location":
			a.Host = value
		case "nt":
			kind = value
		case "devname.bambu.com":
			a.Name = value
		case "devmodel.bambu.com":
			a.ModelID = value
		case "devconnect.bambu.com":
			a.Connect = value
		case "devbind.bambu.com":
			a.Bind = value
		case "devversion.bambu.com":
			a.Firmware = value
		case "devsignal.bambu.com":
			a.Signal = value
		}
	}

	if net.ParseIP(a.Host) == nil {
		a.Host = from
	}

	known := a.ModelID != "" || strings.Contains(kind, "bambulab")
	if !known || len(a.Serial) < 8 || !conn.ValidSerial(a.Serial) {
		return Announcement{}, false
	}

	return a, true
}

// Listener receives the announcements printers send every few seconds.
type Listener struct {
	conns       []net.PacketConn
	unavailable []error
	mu          sync.Mutex // serializes Collect
}

// Listen starts listening on the UDP addresses, or without any on the ports 2021
// and 1990, sharing them with other programs that allow it. Where an address has
// no host, the SSDP multicast group is joined.
//
// Bambu Studio on macOS does not share: its port cannot be opened beside it
// (observed with 02.09 on 2026-12-27). Listen fails when no port can be opened;
// a port held by another program is then [ErrPortInUse].
func Listen(ctx context.Context, addresses ...string) (*Listener, error) {
	if len(addresses) == 0 {
		// Printers announce on the first port; some firmware uses the second.
		addresses = []string{":2021", ":1990"}
	}

	l := &Listener{}
	lc := net.ListenConfig{Control: reuseAddress}

	for _, address := range addresses {
		host, port, _ := net.SplitHostPort(address)

		socket, err := lc.ListenPacket(ctx, "udp4", address)
		if err != nil {
			if portInUse(err) {
				err = fmt.Errorf("%w: %s: %w", ErrPortInUse, port, err)
			} else {
				err = fmt.Errorf("bambu: listen on UDP %s: %w", port, err)
			}

			l.unavailable = append(l.unavailable, err)

			continue
		}

		if host == "" {
			joinGroup(socket)
		}

		l.conns = append(l.conns, socket)
	}

	if len(l.conns) == 0 {
		return nil, errors.Join(l.unavailable...)
	}

	return l, nil
}

// joinGroup subscribes to the SSDP multicast group on every interface that is up
// and does multicast. Printers also broadcast, so an interface that refuses is no
// loss.
func joinGroup(listening net.PacketConn) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return
	}

	socket, ok := listening.(syscall.Conn)
	if !ok {
		return
	}

	raw, err := socket.SyscallConn()
	if err != nil {
		return
	}

	for _, ifi := range interfaces {
		if ifi.Flags&net.FlagUp != 0 && ifi.Flags&net.FlagMulticast != 0 {
			_ = raw.Control(func(fd uintptr) { _ = joinInterface(fd, ifi) })
		}
	}
}

// Unavailable returns why some ports could not be opened.
func (l *Listener) Unavailable() []error { return slices.Clone(l.unavailable) }

// Close stops listening.
func (l *Listener) Close() error {
	var errs []error

	for _, c := range l.conns {
		if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// Collect receives announcements until ctx is done and returns the announced
// printers, at most 64, with the latest announcement of each. Without a
// deadline it collects for 10 seconds. Reaching the deadline is the normal end;
// a cancellation is returned as an error.
func (l *Listener) Collect(ctx context.Context) ([]Announcement, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, findTimeout)
		defer cancel()
	}

	for _, c := range l.conns {
		if err := c.SetReadDeadline(time.Time{}); err != nil {
			return nil, fmt.Errorf("bambu: discover: %w", err)
		}
	}

	stop := context.AfterFunc(ctx, func() {
		for _, c := range l.conns {
			_ = c.SetReadDeadline(time.Unix(1, 0))
		}
	})
	defer stop()

	var (
		mu    sync.Mutex
		found []Announcement
		wg    sync.WaitGroup
	)

	for _, c := range l.conns {
		wg.Go(func() {
			buf := make([]byte, maxPacket)

			for {
				n, addr, err := c.ReadFrom(buf)
				if err != nil {
					return
				}

				from := ""
				if udp, ok := addr.(*net.UDPAddr); ok {
					from = udp.IP.String()
				}

				a, ok := parseAnnouncement(buf[:n], from)
				if !ok {
					continue
				}

				mu.Lock()
				switch i := slices.IndexFunc(found, func(f Announcement) bool { return f.Serial == a.Serial }); {
				case i >= 0:
					found[i] = a
				case len(found) < maxDiscovered:
					found = append(found, a)
				}
				mu.Unlock()
			}
		})
	}

	wg.Wait()

	if err := ctx.Err(); errors.Is(err, context.Canceled) {
		return found, fmt.Errorf("bambu: discover: %w", err)
	}

	return found, nil
}

// Find returns the printers that announce themselves until ctx is done, or
// within 10 seconds without a deadline. When it found none and could not
// open a port, the error says why, and is [ErrPortInUse] for a port that
// another program holds: a printer may have been announcing there. Beside
// printers that were found such a port is not reported; use [Listen] to learn of
// it.
func Find(ctx context.Context) ([]Announcement, error) {
	return find(ctx)
}

// find listens on the addresses, collects once and stops.
func find(ctx context.Context, addresses ...string) ([]Announcement, error) {
	l, err := Listen(ctx, addresses...)
	if err != nil {
		return nil, err
	}

	found, err := l.Collect(ctx)
	if len(found) == 0 {
		err = errors.Join(append(l.Unavailable(), err)...)
	}

	return found, errors.Join(err, l.Close())
}
