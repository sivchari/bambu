// Package rtsp relays one RTSP connection of a local program to a server and
// adds the authentication, so that the program is never given the password.
package rtsp

import (
	"bufio"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Limits on what either side may send, far above what RTSP needs.
const (
	maxLine    = 16 << 10
	maxHeaders = 64
	maxBody    = 256 << 10
	maxRetries = 2
	// How long a connection to the relay has to send its first request.
	greetingTimeout = 2 * time.Second
)

var (
	// A server's own address inside a reply.
	authority     = regexp.MustCompile(`rtsps?://[^/\s;,"]+`)
	authParameter = regexp.MustCompile(`(\w+)="?([^",]*)"?`)
)

// message is one RTSP request or response, or one interleaved data packet.
type message struct {
	packet  []byte // set for interleaved data only
	start   string
	headers []string // "Name: value"
	body    []byte
}

func readMessage(r *bufio.Reader) (message, error) {
	first, err := r.Peek(1)
	if err != nil {
		return message{}, fmt.Errorf("read: %w", err)
	}

	// Interleaved data: '$', channel, two bytes of length, payload.
	if first[0] == '$' {
		head, err := r.Peek(4)
		if err != nil {
			return message{}, fmt.Errorf("read packet: %w", err)
		}

		packet := make([]byte, 4+int(binary.BigEndian.Uint16(head[2:])))
		if _, err := io.ReadFull(r, packet); err != nil {
			return message{}, fmt.Errorf("read packet: %w", err)
		}

		return message{packet: packet}, nil
	}

	var m message

	// The start line, then the headers up to an empty line.
	for started := false; ; {
		raw, err := r.ReadSlice('\n')
		if err != nil {
			return message{}, fmt.Errorf("read line: %w", err)
		}

		line := strings.TrimRight(string(raw), "\r\n")
		if !started {
			m.start, started = line, true

			continue
		}

		if line == "" {
			break
		}

		if len(m.headers) == maxHeaders {
			return message{}, errors.New("too many headers")
		}

		m.headers = append(m.headers, line)
	}

	if length := m.header("Content-Length"); length != "" {
		n, err := strconv.Atoi(length)
		if err != nil || n < 0 || n > maxBody {
			return message{}, fmt.Errorf("bad content length %q", length)
		}

		m.body = make([]byte, n)
		if _, err := io.ReadFull(r, m.body); err != nil {
			return message{}, fmt.Errorf("read body: %w", err)
		}
	}

	return m, nil
}

// values returns every value of a header.
func (m message) values(name string) []string {
	var out []string

	for _, h := range m.headers {
		if k, v, ok := strings.Cut(h, ":"); ok && strings.EqualFold(strings.TrimSpace(k), name) {
			out = append(out, strings.TrimSpace(v))
		}
	}

	return out
}

func (m message) header(name string) string {
	if v := m.values(name); len(v) > 0 {
		return v[0]
	}

	return ""
}

func (m *message) setHeader(name, value string) {
	m.headers = slices.DeleteFunc(m.headers, func(h string) bool {
		k, _, ok := strings.Cut(h, ":")

		return ok && strings.EqualFold(strings.TrimSpace(k), name)
	})
	if value != "" {
		m.headers = append(m.headers, name+": "+value)
	}
}

func (m message) bytes() []byte {
	if m.packet != nil {
		return m.packet
	}

	out := []byte(m.start + "\r\n")
	for _, h := range m.headers {
		out = append(out, h+"\r\n"...)
	}

	out = append(out, "\r\n"...)

	return append(out, m.body...)
}

// challenge is what a server asks for in a 401 reply.
type challenge struct {
	digest       bool
	realm, nonce string
	stale        bool
}

func parseChallenge(values []string) (challenge, bool) {
	var found challenge

	ok := false

	for _, v := range values {
		scheme, rest, _ := strings.Cut(v, " ")

		c := challenge{digest: strings.EqualFold(scheme, "Digest")}
		if !c.digest && !strings.EqualFold(scheme, "Basic") {
			continue
		}

		for _, p := range authParameter.FindAllStringSubmatch(rest, -1) {
			switch strings.ToLower(p[1]) {
			case "realm":
				c.realm = p[2]
			case "nonce":
				c.nonce = p[2]
			case "stale":
				c.stale = strings.EqualFold(p[2], "true")
			}
		}

		// Digest is preferred over Basic.
		if !ok || c.digest {
			found, ok = c, true
		}
	}

	return found, ok
}

func (c challenge) authorization(method, uri, username, password string) string {
	if !c.digest {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password))
	}

	hash := func(s string) string {
		sum := md5.Sum([]byte(s))

		return hex.EncodeToString(sum[:])
	}
	response := hash(hash(username+":"+c.realm+":"+password) + ":" + c.nonce + ":" + hash(method+":"+uri))

	return fmt.Sprintf(`Digest username="%s", realm="%s", nonce="%s", uri="%s", response="%s"`,
		username, c.realm, c.nonce, uri, response)
}

