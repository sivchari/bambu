package bambu_test

import (
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
)

// The test CA is none of Bambu Lab's, and a wrong access code is tried once.
func TestConnect_Refused(t *testing.T) {
	t.Parallel()

	f := start(t)

	p := f.Config()
	p.RootCAs = nil

	if _, err := bambu.Dial(t.Context(), p); !errors.Is(err, bambu.ErrCertificate) {
		t.Errorf("err = %v, want ErrCertificate", err)
	}

	p = f.Config()
	p.AccessCode = bambu.NewAccessCode("00000000")

	_, err := bambu.Dial(t.Context(), p)
	if !errors.Is(err, bambu.ErrAccessCode) || errors.Is(err, bambu.ErrUnreachable) || len(f.Credentials()) != 1 {
		t.Errorf("err = %v after %d logins, want ErrAccessCode after one", err, len(f.Credentials()))
	}
}

func TestConnect_HonorsContext(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := start(t)
		p := f.Config()
		// A printer that never answers the TLS handshake.
		p.DialContext = func(context.Context, string, string) (net.Conn, error) {
			near, peer := net.Pipe()

			go func() { _, _ = io.Copy(io.Discard, peer) }()

			return near, nil
		}

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		began := time.Now()

		if _, err := bambu.Dial(ctx, p); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != time.Second {
			t.Fatalf("silent handshake: %v after %v", err, time.Since(began))
		}

		f.Script(func(bambutest.Command) ([]bambutest.Report, bool) { return nil, true })

		ctx, cancel = context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		began = time.Now()

		if _, err := bambu.Dial(ctx, f.Config()); !errors.Is(err, bambu.ErrNoReply) || time.Since(began) != time.Second {
			t.Fatalf("no status: %v after %v", err, time.Since(began))
		}
	})
}

// Every connection is limited, even when the caller's context is not.
func TestDial_DialContextGetsADeadline(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		stop := errors.New("enough")

		var left time.Duration

		p := &bambu.Printer{Host: "192.0.2.1", Serial: serial, AccessCode: bambu.NewAccessCode("1")}
		p.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			if deadline, ok := ctx.Deadline(); ok {
				left = time.Until(deadline)
			}

			return nil, stop
		}

		if _, err := bambu.Dial(t.Context(), p); !errors.Is(err, stop) || left != 10*time.Second {
			t.Errorf("err = %v; the connection had %v, want 10s", err, left)
		}
	})
}

func TestClose_LeavesNoGoroutines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := start(t)
		before := runtime.NumGoroutine()

		c, err := bambu.Dial(t.Context(), f.Config())
		if err != nil {
			t.Fatal(err)
		}

		if err := errors.Join(c.Close(), c.Close()); err != nil {
			t.Fatal(err)
		}

		synctest.Wait()

		if n := runtime.NumGoroutine(); n > before {
			t.Errorf("goroutines: want %d, have %d", before, n)
		}
	})
}
