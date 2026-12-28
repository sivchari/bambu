// Package bambutest provides a fake Bambu Lab printer for tests, as
// net/http/httptest does for HTTP. It serves MQTT, implicit FTPS, the port 6000
// camera or file service and RTSPS over connections in memory, which only
// [Printer.DialContext] opens. In a [testing/synctest] bubble, make the printer
// inside the bubble.
//
// It serves tests of this module and of programs built on it. It does not act a
// printer out: apart from stored files, what it holds stays as set, whatever
// commands arrive. It may change between versions of the module.
package bambutest

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"slices"
	"strconv"
	"sync"
	"syscall"

	"github.com/sivchari/bambu"
	"github.com/sivchari/bambu/internal/testca"
)

// Defaults of a new printer.
const (
	DefaultSerial     = "22E8AJ000000001"
	DefaultAccessCode = "12345678"
)

// Printer is a fake printer. The exported fields may be changed until Start.
type Printer struct {
	// Serial is the serial number. Its first three characters choose the model,
	// as [bambu.ModelBySerial] does.
	Serial string
	// AccessCode is the access code the printer accepts.
	AccessCode string
	// CertificateName is the device the certificate names. Empty means Serial.
	CertificateName string
	// UntrustedCertificate signs the certificate with an authority that RootCAs
	// does not contain.
	UntrustedCertificate bool
	// Certificates holds, by the printer's port (8883, 990, 6000 or 322), what
	// that service presents instead of the printer's certificate. Each chain is
	// sent as it is.
	Certificates map[int]tls.Certificate
	// Status holds the fields of the full status report. After Start,
	// [Printer.SetStatus] changes it.
	Status map[string]any

	ca *testca.CA
	// ftpsTLS also serves the data connections, which resume the session of the
	// control connection.
	ftpsTLS *tls.Config

	wg sync.WaitGroup

	mu     sync.Mutex
	closed bool
	// ports takes the connections to each port listened on; its functions are
	// called with mu held.
	ports map[int]func(net.Conn)
	// passivePort is the port of the last passive FTP reply.
	passivePort int
	conns       map[net.Conn]struct{}

	credentials []string
	appBytes    int

	mqtt   mqttState
	ftps   ftpsState
	camera cameraState
	// internal is the storage built into the printer.
	internal internalState
	rtsp     rtspState
}

// NewPrinter starts a printer with the default serial number, access code and
// status. The caller should call Close when finished.
func NewPrinter() *Printer {
	p := NewUnstartedPrinter()
	p.Start()

	return p
}

// NewUnstartedPrinter returns a printer to configure and then Start. The methods
// that set what it stores or answers may be called before Start too.
func NewUnstartedPrinter() *Printer {
	p := &Printer{
		Serial:     DefaultSerial,
		AccessCode: DefaultAccessCode,
		Status:     DefaultStatus(),
		ca:         testca.New(),
		ports:      map[int]func(net.Conn){},
		conns:      map[net.Conn]struct{}{},
		// Any number above those of the services.
		passivePort: 50000,
	}
	p.mqtt.subscribers = map[*mqttConn]struct{}{}
	p.ftps.files = map[string][]byte{}
	p.ftps.dates = map[string]string{}
	p.ftps.replies = map[string]string{}
	p.camera.frame = []byte("\xff\xd8fake jpeg\xff\xd9")

	return p
}

// Start makes the printer listen. It panics when it cannot make its
// certificates, and must be called only once.
//
// As on a real printer, an intermediate authority signed by the one of RootCAs
// issues the printer's certificate. Port 6000 sends that certificate alone, as a
// P2S does; the other ports send the intermediate after it.
func (p *Printer) Start() {
	root := p.ca
	if p.UntrustedCertificate {
		root = testca.New()
	}

	device := root.Intermediate("fake device CA")
	alone := device.Issue(cmp.Or(p.CertificateName, p.Serial))
	chain := alone
	chain.Certificate = [][]byte{alone.Certificate[0], device.Certificate().Raw}

	p.ftpsTLS = p.serverConfig(990, chain)
	p.mqtt.status = p.Status

	p.listen(8883, p.serverConfig(8883, chain), p.serveMQTT)
	p.listen(990, p.ftpsTLS, p.serveFTPS)
	p.listen(6000, p.serverConfig(6000, alone), p.serveCamera)
	p.listen(322, p.serverConfig(322, chain), p.serveRTSP)
}

// serverConfig returns the TLS configuration of the service on a port of the
// printer, which presents own unless Certificates says otherwise.
func (p *Printer) serverConfig(port int, own tls.Certificate) *tls.Config {
	if other, ok := p.Certificates[port]; ok {
		own = other
	}

	return &tls.Config{Certificates: []tls.Certificate{own}, MinVersion: tls.VersionTLS12}
}

// Close stops the printer and waits for its goroutines.
func (p *Printer) Close() {
	p.mu.Lock()
	p.closed = true

	for c := range p.conns {
		_ = c.Close()
	}
	p.mu.Unlock()

	p.wg.Wait()
}

// Config returns a new description of this printer, ready to connect to.
func (p *Printer) Config() *bambu.Printer {
	return &bambu.Printer{
		// The name never resolves, so a connection that does not go through
		// DialContext fails.
		Host:        "printer.invalid",
		Serial:      p.Serial,
		AccessCode:  bambu.NewAccessCode(p.AccessCode),
		RootCAs:     p.RootCAs(),
		DialContext: p.DialContext,
	}
}

// DialContext connects to this printer whatever the host of addr is, over a
// connection in memory. It reaches the ports of a real printer and those of its
// passive FTP replies, and refuses any other.
func (p *Printer) DialContext(ctx context.Context, _, addr string) (net.Conn, error) {
	_, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("bambutest: %w", err)
	}

	port, err := strconv.Atoi(portText)
	if err != nil {
		return nil, fmt.Errorf("bambutest: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("bambutest: dial %s: %w", addr, err)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	accept := p.ports[port]
	if accept == nil || p.closed {
		return nil, fmt.Errorf("bambutest: dial %s: %w", addr, syscall.ECONNREFUSED)
	}

	client, server := pipe(port)
	accept(server)

	return client, nil
}

// RootCAs returns the authority that signs the printer's certificate.
func (p *Printer) RootCAs() *x509.CertPool { return p.ca.Pool() }

// Credentials returns every access code any service received.
func (p *Printer) Credentials() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.credentials)
}

// ReceivedBytes returns the number of bytes clients sent inside TLS.
func (p *Printer) ReceivedBytes() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.appBytes
}

func (p *Printer) recordCredential(code string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.credentials = append(p.credentials, code)
}

type countingConn struct {
	net.Conn

	p *Printer
}

func (c countingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)

	c.p.mu.Lock()
	c.p.appBytes += n
	c.p.mu.Unlock()

	return n, err
}

// listen speaks TLS on the connections to a port and hands each one to serve.
func (p *Printer) listen(port int, cfg *tls.Config, serve func(net.Conn)) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.ports[port] = func(raw net.Conn) {
		conn := tls.Server(raw, cfg)
		p.conns[conn] = struct{}{}

		p.wg.Go(func() {
			defer p.untrack(conn)

			if err := conn.Handshake(); err != nil {
				return
			}

			serve(countingConn{Conn: conn, p: p})
		})
	}
}

func (p *Printer) track(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return false
	}

	p.conns[c] = struct{}{}

	return true
}

func (p *Printer) untrack(c net.Conn) {
	p.mu.Lock()
	delete(p.conns, c)
	p.mu.Unlock()

	_ = c.Close()
}
