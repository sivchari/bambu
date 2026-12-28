// Package mqtt is the connection to a printer's MQTT server. It is the only
// package that knows the MQTT library, github.com/eclipse/paho.mqtt.golang, and
// it keeps the library to the one connection it is given: the library neither
// dials nor reconnects, so that nothing is sent on a connection the caller has
// not checked and no message is sent a second time.
package mqtt

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"sync"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"
)

const (
	// keepAlive is how long either direction may be idle before a PINGREQ, and
	// pingTimeout how long its PINGRESP may take.
	keepAlive   = 30 * time.Second
	pingTimeout = 10 * time.Second
	// writeTimeout limits every write: a peer that takes nothing for that long is
	// lost. A write that blocks would hold the pings back too.
	writeTimeout = 10 * time.Second
	// disconnectWait is how long closing waits for a peer that takes nothing.
	disconnectWait = 250 * time.Millisecond
	// maxMessage bounds a received packet; a longer one ends the connection
	// unread. A full report has some tens of kilobytes.
	maxMessage = 4 << 20
	// subscriptionFailed is the SUBACK return code of a refusal, section 3.9.3 of
	// the MQTT 3.1.1 standard.
	subscriptionFailed = 0x80
)

// ErrClosed reports a connection that was lost or closed.
var ErrClosed = errors.New("mqtt: connection lost")

var errSubscription = errors.New("mqtt: subscription refused")

// ConnectError is the return code of a CONNACK that refused the connection,
// section 3.2.2.3.
type ConnectError byte

// The return codes with which a server refuses the user name or the password.
const (
	BadCredentials ConnectError = 4
	NotAuthorized  ConnectError = 5
)

// Error names the return code.
func (e ConnectError) Error() string {
	reasons := []string{"protocol version", "client identifier", "server unavailable", "bad user name or password", "not authorized"}
	if i := int(e) - 1; i >= 0 && i < len(reasons) {
		return "mqtt: connection refused: " + reasons[i]
	}

	return fmt.Sprintf("mqtt: connection refused with code %d", byte(e))
}

// conn is the connection as paho gets it, with limits paho does not set.
type conn struct{ net.Conn }

// Write fails when the peer does not take b within writeTimeout.
func (c conn) Write(b []byte) (int, error) {
	// A connection that takes no deadline is still ended by closing it.
	_ = c.SetWriteDeadline(time.Now().Add(writeTimeout))

	return c.Conn.Write(b)
}

// Close closes the connection, and aborts it when the peer does not take the
// farewell of TLS.
func (c conn) Close() error {
	timer := time.AfterFunc(disconnectWait, c.abort)
	defer timer.Stop()

	return c.Conn.Close()
}

// abort closes the connection without the farewell of TLS, which a peer that
// takes nothing would hold up.
func (c conn) abort() {
	raw := c.Conn
	if t, ok := raw.(*tls.Conn); ok {
		raw = t.NetConn()
	}

	// The connection is given up whatever closing it says.
	_ = raw.Close()
}

// Client is one connection to a server. It does not reconnect. It is safe for
// concurrent use.
type Client struct {
	client paho.Client
	conn   conn
	// calls is full while a call is inside paho or Close disconnects.
	calls chan struct{}
	// done is closed when the connection is lost or closed. err, which wraps
	// ErrClosed and says why, is set before.
	done     chan struct{}
	err      error
	dropOnce sync.Once
}

