package files

// The printer's files are served over implicit FTPS, and the printer only
// accepts a data connection that resumes the TLS session of the control
// connection.

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/internal/conn"
)

const (
	chunkSize   = 64 * 1024
	quitTimeout = 2 * time.Second

	// maxReply and maxListing bound what is gathered in memory from the printer:
	// one reply of the control connection and one directory listing.
	maxReply   = 64 << 10
	maxListing = 16 << 20

	// openFailed is in the reply that ends the listing of a directory the
	// printer's server (vsftpd) could not open. The reply code says success.
	openFailed = "failed to open directory"

	// finalReplyTimeout limits the reply that ends a completed transfer. A
	// printer may still be writing the file then: an A1 was reported to have
	// sent none after 60 s (https://github.com/maziggy/bambuddy/issues/3538), and
	// an H2D to take over 30 s (a comment in bambuddy's bambu_ftp.py).
	finalReplyTimeout = 2 * time.Minute
)

// Client is a logged in session with the files on the USB stick or SD card of one
// printer. Paths are
// absolute, with forward slashes. Operations run one at a time; Close may be
// called at any time. After a cancelled or broken operation the session is
// unusable and a new one is needed.
//
// An operation fails with an [*fs.PathError]. A missing file or directory
// satisfies errors.Is(err, fs.ErrNotExist) and a malformed path fs.ErrInvalid.
// A reply in which the printer refuses a command is a [*textproto.Error] in the
// chain. [Client.Remove] and [Client.Upload] also fail with [bambu.ErrNoReply]
// when the change may have been made and no answer says so.
type Client struct {
	printer conn.Printer
	code    bambu.AccessCode
	trust   *conn.Trust

	mu   sync.Mutex
	conn net.Conn
	text *textproto.Conn
	// replies is conn as text reads it. It ends a reply that goes on too long:
	// textproto gathers the lines of one without limit.
	replies *io.LimitedReader
	broken  bool

	closing closer
}

// Dial connects to the printer and logs in. The access code is sent only
// after the printer proved its serial number, unless p.InsecureSkipVerify is
// set. It gives up after 30 seconds without a connection, or sooner when ctx
// ends. The session tolerates a printer that is silent for as long; a transfer
// that keeps moving has no limit, and the printer may take 2 minutes to say that
// a completed one is done.
//
// It fails with [bambu.ErrInvalidArgument], [bambu.ErrCertificate],
// [bambu.ErrAccessCode] or [bambu.ErrUnreachable].
func Dial(ctx context.Context, p *bambu.Printer) (*Client, error) {
	link := conn.Printer{
		Host: p.Host, Serial: p.Serial, RootCAs: p.RootCAs,
		InsecureSkipVerify: p.InsecureSkipVerify, DialContext: p.DialContext,
	}
	if err := link.Validate(); err != nil {
		return nil, err
	}

	// The code becomes part of a command line.
	if p.AccessCode.IsZero() || strings.ContainsFunc(p.AccessCode.Reveal(), unicode.IsControl) {
		return nil, fmt.Errorf("%w: empty or malformed", bambu.ErrAccessCode)
	}

	trust, err := link.Trust()
	if err != nil {
		return nil, err
	}

	trust.KeepSessions()

	dialCtx, cancel := context.WithTimeout(ctx, idleTimeout)
	defer cancel()

	control, err := trust.Dial(dialCtx, conn.FTPSPort)
	if err != nil {
		return nil, conn.DialError(err)
	}

	replies := &io.LimitedReader{R: control}
	c := &Client{
		printer: link, code: p.AccessCode, trust: trust, conn: control, replies: replies,
		text: textproto.NewConn(struct {
			io.Reader
			io.WriteCloser
		}{replies, control}),
	}

	if err := c.run(ctx, func(context.Context) error { return c.login() }); err != nil {
		return nil, errors.Join(err, c.Close())
	}

	return c, nil
}

