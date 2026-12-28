package bambutest

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"strconv"
	"sync"
)

// The first byte, type and flags, of the MQTT 3.1.1 packets the fake reads and
// writes. It does so apart from the client, so that a mistake in the client's
// codec cannot hide behind the same one here.
const (
	mqttConnect   = 0x10
	mqttConnAck   = 0x20
	mqttPublish   = 0x30 // the low bits vary
	mqttPubAck    = 0x40
	mqttSubscribe = 0x82
	mqttSubAck    = 0x90
	mqttPingReq   = 0xC0
	mqttPingResp  = 0xD0
)

var errMalformed = errors.New("bambutest: malformed packet")

// Report is one message on the report topic.
type Report = map[string]any

// Command is one message the printer received on the request topic.
type Command struct {
	// Section is the top-level key, for example "print".
	Section string
	Body    map[string]any
}

// Name returns the command name.
func (c Command) Name() string {
	s, _ := c.Body["command"].(string)

	return s
}

// SequenceID returns the sequence id.
func (c Command) SequenceID() string {
	s, _ := c.Body["sequence_id"].(string)

	return s
}

// Script decides the answer to a command. Returning false leaves the command to
// the default behaviour; returning true with no reports is silence.
type Script func(Command) ([]Report, bool)

type mqttState struct {
	status      map[string]any
	script      Script
	commands    []Command
	subscribers map[*mqttConn]struct{}
	// nozzleMapping answers get_auto_nozzle_mapping.
	nozzleMapping []int
}

type mqttConn struct {
	conn net.Conn
	mu   sync.Mutex
}

// write sends one packet of this first byte and body.
func (c *mqttConn) write(head byte, body []byte) {
	out := []byte{head}

	// The length takes seven bits a byte, the eighth saying that more follow.
	n := len(body)
	for ; n > 127; n /= 128 {
		out = append(out, byte(n%128+128))
	}

	out = append(append(out, byte(n)), body...)

	c.mu.Lock()
	defer c.mu.Unlock()

	// A client that went away is not the fake's problem.
	_, _ = c.conn.Write(out)
}

// readPacket returns the first byte of the next packet and what follows its
// length.
func readPacket(r *bufio.Reader) (byte, []byte, error) {
	head, err := r.ReadByte()
	if err != nil {
		return 0, nil, fmt.Errorf("bambutest: read: %w", err)
	}

	length := 0

	for unit := 1; ; unit *= 128 {
		b, err := r.ReadByte()
		if err != nil {
			return 0, nil, fmt.Errorf("bambutest: read: %w", err)
		}

		length += int(b%128) * unit
		// Far above what a client sends.
		if length > 1<<20 {
			return 0, nil, errMalformed
		}

		if b < 128 {
			break
		}
	}

	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, fmt.Errorf("bambutest: read: %w", err)
	}

	return head, body, nil
}

// field splits the string that b starts with, two bytes of length and the text,
// from what follows it.
func field(b []byte) (string, []byte, error) {
	if len(b) < 2 || len(b)-2 < int(binary.BigEndian.Uint16(b)) {
		return "", nil, errMalformed
	}

	end := 2 + int(binary.BigEndian.Uint16(b))

	return string(b[2:end]), b[end:], nil
}

// Ack returns the printer's reply to c with the given result. Fields of extra
// are added to the reply.
func Ack(c Command, result string, extra map[string]any) Report {
	body := maps.Clone(c.Body)
	body["result"] = result
	maps.Copy(body, extra)

	return Report{c.Section: body}
}

// Push returns a partial status report.
func Push(fields map[string]any) Report {
	body := maps.Clone(fields)
	body["command"] = "push_status"
	body["msg"] = 1

	return Report{"print": body}
}

// Full returns a complete status report.
func Full(fields map[string]any) Report {
	body := maps.Clone(fields)
	body["command"] = "push_status"
	body["msg"] = 0

	return Report{"print": body}
}

// DefaultStatus returns the status of an idle P2S with Developer Mode on.
func DefaultStatus() map[string]any {
	return map[string]any{
		"gcode_state":          "IDLE",
		"nozzle_temper":        25.0,
		"nozzle_target_temper": 0.0,
		"bed_temper":           24.0,
		"bed_target_temper":    0.0,
		"chamber_temper":       23.0,
		"nozzle_diameter":      "0.4",
		"nozzle_type":          "stainless_steel",
		"fun":                  "0",
		"print_error":          0,
		"hms":                  []any{},
		"lights_report":        []any{map[string]any{"node": "chamber_light", "mode": "off"}},
		"ipcam":                map[string]any{"rtsp_url": "rtsps://192.0.2.1:322/streaming/live/1"},
		"sdcard":               true,
		// Bits 8-9: the storage is normal.
		"home_flag": 1 << 8,
	}
}

// StorageFields returns the status fields that report a storage state, numbered
// as the printer does: 0 none, 1 normal, 2 abnormal, 3 read-only. A status with
// the newer packed fields reports the state in bits 12-13 of aux.
func StorageFields(state int) map[string]any {
	return map[string]any{"sdcard": state != 0, "home_flag": state << 8, "aux": strconv.FormatUint(uint64(state&3)<<12, 16)}
}

// Script sets how commands are answered.
func (p *Printer) Script(s Script) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.mqtt.script = s
}

// Commands returns the received commands.
func (p *Printer) Commands() []Command {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.mqtt.commands)
}

// SetStatus replaces the whole status, as after a change at the printer, and
// reports it to every subscribed client. The printer keeps status, which must
// not be changed afterwards.
func (p *Printer) SetStatus(status map[string]any) {
	p.mu.Lock()
	p.Status, p.mqtt.status = status, status
	p.mu.Unlock()

	p.Publish(Full(status))
}