// Connect opens a session over nc, which it takes over: it is closed on
// failure. A refusal of the server is a [ConnectError]. handle is given the
// payload of each message, in order and one at a time: it must not block.
func Connect(ctx context.Context, nc net.Conn, clientID, username, password string, handle func([]byte)) (*Client, error) {
	c := &Client{conn: conn{nc}, calls: make(chan struct{}, 1), done: make(chan struct{})}
	c.client = paho.NewClient(paho.NewClientOptions().
		// paho wants an address, and never dials it: the function hands it the
		// connection.
		AddBroker("tcp://printer").
		SetCustomOpenConnectionFn(func(*url.URL, paho.ClientOptions) (net.Conn, error) { return c.conn, nil }).
		// Without a version set here paho tries MQTT 3.1 after a refusal.
		SetProtocolVersion(4).
		SetAutoReconnect(false).
		SetConnectRetry(false).
		SetCleanSession(true).
		SetClientID(clientID).
		SetUsername(username).
		SetPassword(password).
		SetKeepAlive(keepAlive).
		SetPingTimeout(pingTimeout).
		// ctx limits connecting.
		SetConnectTimeout(0).
		// Also how long paho holds a caller it cannot take a packet from.
		SetWriteTimeout(writeTimeout).
		SetMaxIncomingPacketSize(maxMessage).
		SetOrderMatters(true).
		// Set before connecting and for every topic, so that no message is lost
		// before the subscription is answered.
		SetDefaultPublishHandler(func(_ paho.Client, m paho.Message) { handle(m.Payload()) }).
		SetConnectionLostHandler(func(_ paho.Client, err error) { c.drop(err) }).
		// Otherwise paho writes to the loggers the program set for it.
		SetLogger(slog.New(slog.DiscardHandler)))

	stop := context.AfterFunc(ctx, c.conn.abort)
	token := c.client.Connect()
	<-token.Done()

	err := token.Error()

	var refusal ConnectError
	// The codes from ErrNetworkError on are paho's own, not of a CONNACK.
	if code := token.(*paho.ConnectToken).ReturnCode(); code != 0 && code < packets.ErrNetworkError {
		refusal = ConnectError(code)
		err = refusal
	}

	// The error of a connection that ctx closed says less than ctx does.
	if !stop() && refusal == 0 {
		err = ctx.Err()
	}

	if err == nil {
		return c, nil
	}

	// ctx ended after the CONNACK, and paho is running.
	if token.Error() == nil {
		c.Close()
	}

	c.conn.abort()

	if refusal != 0 {
		return nil, refusal
	}

	return nil, fmt.Errorf("mqtt: connect: %w", err)
}

// drop reports the connection as ended by cause. Only the first call counts.
func (c *Client) drop(cause error) {
	c.dropOnce.Do(func() {
		c.err = fmt.Errorf("%w: %w", ErrClosed, cause)
		close(c.done)
	})
}

// Done is closed when the connection is lost or closed.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err returns nil until Done is closed, and then an error that wraps ErrClosed
// and what ended the connection.
func (c *Client) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// Close says goodbye, disconnects and waits for what the client started. It may
// be called more than once, also while messages are being published.
func (c *Client) Close() {
	// A peer that takes nothing holds paho's writer, and with it the call inside
	// paho and the DISCONNECT.
	timer := time.AfterFunc(disconnectWait, c.conn.abort)
	defer timer.Stop()

	c.drop(net.ErrClosed)

	c.calls <- struct{}{}
	defer func() { <-c.calls }()

	// Disconnect returns early when its limit runs out, so the limit is one that
	// the abort above stays well within.
	c.client.Disconnect(uint(writeTimeout / time.Millisecond))
}

// await runs call, which hands a packet to paho, and waits for what it comes to,
// but not past ctx or the connection. paho holds its caller while the connection
// takes no more, so call runs apart from the wait, one at a time, so that Close
// has only one to wait for. A packet that was given up on may still leave.
func (c *Client) await(ctx context.Context, call func() paho.Token) (paho.Token, error) {
	// Sending may be possible although ctx is done.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	select {
	case c.calls <- struct{}{}:
	case <-c.done:
		return nil, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	handed := make(chan paho.Token, 1)

	go func() {
		handed <- call()

		<-c.calls
	}()

	var token paho.Token

	select {
	case token = <-handed:
	case <-c.done:
		return nil, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	select {
	case <-token.Done():
	case <-c.done:
		// Both may have happened, and then the answer arrived.
		select {
		case <-token.Done():
		default:
			return nil, c.err
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	if err := token.Error(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrClosed, err)
	}

	return token, nil
}

// Subscribe asks for the messages of topic at QoS 0 and waits for the answer.
func (c *Client) Subscribe(ctx context.Context, topic string) error {
	token, err := c.await(ctx, func() paho.Token { return c.client.Subscribe(topic, 0, nil) })
	if err == nil && token.(*paho.SubscribeToken).Result()[topic] == subscriptionFailed {
		return errSubscription
	}

	return err
}

// Publish sends a message at QoS 0 or 1. It returns once a QoS 0 message is
// written or a QoS 1 message acknowledged, and not later than ctx. The error of
// a lost connection wraps [ErrClosed]. payload must not be changed afterwards.
func (c *Client) Publish(ctx context.Context, topic string, payload []byte, qos byte) error {
	_, err := c.await(ctx, func() paho.Token { return c.client.Publish(topic, qos, false, payload) })
	// paho reports success for a QoS 0 message that it drops because the
	// connection has just ended.
	if err == nil && qos == 0 && !c.client.IsConnectionOpen() {
		return ErrClosed
	}

	return err
}