func (c *Client) login() error {
	if _, err := c.read(220, idleTimeout); err != nil {
		return err
	}

	if _, err := c.command(331, "USER "+conn.Username); err != nil {
		return err
	}

	if _, err := c.command(230, "PASS "+c.code.Reveal()); err != nil {
		var reply *textproto.Error
		if errors.As(err, &reply) && reply.Code == 530 {
			return bambu.ErrAccessCode
		}

		return err
	}

	for _, cmd := range []string{"PBSZ 0", "PROT P", "TYPE I"} {
		if _, err := c.command(200, cmd); err != nil {
			return err
		}
	}

	return nil
}

// Close ends the session. As with [net.Conn], it does not wait for a running
// operation, which is interrupted and fails with [bambu.ErrUnreachable]. A
// source or a destination of a transfer that blocks is not interrupted.
func (c *Client) Close() error {
	// Between operations only, and on a session that still works, there is a
	// goodbye to say.
	if c.mu.TryLock() {
		if !c.broken {
			c.broken = true
			// Saying goodbye is a courtesy; the connection is closed either way.
			_ = c.conn.SetDeadline(time.Now().Add(quitTimeout))
			if err := c.text.PrintfLine("QUIT"); err == nil {
				c.replies.N = maxReply
				_, _, _ = c.text.ReadResponse(221)
			}
		}

		c.mu.Unlock()
	}

	c.closing.close()

	if err := c.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("bambu: close: %w", err)
	}

	return nil
}

// ReadDir returns the entries of a directory, ordered by name. A directory that
// cannot be opened does not exist as far as the reply tells; a server may report
// an empty one that way too.
//
// Modification times have the printer's clock and no time zone; they are read
// as UTC, which is right where [bambu.Model.ListTimesUTC] is set. Some have no
// time of day, see [Info.DateOnly].
func (c *Client) ReadDir(ctx context.Context, name string) ([]Info, error) {
	files, err := c.list(ctx, name)
	if err != nil {
		return nil, pathError("readdir", name, err)
	}

	return files, nil
}

// Stat describes one file or directory. Its modification time is read as in
// [Client.ReadDir].
func (c *Client) Stat(ctx context.Context, name string) (Info, error) {
	switch {
	case !conn.ValidPath(name):
		return Info{}, pathError("stat", name, fmt.Errorf("%w: %q", errInvalidPath, name))
	case strings.HasSuffix(name, "/"):
		return Info{}, pathError("stat", name, fmt.Errorf("%w: %q names a directory", errInvalidPath, name))
	}

	files, err := c.list(ctx, path.Dir(name))
	if err != nil {
		return Info{}, pathError("stat", name, err)
	}

	base := path.Base(name)

	i := slices.IndexFunc(files, func(f Info) bool { return path.Base(f.Path) == base })
	if i < 0 {
		return Info{}, pathError("stat", name, fmt.Errorf("%w: %q", errNotFound, name))
	}

	return files[i], nil
}

// Remove deletes a file.
func (c *Client) Remove(ctx context.Context, name string) error {
	switch {
	case !conn.ValidPath(name):
		return pathError("remove", name, fmt.Errorf("%w: %q", errInvalidPath, name))
	case strings.HasSuffix(name, "/"):
		return pathError("remove", name, fmt.Errorf("%w: %q names a directory", errInvalidPath, name))
	}

	var left bool

	err := c.run(ctx, func(context.Context) error {
		left = true
		_, err := c.command(250, "DELE "+name)

		return err
	})

	return pathError("remove", name, unanswered(left, err))
}

// Upload stores size bytes read from r as name, replacing an existing file, and
// returns what a print of it names. It verifies the size the printer then
// reports, failing with [ErrSizeMismatch]. A failed upload can leave a partial
// file behind. To follow the progress, wrap r.
func (c *Client) Upload(ctx context.Context, name string, r io.Reader, size int64) (bambu.PrintFile, error) {
	switch {
	case !conn.ValidPath(name):
		return bambu.PrintFile{}, pathError("upload", name, fmt.Errorf("%w: %q", errInvalidPath, name))
	case strings.HasSuffix(name, "/"):
		return bambu.PrintFile{}, pathError("upload", name, fmt.Errorf("%w: %q names a directory", errInvalidPath, name))
	}

	var left bool

	err := c.run(ctx, func(ctx context.Context) error { return c.store(ctx, name, r, size, &left) })
	if err != nil {
		return bambu.PrintFile{}, pathError("upload", name, unanswered(left, err))
	}

	return bambu.ExternalPrintFile(name), nil
}

