package mqtt

import (
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// The tests do not run in parallel, so that noneLeft sees one test at a time.

// pipe is an end of a net.Pipe that reports its own closing as a TCP connection
// does, which paho tells apart from a lost connection.
type pipe struct{ net.Conn }

func (p pipe) Read(b []byte) (int, error)  { return asTCP(p.Conn.Read(b)) }
func (p pipe) Write(b []byte) (int, error) { return asTCP(p.Conn.Write(b)) }

func asTCP(n int, err error) (int, error) {
	if errors.Is(err, io.ErrClosedPipe) {
		err = net.ErrClosed
	}

	return n, err
}

// openPipe returns a connected client and the server's end of its connection,
// which reads nothing more by itself.
func openPipe(t *testing.T, handle func([]byte)) (*Client, net.Conn) {
	near, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })

	go func() {
		_, _ = peer.Read(make([]byte, 128))      // CONNECT, sent in one write
		_, _ = peer.Write([]byte{0x20, 2, 0, 0}) // CONNACK
	}()

	c, err := Connect(t.Context(), pipe{near}, "id", "u", "p", handle)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}

	return c, peer
}

// noneLeft fails the test when a goroutine of paho, or one inside it, is left.
func noneLeft(t *testing.T) {
	synctest.Wait()

	buf := make([]byte, 1<<20)
	if stacks := string(buf[:runtime.Stack(buf, true)]); strings.Contains(stacks, "paho.mqtt.golang") {
		t.Errorf("left behind:\n%s", stacks)
	}
}

func TestConnect_NoAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		near, peer := net.Pipe()
		defer func() { _ = peer.Close() }()

		go func() { _, _ = peer.Read(make([]byte, 128)) }()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		if _, err := Connect(ctx, pipe{near}, "id", "u", "p", nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v", err)
		}

		// A CONNECT that is not even taken ends without a deadline too.
		deaf, _ := net.Pipe()

		start := time.Now()

		if _, err := Connect(t.Context(), deaf, "id", "u", "p", nil); err == nil || time.Since(start) != writeTimeout {
			t.Errorf("err = %v after %v", err, time.Since(start))
		}

		noneLeft(t)
	})
}

func TestClient_RefusedSubscription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		got := make(chan string, 1)
		c, peer := openPipe(t, func(b []byte) { got <- string(b) })

		go func() {
			sent := make([]byte, 128)
			_, _ = peer.Read(sent) // SUBSCRIBE, its identifier in bytes 2 and 3
			// A message ahead of the answer to the subscription is delivered too.
			_, _ = peer.Write([]byte{0x30, 4, 0, 1, 'a', 'x'})
			_, _ = peer.Write([]byte{0x90, 3, sent[2], sent[3], subscriptionFailed})
			_, _ = io.Copy(io.Discard, peer)
		}()

		if err := c.Subscribe(t.Context(), "a"); !errors.Is(err, errSubscription) {
			t.Errorf("err = %v", err)
		}

		if message := <-got; message != "x" {
			t.Errorf("delivered %q", message)
		}

		c.Close()
		noneLeft(t)
	})
}

// A peer that takes nothing holds neither a caller nor Close.
func TestClient_StalledPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := openPipe(t, nil)

		// paho takes two messages off the callers' hands and holds the third
		// caller; the fourth waits for that one.
		for _, qos := range []byte{0, 1, 0, 1} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)

			if err := c.Publish(ctx, "a", []byte("x"), qos); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v", err)
			}

			cancel()
		}

		var wg sync.WaitGroup

		for range 3 {
			wg.Go(func() {
				if err := c.Publish(t.Context(), "a", []byte("x"), 1); !errors.Is(err, ErrClosed) {
					t.Errorf("publishing while closed: %v", err)
				}
			})
		}

		synctest.Wait()

		start := time.Now()

		wg.Go(c.Close)
		wg.Go(c.Close)
		wg.Wait()

		if after := time.Since(start); after != disconnectWait {
			t.Errorf("Close took %v", after)
		}

		noneLeft(t)
	})
}
