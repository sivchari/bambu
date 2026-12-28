package files

import (
	"errors"
	"io/fs"
)

// Errors of this package beside those of package bambu. Test for them with
// errors.Is.
var (
	// ErrSizeMismatch reports a transfer that moved another number of bytes than
	// announced.
	ErrSizeMismatch = errors.New("bambu: size mismatch")
	// ErrChecksumMismatch reports a transfer whose content is not what the sender
	// announced.
	ErrChecksumMismatch = errors.New("bambu: checksum mismatch")
	// ErrStorageUnavailable reports that the printer cannot use the storage a
	// request of its file service names.
	ErrStorageUnavailable = errors.New("bambu: storage unavailable")
	// ErrProtocol reports an answer this package cannot read.
	ErrProtocol = errors.New("bambu: unreadable answer from the printer")
)

var (
	errNotFound    error = &fileError{"bambu: no such file or directory", fs.ErrNotExist}
	errInvalidPath error = &fileError{"bambu: invalid path", fs.ErrInvalid}
)

// fileError is an error of package io/fs under the text of this package.
type fileError struct {
	text string
	kind error
}

func (e *fileError) Error() string { return e.text }

func (e *fileError) Unwrap() error { return e.kind }
