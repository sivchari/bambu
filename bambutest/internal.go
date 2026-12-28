package bambutest

// The file service that newer printers run on port 6000 for the storage built
// into them. The other models send camera pictures on that port, and answer a
// login to the file service with nothing.

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/sivchari/bambu"
)

// The kinds of frame of the file service.
const (
	loginMagic      = 0x0101013F
	loginReplyMagic = 0x0001013F
	controlMagic    = 0x0102013F
	replyMagic      = 0x0002013F
	rejectMagic     = 0x0003013F
)

// Values of [InternalRequest.Command]: the two handshake steps, and the commands
// the fake serves.
const (
	InternalLogin    = -2
	InternalSetup    = -1
	InternalList     = 1
	InternalDownload = 4
	InternalUpload   = 5
)

// InternalHistory is where uploaded files land.
const InternalHistory = "/userdata/model/history"

const (
	timelapseTree = "/userdata/media/timelapse/"
	modelTree     = "/userdata/model/"

	// The sizes a printer was seen to use for download and upload pieces.
	downloadPiece = 20 * 1024
	uploadPieceKB = 255

	maxInternalFrame = 8 << 20
)

// InternalRequest is one frame a client sent to the file service.
type InternalRequest struct {
	// Command is a value such as InternalList.
	Command  int
	Sequence uint32
	// Req holds the request's fields; for InternalLogin it has user and code.
	Req map[string]any
	// Data is what followed the message.
	Data []byte
}

// Reply returns the frame that answers r with a result code, a reply body and
// binary data, both of which may be nil.
func (r InternalRequest) Reply(result int, reply any, data []byte) []byte {
	message := map[string]any{"cmdtype": r.Command, "mtype": 0x3001, "sequence": r.Sequence, "result": result}
	if reply != nil {
		message["reply"] = reply
	}

	payload, err := json.Marshal(message)
	if err != nil {
		panic("bambutest: " + err.Error())
	}

	if data != nil {
		payload = append(append(payload, "\n\n"...), data...)
	}

	return internalFrame(replyMagic, payload)
}

// internalFrame returns a frame with the given magic and payload.
func internalFrame(magic uint32, payload []byte) []byte {
	le := binary.LittleEndian
	frame := make([]byte, 16, 16+len(payload))
	le.PutUint32(frame, uint32(len(payload)))
	le.PutUint32(frame[4:], magic)
	le.PutUint32(frame[8:], 1)

	return append(frame, payload...)
}

// InternalAnswer is what the file service sends for a request.
type InternalAnswer struct {
	// Send is written to the connection as it is, such as what
	// [InternalRequest.Reply] returns.
	Send []byte
	// HangUp closes the connection afterwards.
	HangUp bool
}

// InternalScript answers a frame instead of the printer. With ok false the frame
// is served normally.
type InternalScript func(InternalRequest) (answer InternalAnswer, ok bool)

type internalFile struct {
	data     []byte
	modified time.Time
}

type internalState struct {
	files    map[string]internalFile
	requests []InternalRequest
	script   InternalScript
	sessions int
	pieceKB  int
}

// PutInternalFile stores a file in the internal storage.
func (p *Printer) PutInternalFile(name string, data []byte, modified time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.internal.files == nil {
		p.internal.files = map[string]internalFile{}
	}

	p.internal.files[name] = internalFile{data: slices.Clone(data), modified: modified}
}

// InternalFile returns a file of the internal storage.
func (p *Printer) InternalFile(name string) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	f, ok := p.internal.files[name]

	return slices.Clone(f.data), ok
}

// ScriptInternal sets what answers the frames sent to the file service.
func (p *Printer) ScriptInternal(s InternalScript) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.internal.script = s
}

// SetInternalPieceSize sets the size in KiB of the pieces an upload is asked to
// be sent in.
func (p *Printer) SetInternalPieceSize(kib int) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.internal.pieceKB = kib
}

// InternalRequests returns the frames the file service received.
func (p *Printer) InternalRequests() []InternalRequest {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.internal.requests)
}

// InternalSessions returns how many logins the file service received.
func (p *Printer) InternalSessions() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.internal.sessions
}

// internalConn is one session with the file service.
type internalConn struct {
	p      *Printer
	conn   net.Conn
	upload *pendingUpload
}

