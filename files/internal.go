package files

// The storage built into a printer is served by a file service on TLS port
// 6000, the port on which other models send their camera pictures.

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/internal/conn"
	"github.com/sivchari/bambu/internal/tunnel"
)

const (
	// listStorage is the storage label Bambu Studio lists the internal storage
	// by; uploads use tunnel.UploadStorage. Others reported that a label does not
	// mean the same on every model, so no others are tried.
	listStorage = "internal"

	// Result codes of the file service that need their own treatment.
	resultOK          = 0
	resultContinue    = 1
	resultBadRequest  = 2
	resultNoFile      = 10
	resultCheckFailed = 15
	resultNoStorage   = 17
	resultAPIVersion  = 18
	resultFileExists  = 19

	// maxSkipped limits the frames read past before an answer: notifications,
	// late replies of earlier requests and replies that carry nothing.
	maxSkipped = 64
	// maxChunk limits the upload piece size the printer may ask for, in KiB.
	maxChunk = 4096
	// uploadWaits is how many idle timeouts the printer may take to check and
	// store an upload after the last piece.
	uploadWaits = 4
)

// loginField is the room for the user name and for the access code in the login
// payload.
const loginField = 8

// resultNames are the names Bambu Studio gives the result codes.
var resultNames = map[int]string{
	2: "bad request", 3: "pipe error", 4: "cancelled", 5: "busy", 6: "timed out",
	10: "no such file", 11: "invalid file name", 12: "file size error", 13: "cannot open the file",
	14: "read or write error", 15: "file check failed", 16: "wrong file type", 17: "storage unavailable",
	18: "API version not supported", 19: "file exists", 20: "not enough space", 21: "cannot create the file",
	22: "cannot write the file", 23: "MD5 mismatch", 24: "cannot rename the file", 25: "send error",
}

// ResultError is a result code with which the file service of the internal
// storage ended a request.
type ResultError struct {
	Code int
	// Err is what the code means: [bambu.ErrRejected], [bambu.ErrUnsupported],
	// [ErrStorageUnavailable] or a form of [fs.ErrNotExist].
	Err error
}

// Error names the code.
func (e *ResultError) Error() string {
	name := resultNames[e.Code]
	if name == "" {
		name = "unknown code"
	}

	return fmt.Sprintf("%v (the printer answered %d, %s)", e.Err, e.Code, name)
}

// Unwrap returns the meaning of the code.
func (e *ResultError) Unwrap() error { return e.Err }

// resultError returns the failure that the result code of command cmd means.
func resultError(cmd, code int) *ResultError {
	err := bambu.ErrRejected

	switch {
	case code == resultNoFile, cmd == tunnel.CmdDownload && code == resultCheckFailed:
		err = errNotFound
	case code == resultNoStorage:
		err = ErrStorageUnavailable
	// A download answers "bad request" for a path the firmware does not serve.
	case code == resultAPIVersion, cmd == tunnel.CmdDownload && code == resultBadRequest:
		err = bambu.ErrUnsupported
	}

	return &ResultError{Code: code, Err: err}
}

// internalTrees are the directories below which a P2S keeps the files of each
// list. A printer may use others, so what it has listed counts as well.
var internalTrees = map[bambu.FileKind]string{
	bambu.FileTimelapse: "/userdata/media/timelapse/",
	bambu.FileModel:     "/userdata/model/",
}

// InternalClient is a logged in session with the storage built into one printer.
// Files are addressed by the path [InternalClient.List] returns. Operations run
// one at a time; Close may be called at any time.
//
// An operation fails with an [*fs.PathError]. A missing file satisfies
// errors.Is(err, fs.ErrNotExist), and a result code of the printer is a
// [*ResultError] in the chain. [InternalClient.Upload] also fails with
// [bambu.ErrNoReply] when the file may have been stored and no answer says so.
// After any other failure the session is unusable and a new one is needed. Some
// printers restart their network service after several sessions within a minute,
// so keep one for several operations.
type InternalClient struct {
	storage bambu.InternalStorage
	code    bambu.AccessCode
	conn    net.Conn

	mu sync.Mutex
	// frames counts the frames sent and sequence the requests.
	frames   uint32
	sequence uint32
	broken   bool
	// listed holds the paths the printer has listed in this session.
	listed sync.Map

	closing closer
}

