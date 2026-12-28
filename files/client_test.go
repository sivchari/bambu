package files_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/textproto"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
	"github.com/sivchari/bambu/files"
)

// A serial number of an A1, which has the port 6000 camera.
const a1Serial = "03900A000000001"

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

func dialFiles(t *testing.T, f *bambutest.Printer) *files.Client {
	t.Helper()

	c, err := files.Dial(t.Context(), f.Config())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}

	t.Cleanup(func() { _ = c.Close() })

	return c
}

func TestClient_UploadListStatDownloadDelete(t *testing.T) {
	t.Parallel()

	f := start(t)
	f.PutFile("/cache/old.gcode.3mf", []byte("old"))

	c := dialFiles(t, f)
	ctx := t.Context()
	data := bytes.Repeat([]byte("0123456789abcdef"), 20_000)
	size := int64(len(data))

	file, err := c.Upload(ctx, "/my model.gcode.3mf", bytes.NewReader(data), size)
	if err != nil || file != bambu.ExternalPrintFile("/my model.gcode.3mf") {
		t.Fatalf("Upload = %v, %v", file, err)
	}

	if stored, _ := f.File("/my model.gcode.3mf"); !bytes.Equal(stored, data) {
		t.Fatalf("stored %d bytes, want %d", len(stored), size)
	}

	entries, err := c.ReadDir(ctx, "/")
	if err != nil || len(entries) != 2 || !entries[0].IsDir || entries[1].Path != "/my model.gcode.3mf" {
		t.Fatalf("ReadDir = %v, %v", entries, err)
	}

	if entry, err := c.Stat(ctx, "/cache/old.gcode.3mf"); err != nil || entry.Size != 3 || entry.IsDir {
		t.Fatalf("Stat = %+v, %v", entry, err)
	}

	var got bytes.Buffer

	if n, err := c.Download(ctx, "/my model.gcode.3mf", &got); err != nil || n != size || !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("Download = %d, %v", n, err)
	}

	if err := c.Remove(ctx, "/my model.gcode.3mf"); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	if _, ok := f.File("/my model.gcode.3mf"); ok {
		t.Error("file still there")
	}
}

// The printer ends the listing of a directory it cannot open with a successful
// reply code, and without a trailing slash it does not even say so.
func TestClient_List_Directories(t *testing.T) {
	t.Parallel()

	f := start(t)
	f.MakeDir("/empty")
	c := dialFiles(t, f)

	// One session, so that a refused listing must leave it usable.
	if entries, err := c.ReadDir(t.Context(), "/nowhere"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("/nowhere = %v, %v; want fs.ErrNotExist", entries, err)
	}

	if entries, err := c.ReadDir(t.Context(), "/empty"); err != nil || len(entries) != 0 {
		t.Errorf("/empty = %v, %v", entries, err)
	}

	// A failure that may pass says nothing about the directory.
	f.SetSlashListReply("425 cannot open data connection")

	var reply *textproto.Error
	if _, err := c.ReadDir(t.Context(), "/empty"); !errors.As(err, &reply) || reply.Code != 425 {
		t.Errorf("err = %v, want reply 425", err)
	}
}

func TestClient_InvalidPaths(t *testing.T) {
	t.Parallel()

	f := start(t)
	c := dialFiles(t, f)
	ctx := t.Context()
	before := len(f.FTPCommands())

	for _, p := range []string{"relative", "/a/../b", "/a\r\nDELE /b"} {
		_, listErr := c.ReadDir(ctx, p)
		_, statErr := c.Stat(ctx, p)
		_, downErr := c.Download(ctx, p, io.Discard)
		_, upErr := c.Upload(ctx, p, strings.NewReader("x"), 1)

		for _, err := range []error{listErr, statErr, downErr, c.Remove(ctx, p), upErr} {
			if !errors.Is(err, fs.ErrInvalid) {
				t.Errorf("%q: err = %v, want fs.ErrInvalid", p, err)
			}
		}
	}

	if after := f.FTPCommands(); len(after) != before {
		t.Errorf("commands sent: %q", after[before:])
	}
}

