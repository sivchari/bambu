package discovery_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/sivchari/bambu/discovery"
)

func notify(serial, location, name string) string {
	return "NOTIFY * HTTP/1.1\r\nHOST: 239.255.255.250:1990\r\nServer: UPnP/1.0\r\n" +
		"Location: " + location + "\r\nNT: urn:bambulab-com:device:3dprinter:1\r\nUSN: " + serial + "\r\n" +
		"DevModel.bambu.com: N7\r\nDevName.bambu.com: " + name + "\r\nDevConnect.bambu.com: lan\r\n" +
		"DevBind.bambu.com: free\r\nDevVersion.bambu.com: 01.02.03.04\r\nDevSignal.bambu.com: -40\r\n\r\n"
}

// Anyone on the network can send an announcement.
func TestParseAnnouncement_Hostile(t *testing.T) {
	t.Parallel()

	const sn, sender = "22E8AJ000000001", "192.0.2.99"

	if got, ok := discovery.ParseAnnouncement([]byte(notify(sn, "http://evil.example/", "a\u202egnp.exe")), sender); !ok ||
		got.Host != sender || got.Name != "agnp.exe" {
		t.Errorf("%+v, accepted %v", got, ok)
	}

	if got, ok := discovery.ParseAnnouncement([]byte(notify("../../etc/passwd", "192.0.2.1", "x")), sender); ok {
		t.Errorf("accepted %+v", got)
	}
}

// anyPort is a port of the loopback interface that the system picks.
const anyPort = "127.0.0.1:0"

func listen(t *testing.T, addresses ...string) *discovery.Listener {
	t.Helper()

	l, err := discovery.Listen(t.Context(), addresses...)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	t.Cleanup(func() { _ = l.Close() })

	return l
}

func TestListener_CollectsFromBothPorts(t *testing.T) {
	t.Parallel()

	l := listen(t, anyPort, anyPort)

	// The datagrams wait in the socket buffers until Collect reads them.
	for i, addr := range l.Addrs() {
		c, err := net.Dial("udp4", addr.String())
		if err != nil {
			t.Fatal(err)
		}

		serial := []string{"SERIAL0000001", "SERIAL0000002"}[i]

		for range 2 {
			if _, err := c.Write([]byte(notify(serial, "192.0.2.1", "x"))); err != nil {
				t.Fatal(err)
			}
		}

		_ = c.Close()
	}

	// Collect drops what a loaded machine did not get to read in time.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	got, err := l.Collect(ctx)
	if err != nil {
		t.Fatal(err)
	}

	var serials []string
	for _, p := range got {
		serials = append(serials, p.Serial)
	}

	slices.Sort(serials)

	if !slices.Equal(serials, []string{"SERIAL0000001", "SERIAL0000002"}) {
		t.Fatalf("got %q", serials)
	}
}

func TestListener_Cancelled(t *testing.T) {
	l := listen(t, anyPort, anyPort)
	before := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := l.Collect(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines: want %d, have %d", before, runtime.NumGoroutine())
		}

		runtime.Gosched()
	}
}

// Anyone on the network can announce any number of printers.
func TestListener_Flood(t *testing.T) {
	t.Parallel()

	l := listen(t, anyPort)

	c, err := net.Dial("udp4", l.Addrs()[0].String())
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = c.Close() }()

	// Fewer than the socket buffer holds, more than are returned.
	for i := range 100 {
		if _, err := c.Write([]byte(notify(fmt.Sprintf("SERIAL%07d", i), "192.0.2.1", "x"))); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	if got, err := l.Collect(ctx); err != nil || len(got) == 0 || len(got) > discovery.MaxDiscovered {
		t.Fatalf("got %d, %v", len(got), err)
	}
}

// A port that another program holds is reported when nothing is found: an empty
// result alone would read as "no printer here".
func TestFind_PortHeldExclusively(t *testing.T) {
	t.Parallel()

	holder, err := exclusive.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = holder.Close() })

	udp, ok := holder.LocalAddr().(*net.UDPAddr)
	if !ok {
		t.Fatal("not UDP")
	}

	// Nothing has to happen before this runs out.
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()

	found, err := discovery.FindOn(ctx, udp.String(), anyPort)
	if len(found) != 0 || !errors.Is(err, discovery.ErrPortInUse) {
		t.Fatalf("found %+v, err = %v, want ErrPortInUse", found, err)
	}
}

// Bambu Studio listens on the same ports.
func TestListen_SharesPortWithOtherListeners(t *testing.T) {
	t.Parallel()

	first := listen(t, anyPort).Addrs()[0]

	if second := listen(t, first.String()); len(second.Addrs()) != 1 || len(second.Unavailable()) != 0 {
		t.Fatalf("second: %v %v", second.Addrs(), second.Unavailable())
	}
}
