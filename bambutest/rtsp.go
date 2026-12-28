package bambutest

import (
	"bufio"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
)

const (
	rtspRealm = "fake printer"
	rtspNonce = "5f2b8c1d0a9e"
)

// RTSPRequest is a request the RTSPS service received.
type RTSPRequest struct {
	Method string
	URI    string
	// Authorized reports whether the request carried a correct digest.
	Authorized bool
}

type rtspState struct {
	requests []RTSPRequest
}

// RTSPRequests returns the received RTSP requests.
func (p *Printer) RTSPRequests() []RTSPRequest {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.rtsp.requests)
}

// serveRTSP speaks enough RTSP for one client: digest authentication, then the
// frame of SetFrame as a single interleaved packet after PLAY.
func (p *Printer) serveRTSP(conn net.Conn) {
	r := bufio.NewReader(conn)
	tp := textproto.NewReader(r)

	for {
		// Clients send interleaved data of their own between requests.
		if head, err := r.Peek(4); err == nil && head[0] == '$' {
			if _, err := io.CopyN(io.Discard, r, 4+int64(binary.BigEndian.Uint16(head[2:]))); err != nil {
				return
			}

			continue
		}

		line, err := tp.ReadLine()
		if err != nil {
			return
		}

		header, err := tp.ReadMIMEHeader()
		if err != nil {
			return
		}

		if n, _ := strconv.Atoi(header.Get("Content-Length")); n > 0 {
			if _, err := io.CopyN(io.Discard, r, int64(n)); err != nil {
				return
			}
		}

		method, rest, _ := strings.Cut(line, " ")
		uri, _, _ := strings.Cut(rest, " ")
		ok := p.digestOK(method, header.Get("Authorization"))

		p.mu.Lock()
		p.rtsp.requests = append(p.rtsp.requests, RTSPRequest{Method: method, URI: uri, Authorized: ok})
		p.mu.Unlock()

		if !ok {
			fmt.Fprintf(conn, "RTSP/1.0 401 Unauthorized\r\nCSeq: %s\r\nWWW-Authenticate: Digest realm=%q, nonce=%q\r\n\r\n",
				header.Get("Cseq"), rtspRealm, rtspNonce)

			continue
		}

		// Like a real server, DESCRIBE names the stream by its own address.
		var extra, body string

		if method == "DESCRIBE" {
			base := "rtsps://" + conn.LocalAddr().String() + "/streaming/live/1/"
			body = "v=0\r\nm=video 0 RTP/AVP 96\r\na=control:" + base + "trackID=1\r\n"
			extra = fmt.Sprintf("Content-Base: %s\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n", base, len(body))
		}

		fmt.Fprintf(conn, "RTSP/1.0 200 OK\r\nCSeq: %s\r\nSession: 1\r\n%s\r\n%s", header.Get("Cseq"), extra, body)

		if method == "PLAY" {
			frame := p.frame()
			packet := binary.BigEndian.AppendUint16([]byte{'$', 0}, uint16(len(frame)))
			_, _ = conn.Write(append(packet, frame...))
		}
	}
}

func (p *Printer) digestOK(method, authorization string) bool {
	params, ok := strings.CutPrefix(authorization, "Digest ")
	if !ok {
		return false
	}

	fields := map[string]string{}

	for part := range strings.SplitSeq(params, ", ") {
		k, v, _ := strings.Cut(part, "=")
		fields[k] = strings.Trim(v, `"`)
	}

	hash := func(s string) string {
		sum := md5.Sum([]byte(s))

		return hex.EncodeToString(sum[:])
	}

	want := hash(hash("bblp:"+rtspRealm+":"+p.AccessCode) + ":" + rtspNonce + ":" + hash(method+":"+fields["uri"]))

	return fields["username"] == "bblp" && fields["response"] == want
}