// DialInternal connects to the file service of the printer and logs in. s is
// what the printer's status reports, [bambu.Status.InternalStorage]; without
// s.FileService, and on the models that serve camera pictures on the same port,
// nothing is dialed and it fails with [bambu.ErrUnsupported].
//
// The access code is sent only after the printer proved its serial number,
// unless p.InsecureSkipVerify is set. It gives up after 30 seconds, or sooner
// when ctx ends. The session tolerates a printer that is silent for as long; a
// transfer that keeps moving has no limit.
//
// It further fails with [bambu.ErrInvalidArgument], [bambu.ErrCertificate],
// [bambu.ErrAccessCode], [bambu.ErrRejected], [ErrProtocol] or
// [bambu.ErrUnreachable]. A wrong access code is not told apart: the printer
// rejects the login, [bambu.ErrRejected], as it is also reported to do with the
// liveview of LAN mode off, or hangs up.
// [bambu.ErrAccessCode] is only for a code that cannot be sent.
func DialInternal(ctx context.Context, p *bambu.Printer, s bambu.InternalStorage) (*InternalClient, error) {
	link := conn.Printer{
		Host: p.Host, Serial: p.Serial, RootCAs: p.RootCAs,
		InsecureSkipVerify: p.InsecureSkipVerify, DialContext: p.DialContext,
	}
	if err := link.Validate(); err != nil {
		return nil, err
	}

	if bambu.ModelOf(p).Camera == bambu.CameraJPEG {
		return nil, fmt.Errorf("%w: this model has no file service for internal storage", bambu.ErrUnsupported)
	}

	if !s.FileService {
		return nil, fmt.Errorf("%w: the printer reports no file service for internal storage", bambu.ErrUnsupported)
	}

	if p.AccessCode.IsZero() || len(p.AccessCode.Reveal()) > loginField {
		return nil, fmt.Errorf("%w: empty or longer than %d bytes", bambu.ErrAccessCode, loginField)
	}

	trust, err := link.Trust()
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, idleTimeout)
	defer cancel()

	service, err := trust.Dial(ctx, conn.Port6000)
	if err != nil {
		return nil, conn.DialError(err)
	}

	// The frame counter starts at a random number. Read never fails.
	var frames [4]byte
	_, _ = rand.Read(frames[:])

	c := &InternalClient{
		storage: s, code: p.AccessCode, conn: service, frames: binary.LittleEndian.Uint32(frames[:]) >> 1,
	}

	if err := c.run(ctx, func(context.Context) error { return c.login() }); err != nil {
		return nil, errors.Join(err, c.Close())
	}

	return c, nil
}

