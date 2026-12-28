package files

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sivchari/bambu/internal/conn"
	"github.com/sivchari/bambu/internal/tunnel"
)

func FuzzTunnelFrame(f *testing.F) {
	frame := func(payload string) []byte {
		var b bytes.Buffer
		if err := tunnel.WriteFrame(&b, tunnel.MagicReply, 0, []byte(payload)); err != nil {
			f.Fatal(err)
		}

		return b.Bytes()
	}

	f.Add(frame(`{"cmdtype":1,"sequence":1,"result":0,"reply":{"file_lists":[{"path":"/a","size":1,"time":2}]}}`))
	f.Add(frame("{\"cmdtype\":4,\"sequence\":1,\"result\":0,\"reply\":{\"offset\":0,\"total\":2,\"size\":2}}\n\nab"))
	f.Add(frame(`{"cmdtype":256,"notify":{}}`))
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})

	f.Fuzz(func(t *testing.T, stream []byte) {
		_, payload, err := tunnel.ReadFrame(bytes.NewReader(stream))
		if err != nil {
			return
		}

		reply, data, err := tunnel.ParseReply(payload)
		if err != nil {
			return
		}

		if len(data) > len(payload) {
			t.Fatalf("%d bytes of data in a payload of %d", len(data), len(payload))
		}

		files, err := parseFileList(&reply)
		if err == nil {
			for _, file := range files {
				if !conn.ValidPath(file.Path) || strings.HasSuffix(file.Path, "/") || file.Size < 0 {
					t.Fatalf("accepted %q of %d bytes", file.Path, file.Size)
				}
			}
		}
	})
}
