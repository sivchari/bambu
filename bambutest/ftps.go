package bambutest

import (
	"bufio"
	"cmp"
	"crypto/tls"
	"fmt"
	"io"
	"maps"
	"net"
	"path"
	"slices"
	"strings"
	"time"
)

// The final replies of vsftpd, as a P2S sends them.
const (
	listed      = "226 Directory send OK."
	notListed   = "226 Transfer done (but failed to open directory)."
	transferred = "226 transfer complete"
)

type ftpsState struct {
	files map[string][]byte
	dirs  []string
	// dates are the date fields of listings, by path, where not the usual ones.
	dates map[string]string
	// slashReply answers the listing of a path with a trailing slash, when set.
	slashReply string
	replies    map[string]string
	commands   []string
	truncate   int
	finalDelay time.Duration
}

// PutFile stores a file. Directories exist when a file is below them.
func (p *Printer) PutFile(name string, data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.ftps.files[name] = slices.Clone(data)
}

// SetListDate sets the date fields that a listing shows for the file name, such
// as "Dec 20 18:27" or, without a time of day, "Jan 09  2024". Other files are
// listed as "Jan 02 03:04".
func (p *Printer) SetListDate(name, date string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.ftps.dates[name] = date
}

// MakeDir creates a directory that may stay empty.
func (p *Printer) MakeDir(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.ftps.dirs = append(p.ftps.dirs, path.Clean(name))
}

// File returns the content of the file name and whether there is one.
func (p *Printer) File(name string) ([]byte, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	b, ok := p.ftps.files[name]

	return slices.Clone(b), ok
}

// SetFTPReply answers the FTP command verb with reply instead of performing it.
func (p *Printer) SetFTPReply(verb, reply string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.ftps.replies[verb] = reply
}

// SetSlashListReply answers LIST of a path other than / that ends in a slash
// with reply, as a server that does not take such a path would.
func (p *Printer) SetSlashListReply(reply string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.ftps.slashReply = reply
}

// TruncateUploads drops the last n bytes of every upload, as a full card does.
func (p *Printer) TruncateUploads(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.ftps.truncate = n
}

// DelayTransferReply holds back by d the reply that ends a transfer, as a
// printer that is still writing the file does.
func (p *Printer) DelayTransferReply(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.ftps.finalDelay = d
}

// FTPCommands returns the received FTP command lines without the password.
func (p *Printer) FTPCommands() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.ftps.commands)
}

type ftpSession struct {
	p    *Printer
	conn net.Conn
	// data receives the data connection to port, that of the last passive reply.
	// It is nil without one.
	data     chan net.Conn
	port     int
	loggedIn bool
}

func (s *ftpSession) say(format string, args ...any) {
	_, _ = fmt.Fprintf(s.conn, format+"\r\n", args...)
}

func (p *Printer) serveFTPS(conn net.Conn) {
	s := &ftpSession{p: p, conn: conn}
	defer s.closePassive()

	s.say("220 bambutest is ready")

	r := bufio.NewReader(conn)

	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}

		verb, arg, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		if !s.handle(verb, arg) {
			return
		}
	}
}

func (s *ftpSession) handle(verb, arg string) bool {
	p := s.p

	p.mu.Lock()
	reply, scripted := p.ftps.replies[verb]

	if !scripted && verb == "LIST" && arg != "/" && strings.HasSuffix(arg, "/") {
		reply, scripted = p.ftps.slashReply, p.ftps.slashReply != ""
	}

	if verb != "PASS" {
		p.ftps.commands = append(p.ftps.commands, strings.TrimSpace(verb+" "+arg))
	}
	p.mu.Unlock()

	if scripted {
		s.say("%s", reply)

		return true
	}

	switch verb {
	case "USER":
		s.say("331 send the access code")
	case "PASS":
		p.recordCredential(arg)

		s.loggedIn = arg == p.AccessCode
		if !s.loggedIn {
			s.say("530 wrong access code")

			return true
		}

		s.say("230 access code accepted")
	case "QUIT":
		s.say("221 closing the session")

		return false
	default:
		if !s.loggedIn {
			s.say("530 log in first")

			return true
		}

		s.handleSession(verb, arg)
	}

	return true
}