// pendingRequest is a request waiting for its response.
type pendingRequest struct {
	request    message
	authorized bool
	retries    int
}

// Relay relays the first local connection that knows its URL to a server.
type Relay struct {
	localURL    string // what the local program is told: rtsp://127.0.0.1:port/token
	upstreamURL string
	upstream    net.Conn
	listener    net.Listener
	username    string
	// password is asked for each time, so that the relay holds no copy of it.
	password func() string

	denied atomic.Bool
	cancel context.CancelFunc
	done   chan struct{}

	mu        sync.Mutex // guards the fields below and writes to upstream
	challenge *challenge
	pending   map[string]*pendingRequest // by CSeq
}

// NewRelay listens on 127.0.0.1 and relays to upstream, a connection to the
// server at upstreamURL that the relay takes over. The caller must call Close.
func NewRelay(ctx context.Context, upstream net.Conn, upstreamURL, username string, password func() string) (*Relay, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}

	// The path element that tells the connection of the caller's program from
	// that of another local one.
	token := strings.ToLower(rand.Text())

	ctx, cancel := context.WithCancel(ctx)
	r := &Relay{
		localURL:    "rtsp://" + listener.Addr().String() + "/" + token,
		upstreamURL: upstreamURL,
		upstream:    upstream,
		listener:    listener,
		username:    username,
		password:    password,
		cancel:      cancel,
		done:        make(chan struct{}),
		pending:     map[string]*pendingRequest{},
	}

	// Closing the connections is what unblocks the reads.
	context.AfterFunc(ctx, func() {
		_ = listener.Close()
		_ = upstream.Close()
	})

	go r.serve(ctx)

	return r, nil
}

// URL is what stands for the server's URL: the local program appends the path of
// a stream to it.
func (r *Relay) URL() string { return r.localURL }

// Denied reports that the server refused the password.
func (r *Relay) Denied() bool { return r.denied.Load() }

// Close stops the relay and waits for its goroutines.
func (r *Relay) Close() {
	r.cancel()
	<-r.done
}

func (r *Relay) serve(ctx context.Context) {
	defer close(r.done)
	defer r.cancel()

	local, br, first, ok := r.accept(ctx)
	if !ok {
		return
	}

	stop := context.AfterFunc(ctx, func() { _ = local.Close() })
	defer stop()

	defer func() { _ = local.Close() }()

	var wg sync.WaitGroup

	// Either side ending ends the whole relay.
	wg.Go(func() {
		defer r.cancel()

		r.fromClient(br, first)
	})
	wg.Go(func() {
		defer r.cancel()

		r.fromServer(local)
	})
	wg.Wait()
}

