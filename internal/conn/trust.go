package conn

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// bambuCA holds the authorities Bambu Studio ships as resources/cert/printer.cer:
// BBL CA, and BBL CA2 RSA and ECC, each self-signed and signed by BBL CA.
//
//go:embed bambu_ca.pem
var bambuCA []byte

// probeTimeout limits the extra handshake with the MQTT port, so that a port
// that does not answer is reported as such while the connection that waits for
// its certificates is still open.
const probeTimeout = 5 * time.Second

// certificates returns the Bambu Lab CA certificates that printers are verified
// against when Printer.RootCAs is nil.
func certificates() []*x509.Certificate {
	var certs []*x509.Certificate

	for rest := bambuCA; ; {
		var block *pem.Block

		block, rest = pem.Decode(rest)
		if block == nil {
			return certs
		}

		cert, err := x509.ParseCertificate(block.Bytes)
		if err == nil {
			certs = append(certs, cert)
		}
	}
}

// Trust verifies the TLS connections of one session with a printer.
//
// Not every port sends the intermediate authority between the printer's
// certificate and the trusted ones: port 6000 of a P2S sends its certificate
// alone, while the MQTT port sends both. What is missing is then taken from the
// MQTT port of the same printer. It is only ever a link in a chain that has to
// end at a trusted authority, so it does not matter who answers there.
type Trust struct {
	printer Printer
	// base is cloned for every handshake.
	base *tls.Config
	// roots is nil when nothing is verified.
	roots *x509.CertPool

	mu sync.Mutex
	// intermediates are what the MQTT port sent, kept once they led a
	// certificate to a root: a resumed session is verified again.
	intermediates []*x509.Certificate
}

// Trust returns what verifies the connections to the printer. A handshake fails
// with ErrCertificate, before any application data, unless the common name of
// the certificate is the serial number and the certificate chains to a trusted
// authority; the standard host name check does not apply. The check also runs on
// resumed sessions.
func (p *Printer) Trust() (*Trust, error) {
	if p.Serial == "" && !p.InsecureSkipVerify {
		return nil, fmt.Errorf("%w: no serial number to compare with", ErrCertificate)
	}

	t := &Trust{
		printer: *p,
		base: &tls.Config{
			ServerName: p.Serial,
			MinVersion: tls.VersionTLS12,
			// Verification happens in VerifyConnection, against the serial number.
			InsecureSkipVerify: true,
		},
	}

	if p.InsecureSkipVerify {
		return t, nil
	}

	t.roots = p.RootCAs
	if t.roots == nil {
		t.roots = x509.NewCertPool()
		for _, c := range certificates() {
			t.roots.AddCert(c)
		}
	}

	return t, nil
}

// KeepSessions lets later handshakes resume the TLS session of an earlier one.
// Call it before the first handshake.
func (t *Trust) KeepSessions() {
	t.base.ClientSessionCache = tls.NewLRUClientSessionCache(4)
}

// Config returns the configuration for one handshake with a port of the printer.
// ctx bounds what verifying the certificate takes.
func (t *Trust) Config(ctx context.Context, port int) *tls.Config {
	cfg := t.base.Clone()
	if t.roots != nil {
		cfg.VerifyConnection = func(state tls.ConnectionState) error {
			return t.certificateError(ctx, port, state.PeerCertificates)
		}
	}

	return cfg
}

// Dial opens a connection to a port of the printer on which the printer has
// proved its identity, as far as its configuration asks for it.
func (t *Trust) Dial(ctx context.Context, port int) (*tls.Conn, error) {
	return t.printer.handshake(ctx, port, t.Config(ctx, port))
}

// certificateError returns why the certificates a port of the printer sent are
// not the printer's, nil when they are. It asks the MQTT port for the
// intermediate authorities when the issuer is not among them.
func (t *Trust) certificateError(ctx context.Context, port int, sent []*x509.Certificate) error {
	if len(sent) == 0 {
		return fmt.Errorf("%w: no certificate", ErrCertificate)
	}

	// The name is checked first, so that nothing is looked up for another device
	// and it is reported as that whether or not its chain is complete. It is
	// repeated only when it looks like a serial number, because nothing vouches
	// for it.
	switch cn := sent[0].Subject.CommonName; {
	case cn == t.printer.Serial:
	case !ValidSerial(cn):
		return fmt.Errorf("%w: certificate does not name the serial number %q", ErrCertificate, t.printer.Serial)
	default:
		return fmt.Errorf("%w: certificate is for %q, not %q", ErrCertificate, cn, t.printer.Serial)
	}

	t.mu.Lock()
	known := t.intermediates
	t.mu.Unlock()

	err := t.chain(sent, known)
	if err == nil {
		return nil
	}

	sentIssuer := slices.ContainsFunc(sent, func(c *x509.Certificate) bool {
		return bytes.Equal(c.RawSubject, sent[0].RawIssuer)
	})

	var unknown x509.UnknownAuthorityError
	if !errors.As(err, &unknown) || port == MQTTPort || sentIssuer {
		return fmt.Errorf("%w: %w", ErrCertificate, err)
	}

	more, probeErr := t.probe(ctx)

	switch {
	case probeErr != nil:
		return fmt.Errorf("%w: %w: port %d did not send the issuer, and port %d could not be asked for it: %w",
			ErrCertificate, err, port, MQTTPort, probeErr)
	case len(more) == 0:
		return fmt.Errorf("%w: %w: neither port %d nor port %d sends the issuer", ErrCertificate, err, port, MQTTPort)
	}

	if err := t.chain(sent, more); err != nil {
		return fmt.Errorf("%w: with the intermediate certificates of port %d: %w", ErrCertificate, MQTTPort, err)
	}

	t.mu.Lock()
	t.intermediates = more
	t.mu.Unlock()

	return nil
}

// chain verifies that the first certificate of sent leads to a root, through the
// rest of sent, the roots and more.
func (t *Trust) chain(sent, more []*x509.Certificate) error {
	// A printer may send only its leaf, so trusted authorities also serve as
	// intermediates.
	intermediates := t.roots.Clone()
	for _, c := range slices.Concat(sent[1:], more) {
		intermediates.AddCert(c)
	}

	_, err := sent[0].Verify(x509.VerifyOptions{
		Roots:         t.roots,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})
	if err != nil {
		return fmt.Errorf("verify chain: %w", err)
	}

	return nil
}

// probe returns the certificates the MQTT port sends after its own. Nothing but
// the TLS handshake goes there, and nothing it sends is trusted by itself.
func (t *Trust) probe(ctx context.Context) ([]*x509.Certificate, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	cfg := t.base.Clone()
	// The sessions of other ports are kept under the same name.
	cfg.ClientSessionCache = nil

	conn, err := t.printer.handshake(ctx, MQTTPort, cfg)
	if err != nil {
		return nil, err
	}

	// The certificates arrived; how the connection ends does not matter.
	defer func() { _ = conn.Close() }()

	sent := conn.ConnectionState().PeerCertificates

	return sent[min(1, len(sent)):], nil
}
