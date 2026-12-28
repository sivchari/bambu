// Package camera takes still pictures with the camera of a printer.
//
// A1, A2L and P1 printers serve JPEG frames on port 6000. The others serve H.264
// over RTSPS, which needs the ffmpeg program to decode. ffmpeg is never given the
// access code: it would show in the process list, and ffmpeg does not verify the
// printer's certificate. Instead it talks to a proxy on 127.0.0.1 inside this
// process that verifies the printer and authenticates on ffmpeg's behalf.
package camera

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/internal/conn"
	"github.com/sivchari/bambu/internal/rtsp"
)

const (
	maxFrame = 16 << 20
	// The login packet of the port 6000 protocol has this much room for the
	// access code.
	codeSize = 32

	streamPath = "/streaming/live/1"
	// How much of ffmpeg's messages an error repeats.
	maxStderr = 2 << 10
	// snapshotTimeout limits taking a picture, unless the context has a
	// deadline.
	snapshotTimeout = 20 * time.Second
)

// Option changes how [Snapshot] runs ffmpeg, which only the pictures of RTSPS
// cameras need.
type Option func(*options)

type options struct {
	ffmpeg string
	env    []string
}

// WithFFmpeg sets the program that decodes the video, a name to search in PATH or
// a path. Empty means "ffmpeg", as without this option.
func WithFFmpeg(program string) Option {
	return func(o *options) { o.ffmpeg = program }
}

// WithEnv sets the environment of ffmpeg, as in [os/exec.Cmd]; nil means that of
// this process, as without this option. Variables whose value is the access code
// are left out either way.
func WithEnv(env []string) Option {
	return func(o *options) { o.env = env }
}

// Snapshot returns one JPEG from the camera of p, by the protocol of the
// printer's model. Without a deadline it gives up after 20 seconds.
//
// It fails with [bambu.ErrUnknownModel] on an unknown model, with
// [ErrFFmpegMissing], [ErrRefused] or [ErrNoPicture], and with the errors of a
// connection.
func Snapshot(ctx context.Context, p *bambu.Printer, opts ...Option) ([]byte, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	link := conn.Printer{
		Host: p.Host, Serial: p.Serial, RootCAs: p.RootCAs,
		InsecureSkipVerify: p.InsecureSkipVerify, DialContext: p.DialContext,
	}
	if err := link.Validate(); err != nil {
		return nil, err
	}

	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, snapshotTimeout)
		defer cancel()
	}

	switch bambu.ModelOf(p).Camera {
	case bambu.CameraJPEG:
		return fetchJPEG(ctx, &link, p.AccessCode)
	case bambu.CameraRTSP:
		return fetchRTSP(ctx, &link, p.AccessCode, o)
	default:
		return nil, bambu.ErrUnknownModel
	}
}

// fetchJPEG returns one frame of the port 6000 protocol.
func fetchJPEG(ctx context.Context, link *conn.Printer, code bambu.AccessCode) ([]byte, error) {
	if code.IsZero() || len(code.Reveal()) > codeSize {
		return nil, fmt.Errorf("%w: empty or longer than %d bytes", bambu.ErrAccessCode, codeSize)
	}

	trust, err := link.Trust()
	if err != nil {
		return nil, err
	}

	// The access code is sent only on a connection on which the printer has
	// proved its identity.
	picture, err := trust.Dial(ctx, conn.Port6000)
	if err != nil {
		return nil, conn.DialError(err)
	}

	defer func() { _ = picture.Close() }()

	stop := context.AfterFunc(ctx, func() { _ = picture.Close() })
	defer stop()

	frame, err := readFrame(picture, code)
	if err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoPicture, ctx.Err())
	}

	return frame, err
}