// login sends the access code and sets up the message channel.
func (c *InternalClient) login() error {
	login := make([]byte, 2*loginField)
	copy(login, conn.Username)
	copy(login[loginField:], c.code.Reveal())

	if err := c.send(tunnel.MagicLogin, login); err != nil {
		return err
	}

	magic, _, err := c.receive(idleTimeout)
	if err != nil {
		return fmt.Errorf("login to the file service, which a wrong access code may end: %w", err)
	}

	// Only the low three bytes of a magic say what a frame of the printer is.
	switch magic & tunnel.MagicChannel {
	case tunnel.MagicLoginReply & tunnel.MagicChannel:
	// The same frame is reported for liveview off and for a login of another
	// protocol, so it does not prove the access code wrong
	// (https://github.com/ClusterM/open-bamboo-networking/blob/09823e9/research/06.04-port-6000.md).
	case tunnel.MagicReject & tunnel.MagicChannel:
		return fmt.Errorf("login to the file service, check the access code: %w: "+
			"the printer rejected the session with the file service", bambu.ErrRejected)
	default:
		return fmt.Errorf("login to the file service, check the access code: %w: frame magic %#08x, want %#08x",
			ErrProtocol, magic, tunnel.MagicLoginReply)
	}

	type setup struct {
		AV    int    `json:"t_av"`
		Mtype int    `json:"mtype"`
		Peer  int    `json:"peer_t"`
		ID    string `json:"pid"`
		// Version is the version of Bambu Studio's library that printers have
		// been seen to accept.
		Version string `json:"ver"`
	}

	// Read never fails.
	var id [4]byte
	_, _ = rand.Read(id[:])

	payload, err := tunnel.Marshal(struct {
		Sequence int   `json:"sequence"`
		Mtype    int   `json:"mtype"`
		Req      setup `json:"req"`
	}{Mtype: tunnel.TypeSetup, Req: setup{
		AV: 1, Mtype: tunnel.TypeControl, Peer: 3, ID: hex.EncodeToString(id[:]), Version: "02.03.00.00",
	}})
	if err != nil {
		return fmt.Errorf("bambu: %w", err)
	}

	if err := c.send(tunnel.MagicControl, payload); err != nil {
		return err
	}

	magic, payload, err = c.receive(idleTimeout)
	if err != nil {
		return fmt.Errorf("setting up the file service: %w", err)
	}

	switch magic & tunnel.MagicChannel {
	case tunnel.MagicReply & tunnel.MagicChannel:
	case tunnel.MagicReject & tunnel.MagicChannel:
		return fmt.Errorf("%w: the printer rejected the session with the file service", bambu.ErrRejected)
	default:
		return fmt.Errorf("%w: frame magic %#08x, want %#08x", ErrProtocol, magic, tunnel.MagicReply)
	}

	reply, _, err := tunnel.ParseReply(payload)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrProtocol, err)
	}

	if reply.Result == nil || *reply.Result != resultOK {
		return fmt.Errorf("%w: the printer did not set up the file service: %.200q", bambu.ErrRejected, payload)
	}

	return nil
}

// Close ends the session. As with [net.Conn], it does not wait for a running
// operation, which is interrupted and fails with [bambu.ErrUnreachable]. A
// source or a destination of a transfer that blocks is not interrupted.
func (c *InternalClient) Close() error {
	c.closing.close()

	if err := c.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("bambu: close: %w", err)
	}

	return nil
}

// List returns the files of one kind, ordered by path. It fails with
// [bambu.ErrUnsupported] for a kind the printer does not offer, see
// [bambu.InternalStorage.Kinds], and with [ErrStorageUnavailable].
//
// A path is the one by which the printer knows the file, and ModTime the
// instant it reports in Unix seconds, in UTC, unlike a time of a [Client].
func (c *InternalClient) List(ctx context.Context, kind bambu.FileKind) ([]Info, error) {
	var (
		files []Info
		err   error
	)

	switch {
	case kind != bambu.FileTimelapse && kind != bambu.FileModel:
		err = fmt.Errorf("%w: unknown kind of file %q", bambu.ErrInvalidArgument, kind)
	case !slices.Contains(c.storage.Kinds(), kind):
		err = fmt.Errorf("%w: the printer does not offer its internal %s files", bambu.ErrUnsupported, kind)
	default:
		err = c.run(ctx, func(context.Context) error {
			files, err = c.list(kind)

			return err
		})
	}

	if err != nil {
		return nil, pathError("list", string(kind), err)
	}

	return files, nil
}

// Stat describes one file, found by listing what the printer offers. The result
// is that of [InternalClient.List].
func (c *InternalClient) Stat(ctx context.Context, name string) (Info, error) {
	kinds := c.storage.Kinds()

	switch {
	case !conn.ValidPath(name):
		return Info{}, pathError("stat", name, fmt.Errorf("%w: %q", errInvalidPath, name))
	case strings.HasSuffix(name, "/"):
		return Info{}, pathError("stat", name, fmt.Errorf("%w: %q names a directory", errInvalidPath, name))
	case len(kinds) == 0:
		return Info{}, pathError("stat", name, fmt.Errorf("%w: the printer offers no list of its internal files", bambu.ErrUnsupported))
	}

	var found *Info

	err := c.run(ctx, func(context.Context) error {
		for _, kind := range kinds {
			files, err := c.list(kind)
			if err != nil {
				return err
			}

			if i := slices.IndexFunc(files, func(f Info) bool { return f.Path == name }); i >= 0 {
				found = &files[i]

				break
			}
		}

		return nil
	})

	// Not finding a file leaves the session usable, unlike a failed listing.
	if err == nil && found == nil {
		err = fmt.Errorf("%w: %q", errNotFound, name)
	}

	if err != nil {
		return Info{}, pathError("stat", name, err)
	}

	return *found, nil
}

