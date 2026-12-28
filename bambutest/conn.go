package bambutest

import (
	"bytes"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// conn is one end of a connection in memory. Unlike [net.Pipe] it buffers, so
// that neither end of a TLS handshake waits for the other to read, and unlike a
// socket it lets a testing/synctest bubble see who waits. A write never waits,
// and what is written to an end that was closed is lost.
type conn struct {
	in, out       *stream
	local, remote net.Addr
}

// stream is one direction of a connection.
type stream struct {
	mu sync.Mutex
	// changed is broadcast when what follows changes and when the deadline passes.
	changed sync.Cond
	data    bytes.Buffer
	// Each end closes its own side of the two.
	readClosed, writeClosed bool
	deadline                time.Time // of reads
	timer                   *time.Timer
}

// pipe returns the two ends of a connection to a port of the printer.
func pipe(port int) (client, server net.Conn) {
	up, down := &stream{}, &stream{}
	up.changed.L, down.changed.L = &up.mu, &down.mu

	here := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}
	there := &net.TCPAddr{IP: here.IP, Port: port}

	return conn{down, up, here, there}, conn{up, down, there, here}
}

func (c conn) Read(b []byte) (int, error) {
	s := c.in
	s.mu.Lock()
	defer s.mu.Unlock()

	for {
		switch {
		case s.readClosed:
			return 0, net.ErrClosed
		case !s.deadline.IsZero() && !time.Now().Before(s.deadline):
			return 0, os.ErrDeadlineExceeded
		case s.data.Len() > 0:
			return s.data.Read(b)
		case s.writeClosed:
			return 0, io.EOF
		}

		s.changed.Wait()
	}
}

func (c conn) Write(b []byte) (int, error) {
	s := c.out
	s.mu.Lock()
	defer s.mu.Unlock()

	switch {
	case s.writeClosed:
		return 0, net.ErrClosed
	case s.readClosed:
		return len(b), nil
	}

	s.changed.Broadcast()

	return s.data.Write(b)
}

func (c conn) Close() error {
	c.in.update(func(s *stream) { s.readClosed = true })
	c.out.update(func(s *stream) { s.writeClosed = true })

	return nil
}

// update changes s and wakes its reader.
func (s *stream) update(change func(*stream)) {
	s.mu.Lock()
	defer s.mu.Unlock()

	change(s)
	s.changed.Broadcast()
}

func (c conn) LocalAddr() net.Addr  { return c.local }
func (c conn) RemoteAddr() net.Addr { return c.remote }

func (c conn) SetDeadline(t time.Time) error { return c.SetReadDeadline(t) }

func (c conn) SetReadDeadline(t time.Time) error {
	c.in.update(func(s *stream) {
		if s.timer != nil {
			s.timer.Stop()
		}

		s.deadline = t
		if !t.IsZero() {
			s.timer = time.AfterFunc(time.Until(t), func() { s.update(func(*stream) {}) })
		}
	})

	return nil
}

// SetWriteDeadline does nothing: a write never waits.
func (c conn) SetWriteDeadline(time.Time) error { return nil }
