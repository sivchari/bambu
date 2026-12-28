package bambu

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	mathrand "math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sivchari/bambu/internal/conn"
	"github.com/sivchari/bambu/internal/mqtt"
)

const (
	// Reports without the msg field count as full when they have this many
	// fields; a full report has far more and a partial one far fewer.
	fullReportFields = 20

	// The HMS entry of [verifyFailed].
	verifyFailedAttr = 0x05000500
	verifyFailedCode = 0x00010007
)

// waiter waits for what one command comes to.
type waiter struct {
	command string
	// sent is the body of the command, which a reply may echo.
	sent object
	// answer is the field whose presence makes a reply the answer of a query,
	// which need not say that it succeeded.
	answer string
	// asks marks a command that only asks, which a dry run sends too.
	asks bool
	// shows tells whether a status report shows the command carried out, for a
	// command that may go unanswered. It is set once the command is sent, so
	// that no earlier report counts. Guarded by Client.mu.
	shows  func(report object) bool
	result chan outcome
	// alreadyRefused is set when the HMS entry was there before the command.
	alreadyRefused bool
}

// outcome is what a command came to: the reply that decided it, or an error and
// no reply.
type outcome struct {
	reply object
	err   error
}

// resolve records what the command came to. Only the first call counts.
func (w *waiter) resolve(reply object, err error) {
	if err != nil {
		reply = nil
	}

	select {
	case w.result <- outcome{reply, err}:
	default:
	}
}

// Client is a connection to one printer, for its status and for control. It is
// safe for concurrent use. A lost connection is not reopened; dial again.
//
// The control methods fail with [ErrUnsupported] on a printer of an unknown
// model or one that lacks what they control, with [ErrInvalidArgument] on a bad
// value and with [ErrState] when the printer cannot do it as it is now or has
// not said enough to tell (see [Status.Complete]); nothing is sent then. A
// command that was sent fails
// with a [CommandError]. Each one is limited, the sending and the wait for its
// reply together, by the deadline of its context, or to 10 seconds without one.
type Client struct {
	*connection
	// dry makes the control methods send nothing.
	dry bool
}

// connection is what a client and its dry runs share.
type connection struct {
	serial string
	model  Model
	// rack is set when either the configured model or the serial number says
	// that the printer has a nozzle rack.
	rack bool

	session *mqtt.Client

	mu    sync.Mutex
	state object
	// snap is what state says. It is replaced, never changed.
	snap       *snapshot
	complete   bool
	receivedAt time.Time
	firmware   string
	// mainboardFirmware is the version of the X1 series' second processor.
	mainboardFirmware string
	reports           int // reports carrying gcode_state
	full              int // full reports
	changed           chan struct{}
	waiters           map[string]*waiter
	sequence          int
}

// Dial connects to the printer, subscribes to its reports and waits for its
// status. The access code is sent only after the printer proved its serial
// number, unless p.InsecureSkipVerify is set.
//
// Dial gives up after 10 seconds without a connection and after 15 seconds
// without a status, or sooner when ctx ends. It fails with
// [ErrInvalidArgument], [ErrCertificate], [ErrAccessCode], [ErrUnreachable] or
// [ErrNoReply].
func Dial(ctx context.Context, p *Printer) (*Client, error) {
	link := conn.Printer{
		Host: p.Host, Serial: p.Serial, RootCAs: p.RootCAs,
		InsecureSkipVerify: p.InsecureSkipVerify, DialContext: p.DialContext,
	}
	if err := link.Validate(); err != nil {
		return nil, err
	}

	trust, err := link.Trust()
	if err != nil {
		return nil, err
	}

	m := ModelOf(p)
	bySerial, _ := ModelBySerial(p.Serial)

	c := &Client{connection: &connection{
		serial:   p.Serial,
		model:    m,
		rack:     m.NozzleRack || bySerial.NozzleRack,
		state:    object{},
		changed:  make(chan struct{}),
		waiters:  map[string]*waiter{},
		sequence: 100000 + mathrand.IntN(100_000_000),
	}}
	c.snap = c.parse()

	if err := c.connect(ctx, trust, p.AccessCode); err != nil {
		return nil, err
	}

	// The reply arrives before the status, so the version is known afterwards.
	err = c.publish(ctx, "info", object{"sequence_id": c.nextSequence(), "command": "get_version"}, 0)
	if err == nil {
		statusCtx, cancel := context.WithTimeout(ctx, statusTimeout)
		defer cancel()

		_, err = c.Refresh(statusCtx)
	}

	if err != nil {
		return nil, errors.Join(err, c.Close())
	}

	return c, nil
}