// Download writes the file's content to w and returns the number of bytes. It
// fails with [ErrSizeMismatch] or [ErrChecksumMismatch] when the
// content is not what the printer announced, and with [bambu.ErrUnsupported]
// for a file the printer does not let be read. On failure w may have received
// part of the content.
//
// Like [InternalClient.List], it asks only for what the printer offers: a file
// that List or [InternalClient.Stat] has returned in this session, or one where
// an offered list keeps its files. For any other it fails with
// [bambu.ErrUnsupported] and sends nothing.
func (c *InternalClient) Download(ctx context.Context, name string, w io.Writer) (int64, error) {
	_, listed := c.listed.Load(name)
	offered := listed || slices.ContainsFunc(c.storage.Kinds(), func(kind bambu.FileKind) bool {
		return strings.HasPrefix(name, internalTrees[kind])
	})

	switch {
	case !conn.ValidPath(name):
		return 0, pathError("download", name, fmt.Errorf("%w: %q", errInvalidPath, name))
	case strings.HasSuffix(name, "/"):
		return 0, pathError("download", name, fmt.Errorf("%w: %q names a directory", errInvalidPath, name))
	case !offered:
		return 0, pathError("download", name,
			fmt.Errorf("%w: %q is not among the internal files the printer offers", bambu.ErrUnsupported, name))
	}

	var received int64

	err := c.run(ctx, func(context.Context) error {
		var err error

		received, err = c.download(name, w)

		return err
	})

	return received, pathError("download", name, err)
}

// Upload stores size bytes read from r as name, a file name without a
// directory, replacing a file of that name, and returns what a print of it
// names. The printer checks the MD5 of what it received. It fails with
// [bambu.ErrUnsupported] unless the printer can print from its internal
// storage, and with [ErrSizeMismatch] when r does not hold size bytes.
//
// The printer keeps only a few uploaded files and silently deletes the oldest to
// make room; eight on an H2C and an H2D, not measured on other models. Upload
// right before the file is needed.
func (c *InternalClient) Upload(ctx context.Context, name string, r io.Reader, size int64) (bambu.PrintFile, error) {
	var (
		err error
		sum string
	)

	switch {
	case !tunnel.ValidName(name):
		err = fmt.Errorf("%w: %q is not a plain file name", errInvalidPath, name)
	case size <= 0:
		err = fmt.Errorf("%w: size %d", bambu.ErrInvalidArgument, size)
	case !c.storage.FileService || !c.storage.Printing:
		err = fmt.Errorf("%w: the printer does not print from its internal storage", bambu.ErrUnsupported)
	default:
		var left bool

		err = c.run(ctx, func(ctx context.Context) error {
			sum, err = c.upload(ctx, name, r, size, &left)

			return err
		})
		err = unanswered(left, err)
	}

	if err != nil {
		return bambu.PrintFile{}, pathError("upload", name, err)
	}

	return bambu.InternalPrintFile(name, sum), nil
}

// run serializes an operation and ties the connection to its context, which ends
// with ctx or with Close.
func (c *InternalClient) run(ctx context.Context, op func(context.Context) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.closing.run(ctx, c.conn, &c.broken, func(ctx context.Context) error {
		err := op(ctx)
		// A result code ends a request cleanly. After anything else the two sides
		// may be out of step.
		var result *ResultError
		if err != nil && !errors.As(err, &result) {
			c.broken = true
			_ = c.conn.Close()
		}

		return err
	})
}

// send writes one frame.
func (c *InternalClient) send(magic uint32, payload []byte) error {
	counter := c.frames
	c.frames++

	if err := c.conn.SetDeadline(time.Now().Add(idleTimeout)); err != nil {
		return fmt.Errorf("%w: set deadline: %w", bambu.ErrUnreachable, err)
	}

	if err := tunnel.WriteFrame(c.conn, magic, counter, payload); err != nil {
		return fmt.Errorf("%w: send: %w", bambu.ErrUnreachable, err)
	}

	return nil
}

