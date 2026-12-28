package bambutest

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"slices"
)

type cameraState struct {
	frame  []byte
	header []byte
}

// SetFrame sets the JPEG both cameras send.
func (p *Printer) SetFrame(jpeg []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.camera.frame = slices.Clone(jpeg)
}

// SetFrameHeader replaces the 16-byte header of the JPEG protocol.
func (p *Printer) SetFrameHeader(header []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.camera.header = slices.Clone(header)
}

func (p *Printer) frame() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.camera.frame)
}

// serveCamera serves port 6000, which carries either the camera protocol or the
// file service of the internal storage.
func (p *Printer) serveCamera(conn net.Conn) {
	login := make([]byte, 80)
	// The header of a file service login is as long as the start of the camera's.
	if _, err := io.ReadFull(conn, login[:16]); err != nil {
		return
	}

	if binary.LittleEndian.Uint32(login[4:]) == loginMagic {
		p.serveInternal(conn, login[:16])

		return
	}

	if _, err := io.ReadFull(conn, login[16:]); err != nil {
		return
	}

	field := func(b []byte) string { return string(bytes.TrimRight(b, "\x00")) }

	code := field(login[48:80])
	p.recordCredential(code)

	le := binary.LittleEndian
	if le.Uint32(login) != 0x40 || le.Uint32(login[4:]) != 0x3000 || field(login[16:48]) != "bblp" || code != p.AccessCode {
		return
	}

	frame := p.frame()

	p.mu.Lock()
	header := slices.Clone(p.camera.header)
	p.mu.Unlock()

	if header == nil {
		header = make([]byte, 16)
		le.PutUint32(header, uint32(len(frame)))
		le.PutUint32(header[8:], 1)
	}

	if _, err := conn.Write(append(header, frame...)); err != nil {
		return
	}

	// The printer keeps streaming; wait for the client to hang up.
	_, _ = io.Copy(io.Discard, conn)
}
