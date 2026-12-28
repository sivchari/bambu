package camera_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
	"github.com/sivchari/bambu/camera"
)

// A serial number of an A1, which has the port 6000 camera.
const a1Serial = "03900A000000001"

var frame = []byte("\xff\xd8a picture\xff\xd9")

// The test binary stands in for ffmpeg when fakeFFmpegMode is set.
const (
	fakeFFmpegMode = "CAMERA_TEST_FFMPEG"
	fakeFFmpegLog  = "CAMERA_TEST_FFMPEG_LOG"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeFFmpegMode); mode != "" {
		os.Exit(fakeFFmpeg(mode))
	}

	os.Exit(m.Run())
}

func fakeFFmpeg(mode string) int {
	// Record what a process listing would show.
	seen := strings.Join(append(os.Args[1:], os.Environ()...), "\n")
	if err := os.WriteFile(os.Getenv(fakeFFmpegLog), []byte(seen), 0o600); err != nil {
		return 2
	}

	if mode == "hang" {
		time.Sleep(time.Hour)
	}

	if err := playOneFrame(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)

		return 1
	}

	return 0
}

// playOneFrame does what "ffmpeg -i url -frames:v 1" does on the network.
func playOneFrame(args []string) error {
	input := args[slices.Index(args, "-i")+1]

	u, err := url.Parse(input)
	if err != nil || u.Scheme != "rtsp" || u.User != nil {
		return fmt.Errorf("bad input %q", input)
	}

	// Another local process guessing the port must not get the stream.
	stranger, err := net.Dial("tcp", u.Host)
	if err != nil {
		return err
	}

	_, _ = fmt.Fprintf(stranger, "PLAY rtsp://%s/streaming/live/1 RTSP/1.0\r\nCSeq: 1\r\n\r\n", u.Host)

	if reply, _ := io.ReadAll(stranger); len(reply) != 0 {
		return fmt.Errorf("a stranger got a reply: %q", reply)
	}

	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		return err
	}

	defer func() { _ = conn.Close() }()

	r := bufio.NewReader(conn)
	tp := textproto.NewReader(r)
	target := input

	for seq, method := range []string{"OPTIONS", "DESCRIBE", "SETUP", "PLAY"} {
		// An interleaved packet of its own, as ffmpeg sends RTCP.
		if method == "PLAY" {
			if _, err := conn.Write([]byte{'$', 1, 0, 2, 'h', 'i'}); err != nil {
				return err
			}
		}

		if _, err := fmt.Fprintf(conn, "%s %s RTSP/1.0\r\nCSeq: %d\r\n\r\n", method, target, seq+1); err != nil {
			return err
		}

		status, err := tp.ReadLine()
		if err != nil {
			return err
		}

		header, err := tp.ReadMIMEHeader()
		if err != nil || !strings.Contains(status, " 200 ") {
			return fmt.Errorf("%s: %s, %w", method, status, err)
		}

		n, _ := strconv.Atoi(header.Get("Content-Length"))
		body := make([]byte, n)

		if _, err := io.ReadFull(r, body); err != nil {
			return err
		}

		if method == "DESCRIBE" {
			_, control, _ := strings.Cut(string(body), "a=control:")
			target = strings.TrimSpace(control)

			if !strings.HasPrefix(target, input) {
				return fmt.Errorf("server address leaked through: %q", target)
			}
		}
	}

	head := make([]byte, 4)
	if _, err := io.ReadFull(r, head); err != nil || head[0] != '$' {
		return fmt.Errorf("no packet: %q %v", head, err)
	}

	packet := make([]byte, binary.BigEndian.Uint16(head[2:]))
	if _, err := io.ReadFull(r, packet); err != nil {
		return err
	}

	_, err = os.Stdout.Write(packet)

	return err
}

// useFakeFFmpeg returns the option that runs this binary as ffmpeg and a
// function that reads what it was given.
func useFakeFFmpeg(t *testing.T, mode string) (camera.Option, func() string) {
	t.Helper()

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	log := filepath.Join(t.TempDir(), "ffmpeg.log")
	t.Setenv(fakeFFmpegMode, mode)
	t.Setenv(fakeFFmpegLog, log)
	// Built with -race, this binary would otherwise sleep a second as it exits.
	t.Setenv("GORACE", "atexit_sleep_ms=0")

	return camera.WithFFmpeg(self), func() string {
		seen, err := os.ReadFile(log)
		if err != nil {
			return ""
		}

		return string(seen)
	}
}