// connect opens the MQTT connection and subscribes to the printer's reports.
func (c *Client) connect(ctx context.Context, trust *conn.Trust, code AccessCode) error {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	// The access code is sent only on a connection on which the printer has
	// proved its identity.
	tlsConn, err := trust.Dial(ctx, conn.MQTTPort)
	if err == nil {
		c.session, err = mqtt.Connect(ctx, tlsConn, "bambu-"+rand.Text()[:10], conn.Username, code.Reveal(), c.onMessage)
	}

	var refusal mqtt.ConnectError

	switch {
	case errors.As(err, &refusal) && (refusal == mqtt.BadCredentials || refusal == mqtt.NotAuthorized):
		return fmt.Errorf("%w: %w", ErrAccessCode, err)
	case errors.Is(err, ErrCertificate):
		return err
	case ctx.Err() != nil:
		return fmt.Errorf("%w: %w", ErrUnreachable, ctx.Err())
	case err != nil:
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	}

	if err := c.session.Subscribe(ctx, "device/"+c.serial+"/report"); err != nil {
		return errors.Join(fmt.Errorf("%w: subscribe: %w", ErrUnreachable, err), c.Close())
	}

	return nil
}

// DryRun returns a client on the same connection whose control methods make
// every check and send nothing, so that a caller can refuse before it has a
// person confirm. What only asks the printer something still does:
// [Client.Refresh], [Client.FlowProfiles] and [Client.PlanRackPrint]. Closing
// either client closes the connection.
func (c *Client) DryRun() *Client { return &Client{connection: c.connection, dry: true} }

// Close disconnects. It may be called more than once.
func (c *Client) Close() error {
	c.session.Close()

	return nil
}

// Done is closed when the connection is lost or closed.
func (c *Client) Done() <-chan struct{} { return c.session.Done() }

// Err returns nil until Done is closed, and then why the connection ended: an
// error that wraps [ErrUnreachable], and [net.ErrClosed] after [Client.Close].
func (c *Client) Err() error {
	if err := c.session.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	}

	return nil
}

// Model returns the printer's model.
func (c *Client) Model() Model { return c.model }

// Changed returns a channel that is closed at the next status report. Call it
// before Status to not miss an update.
func (c *Client) Changed() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.changed
}

// Status returns the status as last reported, without contacting the printer.
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()

	// A status of its own for every caller, who may change what it holds.
	return c.parse().Status
}

// latest returns what commands are judged by, which the caller must not change.
func (c *Client) latest() *snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.snap
}

// parse reads the merged reports. c.mu is held.
func (c *Client) parse() *snapshot {
	s := parseStatus(c.state, c.model)
	s.Complete = c.complete
	s.ReceivedAt = c.receivedAt
	s.FirmwareVersion = c.firmware

	// The model or the serial number says so, whatever the report does.
	if c.rack && s.Rack == nil {
		s.Rack = &Rack{}
	}

	return s
}

// Refresh asks the printer for its complete status and returns it. When only
// partial reports arrive, it returns what is known 3 seconds after the
// first of them. Without a deadline it waits at most 15 seconds.
//
// Reports are not matched to the request: one that was already on its way, full
// or partial, counts as the answer, so the returned status may predate the call.
//
// The printer documentation advises against asking a P1P more often than every
// five minutes; Status is kept current by the printer's own reports.
func (c *Client) Refresh(ctx context.Context) (Status, error) {
	ctx, cancel := withDefault(ctx, statusTimeout)
	defer cancel()

	c.mu.Lock()
	full, reports := c.full, c.reports
	c.mu.Unlock()

	if err := c.pushAll(ctx); err != nil {
		return Status{}, err
	}

	var settle <-chan time.Time

	for {
		c.mu.Lock()
		gotFull, gotAny, changed := c.full > full, c.reports > reports, c.changed
		c.mu.Unlock()

		if gotFull {
			return c.Status(), nil
		}

		if gotAny && settle == nil {
			settle = time.After(settleDelay)
		}

		select {
		case <-changed:
		case <-settle:
			return c.Status(), nil
		case <-c.session.Done():
			return Status{}, fmt.Errorf("%w: connection lost", ErrUnreachable)
		case <-ctx.Done():
			if gotAny {
				return c.Status(), nil
			}

			return Status{}, fmt.Errorf("%w: no status report: %w", ErrNoReply, ctx.Err())
		}
	}
}

