package files_test

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
	"github.com/sivchari/bambu/files"
)

// silencedConn swallows what arrives while silent is set.
type silencedConn struct {
	net.Conn

	silent *atomic.Bool
}

func (c silencedConn) Read(b []byte) (int, error) {
	for {
		n, err := c.Conn.Read(b)
		if err != nil || !c.silent.Load() {
			return n, err
		}
	}
}

// Close ends an operation that waits for the printer. A change that may have
// been made is reported as ErrNoReply.
func TestClient_CloseInterrupts(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		// data puts the silence on the data connection instead of all of them.
		data bool
		// reached is the command after which the operation hangs.
		reached string
		op      func(context.Context, *files.Client) error
		unknown bool
	}{
		{"download waiting for data", true, "RETR /a", func(ctx context.Context, c *files.Client) error {
			_, err := c.Download(ctx, "/a", io.Discard)

			return err
		}, false},
		{"removal that may have happened", false, "DELE /a", func(ctx context.Context, c *files.Client) error {
			return c.Remove(ctx, "/a")
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				f := start(t)
				f.PutFile("/a", make([]byte, 1000))

				var silent atomic.Bool

				p := f.Config()
				direct := p.DialContext
				// The connections of quiet go silent without closing, as those to a
				// printer that lost its network do.
				quiet := func(ctx context.Context, network, addr string) (net.Conn, error) {
					c, err := direct(ctx, network, addr)
					if err != nil {
						return nil, err
					}

					return silencedConn{Conn: c, silent: &silent}, nil
				}

				p.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
					if _, port, err := net.SplitHostPort(addr); tt.data && err == nil && port == strconv.Itoa(990) {
						return direct(ctx, network, addr)
					}

					return quiet(ctx, network, addr)
				}

				c, err := files.Dial(t.Context(), p)
				if err != nil {
					t.Fatal(err)
				}

				silent.Store(true)

				result := make(chan error, 1)

				go func() { result <- tt.op(t.Context(), c) }()

				// The operation now waits for what does not arrive.
				synctest.Wait()

				reached := func(line string) bool { return strings.HasPrefix(line, tt.reached) }
				if !slices.ContainsFunc(f.FTPCommands(), reached) {
					t.Fatalf("no %s in %q", tt.reached, f.FTPCommands())
				}

				began := time.Now()

				if err := c.Close(); err != nil {
					t.Errorf("Close: %v", err)
				}

				// Without Close, only the idle limit would end the wait.
				err = <-result
				if !errors.Is(err, bambu.ErrUnreachable) || errors.Is(err, bambu.ErrNoReply) != tt.unknown || time.Since(began) != 0 {
					t.Errorf("err = %v after %v, want unknown outcome reported: %t", err, time.Since(began), tt.unknown)
				}
			})
		})
	}
}

func TestInternalClient_CloseInterrupts(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := start(t)
		reached := make(chan struct{})
		f.ScriptInternal(func(r bambutest.InternalRequest) (bambutest.InternalAnswer, bool) {
			if _, ok := r.Req["file_md5"]; !ok {
				return bambutest.InternalAnswer{}, false
			}

			close(reached)

			return bambutest.InternalAnswer{}, true
		})

		c := dialInternal(t, f)
		result := make(chan error, 1)

		go func() {
			_, err := c.Upload(t.Context(), "a.3mf", strings.NewReader("x"), 1)
			result <- err
		}()

		<-reached

		began := time.Now()

		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}

		// The printer may have the whole file.
		if err := <-result; !errors.Is(err, bambu.ErrNoReply) || time.Since(began) != 0 {
			t.Errorf("err = %v after %v, want ErrNoReply at once", err, time.Since(began))
		}
	})
}
