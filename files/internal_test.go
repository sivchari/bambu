package files_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/bambutest"
	"github.com/sivchari/bambu/files"
)

var allInternal = bambu.InternalStorage{FileService: true, Timelapses: true, Models: true, Printing: true}

const lapse = "/userdata/media/timelapse/video_2026-12-20_10-00-00.mp4"

func dialInternal(t *testing.T, f *bambutest.Printer) *files.InternalClient {
	t.Helper()

	c, err := files.DialInternal(t.Context(), f.Config(), allInternal)
	if err != nil {
		t.Fatalf("DialInternal: %v", err)
	}

	t.Cleanup(func() { _ = c.Close() })

	return c
}

// content returns n bytes that differ from each other in every piece.
func content(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i/251)
	}

	return b
}

// answerWith makes the file service answer every command cmd with the frames of
// build.
func answerWith(f *bambutest.Printer, cmd int, build func(bambutest.InternalRequest) bambutest.InternalAnswer) {
	f.ScriptInternal(func(r bambutest.InternalRequest) (bambutest.InternalAnswer, bool) {
		if r.Command != cmd {
			return bambutest.InternalAnswer{}, false
		}

		return build(r), true
	})
}

func TestInternalClient_RoundTrip(t *testing.T) {
	t.Parallel()

	f := start(t)
	data := content(50_000)
	f.PutInternalFile(lapse, data, time.Date(2026, time.December, 20, 10, 0, 0, 0, time.UTC))
	f.SetInternalPieceSize(1)

	c := dialInternal(t, f)
	ctx := t.Context()

	files, err := c.List(ctx, bambu.FileTimelapse)
	if err != nil || len(files) != 1 || files[0].Path != lapse || files[0].Size != 50_000 {
		t.Fatalf("List = %v, %v", files, err)
	}

	if info, err := c.Stat(ctx, lapse); err != nil || info.Size != 50_000 {
		t.Fatalf("Stat = %v, %v", info, err)
	}

	var got bytes.Buffer

	if n, err := c.Download(ctx, lapse, &got); err != nil || n != 50_000 || !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("Download = %d, %v", n, err)
	}

	sent := len(f.InternalRequests())
	upload := content(3000)

	sum := md5.Sum(upload)

	file, err := c.Upload(ctx, "my model.gcode.3mf", iotest.OneByteReader(bytes.NewReader(upload)), 3000)
	if err != nil || file != bambu.InternalPrintFile("my model.gcode.3mf", hex.EncodeToString(sum[:])) {
		t.Fatalf("Upload = %v, %v", file, err)
	}

	if stored, ok := f.InternalFile(bambutest.InternalHistory + "/my model.gcode.3mf"); !ok || !bytes.Equal(stored, upload) {
		t.Fatalf("stored %d bytes", len(stored))
	}

	requests := f.InternalRequests()
	announcement, err := json.Marshal(requests[sent].Req)

	if want := `{"path":"my model.gcode.3mf","storage":"emmc","total":3000,"type":"model"}`; err != nil || string(announcement) != want {
		t.Errorf("announcement = %s, want %s", announcement, want)
	}

	last := requests[sent+3]

	piece := [...]any{len(last.Data), last.Req["offset"], last.Req["file_md5"]}
	if piece != [...]any{952, 2048.0, hex.EncodeToString(sum[:])} {
		t.Errorf("last piece = %v with %d bytes", last.Req, len(last.Data))
	}
}

// An upload is reported as done only when the printer stored all of it.
func TestInternalClient_UploadNotStored(t *testing.T) {
	t.Parallel()

	turnDown := func(result int, reply map[string]any) func(*bambutest.Printer) {
		return func(f *bambutest.Printer) {
			answerWith(f, bambutest.InternalUpload, func(r bambutest.InternalRequest) bambutest.InternalAnswer {
				return bambutest.InternalAnswer{Send: r.Reply(result, reply, nil)}
			})
		}
	}

	for name, tt := range map[string]struct {
		option func(*bambutest.Printer)
		size   int64
		want   error
	}{
		"turned down": {turnDown(20, nil), 10, bambu.ErrRejected},
		// Pieces of no size would be sent for ever.
		"no piece size":                {turnDown(1, map[string]any{}), 10, files.ErrProtocol},
		"source shorter than the size": {func(*bambutest.Printer) {}, 20, files.ErrSizeMismatch},
		"source longer than the size":  {func(*bambutest.Printer) {}, 9, files.ErrSizeMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := start(t)
			tt.option(f)
			c := dialInternal(t, f)

			_, err := c.Upload(t.Context(), "a.3mf", strings.NewReader("xxxxxxxxxx"), tt.size)
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}

			f.Close()

			if _, ok := f.InternalFile(bambutest.InternalHistory + "/a.3mf"); ok {
				t.Error("stored")
			}
		})
	}
}

