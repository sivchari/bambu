package files

import (
	"context"
	"fmt"
	"io"
	"sync"

	"github.com/sivchari/bambu"
)

// closer lets the Close of a session end the operation that runs in it, which
// holds the lock of the session. Its zero value is open.
type closer struct {
	mu     sync.Mutex
	closed bool
	// cancel ends the context of the running operation; nil without one.
	cancel context.CancelFunc
}

// run runs an operation of the session on conn, which it closes when ctx ends or
// the session is closed. Either of the two leaves *broken set, and an operation
// does not run once it is. The caller holds the lock of the session.
func (c *closer) run(ctx context.Context, conn io.Closer, broken *bool, op func(context.Context) error) error {
	opCtx, cancel := context.WithCancel(ctx)

	// close ends the operation through cancel.
	c.mu.Lock()
	c.cancel = cancel
	open := !c.closed
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()

		c.cancel = nil

		cancel()
	}()

	if !open || *broken {
		return fmt.Errorf("%w: session is closed", bambu.ErrUnreachable)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("bambu: %w", err)
	}

	stop := context.AfterFunc(opCtx, func() { _ = conn.Close() })

	err := op(opCtx)
	interrupted := !stop()

	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()

	switch {
	case closed:
		*broken = true

		if err != nil {
			// err is only quoted: it may hold the error of a context that the
			// caller did not cancel.
			return fmt.Errorf("%w: session closed during the operation: %s", bambu.ErrUnreachable, err.Error())
		}

		return nil
	case interrupted:
		*broken = true

		return fmt.Errorf("bambu: interrupted: %w", context.Cause(ctx))
	}

	return err
}

func (c *closer) close() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.closed = true

	if c.cancel != nil {
		c.cancel()
	}
}