type pendingUpload struct {
	sequence uint32
	name     string
	total    int
	data     []byte
}

// serveInternal serves a connection that began with the header of a login.
func (p *Printer) serveInternal(conn net.Conn, header []byte) {
	// The camera models hold such a connection without a word.
	if model, _ := bambu.ModelBySerial(p.Serial); model.Camera == bambu.CameraJPEG {
		_, _ = io.Copy(io.Discard, conn)

		return
	}

	c := &internalConn{p: p, conn: conn}
	stream := io.MultiReader(bytes.NewReader(header), conn)
	loggedIn := false

	for {
		magic, payload, ok := readInternalFrame(stream)
		if !ok {
			return
		}

		var (
			request InternalRequest
			answer  InternalAnswer
		)

		switch {
		case !loggedIn:
			if magic != loginMagic || len(payload) != 16 {
				return
			}

			request = c.login(payload)
			if request.Req["user"] != "bblp" || request.Req["code"] != p.AccessCode {
				reject := []byte{0xFF, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0}
				answer = InternalAnswer{Send: internalFrame(rejectMagic, reject), HangUp: true}
			} else {
				answer = InternalAnswer{Send: internalFrame(loginReplyMagic, make([]byte, 4))}
			}

			loggedIn = true
		case magic != controlMagic:
			return
		default:
			if request, ok = parseInternalRequest(payload); !ok {
				return
			}
		}

		p.mu.Lock()
		p.internal.requests = append(p.internal.requests, request)
		script := p.internal.script
		p.mu.Unlock()

		scripted := false

		if script != nil {
			var a InternalAnswer
			if a, scripted = script(request); scripted {
				answer = a
			}
		}

		if !scripted && request.Command != InternalLogin {
			answer = c.serve(request)
		}

		if _, err := conn.Write(answer.Send); err != nil {
			return
		}

		if answer.HangUp {
			return
		}
	}
}

func readInternalFrame(r io.Reader) (magic uint32, payload []byte, ok bool) {
	header := make([]byte, 16)
	if _, err := io.ReadFull(r, header); err != nil {
		return 0, nil, false
	}

	le := binary.LittleEndian

	size := le.Uint32(header)
	if size > maxInternalFrame {
		return 0, nil, false
	}

	payload = make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, false
	}

	return le.Uint32(header[4:]), payload, true
}

func (c *internalConn) login(payload []byte) InternalRequest {
	field := func(b []byte) string { return string(bytes.TrimRight(b, "\x00")) }
	code := field(payload[8:])
	c.p.recordCredential(code)

	c.p.mu.Lock()
	c.p.internal.sessions++
	c.p.mu.Unlock()

	return InternalRequest{Command: InternalLogin, Req: map[string]any{"user": field(payload[:8]), "code": code}}
}

func parseInternalRequest(payload []byte) (InternalRequest, bool) {
	var message struct {
		Mtype    int            `json:"mtype"`
		Cmdtype  int            `json:"cmdtype"`
		Sequence uint32         `json:"sequence"`
		Req      map[string]any `json:"req"`
	}

	dec := json.NewDecoder(bytes.NewReader(payload))
	if err := dec.Decode(&message); err != nil {
		return InternalRequest{}, false
	}

	request := InternalRequest{Command: message.Cmdtype, Sequence: message.Sequence, Req: maps.Clone(message.Req)}
	if data, ok := bytes.CutPrefix(payload[dec.InputOffset():], []byte("\n\n")); ok {
		request.Data = data
	}

	switch message.Mtype {
	case 0x3003:
		request.Command = InternalSetup

		return request, true
	case 0x3001:
		return request, true
	default:
		return InternalRequest{}, false
	}
}

// serve answers a request as a printer does.
func (c *internalConn) serve(r InternalRequest) InternalAnswer {
	switch r.Command {
	case InternalSetup:
		reply := []byte(`{"mtype":12291,"sequence":0,"result":0,"reply":{}}`)

		return InternalAnswer{Send: internalFrame(replyMagic, reply)}
	case InternalList:
		return c.list(r)
	case InternalDownload:
		return c.download(r)
	case InternalUpload:
		return c.receive(r)
	default:
		// A printer does not answer a command it does not know.
		return InternalAnswer{}
	}
}