// Neither a name of the caller nor one of the printer's listing leaves the
// directories of the service.
func TestInternalClient_HostilePaths(t *testing.T) {
	t.Parallel()

	f := start(t)
	answerWith(f, bambutest.InternalList, func(r bambutest.InternalRequest) bambutest.InternalAnswer {
		files := []any{map[string]any{"name": "a.mp4", "path": "/userdata/../etc/passwd", "size": 1, "time": 1}}

		return bambutest.InternalAnswer{Send: r.Reply(0, map[string]any{"file_lists": files}, nil)}
	})
	c := dialInternal(t, f)

	if _, err := c.Upload(t.Context(), "a/b.3mf", strings.NewReader("x"), 1); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("Upload = %v, want fs.ErrInvalid", err)
	}

	if _, err := c.Download(t.Context(), "/etc/passwd", io.Discard); !errors.Is(err, bambu.ErrUnsupported) {
		t.Errorf("Download = %v, want ErrUnsupported", err)
	}

	// The handshake is all that was sent.
	if n := len(f.InternalRequests()); n != 2 {
		t.Errorf("%d requests", n)
	}

	if got, err := c.List(t.Context(), bambu.FileTimelapse); !errors.Is(err, files.ErrProtocol) {
		t.Errorf("List = %v, %v", got, err)
	}
}

// A listing sent in parts that never end does not grow without limit.
func TestInternalClient_ListingTooLarge(t *testing.T) {
	t.Parallel()

	f := start(t)
	answerWith(f, bambutest.InternalList, func(r bambutest.InternalRequest) bambutest.InternalAnswer {
		long := "/" + strings.Repeat("a", 1<<20)
		page := r.Reply(1, map[string]any{"file_lists": []any{map[string]any{"path": long, "size": 1}}}, nil)

		return bambutest.InternalAnswer{Send: bytes.Repeat(page, 20), HangUp: true}
	})

	if _, err := dialInternal(t, f).List(t.Context(), bambu.FileTimelapse); !errors.Is(err, files.ErrProtocol) {
		t.Fatalf("err = %.200v", err)
	}
}

// shortWriter takes nothing of what it is given and reports no error.
type shortWriter struct{}

func (shortWriter) Write([]byte) (int, error) { return 0, nil }

func TestInternalClient_DownloadDamaged(t *testing.T) {
	t.Parallel()

	type piece struct {
		result, offset, total, size int
		// sumOf is what the MD5 of the piece is made of, empty for none.
		sumOf, data string
	}

	for name, tt := range map[string]struct {
		pieces []piece
		to     io.Writer // nil is a buffer
		want   error
	}{
		"ok in two": {pieces: []piece{
			{result: 1, total: 4, size: 2, data: "ab"},
			{offset: 2, total: 4, size: 2, sumOf: "abcd", data: "cd"},
		}},
		"wrong MD5":  {pieces: []piece{{total: 4, size: 4, sumOf: "abce", data: "abcd"}}, want: files.ErrChecksumMismatch},
		"no MD5":     {pieces: []piece{{total: 4, size: 4, data: "abcd"}}, want: files.ErrChecksumMismatch},
		"ends early": {pieces: []piece{{total: 4, size: 2, sumOf: "ab", data: "ab"}}, want: files.ErrSizeMismatch},
		"too long":   {pieces: []piece{{total: 3, size: 4, sumOf: "abcd", data: "abcd"}}, want: files.ErrSizeMismatch},
		"gap": {pieces: []piece{
			{result: 1, total: 6, size: 2, data: "ab"},
			{offset: 4, total: 6, size: 2, data: "ef"},
		}, want: files.ErrProtocol},
		"only empty pieces": {pieces: slices.Repeat([]piece{{result: 1, total: 4}}, 100), want: files.ErrProtocol},
		"writer takes less": {
			pieces: []piece{{total: 4, size: 4, sumOf: "abcd", data: "abcd"}}, to: shortWriter{}, want: io.ErrShortWrite,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := start(t)
			answerWith(f, bambutest.InternalDownload, func(r bambutest.InternalRequest) bambutest.InternalAnswer {
				var send []byte

				for _, p := range tt.pieces {
					reply := map[string]any{"offset": p.offset, "total": p.total, "size": p.size}
					if p.sumOf != "" {
						sum := md5.Sum([]byte(p.sumOf))
						reply["file_md5"] = strings.ToUpper(hex.EncodeToString(sum[:]))
					}

					send = append(send, r.Reply(p.result, reply, []byte(p.data))...)
				}

				return bambutest.InternalAnswer{Send: send, HangUp: true}
			})

			var got bytes.Buffer

			to := tt.to
			if to == nil {
				to = &got
			}

			if _, err := dialInternal(t, f).Download(t.Context(), lapse, to); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}

			if tt.want == nil && got.String() != "abcd" || got.Len() > 4 {
				t.Errorf("content = %q", got.String())
			}
		})
	}
}