// Publish sends a report to every subscribed client. A report does not change
// the status, so the next request for it undoes what the report said;
// [Printer.SetStatus] changes it.
func (p *Printer) Publish(r Report) {
	payload, err := json.Marshal(r)
	if err != nil {
		return
	}

	p.mu.Lock()
	subscribers := slices.Collect(maps.Keys(p.mqtt.subscribers))
	p.mu.Unlock()

	// A PUBLISH packet is the length of the topic, the topic and the payload.
	topic := "device/" + p.Serial + "/report"
	body := binary.BigEndian.AppendUint16(nil, uint16(len(topic)))
	body = append(append(body, topic...), payload...)

	for _, s := range subscribers {
		s.write(mqttPublish, body)
	}
}

// DropMQTT closes every MQTT connection, as a printer that loses power would.
func (p *Printer) DropMQTT() {
	p.mu.Lock()
	defer p.mu.Unlock()

	for s := range p.mqtt.subscribers {
		_ = s.conn.Close()
	}
}

// login reads a CONNECT of protocol level 4 that asks for a clean session with
// a user name and a password.
func login(r *bufio.Reader) (username, password string, err error) {
	head, body, err := readPacket(r)
	if err != nil {
		return "", "", err
	}

	protocol, rest, err := field(body)
	// The level, the flags and two bytes of keep alive come before the client id.
	if err != nil || head != mqttConnect || protocol != "MQTT" || len(rest) < 4 || rest[0] != 4 || rest[1] != 0xC2 {
		return "", "", errMalformed
	}

	clientID, rest, err := field(rest[4:])
	if err != nil || clientID == "" {
		return "", "", errMalformed
	}

	username, rest, err = field(rest)
	if err != nil {
		return "", "", err
	}

	password, rest, err = field(rest)
	if err != nil || len(rest) != 0 {
		return "", "", errMalformed
	}

	return username, password, nil
}

func (p *Printer) serveMQTT(conn net.Conn) {
	c := &mqttConn{conn: conn}
	r := bufio.NewReader(conn)

	username, password, err := login(r)
	if err != nil {
		return
	}

	p.recordCredential(password)

	if username != "bblp" || password != p.AccessCode {
		// Return code 5 is "not authorized".
		c.write(mqttConnAck, []byte{0, 5})

		return
	}

	c.write(mqttConnAck, []byte{0, 0})

	defer func() {
		p.mu.Lock()
		delete(p.mqtt.subscribers, c)
		p.mu.Unlock()
	}()

	for {
		head, body, err := readPacket(r)

		switch {
		case err != nil:
			return
		case head == mqttSubscribe:
			err = p.subscribe(c, body)
		case head&0xF0 == mqttPublish:
			err = p.receive(c, head, body)
		case head == mqttPingReq:
			c.write(mqttPingResp, nil)
		default:
			// DISCONNECT, or what a client does not send.
			return
		}

		if err != nil {
			return
		}
	}
}

func (p *Printer) subscribe(c *mqttConn, body []byte) error {
	if len(body) < 2 {
		return errMalformed
	}

	// The acknowledgement repeats the identifier and grants QoS 0 to each topic.
	ack := slices.Clone(body[:2])

	for rest := body[2:]; len(rest) > 0; {
		topic, after, err := field(rest)
		if err != nil || len(after) == 0 || after[0] > 2 {
			return errMalformed
		}

		// Like the printer, only its own report topic ever carries messages.
		if topic == "device/"+p.Serial+"/report" {
			p.mu.Lock()
			p.mqtt.subscribers[c] = struct{}{}
			p.mu.Unlock()
		}

		ack, rest = append(ack, 0), after[1:]
	}

	c.write(mqttSubAck, ack)

	return nil
}

func (p *Printer) receive(c *mqttConn, head byte, body []byte) error {
	topic, payload, err := field(body)
	if err != nil {
		return err
	}

	// Above QoS 0 an identifier follows the topic and is acknowledged.
	if head&0x06 != 0 {
		if len(payload) < 2 {
			return errMalformed
		}

		c.write(mqttPubAck, payload[:2])
		payload = payload[2:]
	}

	var message map[string]map[string]any
	if topic != "device/"+p.Serial+"/request" || json.Unmarshal(payload, &message) != nil {
		return nil
	}

	for section, body := range message {
		p.answer(Command{Section: section, Body: body})
	}

	return nil
}

func (p *Printer) answer(cmd Command) {
	p.mu.Lock()
	p.mqtt.commands = append(p.mqtt.commands, cmd)
	script, status := p.mqtt.script, p.mqtt.status
	mapping := p.mqtt.nozzleMapping
	p.mu.Unlock()

	if script != nil {
		if replies, handled := script(cmd); handled {
			for _, r := range replies {
				p.Publish(r)
			}

			return
		}
	}

	switch cmd.Name() {
	case "pushall":
		p.Publish(Full(status))
	case "get_version":
		p.Publish(Report{"info": map[string]any{
			"command":     "get_version",
			"sequence_id": cmd.SequenceID(),
			"module":      []any{map[string]any{"name": "ota", "sw_ver": "01.02.03.04"}},
		}})
	case "get_auto_nozzle_mapping":
		if len(mapping) == 0 {
			p.Publish(Ack(cmd, "failed", map[string]any{"reason": "bambutest: no nozzle mapping set"}))

			return
		}

		p.Publish(MappingReply(cmd, mapping...))
	default:
		p.Publish(Ack(cmd, "success", nil))
	}
}