// pushAll asks the printer for a full status report.
func (c *Client) pushAll(ctx context.Context) error {
	request := object{"sequence_id": c.nextSequence(), "command": "pushall", "version": 1, "push_target": 1}

	return c.publish(ctx, "pushing", request, 0)
}

func (c *Client) nextSequence() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.sequence++

	return strconv.Itoa(c.sequence)
}

// publish sends one message on the request topic. ctx limits the whole wait, as
// does replyTimeout without a deadline; a message that was given up on may still
// leave afterwards.
func (c *Client) publish(ctx context.Context, section string, body object, qos byte) error {
	select {
	case <-c.session.Done():
		return fmt.Errorf("%w: connection lost", ErrUnreachable)
	default:
	}

	payload, err := json.Marshal(object{section: body})
	if err != nil {
		return fmt.Errorf("bambu: encode request: %w", err)
	}

	// For the callers that wait for no reply.
	ctx, cancel := withDefault(ctx, replyTimeout)
	defer cancel()

	switch err := c.session.Publish(ctx, "device/"+c.serial+"/request", payload, qos); {
	case errors.Is(err, mqtt.ErrClosed):
		return fmt.Errorf("%w: connection lost", ErrUnreachable)
	case err != nil:
		return fmt.Errorf("bambu: publish: %w", err)
	default:
		return nil
	}
}

// send publishes a command and waits for the reply with its sequence id and
// command name. Without a reply the outcome is unknown.
func (c *Client) send(ctx context.Context, section, command string, fields object) error {
	_, err := c.exchange(ctx, section, fields, &waiter{command: command}, nil)

	return err
}

// exchange publishes the command of w and waits for what it comes to. It returns
// the reply that decided the command, which is nil with an error and when a
// report decided it: one received after sending for which shows, which may be
// nil, is true also means success. A reply that says neither success nor failure
// decides the command only when it has the field w.answer. Only a query goes to
// a printer of an unknown model.
func (c *Client) exchange(ctx context.Context, section string, fields object, w *waiter, shows func(object) bool) (object, error) {
	command := w.command

	if !w.asks && !c.model.Known() {
		return nil, errUnknownModel
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("bambu: %s not sent: %w", command, err)
	}

	select {
	case <-c.session.Done():
		return nil, fmt.Errorf("%w: %s not sent", ErrUnreachable, command)
	default:
	}

	if c.dry && !w.asks {
		return nil, nil
	}

	seq := c.nextSequence()
	body := object{"sequence_id": seq, "command": command}
	maps.Copy(body, fields)
	w.sent, w.result = body, make(chan outcome, 1)

	c.mu.Lock()
	// The HMS entry of an earlier command may still be there.
	w.alreadyRefused = verifyFailed(c.snap.HMS)
	c.waiters[seq] = w
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.waiters, seq)
		c.mu.Unlock()
	}()

	// sent is why sending failed, nil when it did not.
	noReply := func(sent error) (object, error) {
		// A reply may have arrived together with the other event.
		select {
		case o := <-w.result:
			return o.reply, o.err
		default:
		}

		// ctx has no error when it was the default that ran out.
		err := ErrNoReply
		if cause := ctx.Err(); cause != nil {
			err = fmt.Errorf("%w: %w", err, cause)
		}

		// A connection may end before the session says so, when only sending
		// tells.
		lost := c.Err()
		if lost == nil && errors.Is(sent, ErrUnreachable) {
			lost = sent
		}

		var detail string

		switch {
		// After ErrNoReply, as it does not mean that nothing was done.
		case lost != nil:
			err = fmt.Errorf("%w: %w", err, lost)
		case sent != nil:
			detail = sent.Error()
		}

		if c.latest().DeveloperMode == DeveloperModeOff {
			detail = strings.TrimPrefix(detail+"; Developer Mode is off", "; ")
		}

		return nil, &CommandError{Command: command, Err: err, detail: detail}
	}

	// A deadline of the caller replaces the default. It also limits sending: a
	// quiet connection acknowledges nothing.
	limited, cancel := withDefault(ctx, replyTimeout)
	defer cancel()

	// A failed publish may still have reached the printer.
	if err := c.publish(limited, section, body, 1); err != nil {
		return noReply(err)
	}

	if shows != nil {
		c.mu.Lock()
		w.shows = shows
		c.mu.Unlock()

		// A report carries what changed, so one that shows a value the printer
		// already had has to be asked for. Without it the reply can still come,
		// and a lost connection ends the wait below.
		_ = c.pushAll(limited)
	}

	select {
	case o := <-w.result:
		return o.reply, o.err
	case <-limited.Done():
		return noReply(nil)
	case <-c.session.Done():
		return noReply(nil)
	}
}