// A P2S leaves bytes in the header of its frames: a top byte of the magic and
// four last bytes that are not zero.
func TestInternalClient_LeftOverHeaderBytes(t *testing.T) {
	t.Parallel()

	f := start(t)
	f.ScriptInternal(func(r bambutest.InternalRequest) (bambutest.InternalAnswer, bool) {
		var send []byte

		switch r.Command {
		case bambutest.InternalLogin:
			// The reply to a login, which has its own magic.
			send = make([]byte, 20)
			binary.LittleEndian.PutUint32(send, 4)
			binary.LittleEndian.PutUint32(send[4:], 0x0001013F)
		case bambutest.InternalSetup:
			send = r.Reply(0, nil, nil)
		default:
			send = r.Reply(0, map[string]any{"file_lists": []any{map[string]any{"path": lapse, "size": 1}}}, nil)
		}

		send[7] = 0x5A
		copy(send[12:16], "left")

		return bambutest.InternalAnswer{Send: send}, true
	})

	files, err := dialInternal(t, f).List(t.Context(), bambu.FileTimelapse)
	if err != nil || len(files) != 1 || files[0].Path != lapse {
		t.Fatalf("List = %v, %v", files, err)
	}
}

func TestDialInternal_WrongAccessCode(t *testing.T) {
	t.Parallel()

	f := start(t, func(f *bambutest.Printer) { f.AccessCode = "87654321" })
	p := f.Config()
	p.AccessCode = bambu.NewAccessCode(bambutest.DefaultAccessCode)

	_, err := files.DialInternal(t.Context(), p, allInternal)
	if !errors.Is(err, bambu.ErrRejected) || strings.Contains(err.Error(), bambutest.DefaultAccessCode) {
		t.Errorf("err = %v, want ErrRejected without the access code", err)
	}
}

func TestInternalClient_SilenceAndCancel(t *testing.T) {
	t.Parallel()

	silent := func(bambutest.InternalRequest) bambutest.InternalAnswer { return bambutest.InternalAnswer{} }

	// A printer of a camera model says nothing to a login of the file service.
	t.Run("login", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			p := start(t, func(f *bambutest.Printer) { f.Serial = a1Serial }).Config()
			// A wrong description of the printer gets past the model check.
			p.Model = "P2S"

			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			began := time.Now()

			_, err := files.DialInternal(ctx, p, allInternal)
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != time.Second {
				t.Errorf("err = %v after %v", err, time.Since(began))
			}
		})
	})

	t.Run("idle", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			f := start(t)
			answerWith(f, bambutest.InternalList, silent)
			c := dialInternal(t, f)
			began := time.Now()

			_, err := c.List(t.Context(), bambu.FileTimelapse)
			if !errors.Is(err, bambu.ErrUnreachable) || time.Since(began) != 30*time.Second {
				t.Errorf("err = %v after %v", err, time.Since(began))
			}
		})
	})

	t.Run("cancel", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			f := start(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			answerWith(f, bambutest.InternalList, func(r bambutest.InternalRequest) bambutest.InternalAnswer {
				cancel()

				return silent(r)
			})
			c := dialInternal(t, f)
			began := time.Now()

			// Only closing the connection ends the wait before the idle timeout does.
			_, err := c.List(ctx, bambu.FileTimelapse)
			if !errors.Is(err, context.Canceled) || time.Since(began) != 0 {
				t.Errorf("err = %v after %v", err, time.Since(began))
			}
		})
	})
}