// A transfer of another size than announced, or one the printer refuses, is not
// reported as done.
func TestClient_DamagedTransfers(t *testing.T) {
	t.Parallel()

	f := start(t)
	f.TruncateUploads(3)

	upload := func(f *bambutest.Printer, size int64) error {
		_, err := dialFiles(t, f).Upload(t.Context(), "/a", strings.NewReader("0123456789"), size)

		return err
	}

	if err := upload(f, 10); !errors.Is(err, files.ErrSizeMismatch) {
		t.Errorf("printer kept less: %v", err)
	}

	if err := upload(start(t), 11); !errors.Is(err, files.ErrSizeMismatch) {
		t.Errorf("source shorter than announced: %v", err)
	}

	f = start(t)
	f.SetFTPReply("STOR", "552 storage full")

	if err := upload(f, 10); err == nil {
		t.Error("a refused upload was reported as done")
	}

	// A connection lost after the content leaves the outcome unknown.
	f = start(t)
	f.SetFTPReply("SIZE", "not a reply")

	if err := upload(f, 10); !errors.Is(err, bambu.ErrNoReply) {
		t.Errorf("no answer to an upload: %v", err)
	}

	// A download that ends early or runs past the announced size, which also
	// bounds what is written to the caller.
	for _, size := range []int{12, 4} {
		f = start(t)
		f.PutFile("/a", []byte("0123456789"))
		f.SetFTPReply("SIZE", "213 "+strconv.Itoa(size))

		var out bytes.Buffer

		if _, err := dialFiles(t, f).Download(t.Context(), "/a", &out); !errors.Is(err, files.ErrSizeMismatch) || out.Len() > size {
			t.Errorf("wrote %d bytes of %d announced, err = %v", out.Len(), size, err)
		}
	}
}

func TestDial_WrongAccessCode(t *testing.T) {
	t.Parallel()

	p := start(t).Config()
	p.AccessCode = bambu.NewAccessCode("00000000")

	_, err := files.Dial(t.Context(), p)
	if !errors.Is(err, bambu.ErrAccessCode) || strings.Contains(err.Error(), "00000000") {
		t.Fatalf("err = %v, want ErrAccessCode without the code", err)
	}
}

type cancellingReader struct{ cancel context.CancelFunc }

func (r cancellingReader) Read(p []byte) (int, error) {
	r.cancel()

	return len(p), nil
}

func TestClient_UploadHonorsContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// The source never ends, so only cancellation stops the upload.
	_, err := dialFiles(t, start(t)).Upload(ctx, "/a", cancellingReader{cancel}, 1<<40)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

// A printer that is still writing the file it received answers later than it may
// otherwise be silent.
func TestClient_UploadSlowFinalReply(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := start(t)
		// A silence of 30 seconds ends any other step.
		f.DelayTransferReply(time.Minute)

		c := dialFiles(t, f)
		began := time.Now()

		if _, err := c.Upload(t.Context(), "/a", strings.NewReader("0123456789"), 10); err != nil || time.Since(began) != time.Minute {
			t.Fatalf("Upload = %v after %v", err, time.Since(began))
		}
	})
}

// Neither a reply that is never finished nor one without end holds a call.
func TestClient_StuckReply(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f := start(t)
		f.SetFTPReply("DELE", "250-"+strings.Repeat("x\r\n", 64<<10)+"250 deleted")

		if err := dialFiles(t, f).Remove(t.Context(), "/a"); !errors.Is(err, bambu.ErrUnreachable) {
			t.Errorf("endless reply: %v", err)
		}

		c := dialFiles(t, f)
		f.SetFTPReply("DELE", "150-still working")

		began := time.Now()

		if err := c.Remove(t.Context(), "/a"); !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(began) != 30*time.Second {
			t.Errorf("unfinished reply: %v after %v", err, time.Since(began))
		}
	})
}

// The data connection goes through DialContext to the printer's host, not to the
// address in the passive reply.
func TestDial_DataConnection(t *testing.T) {
	t.Parallel()

	f := start(t)
	f.PutFile("/a", []byte("a"))
	p := f.Config()

	var (
		mu     sync.Mutex
		dialed []string
	)

	dial := p.DialContext
	p.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		dialed = append(dialed, network+" "+addr)
		mu.Unlock()

		return dial(ctx, network, addr)
	}

	c, err := files.Dial(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = c.Close() }()

	if _, err := c.Download(t.Context(), "/a", io.Discard); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(dialed) != 2 || !strings.HasPrefix(dialed[1], "tcp printer.invalid:") {
		t.Errorf("dialed %q, want the control and one data connection", dialed)
	}
}

// The connection is limited, even when the caller's context is not.
func TestDial_DialContextGetsADeadline(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		stop := errors.New("enough")

		var left time.Duration

		p := &bambu.Printer{Host: "192.0.2.1", Serial: bambutest.DefaultSerial, AccessCode: bambu.NewAccessCode("1")}
		p.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			if deadline, ok := ctx.Deadline(); ok {
				left = time.Until(deadline)
			}

			return nil, stop
		}

		if _, err := files.Dial(t.Context(), p); !errors.Is(err, stop) || left != 30*time.Second {
			t.Errorf("err = %v; the connection had %v, want 30s", err, left)
		}
	})
}