// start returns a running fake printer that is stopped when the test ends.
func start(t *testing.T, options ...func(*bambutest.Printer)) *bambutest.Printer {
	t.Helper()

	f := bambutest.NewUnstartedPrinter()
	for _, o := range options {
		o(f)
	}

	f.Start()
	t.Cleanup(f.Close)

	return f
}

func waitGoroutines(t *testing.T, want int) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > want {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines: want %d, have %d", want, runtime.NumGoroutine())
		}

		runtime.Gosched()
	}
}

func TestSnapshot_RTSP(t *testing.T) {
	const code = "s3cretCode"

	f := start(t, func(f *bambutest.Printer) { f.AccessCode = code })
	f.SetFrame(frame)
	ffmpeg, seen := useFakeFFmpeg(t, "play")
	// A variable that holds the code must not be passed on, whatever its name.
	t.Setenv("PRINTER_CODE", code)

	before := runtime.NumGoroutine()

	got, err := camera.Snapshot(t.Context(), f.Config(), ffmpeg)
	if err != nil || !bytes.Equal(got, frame) {
		t.Fatalf("Snapshot = %q, %v; printer got %+v", got, err, f.RTSPRequests())
	}

	if s := seen(); s == "" || strings.Contains(s, code) {
		t.Errorf("ffmpeg saw the access code: %q", s)
	}

	waitGoroutines(t, before)
}

func TestSnapshot_RTSPWrongAccessCode(t *testing.T) {
	f := start(t)
	ffmpeg, _ := useFakeFFmpeg(t, "play")
	p := f.Config()
	p.AccessCode = bambu.NewAccessCode("00000000")

	// One challenge and one attempt, no retry with the same wrong code.
	if _, err := camera.Snapshot(t.Context(), p, ffmpeg); !errors.Is(err, bambu.ErrAccessCode) || len(f.RTSPRequests()) != 2 {
		t.Errorf("err = %v after %+v", err, f.RTSPRequests())
	}
}

func TestSnapshot_RTSPTimeout(t *testing.T) {
	f := start(t)
	ffmpeg, _ := useFakeFFmpeg(t, "hang")
	before := runtime.NumGoroutine()

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()

	if _, err := camera.Snapshot(ctx, f.Config(), ffmpeg); !errors.Is(err, camera.ErrNoPicture) {
		t.Fatalf("err = %v", err)
	}

	waitGoroutines(t, before)
}

func TestSnapshot_JPEG(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := start(t, func(f *bambutest.Printer) { f.Serial = a1Serial })
		f.SetFrame(frame)

		if got, err := camera.Snapshot(t.Context(), f.Config()); err != nil || !bytes.Equal(got, frame) {
			t.Fatalf("Snapshot = %q, %v", got, err)
		}

		// A size that no picture has is not allocated, and more that is announced
		// than arrives does not hold the call.
		huge, long := make([]byte, 16), make([]byte, 16)
		binary.LittleEndian.PutUint32(huge, 1<<30)
		binary.LittleEndian.PutUint32(long, 1000)

		// The huge size is refused at once, the long one is waited out.
		for _, tt := range []struct {
			header []byte
			waited time.Duration
		}{{huge, 0}, {long, 20 * time.Second}} {
			f.SetFrameHeader(tt.header)

			began := time.Now()

			_, err := camera.Snapshot(t.Context(), f.Config())
			if !errors.Is(err, camera.ErrNoPicture) || errors.Is(err, context.DeadlineExceeded) != (tt.waited != 0) ||
				time.Since(began) != tt.waited {
				t.Errorf("err = %v after %v, want ErrNoPicture after %v", err, time.Since(began), tt.waited)
			}
		}
	})
}

// The connection is limited, even when the caller's context is not.
func TestSnapshot_DialContextGetsADeadline(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		stop := errors.New("enough")

		var left time.Duration

		p := &bambu.Printer{Host: "192.0.2.1", Serial: a1Serial, AccessCode: bambu.NewAccessCode("1")}
		p.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			if deadline, ok := ctx.Deadline(); ok {
				left = time.Until(deadline)
			}

			return nil, stop
		}

		if _, err := camera.Snapshot(t.Context(), p); !errors.Is(err, stop) || left != 20*time.Second {
			t.Errorf("err = %v; the connection had %v, want 20s", err, left)
		}
	})
}