// receive reads one frame within wait.
func (c *InternalClient) receive(wait time.Duration) (magic uint32, payload []byte, err error) {
	if err := c.conn.SetDeadline(time.Now().Add(wait)); err != nil {
		return 0, nil, fmt.Errorf("%w: set deadline: %w", bambu.ErrUnreachable, err)
	}

	magic, payload, err = tunnel.ReadFrame(c.conn)

	var tooLarge tunnel.SizeError

	switch {
	case errors.As(err, &tooLarge):
		return 0, nil, fmt.Errorf("%w: %w", ErrProtocol, err)
	case err != nil:
		return 0, nil, fmt.Errorf("%w: %w", bambu.ErrUnreachable, err)
	default:
		return magic, payload, nil
	}
}

// request starts a request and returns its sequence number.
func (c *InternalClient) request(cmd int, req any) (uint32, error) {
	c.sequence++

	payload, err := tunnel.Marshal(tunnel.Request{Mtype: tunnel.TypeControl, Cmdtype: cmd, Sequence: c.sequence, Req: req})
	if err != nil {
		return 0, fmt.Errorf("bambu: %w", err)
	}

	return c.sequence, c.send(tunnel.MagicControl, payload)
}

// await reads the next reply to a request, skipping what belongs to none. A
// result other than success or continue fails with a [*ResultError].
func (c *InternalClient) await(cmd int, sequence uint32, wait time.Duration) (tunnel.Reply, []byte, error) {
	for range maxSkipped {
		magic, payload, err := c.receive(wait)
		if err != nil {
			return tunnel.Reply{}, nil, err
		}

		switch magic & tunnel.MagicChannel {
		case tunnel.MagicReply & tunnel.MagicChannel:
		case tunnel.MagicReject & tunnel.MagicChannel:
			return tunnel.Reply{}, nil, fmt.Errorf("%w: the printer rejected the session with the file service", bambu.ErrRejected)
		default:
			return tunnel.Reply{}, nil, fmt.Errorf("%w: frame magic %#08x, want %#08x", ErrProtocol, magic, tunnel.MagicReply)
		}

		reply, data, err := tunnel.ParseReply(payload)
		if err != nil {
			return tunnel.Reply{}, nil, fmt.Errorf("%w: %w", ErrProtocol, err)
		}

		// What the printer sends on its own has a command number of 0x100 or more, so
		// it is not taken for an answer.
		if reply.Sequence == nil || *reply.Sequence != sequence || reply.Cmdtype != nil && *reply.Cmdtype != cmd {
			continue
		}

		if reply.Result == nil {
			return tunnel.Reply{}, nil, fmt.Errorf("%w: a reply without a result", ErrProtocol)
		}

		code := *reply.Result
		if code != resultOK && code != resultContinue && (cmd != tunnel.CmdUpload || code != resultFileExists) {
			return tunnel.Reply{}, nil, resultError(cmd, code)
		}

		return reply, data, nil
	}

	return tunnel.Reply{}, nil, errNoAnswer
}

// errNoAnswer gives up a request whose answer does not come.
var errNoAnswer = fmt.Errorf("%w: no answer within %d frames", ErrProtocol, maxSkipped)

// list is the listing within a session held through run.
func (c *InternalClient) list(kind bambu.FileKind) ([]Info, error) {
	sequence, err := c.request(tunnel.CmdList, struct {
		Type    bambu.FileKind `json:"type"`
		Storage string         `json:"storage"`
		API     int            `json:"api_version"`
		Notify  string         `json:"notify"`
	}{Type: kind, Storage: listStorage, API: 2, Notify: "DETAIL"})
	if err != nil {
		return nil, err
	}

	var files []Info

	// The parts of one listing may not take more room than a single frame could.
	for empty, size := 0, 0; empty < maxSkipped; {
		reply, _, err := c.await(tunnel.CmdList, sequence, idleTimeout)
		if err != nil {
			return nil, err
		}

		if size += len(reply.Reply); size > tunnel.MaxFrame {
			return nil, fmt.Errorf("%w: a listing of more than %d bytes", ErrProtocol, tunnel.MaxFrame)
		}

		page, err := parseFileList(&reply)
		if err != nil {
			return nil, err
		}

		files = append(files, page...)

		for _, f := range page {
			c.listed.Store(f.Path, struct{}{})
		}

		if *reply.Result == resultOK {
			slices.SortFunc(files, func(a, b Info) int { return strings.Compare(a.Path, b.Path) })

			return files, nil
		}

		if len(page) == 0 {
			empty++
		}
	}

	return nil, errNoAnswer
}

