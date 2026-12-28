package bambu

import (
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"
)

// The limits on how long this package waits for a printer.
const (
	// statusTimeout limits the wait for a status report, in Refresh without a
	// deadline and always in Dial.
	statusTimeout = 15 * time.Second
	// connectTimeout limits how long Dial takes to connect and log in.
	connectTimeout = 10 * time.Second
	// replyTimeout limits a command, its sending and the wait for its reply,
	// unless the context has a deadline.
	replyTimeout = 10 * time.Second
	// settleDelay is how long a status request waits for a full report after a
	// partial one arrived.
	settleDelay = 3 * time.Second
)

// Printer describes one printer and how to reach it. Host, Serial and AccessCode
// are required; the zero values of the other fields give the normal behaviour.
//
// The functions that take a Printer copy what they need, so it may be changed or
// reused afterwards.
type Printer struct {
	// Host is the printer's address or host name, without a port.
	Host string
	// Serial is the serial number, as shown on the printer. It is also what the
	// printer's certificate must name.
	Serial string
	// AccessCode is the LAN access code shown on the printer's screen.
	AccessCode AccessCode
	// Model is a model id such as "N7" or a product name such as "P2S". Empty
	// derives the model from the serial number; an unrecognized value makes the
	// printer read-only instead of being replaced by a guess.
	Model string
	// RootCAs are the authorities that may sign the printer's certificate. Nil
	// means the Bambu Lab authorities bundled with this package.
	RootCAs *x509.CertPool
	// InsecureSkipVerify accepts any certificate. The access code then goes to
	// whoever answers at Host.
	InsecureSkipVerify bool
	// DialContext opens the TCP connections to the printer, on which this
	// package then speaks TLS. Nil means a [net.Dialer].
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
}

// withDefault limits ctx to d, unless it has a deadline of its own.
func withDefault(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}

	return context.WithTimeout(ctx, d)
}

const redacted = "[redacted]"

// AccessCode holds the LAN access code of a printer, which must not be printed,
// logged or serialized. Only [AccessCode.Reveal] returns it. The zero value is
// no code.
type AccessCode struct {
	// A pointer, not a string: fmt prints the unexported fields of an enclosing
	// struct without calling methods, and it then shows an address instead of
	// the code.
	value *string
}

// NewAccessCode returns the access code with this value.
func NewAccessCode(value string) AccessCode {
	return AccessCode{value: &value}
}

// Reveal returns the access code.
func (c AccessCode) Reveal() string {
	if c.value == nil {
		return ""
	}

	return *c.value
}

// IsZero reports whether the access code is empty.
func (c AccessCode) IsZero() bool { return c.Reveal() == "" }

// String returns a placeholder.
func (c AccessCode) String() string { return redacted }

// GoString returns a placeholder.
func (c AccessCode) GoString() string { return redacted }

// Format writes a placeholder for every verb.
func (c AccessCode) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted) }

// MarshalText encodes a placeholder, also in JSON.
func (c AccessCode) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// LogValue returns a placeholder for slog.
func (c AccessCode) LogValue() slog.Value { return slog.StringValue(redacted) }