func (s *ftpSession) handleSession(verb, arg string) {
	p := s.p

	switch verb {
	case "PBSZ", "PROT", "TYPE":
		s.say("200 done")
	case "PASV":
		s.passive()
	case "STOR":
		s.transfer(transferred, func(data net.Conn) {
			b, err := io.ReadAll(data)
			if err != nil {
				return
			}

			p.mu.Lock()
			p.ftps.files[arg] = b[:max(len(b)-p.ftps.truncate, 0)]
			p.mu.Unlock()
		})
	case "RETR":
		b, ok := p.File(arg)
		if !ok {
			s.say("550 no such file")

			return
		}

		s.transfer(transferred, func(data net.Conn) { _, _ = data.Write(b) })
	case "LIST":
		lines, ok := p.list(arg)

		final := listed
		if !ok {
			final = notListed
		}

		s.transfer(final, func(data net.Conn) { _, _ = io.WriteString(data, lines) })
	case "SIZE":
		if b, ok := p.File(arg); ok {
			s.say("213 %d", len(b))
		} else {
			s.say("550 no such file")
		}
	case "DELE":
		p.mu.Lock()
		_, ok := p.ftps.files[arg]
		delete(p.ftps.files, arg)
		p.mu.Unlock()

		if ok {
			s.say("250 deleted")
		} else {
			s.say("550 no such file")
		}
	default:
		s.say("502 the fake printer has no such command")
	}
}

// isDir reports whether dir exists. p.mu is held.
func (p *Printer) isDir(dir string) bool {
	below := func(name string) bool { return strings.HasPrefix(name, dir+"/") }

	return dir == "/" || slices.Contains(p.ftps.dirs, dir) || slices.ContainsFunc(p.ftps.dirs, below) ||
		slices.ContainsFunc(slices.Collect(maps.Keys(p.ftps.files)), below)
}

// list renders a listing the way the printer's server does: a path without a
// trailing slash that is not a directory filters its parent by its last element,
// and matching nothing is success. ok is false when no directory could be
// opened.
func (p *Printer) list(arg string) (lines string, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	dir, filter := path.Clean(arg), ""
	if !strings.HasSuffix(arg, "/") && !p.isDir(dir) {
		dir, filter = path.Dir(dir), path.Base(dir)
	}

	if !p.isDir(dir) {
		return "", false
	}

	entries := map[string]string{}
	prefix := strings.TrimSuffix(dir, "/") + "/"
	add := func(name string, size int) {
		rest, below := strings.CutPrefix(name, prefix)
		// The listed directory itself is not one of its entries.
		if !below || rest == "" {
			return
		}

		child, _, isDir := strings.Cut(rest, "/")

		switch {
		case filter != "" && child != filter:
		case isDir:
			entries[child] = "drwxr-xr-x    2 0        0            4096 Mar 04  2026 " + child
		default:
			date := cmp.Or(p.ftps.dates[name], "Jan 02 03:04")
			entries[child] = fmt.Sprintf("-rwxr-xr-x    1 0        0        %8d %s %s", size, date, child)
		}
	}

	for name, data := range p.ftps.files {
		add(name, len(data))
	}

	for _, name := range p.ftps.dirs {
		add(name+"/", 0)
	}

	var out strings.Builder
	for _, k := range slices.Sorted(maps.Keys(entries)) {
		out.WriteString(entries[k] + "\r\n")
	}

	return out.String(), true
}

// closePassive gives up the port of the last passive reply, and a connection to
// it that no transfer took.
func (s *ftpSession) closePassive() {
	s.p.mu.Lock()
	delete(s.p.ports, s.port)
	s.p.mu.Unlock()

	select {
	case c := <-s.data:
		_ = c.Close()
	default:
	}

	s.data = nil
}

func (s *ftpSession) passive() {
	s.closePassive()

	p, data := s.p, make(chan net.Conn, 1)

	p.mu.Lock()
	p.passivePort++
	port := p.passivePort
	// The port takes one connection.
	p.ports[port] = func(c net.Conn) {
		delete(p.ports, port)
		data <- c
	}
	p.mu.Unlock()

	s.data, s.port = data, port

	// The address is wrong on purpose: clients must use the printer's host.
	s.say("227 Entering Passive Mode (192,0,2,1,%d,%d)", port/256, port%256)
}

// transfer accepts the data connection and requires it to resume the control
// connection's TLS session, as the printer does. final is the reply that ends a
// completed transfer.
func (s *ftpSession) transfer(final string, use func(net.Conn)) {
	if s.data == nil {
		s.say("425 use PASV first")

		return
	}

	defer s.closePassive()

	s.say("150 opening data connection")

	var raw net.Conn

	select {
	case raw = <-s.data:
	case <-time.After(5 * time.Second):
		s.say("425 no data connection")

		return
	}

	data := tls.Server(raw, s.p.ftpsTLS)
	if !s.p.track(data) {
		_ = data.Close()

		return
	}

	defer s.p.untrack(data)

	if err := data.Handshake(); err != nil || !data.ConnectionState().DidResume {
		s.say("522 the data connection did not resume the session")

		return
	}

	use(data)

	_ = data.Close()

	s.p.mu.Lock()
	delay := s.p.ftps.finalDelay
	s.p.mu.Unlock()

	time.Sleep(delay)

	s.say("%s", final)
}