// readFrame logs in and reads the first frame.
func readFrame(picture net.Conn, code bambu.AccessCode) ([]byte, error) {
	// Four integers, then user name and code, padded to 32 bytes each.
	login := make([]byte, 80)
	binary.LittleEndian.PutUint32(login, 0x40)
	binary.LittleEndian.PutUint32(login[4:], 0x3000)
	copy(login[16:48], conn.Username)
	copy(login[48:], code.Reveal())

	if _, err := picture.Write(login); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRefused, err)
	}

	// Each frame follows a 16-byte header that starts with its size.
	header := make([]byte, 16)
	if _, err := io.ReadFull(picture, header); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRefused, err)
	}

	size := binary.LittleEndian.Uint32(header)
	if size == 0 || size > maxFrame {
		return nil, fmt.Errorf("%w: frame of %d bytes", ErrNoPicture, size)
	}

	frame := make([]byte, size)
	if _, err := io.ReadFull(picture, frame); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoPicture, err)
	}

	// A JPEG begins and ends with its markers.
	if !bytes.HasPrefix(frame, []byte{0xFF, 0xD8}) || !bytes.HasSuffix(frame, []byte{0xFF, 0xD9}) {
		return nil, fmt.Errorf("%w: %d bytes that are not a JPEG", ErrNoPicture, len(frame))
	}

	return frame, nil
}

// limited keeps the first max bytes written to it.
type limited struct {
	bytes.Buffer

	max int
}

func (l *limited) Write(p []byte) (int, error) {
	l.Buffer.Write(p[:min(len(p), max(l.max-l.Len(), 0))])

	return len(p), nil
}

// fetchRTSP returns one frame of the RTSPS stream, decoded by ffmpeg.
func fetchRTSP(ctx context.Context, link *conn.Printer, code bambu.AccessCode, o options) ([]byte, error) {
	program, err := exec.LookPath(cmp.Or(o.ffmpeg, "ffmpeg"))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFFmpegMissing, err)
	}

	trust, err := link.Trust()
	if err != nil {
		return nil, err
	}

	// Connect first: a wrong certificate or address is reported as such, not as
	// an ffmpeg failure. The relay sends the access code only on a connection on
	// which the printer has proved its identity.
	upstream, err := trust.Dial(ctx, conn.RTSPPort)
	if err != nil {
		return nil, conn.DialError(err)
	}

	upstreamURL := "rtsps://" + net.JoinHostPort(link.Host, strconv.Itoa(conn.RTSPPort))

	relay, err := rtsp.NewRelay(ctx, upstream, upstreamURL, conn.Username, code.Reveal)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("bambu: %w", err), upstream.Close())
	}

	stdout := &limited{max: maxFrame}
	stderr := &limited{max: maxStderr}

	cmd := exec.CommandContext(ctx, program,
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-rtsp_transport", "tcp", "-i", relay.URL()+streamPath,
		// JPEG wants full-range colour; some ffmpeg versions refuse to guess.
		"-frames:v", "1", "-pix_fmt", "yuvj420p", "-f", "image2pipe", "-vcodec", "mjpeg", "pipe:1")

	env := o.env
	if env == nil {
		env = os.Environ()
	}

	cmd.Env = slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		_, value, _ := strings.Cut(kv, "=")

		return !code.IsZero() && value == code.Reveal()
	})
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second

	runErr := cmd.Run()

	relay.Close()

	frame := stdout.Bytes()

	switch {
	case relay.Denied():
		return nil, bambu.ErrAccessCode
	case ctx.Err() != nil:
		return nil, fmt.Errorf("%w: %w", ErrNoPicture, ctx.Err())
	case runErr != nil:
		return nil, fmt.Errorf("%w: ffmpeg: %w: %s", ErrNoPicture, runErr, conn.Quote(strings.TrimSpace(stderr.String())))
	// A JPEG begins and ends with its markers.
	case !bytes.HasPrefix(frame, []byte{0xFF, 0xD8}) || !bytes.HasSuffix(frame, []byte{0xFF, 0xD9}):
		return nil, fmt.Errorf("%w: %d bytes that are not a JPEG", ErrNoPicture, len(frame))
	default:
		return frame, nil
	}
}