func (c *internalConn) list(r InternalRequest) InternalAnswer {
	tree := ""

	switch r.Req["type"] {
	case "timelapse":
		tree = timelapseTree
	case "model":
		tree = modelTree
	default:
		return InternalAnswer{Send: r.Reply(2, nil, nil)}
	}

	if r.Req["storage"] != "internal" {
		return InternalAnswer{Send: r.Reply(17, nil, nil)}
	}

	entries := []any{}

	c.p.mu.Lock()
	for _, name := range slices.Sorted(maps.Keys(c.p.internal.files)) {
		if !strings.HasPrefix(name, tree) {
			continue
		}

		f := c.p.internal.files[name]
		entries = append(entries, map[string]any{
			"name": path.Base(name), "path": name, "time": f.modified.Unix(), "size": len(f.data),
		})
	}
	c.p.mu.Unlock()

	return InternalAnswer{Send: r.Reply(0, map[string]any{"file_lists": entries}, nil)}
}

func (c *internalConn) download(r InternalRequest) InternalAnswer {
	name, _ := r.Req["path"].(string)

	data, ok := c.p.InternalFile(name)
	if !ok {
		return InternalAnswer{Send: r.Reply(15, map[string]any{"file": name}, nil)}
	}

	sum := md5.Sum(data)

	var send []byte

	for offset := 0; ; offset += downloadPiece {
		piece := data[offset:min(offset+downloadPiece, len(data))]
		reply := map[string]any{"offset": offset, "total": len(data), "size": len(piece)}
		result := 1

		last := offset+len(piece) == len(data)
		if last {
			result, reply["file_md5"] = 0, hex.EncodeToString(sum[:])
		}

		// The header as a P2S sends it for a download: the top byte of the magic
		// and the last four bytes are not zero, not the same from frame to frame
		// and mean nothing.
		frame, n := r.Reply(result, reply, piece), offset/downloadPiece
		frame[7] = byte(n%255) + 1
		binary.LittleEndian.PutUint32(frame[12:], 0x9E3779B9*uint32(n+1))
		send = append(send, frame...)

		if last {
			return InternalAnswer{Send: send}
		}
	}
}

// receive takes the announcement of an upload or one of its pieces. Only the
// announcement and the last piece are answered.
func (c *internalConn) receive(r InternalRequest) InternalAnswer {
	number := func(key string) int {
		n, _ := r.Req[key].(float64)

		return int(n)
	}

	if _, announces := r.Req["total"]; announces {
		name, _ := r.Req["path"].(string)
		if r.Req["storage"] != "emmc" || r.Req["type"] != "model" || name == "" {
			return InternalAnswer{Send: r.Reply(17, nil, nil)}
		}

		// Only the last element of the path counts.
		name = path.Join(InternalHistory, path.Base(name))
		c.upload = &pendingUpload{sequence: r.Sequence, name: name, total: number("total")}

		c.p.mu.Lock()
		_, exists := c.p.internal.files[name]
		pieceKB := c.p.internal.pieceKB
		c.p.mu.Unlock()

		if pieceKB == 0 {
			pieceKB = uploadPieceKB
		}

		result := 1
		if exists {
			result = 19
		}

		return InternalAnswer{Send: r.Reply(result, map[string]any{"chunk_size": pieceKB, "offset": 0}, nil)}
	}

	u := c.upload
	if u == nil || u.sequence != r.Sequence || number("offset") != len(u.data) || number("size") != len(r.Data) {
		return InternalAnswer{Send: r.Reply(2, nil, nil), HangUp: true}
	}

	u.data = append(u.data, r.Data...)

	want, last := r.Req["file_md5"].(string)
	if !last {
		return InternalAnswer{}
	}

	c.upload = nil

	sum := md5.Sum(u.data)

	switch {
	case len(u.data) != u.total:
		return InternalAnswer{Send: r.Reply(12, nil, nil)}
	case hex.EncodeToString(sum[:]) != want:
		return InternalAnswer{Send: r.Reply(23, nil, nil)}
	}

	c.p.mu.Lock()
	if c.p.internal.files == nil {
		c.p.internal.files = map[string]internalFile{}
	}

	c.p.internal.files[u.name] = internalFile{data: u.data, modified: time.Now()}
	c.p.mu.Unlock()

	return InternalAnswer{Send: r.Reply(0, nil, nil)}
}