// accept returns the first connection whose request knows the token.
func (r *Relay) accept(ctx context.Context) (net.Conn, *bufio.Reader, message, bool) {
	for {
		conn, err := r.listener.Accept()
		if err != nil {
			return nil, nil, message{}, false
		}

		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		br := bufio.NewReaderSize(conn, maxLine)

		// A silent stranger must not keep the caller's program waiting.
		var m message
		if err = conn.SetReadDeadline(time.Now().Add(greetingTimeout)); err == nil {
			m, err = readMessage(br)
		}

		stop()

		if err == nil && m.packet == nil && conn.SetReadDeadline(time.Time{}) == nil {
			if parts := strings.Fields(m.start); len(parts) == 3 && strings.HasPrefix(parts[1], r.localURL+"/") {
				return conn, br, m, true
			}
		}

		_ = conn.Close()
	}
}

func (r *Relay) fromClient(br *bufio.Reader, m message) {
	for {
		if err := r.forwardRequest(m); err != nil {
			return
		}

		var err error
		if m, err = readMessage(br); err != nil {
			return
		}
	}
}

func (r *Relay) forwardRequest(m message) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if m.packet != nil {
		return r.write(m)
	}

	method, rest, _ := strings.Cut(m.start, " ")
	uri, version, _ := strings.Cut(rest, " ")

	if tail, ok := strings.CutPrefix(uri, r.localURL); ok {
		m.start = method + " " + r.upstreamURL + tail + " " + version
	}

	m.setHeader("Authorization", "")

	req := &pendingRequest{request: m}
	r.pending[m.header("CSeq")] = req

	return r.sendRequest(req)
}

// sendRequest authorizes and writes a request. r.mu is held.
func (r *Relay) sendRequest(req *pendingRequest) error {
	m := req.request
	m.headers = slices.Clone(m.headers)

	if r.challenge != nil {
		method, rest, _ := strings.Cut(m.start, " ")
		uri, _, _ := strings.Cut(rest, " ")
		m.setHeader("Authorization", r.challenge.authorization(method, uri, r.username, r.password()))
		req.authorized = true
	}

	return r.write(m)
}

func (r *Relay) write(m message) error {
	if _, err := r.upstream.Write(m.bytes()); err != nil {
		return fmt.Errorf("write to printer: %w", err)
	}

	return nil
}

func (r *Relay) fromServer(local net.Conn) {
	br := bufio.NewReaderSize(r.upstream, maxLine)

	for {
		m, err := readMessage(br)
		if err != nil {
			return
		}

		if m.packet == nil {
			forward, err := r.handleResponse(&m)
			if err != nil {
				return
			}

			if !forward {
				continue
			}
		}

		if _, err := local.Write(m.bytes()); err != nil {
			return
		}
	}
}

// handleResponse answers an authentication challenge itself, and otherwise
// makes the response point the local program back at the relay.
func (r *Relay) handleResponse(m *message) (forward bool, err error) {
	if status := strings.Fields(m.start); len(status) >= 2 && status[1] == "401" {
		retried, err := r.answerChallenge(*m)
		if retried || err != nil {
			return false, err
		}

		r.denied.Store(true)

		return true, nil
	}

	r.mu.Lock()
	delete(r.pending, m.header("CSeq"))
	r.mu.Unlock()

	for i, h := range m.headers {
		m.headers[i] = authority.ReplaceAllLiteralString(h, r.localURL)
	}

	if len(m.body) > 0 {
		m.body = authority.ReplaceAllLiteral(m.body, []byte(r.localURL))
		m.setHeader("Content-Length", strconv.Itoa(len(m.body)))
	}

	return true, nil
}

// answerChallenge repeats the request with credentials, once unless the server
// says that only its nonce expired.
func (r *Relay) answerChallenge(m message) (retried bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	req, ok := r.pending[m.header("CSeq")]
	c, known := parseChallenge(m.values("WWW-Authenticate"))

	if !ok || !known || (req.authorized && !c.stale) || req.retries >= maxRetries {
		return false, nil
	}

	r.challenge = &c
	req.retries++

	return true, r.sendRequest(req)
}
