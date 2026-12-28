package bambu_test

import (
	"context"
	"net"
	"sync"
	"sync/atomic"

	"github.com/sivchari/bambu"
)

// stall makes the connections opened through it go quiet without closing, as
// those to a printer that lost its network do.
type stall struct {
	// silent makes reads swallow what arrives.
	silent atomic.Bool
	// stuck makes writes block until the connection is closed.
	stuck atomic.Bool
	// broken makes writes fail, which ends the connection.
	broken atomic.Bool
}

// wrap makes the connections of p subject to s.
func (s *stall) wrap(p *bambu.Printer) *bambu.Printer {
	dial := p.DialContext
	p.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}

		return &stallConn{Conn: conn, s: s, closed: make(chan struct{})}, nil
	}

	return p
}

type stallConn struct {
	net.Conn

	s      *stall
	once   sync.Once
	closed chan struct{}
}

func (c *stallConn) Read(b []byte) (int, error) {
	for {
		n, err := c.Conn.Read(b)
		if err != nil || !c.s.silent.Load() {
			return n, err
		}
	}
}

func (c *stallConn) Write(b []byte) (int, error) {
	if c.s.broken.Load() {
		return 0, net.ErrClosed
	}

	if c.s.stuck.Load() {
		<-c.closed

		return 0, net.ErrClosed
	}

	return c.Conn.Write(b)
}

func (c *stallConn) Close() error {
	c.once.Do(func() { close(c.closed) })

	return c.Conn.Close()
}
