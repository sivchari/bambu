// Package files reads, writes and removes the files of a Bambu Lab printer.
//
// [Dial] is for the USB stick or SD card, over implicit FTPS on port 990, and a
// [Client]. Prints started from those files need one in the printer:
// [bambu.Status.Storage] tells whether there is a usable one, and without it
// directory listings can be empty although the printer works.
//
// Some printers also serve the storage built into them, which needs neither.
// [DialInternal] connects to its file service on port 6000 and returns an
// [InternalClient]; [bambu.Status.InternalStorage] tells what the printer
// offers, and the client does not reach further than that.
//
// A missing file or directory is reported as [io/fs.ErrNotExist] and a bad path
// as [io/fs.ErrInvalid]; the other errors are this package's and those of
// package bambu.
package files

import (
	"errors"
	"fmt"
	"io/fs"
	"net/textproto"
	"time"

	"github.com/sivchari/bambu"
)

// idleTimeout is how long a session tolerates a silent printer. It also limits
// opening each of its connections. A transfer that keeps moving has no limit.
const idleTimeout = 30 * time.Second

// Info describes a file or directory on a printer.
type Info struct {
	// Path is absolute.
	Path string
	// Size is in bytes.
	Size int64
	// ModTime is zero when the printer gives none.
	ModTime time.Time
	// DateOnly is set when a listing gives the date of a file and no time of
	// day, as for an older file on a USB stick or SD card: ModTime is then the
	// start of that date and not when the file was written.
	DateOnly bool
	IsDir    bool
}

// pathError returns err as the failure of an operation on name, or nil.
func pathError(op, name string, err error) error {
	if err == nil {
		return nil
	}

	return &fs.PathError{Op: op, Path: name, Err: err}
}

// unanswered returns err, the failure of a change of the printer's files, as
// ErrNoReply when the change may have been made: left says that all of its
// request was sent, and the printer did not say what came of it.
func unanswered(left bool, err error) error {
	var (
		reply  *textproto.Error
		result *ResultError
	)

	// A size that does not match is a change that was not made as asked.
	if !left || err == nil || errors.As(err, &reply) || errors.As(err, &result) || errors.Is(err, ErrSizeMismatch) {
		return err
	}

	return fmt.Errorf("%w: %w", bambu.ErrNoReply, err)
}
