package bambu_test

// Port 6000 of a P2S sends its certificate without the intermediate authority
// that issued it, so the client takes that one from the MQTT port.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"sync"
	"testing"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
	"github.com/sivchari/bambu/camera"
	"github.com/sivchari/bambu/files"
	"github.com/sivchari/bambu/internal/testca"
)

const otherSerial = "22E8AJ000000002"

var allInternal = bambu.InternalStorage{FileService: true, Timelapses: true, Models: true, Printing: true}

// pki is a hierarchy like Bambu Lab's: a trusted root and the intermediate that
// issues the printers' certificates.
type pki struct{ root, device *testca.CA }

func newPKI() pki {
	root := testca.New()

	return pki{root: root, device: root.Intermediate("device CA")}
}

// sending returns cert with more certificates after it, as a port sends them.
func sending(cert tls.Certificate, more ...*x509.Certificate) tls.Certificate {
	chain := slices.Clone(cert.Certificate)
	for _, c := range more {
		chain = append(chain, c.Raw)
	}

	cert.Certificate = chain

	return cert
}

// withCertificates makes the ports of a fake printer present these.
func withCertificates(certs map[int]tls.Certificate) option {
	return func(f *bambutest.Printer) { f.Certificates = certs }
}

// trusting returns f as a printer whose certificates root signs, and a function
// that returns what was dialed.
func trusting(f *bambutest.Printer, root *x509.Certificate) (*bambu.Printer, func() []string) {
	p := f.Config()
	p.RootCAs = x509.NewCertPool()
	p.RootCAs.AddCert(root)

	var (
		mu     sync.Mutex
		dialed []string
	)

	dial := p.DialContext
	p.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, network+" "+addr)
		mu.Unlock()

		return dial(ctx, network, addr)
	}

	return p, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(dialed)
	}
}

// Whichever port sends its certificate alone, the MQTT port is asked once, also
// for a session with a second, resumed connection.
func TestDialFiles_IntermediateFromMQTTPort(t *testing.T) {
	t.Parallel()

	ca := newPKI()
	leaf := ca.device.Issue(serial)
	f := start(t, withCertificates(map[int]tls.Certificate{
		990:  leaf,
		8883: sending(leaf, ca.device.Certificate()),
	}))
	f.PutFile("/a", []byte("a"))
	p, dialed := trusting(f, ca.root.Certificate())

	c, err := files.Dial(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = c.Close() }()

	for range 2 {
		if _, err := c.Download(t.Context(), "/a", io.Discard); err != nil {
			t.Fatal(err)
		}
	}

	// The control connection, one lookup and two data connections.
	want := []string{
		"tcp printer.invalid:990", "tcp printer.invalid:8883",
		"tcp printer.invalid:50001", "tcp printer.invalid:50002",
	}
	if got := dialed(); !slices.Equal(got, want) {
		t.Errorf("dialed %q, want %q", got, want)
	}
}

func TestDialInternal_RejectsCertificate(t *testing.T) {
	t.Parallel()

	genuine, attacker := newPKI(), newPKI()
	leaf := genuine.device.Issue(serial)
	chain := sending(leaf, genuine.device.Certificate())
	forged := attacker.device.Issue(serial)
	direct := attacker.root.Issue(serial)

	for name, tt := range map[string]struct{ six, mqtt tls.Certificate }{
		"forged under the intermediate's name":           {forged, chain},
		"another authority on the MQTT port only":        {leaf, sending(forged, attacker.device.Certificate(), attacker.root.Certificate())},
		"a root from the MQTT port does not get trusted": {direct, sending(direct, attacker.root.Certificate())},
		"another printer's certificate":                  {genuine.device.Issue(otherSerial), chain},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := start(t, withCertificates(map[int]tls.Certificate{6000: tt.six, 8883: tt.mqtt}))
			p, _ := trusting(f, genuine.root.Certificate())

			if _, err := files.DialInternal(t.Context(), p, allInternal); !errors.Is(err, bambu.ErrCertificate) {
				t.Fatalf("err = %v, want ErrCertificate", err)
			}

			if creds, n := f.Credentials(), f.ReceivedBytes(); len(creds) != 0 || n != 0 {
				t.Errorf("sent credentials %q and %d bytes of application data", creds, n)
			}
		})
	}
}

// A printer whose every port presents a forged certificate gets nothing from any
// operation.
func TestOperations_ForgedCertificateSendsNothing(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for name, op := range map[string]struct {
		serial string
		run    func(context.Context, *bambu.Printer) error
	}{
		"status": {serial, func(ctx context.Context, p *bambu.Printer) error {
			_, err := bambu.Dial(ctx, p)

			return err
		}},
		"files": {serial, func(ctx context.Context, p *bambu.Printer) error {
			_, err := files.Dial(ctx, p)

			return err
		}},
		"internal storage": {serial, func(ctx context.Context, p *bambu.Printer) error {
			_, err := files.DialInternal(ctx, p, allInternal)

			return err
		}},
		"JPEG camera": {a1Serial, func(ctx context.Context, p *bambu.Printer) error {
			_, err := camera.Snapshot(ctx, p)

			return err
		}},
		"RTSPS camera": {serial, func(ctx context.Context, p *bambu.Printer) error {
			_, err := camera.Snapshot(ctx, p, camera.WithFFmpeg(self))

			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			genuine, attacker := newPKI(), newPKI()
			forged := attacker.device.Issue(op.serial)
			certs := map[int]tls.Certificate{990: forged, 6000: forged, 322: forged}
			certs[8883] = sending(forged, attacker.device.Certificate(), attacker.root.Certificate())

			f := start(t, withSerial(op.serial), withCertificates(certs))
			p, _ := trusting(f, genuine.root.Certificate())

			if err := op.run(t.Context(), p); !errors.Is(err, bambu.ErrCertificate) {
				t.Fatalf("err = %v, want ErrCertificate", err)
			}

			if creds, n := f.Credentials(), f.ReceivedBytes(); len(creds) != 0 || n != 0 {
				t.Errorf("sent credentials %q and %d bytes of application data", creds, n)
			}
		})
	}
}