// parseFileList reads the files of one reply to a listing.
func parseFileList(reply *tunnel.Reply) ([]Info, error) {
	var body struct {
		Files []struct {
			Path string `json:"path"`
			Time int64  `json:"time"`
			Size *int64 `json:"size"`
		} `json:"file_lists"`
	}

	if err := json.Unmarshal(reply.Reply, &body); err != nil {
		return nil, fmt.Errorf("%w: reply body: %w", ErrProtocol, err)
	}

	files := make([]Info, 0, len(body.Files))

	for _, f := range body.Files {
		// The path goes back to the printer and names the file for the caller.
		if !conn.ValidPath(f.Path) || strings.HasSuffix(f.Path, "/") || f.Size == nil || *f.Size < 0 {
			return nil, fmt.Errorf("%w: unusable entry %.200q in the listing", ErrProtocol, f.Path)
		}

		var modTime time.Time
		// Up to the year 9999, which can still be encoded as text.
		if f.Time > 0 && f.Time < 253402300800 {
			modTime = time.Unix(f.Time, 0).UTC()
		}

		files = append(files, Info{Path: f.Path, Size: *f.Size, ModTime: modTime})
	}

	return files, nil
}

// download is the download within a session held through run.
func (c *InternalClient) download(name string, w io.Writer) (int64, error) {
	sequence, err := c.request(tunnel.CmdDownload, struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
	}{Path: name})
	if err != nil {
		return 0, err
	}

	var received int64

	total := int64(-1)
	sum := md5.New()

	for empty := 0; empty < maxSkipped; {
		reply, data, err := c.await(tunnel.CmdDownload, sequence, idleTimeout)
		if err != nil {
			return received, err
		}

		// What the reply says about the bytes that follow it.
		var f struct {
			Offset *int64 `json:"offset"`
			Total  *int64 `json:"total"`
			Size   *int64 `json:"size"`
			MD5    string `json:"file_md5"`
		}
		if err := json.Unmarshal(reply.Reply, &f); err != nil {
			return received, fmt.Errorf("%w: reply body: %w", ErrProtocol, err)
		}

		// The first piece sets the total the others must agree with.
		if total < 0 && f.Total != nil {
			total = *f.Total
		}

		switch {
		case f.Offset == nil || f.Total == nil || f.Size == nil || *f.Total < 0:
			return received, fmt.Errorf("%w: a piece without a usable offset, total and size", ErrProtocol)
		case *f.Total != total:
			return received, fmt.Errorf("%w: the file size changed from %d to %d", ErrSizeMismatch, total, *f.Total)
		case *f.Offset != received || *f.Size != int64(len(data)):
			return received, fmt.Errorf("%w: %d bytes said to be %d at %d, after %d",
				ErrProtocol, len(data), *f.Size, *f.Offset, received)
		case int64(len(data)) > total-received:
			return received, fmt.Errorf("%w: more than the announced %d bytes", ErrSizeMismatch, total)
		}

		n, err := w.Write(data)
		received += int64(n)

		if err == nil && n != len(data) {
			err = io.ErrShortWrite
		}

		if err != nil {
			return received, fmt.Errorf("write: %w", err)
		}

		sum.Write(data)

		if *reply.Result == resultOK {
			got := hex.EncodeToString(sum.Sum(nil))

			switch {
			case received != total:
				return received, fmt.Errorf("%w: printer announced %d bytes and sent %d", ErrSizeMismatch, total, received)
			case !strings.EqualFold(got, f.MD5):
				return received, fmt.Errorf("%w: received MD5 %s, the printer said %.64q", ErrChecksumMismatch, got, f.MD5)
			default:
				return received, nil
			}
		}

		if len(data) == 0 {
			empty++
		}
	}

	return received, errNoAnswer
}