// store is the upload within a session held through run. It sets left once all
// size bytes are sent, from when on the printer may have the whole file.
func (c *Client) store(ctx context.Context, name string, r io.Reader, size int64, left *bool) error {
	var sent int64

	err := c.transfer(ctx, "STOR "+name, func(data net.Conn) error {
		buf := make([]byte, chunkSize)
		// An empty file is complete with the command that was already sent.
		*left = size == 0

		for {
			n, readErr := r.Read(buf)
			if n > 0 {
				if err := data.SetDeadline(time.Now().Add(idleTimeout)); err != nil {
					return fmt.Errorf("%w: set deadline: %w", bambu.ErrUnreachable, err)
				}

				if _, err := data.Write(buf[:n]); err != nil {
					return fmt.Errorf("%w: send: %w", bambu.ErrUnreachable, err)
				}

				sent += int64(n)
				*left = sent >= size
			}

			switch {
			case errors.Is(readErr, io.EOF):
				return nil
			case readErr != nil:
				return fmt.Errorf("read source: %w", readErr)
			case ctx.Err() != nil:
				return fmt.Errorf("send: %w", ctx.Err())
			}
		}
	})
	if err != nil {
		return err
	}

	if sent != size {
		return fmt.Errorf("%w: announced %d bytes, source had %d", ErrSizeMismatch, size, sent)
	}

	stored, err := c.size(name)
	if err != nil {
		return err
	}

	if stored != size {
		return fmt.Errorf("%w: sent %d bytes, printer has %d", ErrSizeMismatch, size, stored)
	}

	return nil
}

// Download writes the file's content to w and returns the number of bytes. It
// fails with [ErrSizeMismatch] when the content is shorter or longer than
// the printer said; no more than that is written to w. On failure w may have
// received part of the content.
func (c *Client) Download(ctx context.Context, name string, w io.Writer) (int64, error) {
	switch {
	case !conn.ValidPath(name):
		return 0, pathError("download", name, fmt.Errorf("%w: %q", errInvalidPath, name))
	case strings.HasSuffix(name, "/"):
		return 0, pathError("download", name, fmt.Errorf("%w: %q names a directory", errInvalidPath, name))
	}

	var received int64

	err := c.run(ctx, func(ctx context.Context) error {
		size, err := c.size(name)
		if err != nil {
			return err
		}

		if err := c.transfer(ctx, "RETR "+name, func(data net.Conn) error {
			received, err = c.receive(data, w, size)

			return err
		}); err != nil {
			return err
		}

		if received != size {
			return fmt.Errorf("%w: printer announced %d bytes and sent %d", ErrSizeMismatch, size, received)
		}

		return nil
	})

	return received, pathError("download", name, err)
}

// run serializes an operation and ties the connection to its context, which ends
// with ctx or with Close.
func (c *Client) run(ctx context.Context, op func(context.Context) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.closing.run(ctx, c.conn, &c.broken, func(ctx context.Context) error {
		err := op(ctx)
		// A reply that refuses a command ends it cleanly.
		if errors.Is(err, bambu.ErrUnreachable) {
			c.broken = true
		}

		return err
	})
}

// read reads one reply within limit and checks its code.
func (c *Client) read(want int, limit time.Duration) (string, error) {
	if err := c.conn.SetDeadline(time.Now().Add(limit)); err != nil {
		return "", fmt.Errorf("%w: %w", bambu.ErrUnreachable, err)
	}

	c.replies.N = maxReply

	code, message, err := c.text.ReadResponse(0)
	if err != nil {
		return "", fmt.Errorf("%w: %w", bambu.ErrUnreachable, err)
	}

	// A wanted code below 10 accepts its whole class.
	if code != want && code/100 != want {
		reply := fmt.Errorf("bambu: printer replied %w", &textproto.Error{Code: code, Msg: conn.Quote(message)})
		if code == 550 {
			return "", fmt.Errorf("%w: %w", errNotFound, reply)
		}

		return "", reply
	}

	return message, nil
}

