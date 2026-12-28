// Package tunnel is the frames and messages of the file service on port 6000 of
// a printer. Bambu Studio's source has the messages but not the frames, which
// its closed network plugin writes. The frames follow the captures that
// open-bamboo-networking documents in research/06.04-port-6000.md
// (https://github.com/ClusterM/open-bamboo-networking at 09823e9; AGPL, facts
// only, no code or text taken) and the client of ha-bambulab
// (pybambu/media_sources.py).
package tunnel

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Each frame is a 16-byte header of little-endian numbers (payload size, magic,
// frame counter, zero) and the payload. The low three bytes of the magic say
// what a frame of the printer is: a P2S leaves other values than zero in the top
// byte and in the last number, so neither is read.
const (
	headerSize = 16

	// MaxFrame bounds the payload of a received frame.
	MaxFrame = 16 << 20

	MagicLogin      = 0x0101013F
	MagicLoginReply = 0x0001013F
	MagicControl    = 0x0102013F
	MagicReply      = 0x0002013F
	MagicReject     = 0x0003013F

	// MagicChannel selects the low three bytes of a magic.
	MagicChannel = 0x00FFFFFF
)

// Types of messages.
const (
	TypeControl = 0x3001
	TypeSetup   = 0x3003
)

// Commands of the file service, numbered as Bambu Studio numbers them.
const (
	CmdList     = 1
	CmdDownload = 4
	CmdUpload   = 5
)

// UploadStorage is the storage label Bambu Studio uploads into, which is also
// where the URL of a print from the internal storage points.
const UploadStorage = "emmc"

// maxName limits the name of an uploaded file, in bytes.
const maxName = 255

var messageEnd = []byte("\n\n")

// ValidName reports whether name is a file name, without a directory, that a
// file can be uploaded under.
func ValidName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= maxName && utf8.ValidString(name) &&
		!strings.ContainsAny(name, `/\`) && !strings.ContainsFunc(name, unicode.IsControl)
}

// SizeError is the payload size of a frame that announces more than [MaxFrame].
type SizeError uint32

// Error says the size.
func (e SizeError) Error() string { return fmt.Sprintf("a frame of %d bytes", uint32(e)) }

// ReadFrame reads one frame. A payload larger than [MaxFrame] is refused with a
// [SizeError] before anything is allocated for it; any other error is that of r.
func ReadFrame(r io.Reader) (magic uint32, payload []byte, err error) {
	var header [headerSize]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, nil, err
	}

	le := binary.LittleEndian

	size := le.Uint32(header[:])
	if size > MaxFrame {
		return 0, nil, SizeError(size)
	}

	payload = make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return 0, nil, err
	}

	return le.Uint32(header[4:]), payload, nil
}

// WriteFrame writes one frame: the header and then the payload, as Bambu
// Studio's library does.
func WriteFrame(w io.Writer, magic, counter uint32, payload []byte) error {
	var header [headerSize]byte

	le := binary.LittleEndian
	le.PutUint32(header[:], uint32(len(payload)))
	le.PutUint32(header[4:], magic)
	le.PutUint32(header[8:], counter)

	for _, part := range [][]byte{header[:], payload} {
		if _, err := w.Write(part); err != nil {
			return err
		}
	}

	return nil
}

// Request is a message to the printer.
type Request struct {
	Mtype    int    `json:"mtype"`
	Cmdtype  int    `json:"cmdtype"`
	Sequence uint32 `json:"sequence"`
	Req      any    `json:"req"`
}

// Marshal encodes a message the way Bambu Studio does, without escaping the
// characters that only matter inside HTML.
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer

	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(v); err != nil {
		return nil, err
	}

	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// AppendData appends to dst the payload of a message that binary data follows.
func AppendData(dst, message, data []byte) []byte {
	return append(append(append(dst, message...), messageEnd...), data...)
}

// Reply is a message of the printer. A nil field was not there.
type Reply struct {
	Cmdtype  *int            `json:"cmdtype"`
	Sequence *uint32         `json:"sequence"`
	Result   *int            `json:"result"`
	Reply    json.RawMessage `json:"reply"`
}

// ParseReply splits the payload of a frame into its JSON message and the binary
// data that may follow an empty line.
func ParseReply(payload []byte) (reply Reply, data []byte, err error) {
	dec := json.NewDecoder(bytes.NewReader(payload))
	if err := dec.Decode(&reply); err != nil {
		return Reply{}, nil, err
	}

	rest := payload[dec.InputOffset():]
	if data, ok := bytes.CutPrefix(rest, messageEnd); ok {
		return reply, data, nil
	}

	if len(bytes.TrimSpace(rest)) != 0 {
		return Reply{}, nil, fmt.Errorf("%d bytes after the message", len(rest))
	}

	return reply, nil, nil
}