// onMessage runs on the goroutine that reads from the printer, in order, and
// must not block.
func (c *Client) onMessage(payload []byte) {
	var message object
	if json.Unmarshal(payload, &message) != nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if p := obj(message["print"]); p != nil {
		if name := str(p["command"]); name == "push_status" || name == "" {
			c.update(p)
		} else {
			c.reply(p)
		}
	}

	for _, section := range []string{"system", "camera", "xcam"} {
		if r := obj(message[section]); r != nil {
			c.reply(r)
		}
	}

	if info := obj(message["info"]); str(info["command"]) == "get_version" {
		for _, v := range list(info["module"]) {
			module := obj(v)

			switch str(module["name"]) {
			case "ota":
				c.firmware = str(module["sw_ver"])
			case "rv1126":
				c.mainboardFirmware = str(module["sw_ver"])
			}
		}

		c.snap = c.parse()
	}
}

// update folds a status report into the state. c.mu is held.
func (c *Client) update(report object) {
	_, hasState := report["gcode_state"]
	msg, hasMsg := number(report["msg"])

	if hasState && ((hasMsg && msg == 0) || (!hasMsg && len(report) >= fullReportFields)) {
		c.state = report
		c.complete = true
		c.full++
	} else {
		merge(c.state, report, "")
	}

	if hasState {
		c.reports++
	}

	c.receivedAt = time.Now()
	c.snap = c.parse()

	if verifyFailed(c.snap.HMS) {
		for _, w := range c.waiters {
			if !w.alreadyRefused {
				w.resolve(nil, &CommandError{Command: w.command, detail: "HMS 0500_0500_0001_0007", Err: ErrDeveloperModeOff})
			}
		}
	}

	// After the refusals above, which outweigh what the report shows.
	for _, w := range c.waiters {
		if w.shows != nil && w.shows(report) {
			w.resolve(nil, nil)
		}
	}

	close(c.changed)
	c.changed = make(chan struct{})
}

// verifyFailed reports the HMS entry a printer raises when it refuses an
// unsigned command.
func verifyFailed(hms []HMS) bool {
	return slices.ContainsFunc(hms, func(h HMS) bool { return h.Attr == verifyFailedAttr && h.Code == verifyFailedCode })
}

// reply hands a command reply to its waiter. c.mu is held.
func (c *Client) reply(r object) {
	w, ok := c.waiters[str(r["sequence_id"])]
	if !ok || str(r["command"]) != w.command {
		return
	}

	err, final := verdict(w.command, r, c.snap.DeveloperMode == DeveloperModeOff)

	// A refusal that names no cause is all there is to tell it by.
	var refused *CommandError
	if errors.As(err, &refused) && refused.Reason == "" && refused.Code == 0 && refused.Errno == 0 {
		refused.other = replyFields(r, w.sent)
	}

	if final || (w.answer != "" && r[w.answer] != nil) {
		w.resolve(r, err)
	}
}

// verdict reads a command reply. final is false for a reply that says neither
// success nor failure.
//
// Bambu Studio warns about some errno values whatever the result says, so those
// refuse a command even with success. Any other errno beside success is ignored,
// as Bambu Studio ignores it.
func verdict(command string, r object, developerModeOff bool) (err error, final bool) {
	code := int64(num(r["err_code"]))
	errno := int64(num(r["errno"]))
	meaning := errnoMeaning(command, errno, r)
	reason := str(r["reason"])
	result := strings.ToLower(str(r["result"]))
	unsigned := code == 84033543 || code == 84033544 || strings.Contains(strings.ToLower(reason), "verif")

	succeeded := code == 0 && (result == "success" || result == "ok")

	switch {
	case succeeded && meaning == "":
		return nil, true
	case code == 0 && errno == 0 && result == "" && !unsigned:
		return nil, false
	}

	// A printer that reports success did not refuse an unsigned command.
	kind := ErrRejected
	if unsigned || developerModeOff && !succeeded {
		kind = ErrDeveloperModeOff
	}

	return &CommandError{Command: command, Reason: reason, Code: code, Errno: errno, detail: meaning, Err: kind}, true
}
