package conn_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"testing"

	"github.com/sivchari/bambu/internal/conn"
	"github.com/sivchari/bambu/internal/testca"
)

func TestTrust_VerifiesResumedSessions(t *testing.T) {
	t.Parallel()

	const serial = "22E8AJ000000001"

	ca := testca.New()

	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{ca.Issue(serial)}, MinVersion: tls.VersionTLS12})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = l.Close() })

	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}

			// A byte after the handshake makes TLS 1.3 deliver its session ticket.
			_, _ = c.Write([]byte{'x'})
			_, _ = io.Copy(io.Discard, c)
			_ = c.Close()
		}
	}()

	cache := tls.NewLRUClientSessionCache(4)
	// There is no MQTT port to ask for intermediate certificates.
	noMQTT := func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no MQTT port") }

	dial := func(roots *x509.CertPool) (bool, error) {
		trust, err := (&conn.Printer{Serial: serial, RootCAs: roots, DialContext: noMQTT}).Trust()
		if err != nil {
			return false, err
		}

		cfg := trust.Config(context.Background(), conn.Port6000)
		cfg.ClientSessionCache = cache

		c, err := tls.Dial("tcp", l.Addr().String(), cfg)
		if err != nil {
			return false, err
		}

		defer func() { _ = c.Close() }()

		_, err = c.Read(make([]byte, 1))

		return c.ConnectionState().DidResume, err
	}

	if _, err := dial(ca.Pool()); err != nil {
		t.Fatal(err)
	}

	if resumed, err := dial(ca.Pool()); err != nil || !resumed {
		t.Fatalf("second connection: resumed=%v err=%v", resumed, err)
	}

	// A configuration that trusts nothing must still reject the resumed session.
	if _, err := dial(x509.NewCertPool()); !errors.Is(err, conn.ErrCertificate) {
		t.Fatalf("err = %v, want ErrCertificate", err)
	}
}
