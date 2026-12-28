// Package conn is what the connections to a printer share: how it is reached,
// the check of its certificate against the serial number, and how a connection
// that cannot be opened is reported.
package conn

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Errors that package bambu exports under the same names. They are here because
// this package returns them and cannot import that one.
var (
	ErrUnreachable     = errors.New("bambu: unreachable")
	ErrCertificate     = errors.New("bambu: printer certificate mismatch")
	ErrInvalidArgument = errors.New("bambu: invalid argument")
)

// Username is what every service of a printer logs in as.
const Username = "bblp"

// The TLS ports of a printer.
const (
	MQTTPort = 8883
	FTPSPort = 990
	// Port6000 serves camera pictures on some models and the internal storage on
	// others.
	Port6000 = 6000
	RTSPPort = 322
)

// maxWords limits what an error repeats of a sentence, in runes.
const maxWords = 300

// Printer is where a printer is and how its identity is checked: the fields of
// bambu.Printer with the same names.
type Printer struct {
	Host               string
	Serial             string
	RootCAs            *x509.CertPool
	InsecureSkipVerify bool
	DialContext        func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Validate checks that the printer can be used to build addresses and MQTT
// topics.
func (p *Printer) Validate() error {
	switch {
	case p.Host == "" || strings.ContainsAny(p.Host, "/@?# \t\r\n") || strings.Count(p.Host, ":") == 1:
		return fmt.Errorf("%w: host %q must be an address or host name without a port", ErrInvalidArgument, p.Host)
	case !ValidSerial(p.Serial):
		return fmt.Errorf("%w: serial %q must be letters and digits", ErrInvalidArgument, p.Serial)
	default:
		return nil
	}
}

// ValidSerial reports whether s has the shape of a serial number.
func ValidSerial(s string) bool {
	return s != "" && len(s) <= 32 && !slices.ContainsFunc([]rune(s), func(r rune) bool {
		return r >= unicode.MaxASCII || (!unicode.IsLetter(r) && !unicode.IsDigit(r))
	})
}

// ValidPath reports whether name is an absolute path on the printer that cannot
// leave its directory or end a command line early.
func ValidPath(name string) bool {
	return strings.HasPrefix(name, "/") && utf8.ValidString(name) && !strings.ContainsFunc(name, unicode.IsControl) &&
		!slices.Contains(strings.Split(name, "/"), "..")
}

// Dial opens a TCP connection to a port of the printer.
func (p *Printer) Dial(ctx context.Context, port int) (net.Conn, error) {
	dial := p.DialContext
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}

	return dial(ctx, "tcp", net.JoinHostPort(p.Host, strconv.Itoa(port)))
}

// handshake opens a TLS connection to a port of the printer.
func (p *Printer) handshake(ctx context.Context, port int, cfg *tls.Config) (*tls.Conn, error) {
	raw, err := p.Dial(ctx, port)
	if err != nil {
		return nil, err
	}

	conn := tls.Client(raw, cfg)
	if err := conn.HandshakeContext(ctx); err != nil {
		return nil, errors.Join(err, raw.Close())
	}

	return conn, nil
}

// DialError says why a connection to the printer could not be opened.
func DialError(err error) error {
	if errors.Is(err, ErrCertificate) {
		return err
	}

	return fmt.Errorf("%w: %w", ErrUnreachable, err)
}

// Quote returns the words of a printer or a program in quotes they cannot close,
// so that an error does not pass them off as its own.
func Quote(s string) string {
	if r := []rune(s); len(r) > maxWords {
		s = string(r[:maxWords]) + "..."
	}

	return strconv.Quote(s)
}