// upload is the upload within a session held through run. The pieces follow each
// other without waiting: open-bamboo-networking reports that a P2S fails an
// upload whose sender reads in between.
// It sets left when the last piece goes out, without which nothing is stored,
// and returns the MD5 of the content in hexadecimal.
func (c *InternalClient) upload(ctx context.Context, name string, r io.Reader, size int64, left *bool) (string, error) {
	sequence, err := c.request(tunnel.CmdUpload, struct {
		Type    bambu.FileKind `json:"type"`
		Storage string         `json:"storage"`
		Path    string         `json:"path"`
		Total   int64          `json:"total"`
	}{Type: bambu.FileModel, Storage: tunnel.UploadStorage, Path: name, Total: size})
	if err != nil {
		return "", err
	}

	// The answer to the announcement says how large the pieces are to be.
	reply, _, err := c.await(tunnel.CmdUpload, sequence, idleTimeout)
	if err != nil {
		return "", err
	}

	// "File exists" announces an overwrite; success here would mean the printer
	// wants no data, which has not been seen.
	if *reply.Result == resultOK {
		return "", fmt.Errorf("%w: upload finished before any data was sent", ErrProtocol)
	}

	var body struct {
		// ChunkSize is in KiB.
		ChunkSize int   `json:"chunk_size"`
		Offset    int64 `json:"offset"`
	}

	if err := json.Unmarshal(reply.Reply, &body); err != nil {
		return "", fmt.Errorf("%w: reply body: %w", ErrProtocol, err)
	}

	switch {
	case body.ChunkSize < 1 || body.ChunkSize > maxChunk:
		return "", fmt.Errorf("%w: piece size of %d KiB", ErrProtocol, body.ChunkSize)
	case body.Offset != 0:
		return "", fmt.Errorf("%w: the printer asks to resume at byte %d, which is not supported", ErrProtocol, body.Offset)
	}

	sum, err := c.sendPieces(ctx, sequence, body.ChunkSize*1024, r, size, left)
	if err != nil {
		return "", err
	}

	for range maxSkipped {
		reply, _, err := c.await(tunnel.CmdUpload, sequence, uploadWaits*idleTimeout)
		if err != nil {
			return "", err
		}

		if *reply.Result == resultOK {
			return sum, nil
		}
	}

	return "", errNoAnswer
}

// sendPieces sends the content of an accepted upload and returns its MD5. The
// last piece, which carries it, is sent only when r holds exactly size bytes;
// left is set as it goes out.
func (c *InternalClient) sendPieces(ctx context.Context, sequence uint32, chunk int, r io.Reader, size int64, left *bool) (string, error) {
	type piece struct {
		Fragment int    `json:"frag_id"`
		Offset   int64  `json:"offset"`
		Size     int    `json:"size"`
		MD5      string `json:"file_md5,omitempty"`
	}

	sum := md5.New()
	buf := make([]byte, chunk)

	var (
		payload []byte
		sent    int64
		digest  string
	)

	for n := 0; sent < size; n++ {
		data := buf[:min(int64(chunk), size-sent)]

		switch read, err := io.ReadFull(r, data); {
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			return "", fmt.Errorf("%w: announced %d bytes, source had %d", ErrSizeMismatch, size, sent+int64(read))
		case err != nil:
			return "", fmt.Errorf("read source: %w", err)
		}

		sum.Write(data)
		p := piece{Fragment: n, Offset: sent, Size: len(data)}
		sent += int64(len(data))

		if sent == size {
			// The source must hold no more than was announced.
			switch _, err := io.ReadFull(r, make([]byte, 1)); {
			case err == nil:
				return "", fmt.Errorf("%w: announced %d bytes, source has more", ErrSizeMismatch, size)
			case !errors.Is(err, io.EOF):
				return "", fmt.Errorf("read source: %w", err)
			}

			digest = hex.EncodeToString(sum.Sum(nil))
			p.MD5 = digest
		}

		header, err := tunnel.Marshal(tunnel.Request{
			Mtype: tunnel.TypeControl, Cmdtype: tunnel.CmdUpload, Sequence: sequence, Req: p,
		})
		if err != nil {
			return "", fmt.Errorf("bambu: %w", err)
		}

		payload = tunnel.AppendData(payload[:0], header, data)
		*left = sent == size

		if err := c.send(tunnel.MagicControl, payload); err != nil {
			return "", err
		}

		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("send: %w", err)
		}
	}

	return digest, nil
}