func (c *Client) command(want int, line string) (string, error) {
	if err := c.conn.SetDeadline(time.Now().Add(idleTimeout)); err != nil {
		return "", fmt.Errorf("%w: %w", bambu.ErrUnreachable, err)
	}

	if err := c.text.PrintfLine("%s", line); err != nil {
		return "", fmt.Errorf("%w: %w", bambu.ErrUnreachable, err)
	}

	return c.read(want, idleTimeout)
}

// transfer runs a command that uses a data connection. use moves the bytes.
func (c *Client) transfer(ctx context.Context, line string, use func(data net.Conn) error) error {
	message, err := c.command(227, "PASV")
	if err != nil {
		return err
	}

	port, err := passivePort(message)
	if err != nil {
		return err
	}

	dialCtx, cancelDial := context.WithTimeout(ctx, idleTimeout)
	defer cancelDial()

	// The address in the reply is ignored: it is the printer's configured host.
	raw, err := c.printer.Dial(dialCtx, port)
	if err != nil {
		return fmt.Errorf("%w: data connection: %w", bambu.ErrUnreachable, err)
	}

	defer func() { _ = raw.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()

	// The printer starts its TLS handshake only after the transfer command.
	if _, err := c.command(1, line); err != nil {
		return err
	}

	handshakeCtx, cancel := context.WithTimeout(ctx, idleTimeout)
	defer cancel()

	data := tls.Client(raw, c.trust.Config(handshakeCtx, port))
	if err := data.HandshakeContext(handshakeCtx); err != nil {
		return fmt.Errorf("%w: data connection TLS: %w", bambu.ErrUnreachable, err)
	}

	useErr := use(data)
	closeErr := data.Close()

	// The final reply also follows a failed transfer and must be consumed; there
	// is nothing then that the printer could still be writing.
	limit := finalReplyTimeout
	if useErr != nil {
		limit = idleTimeout
	}

	final, replyErr := c.read(2, limit)

	switch {
	case useErr != nil:
		// The session may be out of step, so it is not used again.
		c.broken = true

		return errors.Join(fmt.Errorf("bambu: transfer: %w", useErr), replyErr)
	case replyErr != nil:
		return replyErr
	case strings.Contains(final, openFailed):
		return fmt.Errorf("%w: bambu: printer replied %w", errNotFound, &textproto.Error{Code: 226, Msg: conn.Quote(final)})
	case closeErr != nil:
		return fmt.Errorf("%w: finish transfer: %w", bambu.ErrUnreachable, closeErr)
	default:
		return nil
	}
}

func passivePort(message string) (int, error) {
	_, rest, ok := strings.Cut(message, "(")
	inside, _, ok2 := strings.Cut(rest, ")")
	parts := strings.Split(inside, ",")

	if ok && ok2 && len(parts) == 6 {
		high, err1 := strconv.ParseUint(strings.TrimSpace(parts[4]), 10, 8)
		low, err2 := strconv.ParseUint(strings.TrimSpace(parts[5]), 10, 8)

		if err1 == nil && err2 == nil {
			return int(high<<8 | low), nil
		}
	}

	return 0, fmt.Errorf("%w: unreadable passive reply %q", bambu.ErrUnreachable, message)
}

// list returns the entries of dir.
func (c *Client) list(ctx context.Context, dir string) ([]Info, error) {
	if !conn.ValidPath(dir) {
		return nil, fmt.Errorf("%w: %q", errInvalidPath, dir)
	}

	var files []Info

	err := c.run(ctx, func(ctx context.Context) error {
		var err error

		files, err = c.listOnce(ctx, dir, dir)
		if err != nil || len(files) > 0 || strings.HasSuffix(dir, "/") {
			return err
		}

		// The P2S answers the listing of a missing directory with success and no
		// entries, and tells that it cannot open it only when the path ends in a
		// slash. Other servers may not take the slash, so it is not sent first.
		confirmed, err := c.listOnce(ctx, dir+"/", dir)

		var reply *textproto.Error

		switch {
		case err == nil:
			files = confirmed
		case !errors.Is(err, errNotFound) && errors.As(err, &reply) && reply.Code >= 500:
			// The slash was refused for good, so the first answer stands.
			return nil
		}

		return err
	})
	if err != nil {
		return nil, err
	}

	return files, nil
}

// listOnce sends one LIST command for target, which names the directory dir.
// The caller holds the session, through run.
func (c *Client) listOnce(ctx context.Context, target, dir string) ([]Info, error) {
	var listing strings.Builder

	err := c.transfer(ctx, "LIST "+target, func(data net.Conn) error {
		_, err := c.receive(data, &listing, maxListing)

		return err
	})
	if err != nil {
		return nil, err
	}

	return parseList(dir, listing.String(), time.Now())
}

func (c *Client) size(name string) (int64, error) {
	message, err := c.command(213, "SIZE "+name)
	if err != nil {
		return 0, err
	}

	n, err := strconv.ParseInt(strings.TrimSpace(message), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bambu: unreadable size %q: %w", message, err)
	}

	return n, nil
}

// receive copies a data connection to w until the printer closes it, failing
// with [ErrSizeMismatch] rather than write more than limit bytes.
func (c *Client) receive(data net.Conn, w io.Writer, limit int64) (int64, error) {
	var total int64

	buf := make([]byte, chunkSize)

	for {
		if err := data.SetDeadline(time.Now().Add(idleTimeout)); err != nil {
			return total, fmt.Errorf("%w: set deadline: %w", bambu.ErrUnreachable, err)
		}

		n, readErr := data.Read(buf)
		if int64(n) > limit-total {
			return total, fmt.Errorf("%w: the printer sends more than %d bytes", ErrSizeMismatch, limit)
		}

		if n > 0 {
			written, err := w.Write(buf[:n])
			total += int64(written)

			if err != nil {
				return total, fmt.Errorf("write: %w", err)
			}
		}

		switch {
		// Some FTP servers close without a TLS goodbye. Truncation is still
		// noticed by the final reply and the size check.
		case errors.Is(readErr, io.EOF), errors.Is(readErr, io.ErrUnexpectedEOF):
			return total, nil
		case readErr != nil:
			return total, fmt.Errorf("%w: receive: %w", bambu.ErrUnreachable, readErr)
		}
	}
}

// parseList reads the Unix style listing that the printer gave of dir and orders
// it by name.
func parseList(dir, listing string, now time.Time) ([]Info, error) {
	var files []Info

	for line := range strings.Lines(listing) {
		line = strings.TrimRight(line, "\r\n")
		if line == "" || strings.HasPrefix(line, "total ") {
			continue
		}

		// Eight fields precede the name, which may contain spaces.
		var fields [8]string

		rest := line
		for i := range fields {
			fields[i], rest, _ = strings.Cut(strings.TrimLeft(rest, " "), " ")
		}

		// One space separates the name; further ones are part of it.
		name := rest

		size, err := strconv.ParseInt(fields[4], 10, 64)
		// No file name has a slash; a caller joining one with a directory of its
		// own would leave that directory.
		if err != nil || name == "" || strings.Contains(name, "/") {
			return nil, fmt.Errorf("bambu: unreadable listing line %q", line)
		}

		if name == "." || name == ".." {
			continue
		}

		files = append(files, Info{
			Path:     path.Join(dir, name),
			Size:     size,
			ModTime:  listTime(fields[5], fields[6], fields[7], now),
			DateOnly: !strings.Contains(fields[7], ":"),
			IsDir:    strings.HasPrefix(fields[0], "d"),
		})
	}

	slices.SortFunc(files, func(a, b Info) int { return strings.Compare(a.Path, b.Path) })

	return files, nil
}

// listTime reads "Jan 02 15:04", which means within the last year, or
// "Jan 02 2006". It returns the zero time for anything else.
func listTime(month, day, clock string, now time.Time) time.Time {
	if !strings.Contains(clock, ":") {
		t, err := time.Parse("Jan 2 2006", month+" "+day+" "+clock)
		if err != nil {
			return time.Time{}
		}

		return t
	}

	parse := func(year int) time.Time {
		t, err := time.Parse("Jan 2 15:04 2006", month+" "+day+" "+clock+" "+strconv.Itoa(year))
		if err != nil {
			return time.Time{}
		}

		return t
	}

	t := parse(now.Year())
	if t.After(now.Add(24 * time.Hour)) {
		return parse(now.Year() - 1)
	}

	return t
}
