package channel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// ErrAwaitingServerDial reports that the Endpoint cannot reconnect by itself
// because the Server dials in this direction. The caller must wait for the
// acceptor to attach a new connection instead of dialing.
var ErrAwaitingServerDial = errors.New("endpoint waits for a server-initiated connection")

// EndpointClient is the Endpoint-side channel transport. It supports both
// directions: the Endpoint may dial the Server, or it may accept a connection
// the Server dialed. Initiator records which direction produced the active
// connection so reconnect logic can repeat the same direction.
type EndpointClient struct {
	EndpointID     string
	InstanceID     string
	Hostname       string
	TLSConfig      *tls.Config
	Address        string
	ServerName     string
	RevokedSerials map[string]bool
	Initiator      string
	// Bidirectional means both sides dial at the same time. The Endpoint then
	// always has an address to dial, so a lost connection is recovered by
	// dialing instead of waiting for the Server to dial again.
	Bidirectional bool
	// Addresses is the ordered list of Server addresses to try. When it is set,
	// a dial walks it in order instead of using the single Address.
	Addresses []string
	// OnAttemptFailure is called for every address that refused a dial before the
	// walk moved on. It exists because a successful walk is otherwise silent: the
	// caller sees a connection and cannot tell that an earlier address was tried
	// and refused, so an operator cannot distinguish "the first Server is down"
	// from "the first Server was never configured".
	OnAttemptFailure func(address string, err error)
	// OnServerUnhealthy is called once when consecutive unacknowledged
	// heartbeats reach UnhealthyWindow, before the connection is closed. It
	// exists because the decision is otherwise invisible: the operator would see
	// a reconnect and could not tell a Server that stopped answering from a
	// Server that was restarted.
	OnServerUnhealthy func(unacknowledged time.Duration)
	// OnConnected is called after a connection becomes the active link, in both
	// directions: a dial this Endpoint made and a connection the Server dialed.
	// It exists because adoption is otherwise silent. A successful dial writes
	// no log at all, so an operator reading the Endpoint log cannot tell "the
	// process never started" from "the process started and connected" from "the
	// process started, connected and was later killed". The reconnect path logs
	// its own success, which makes the first connection the only silent one.
	OnConnected func(address string, generation int64, initiator string)
	// OnFailback is called once when the preferred Server answers again and the
	// Endpoint decides to return to it, before the current link is closed. It
	// exists because the decision is otherwise invisible: the operator would see
	// a reconnect and could not tell a recovered primary Server from a link that
	// failed on its own.
	OnFailback func(address string)
	Conn       *websocket.Conn
	Generation int64
	// ServerIdentity names the Server database behind the active connection. It
	// is recorded from the handshake so the Endpoint can tell a restarted Server
	// from a different one.
	ServerIdentity string
	// HeartbeatAckTimeout bounds how long one heartbeat may wait for the
	// Server's acknowledgement before that heartbeat counts as a failure.
	HeartbeatAckTimeout time.Duration
	// UnhealthyWindow is how long consecutive unacknowledged heartbeats must
	// accumulate before the Server is declared unhealthy. It is a duration
	// rather than a count so the rule reads as the operator's own statement: a
	// Server that stops answering for this long is offline.
	UnhealthyWindow time.Duration
	// WriteTimeout bounds one channel write. Without it a write to an
	// unreachable peer blocks until the kernel gives up on the path, which can
	// take minutes; during that block no heartbeat is sent, so the Server's
	// liveness window expires the peer while the Endpoint is still inside a
	// single write call. A bounded write fails instead, and the existing
	// reconnect path then runs.
	WriteTimeout time.Duration
	// SlowWriteThreshold is the duration above which a completed write is
	// reported through OnSlowWrite. It exists because a write that eventually
	// succeeds leaves no trace: the operator sees a gap in the log and cannot
	// tell a slow path from a stalled process. Zero disables the report.
	SlowWriteThreshold time.Duration
	// OnSlowWrite is called once per write that took at least
	// SlowWriteThreshold, with the measured duration and the frame type. It is
	// a report, not a failure: the write already succeeded.
	OnSlowWrite func(frameType string, elapsed time.Duration)
	// heartbeatAck receives one value per acknowledged heartbeat. It is buffered
	// so the channel loop never blocks on it, and it is drained before each send
	// so a stale acknowledgement cannot satisfy the next wait.
	heartbeatAck chan struct{}
	mu           sync.Mutex
}

// ServerDatabaseIdentity reports the Server database identity behind the active
// connection, or an empty string when no connection is attached.
//
// It is read under the lock because a reconnect can replace the connection while
// the Endpoint is deciding whether the Server changed.
func (c *EndpointClient) ServerDatabaseIdentity() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ServerIdentity
}

// dialAttemptTimeout bounds one address attempt.
//
// Without a bound, an address that accepts no connection but never refuses one
// would hold the attempt open until the caller's context expired, so the next
// configured Server would never be tried. A bounded attempt is what makes
// "try the next address" a real behaviour rather than a comment.
const dialAttemptTimeout = 10 * time.Second

// defaultHeartbeatAckTimeout bounds how long one heartbeat waits for the
// Server's acknowledgement. It is shorter than the heartbeat interval so a
// single late reply is decided before the next beat is due, which keeps the
// failure count aligned with elapsed time instead of letting a backlog build.
const defaultHeartbeatAckTimeout = 3 * time.Second

// defaultUnhealthyWindow is how long consecutive unacknowledged heartbeats must
// accumulate before the Server is declared unhealthy. It is deliberately longer
// than one heartbeat: a Server under load can answer late, and tearing the link
// down on a single late reply would turn ordinary load into a re-home.
const defaultUnhealthyWindow = 30 * time.Second

// defaultWriteTimeout bounds one channel write.
//
// It is deliberately shorter than the Server's liveness window, because the
// point of the bound is to fail the write and let the reconnect path run before
// the Server decides the Endpoint is silent. A bound longer than the window
// would leave the original defect in place: the Server would still expire the
// peer while the Endpoint was inside one write.
const defaultWriteTimeout = 10 * time.Second

// defaultSlowWriteThreshold is the duration above which a completed write is
// reported. It is well below the write timeout so a slow-but-successful write is
// visible before it becomes a failure, and it is well above an ordinary write so
// a healthy link never produces a report.
const defaultSlowWriteThreshold = 2 * time.Second

// DialAll tries every configured address in order and returns the first success.
//
// Order is the contract: the operator expresses preference by position. A
// failure on one address is not fatal, because the whole point of a list is that
// another Server may still be reachable. The joined error is returned only when
// every address failed, so a caller can tell "no Server is reachable" from "this
// Server refused me".
//
// Every failed attempt is reported through OnAttemptFailure before the walk
// continues. Without that report a successful walk is completely silent: the
// caller sees a connection and has no way to learn that an earlier address was
// tried and refused, so an operator cannot tell "the first Server is down" from
// "the first Server was never configured". The callback is optional so a caller
// that only needs the outcome is unaffected.
func (c *EndpointClient) DialAll(ctx context.Context, addresses []string) error {
	if len(addresses) == 0 {
		return errors.New("no channel address is configured")
	}
	failures := make([]error, 0, len(addresses))
	for _, address := range addresses {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		attemptCtx, cancel := context.WithTimeout(ctx, dialAttemptTimeout)
		err := c.Dial(attemptCtx, address)
		cancel()
		if err == nil {
			return nil
		}
		failures = append(failures, fmt.Errorf("%s: %w", address, err))
		if c.OnAttemptFailure != nil {
			c.OnAttemptFailure(address, err)
		}
	}
	return errors.Join(failures...)
}

// Dial establishes the Endpoint-initiated WebSocket connection and handshake.
func (c *EndpointClient) Dial(ctx context.Context, address string) error {
	if address == "" {
		return errors.New("channel address is required")
	}
	u, err := url.Parse(address)
	if err != nil {
		return err
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return errors.New("channel address must use ws or wss")
	}
	conn, _, err := websocket.Dial(ctx, address, &websocket.DialOptions{HTTPClient: &http.Client{Transport: &http.Transport{TLSClientConfig: c.TLSConfig}}})
	if err != nil {
		return err
	}
	conn.SetReadLimit(channelReadLimit)
	// The connection is adopted only after the handshake succeeds. Installing it
	// first would leave a half-open connection as the active channel when the
	// handshake fails, so the Endpoint would report ready while nothing works.
	if err := wsjson.Write(ctx, conn, Frame{Type: FrameHello, ProtocolVersion: ProtocolVersion, EndpointID: c.EndpointID, InstanceID: c.InstanceID, Hostname: c.Hostname, Initiator: InitiatorEndpoint}); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "hello failed")
		return err
	}
	var ack Frame
	if err := wsjson.Read(ctx, conn, &ack); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "hello ack failed")
		return err
	}
	if ack.Type == FrameHelloRejected {
		_ = conn.Close(websocket.StatusPolicyViolation, ack.Reason)
		return fmt.Errorf("channel hello rejected: %s", ack.Reason)
	}
	if ack.Type != FrameHelloAck || ack.ConnectionGeneration == "" {
		_ = conn.Close(websocket.StatusPolicyViolation, "invalid hello ack")
		return errors.New("invalid channel hello acknowledgement")
	}
	generation, err := strconv.ParseInt(ack.ConnectionGeneration, 10, 64)
	if err != nil || generation < 1 {
		_ = conn.Close(websocket.StatusPolicyViolation, "invalid generation")
		return errors.New("invalid channel connection generation")
	}
	c.mu.Lock()
	c.Address = address
	c.mu.Unlock()
	// A superseded connection must not confirm adoption, because the Server would
	// then treat a link this Endpoint discarded as successfully established.
	if !c.Attach(conn, generation, InitiatorEndpoint, ack.ServerIdentity) {
		_ = conn.Close(websocket.StatusNormalClosure, "superseded")
		return errors.New("channel connection was superseded by a newer link")
	}
	// The Server waits for this frame before reporting success, so "successfully
	// established" means both sides adopted the same link in both directions.
	if err := wsjson.Write(ctx, conn, Frame{Type: FrameHelloAttached, ProtocolVersion: ProtocolVersion, EndpointID: c.EndpointID, ConnectionGeneration: strconv.FormatInt(generation, 10), Initiator: InitiatorEndpoint}); err != nil {
		_ = conn.Close(websocket.StatusInternalError, "hello attached failed")
		return err
	}
	return nil
}

// Attach adopts a connection the Server dialed. The Server allocated the
// generation, so the Endpoint records it rather than minting its own; fencing
// therefore behaves identically in both directions.
//
// When a dial and an attach race, both sides must converge on the same link. The
// Server assigns a higher generation to the connection it installed later, so the
// Endpoint keeps the highest generation it has seen and closes the older
// connection. Without this comparison the Endpoint could keep a link the Server
// already fenced, and the two sides would disagree about which one is live.
//
// It reports whether this connection became the active link. A superseded
// connection returns false, so the caller never confirms an adoption that did not
// happen.
func (c *EndpointClient) Attach(conn *websocket.Conn, generation int64, initiator, serverIdentity string) bool {
	c.mu.Lock()
	if c.Conn != nil && c.Generation > generation {
		c.mu.Unlock()
		_ = conn.Close(websocket.StatusNormalClosure, "superseded")
		return false
	}
	previous := c.Conn
	address := c.Address
	c.Conn = conn
	c.Generation = generation
	c.Initiator = initiator
	c.ServerIdentity = serverIdentity
	c.mu.Unlock()
	if previous != nil && previous != conn {
		_ = previous.Close(websocket.StatusNormalClosure, "replaced")
	}
	// Reported after the lock is released, because a callback that logs must not
	// run while the connection state is held. Both directions converge here, so
	// one call site covers a dial this Endpoint made and a connection the Server
	// dialed.
	if c.OnConnected != nil {
		c.OnConnected(address, generation, initiator)
	}
	return true
}

// Detach forgets a connection whose transport failed.
//
// It clears only the connection, never the generation. The generation still
// describes the last link the Server assigned, so a reconnect to the same
// Server is fenced exactly as before. Attach accepts any generation while no
// connection is installed, which is what lets the Endpoint adopt a different
// Server whose fence starts lower: a fresh Server begins at 1, and an Endpoint
// that still held the previous Server's generation would reject every new link
// as superseded and reconnect forever.
//
// The connection argument is compared before clearing, so a read that fails on
// a link that has already been replaced cannot erase the live one.
func (c *EndpointClient) Detach(conn *websocket.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if conn != nil && c.Conn != conn {
		return
	}
	c.Conn = nil
}

// Ready reports whether the client has an authenticated active connection.
func (c *EndpointClient) Ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Conn != nil && c.Generation > 0
}

// Reconnect establishes a fresh authenticated channel using the configured address.
func (c *EndpointClient) Reconnect(ctx context.Context) error {
	c.mu.Lock()
	address := c.Address
	addresses := append([]string(nil), c.Addresses...)
	initiator := c.Initiator
	bidirectional := c.Bidirectional
	c.mu.Unlock()
	// In the server-initiated direction the Endpoint has no address to dial, so
	// it must wait for the acceptor to attach a new connection instead of
	// repeatedly failing a dial that can never succeed. In the bidirectional
	// direction the Endpoint does have an address, so it recovers by dialing and
	// the two sides converge again on whichever link is installed last.
	if initiator == InitiatorServer && !bidirectional {
		return ErrAwaitingServerDial
	}
	if len(addresses) > 0 {
		return c.DialAll(ctx, addresses)
	}
	if address == "" {
		return errors.New("channel address is not configured")
	}
	return c.Dial(ctx, address)
}

// failbackProbeTimeout bounds one probe of the preferred Server.
//
// Without a bound, a preferred address that accepts a connection and then never
// answers would hold the probe open until the caller's context expired, so the
// Endpoint would stop noticing that the Server it is attached to is still the
// only one working. A bounded probe is what makes "ask, then decide" a real
// behaviour rather than a comment.
const failbackProbeTimeout = 5 * time.Second

// RunFailback returns the Endpoint to the first configured Server address once
// that Server answers again.
//
// It exists because the reconnect path only walks the ordered address list after
// the working link fails. An Endpoint that failed over to a secondary Server
// therefore stays there for the life of the process: a recovered primary Server
// never pulls it back, and the operator's only remedy was to restart the
// secondary. This loop is the missing observation, not a second reconnect path:
// when the preferred address answers it closes the current link, and the channel
// loop's existing reconnect walks the list from the first entry.
//
// It does nothing in three states, each for its own reason:
//
//   - fewer than two addresses: there is no other Server to return to, and the
//     single address is already the preferred one;
//   - the active link is already on the preferred address: the Endpoint is where
//     it wants to be, and probing would only add load;
//   - no active link: the reconnect path owns that state, and closing nothing
//     would race it.
func (c *EndpointClient) RunFailback(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return errors.New("failback interval must be positive")
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			c.failbackOnce(ctx)
		}
	}
}

// failbackOnce probes the preferred address and closes the active link when the
// preferred Server answers.
//
// The probe is a plain GET of the channel listener's health route, carrying the
// same client certificate the dial uses. That makes the answer stronger than a
// TCP connect: the Server accepted this Endpoint's certificate and answered,
// which is the condition that makes a reconnect worth attempting. A Server that
// answers but then refuses the channel costs one attempt, and DialAll falls
// through to the next address, so the failure is self-correcting.
func (c *EndpointClient) failbackOnce(ctx context.Context) {
	c.mu.Lock()
	addresses := append([]string(nil), c.Addresses...)
	current := c.Address
	conn := c.Conn
	c.mu.Unlock()
	if len(addresses) < 2 || conn == nil {
		return
	}
	preferred := addresses[0]
	if preferred == current {
		return
	}
	if !c.probeHealth(ctx, preferred) {
		return
	}
	if c.OnFailback != nil {
		c.OnFailback(preferred)
	}
	// Closing is the whole mechanism, exactly as it is for an unhealthy Server:
	// the channel loop treats the read error as transport loss and reconnects
	// through the ordered address list, which starts at the preferred entry.
	_ = conn.CloseNow()
}

// probeHealth asks one channel address whether its Server answers.
//
// The channel address is a WebSocket URL, so the scheme is mapped to its HTTP
// equivalent and the listener's health route is appended. The client certificate
// is the same one the dial presents, because the channel listener requires it:
// a probe without it would be refused by a healthy Server and the Endpoint would
// never return to a Server that was in fact ready.
func (c *EndpointClient) probeHealth(ctx context.Context, address string) bool {
	parsed, err := url.Parse(address)
	if err != nil {
		return false
	}
	switch parsed.Scheme {
	case "ws":
		parsed.Scheme = "http"
	case "wss":
		parsed.Scheme = "https"
	default:
		return false
	}
	parsed.Path = HealthPath
	parsed.RawQuery = ""
	probeCtx, cancel := context.WithTimeout(ctx, failbackProbeTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return false
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: c.TLSConfig}}
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	// The body is drained so the connection can be reused, and bounded so a
	// misbehaving Server cannot make the probe read an unbounded document.
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
	return response.StatusCode >= 200 && response.StatusCode < 300
}

// boundedWrite writes one frame under the configured write bound.
//
// The bound is what makes a blocked write fail instead of waiting for the
// kernel's own timeout. Without it a write to an unreachable peer can block for
// minutes, and because the heartbeat is written through the same path, the
// Server's liveness window expires the peer while the Endpoint is still inside a
// single write call. The Endpoint then looks offline while its process is
// healthy, and nothing in its log explains the gap.
//
// The child context is cancelled after the write returns, which is safe because
// the websocket library clears its own write deadline when the write completes
// (`coder/websocket` `write.go`: `setupWriteTimeout(ctx)` followed by
// `defer c.clearWriteTimeout()`). A cancelled child context therefore cannot
// close a connection whose write already succeeded.
func (c *EndpointClient) boundedWrite(ctx context.Context, conn *websocket.Conn, frame Frame) error {
	timeout := c.WriteTimeout
	if timeout <= 0 {
		timeout = defaultWriteTimeout
	}
	writeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	started := time.Now()
	err := wsjson.Write(writeCtx, conn, frame)
	elapsed := time.Since(started)
	// A slow write is reported even when it succeeded, because a successful slow
	// write is otherwise invisible: the operator sees a gap in the log and cannot
	// tell a slow path from a stalled process. A failed write is reported by the
	// caller, so this callback is only about duration.
	if err == nil && c.SlowWriteThreshold > 0 && elapsed >= c.SlowWriteThreshold && c.OnSlowWrite != nil {
		c.OnSlowWrite(frame.Type, elapsed)
	}
	return err
}

// SendFrame writes one protocol frame on the active connection.
func (c *EndpointClient) SendFrame(ctx context.Context, frame Frame) error {
	c.mu.Lock()
	conn := c.Conn
	generation := c.Generation
	c.mu.Unlock()
	if conn == nil {
		return ErrOffline
	}
	if frame.ConnectionGeneration == "" {
		frame.ConnectionGeneration = strconv.FormatInt(generation, 10)
	}
	return c.boundedWrite(ctx, conn, frame)
}

// SendHeartbeat sends a bounded liveness frame on the active connection.
func (c *EndpointClient) SendHeartbeat(ctx context.Context) error {
	c.mu.Lock()
	conn, generation := c.Conn, c.Generation
	c.mu.Unlock()
	if conn == nil {
		return ErrOffline
	}
	return c.boundedWrite(ctx, conn, Frame{Type: FrameHeartbeat, ProtocolVersion: ProtocolVersion, ConnectionGeneration: strconv.FormatInt(generation, 10)})
}

// Read reads one server frame and rejects a generation change.
//
// A transport failure detaches the connection it was reading, because that link
// is gone and there is nothing left to fence against. A generation mismatch is
// different: the Server considers another link authoritative, so the connection
// is kept and the bidirectional convergence rule decides which link survives.
func (c *EndpointClient) Read(ctx context.Context) (Frame, error) {
	c.mu.Lock()
	conn, generation := c.Conn, c.Generation
	c.mu.Unlock()
	if conn == nil {
		return Frame{}, ErrOffline
	}
	var frame Frame
	if err := wsjson.Read(ctx, conn, &frame); err != nil {
		// The context ending is a shutdown, not a transport failure, so the
		// connection is left for Close to release.
		if ctx.Err() == nil {
			c.Detach(conn)
		}
		return Frame{}, err
	}
	if frame.ConnectionGeneration != "" && frame.ConnectionGeneration != strconv.FormatInt(generation, 10) {
		return Frame{}, ErrFenced
	}
	return frame, nil
}

// heartbeatAckChannel returns the acknowledgement channel, allocating it on
// first use.
//
// Lazy allocation exists because the channel is an implementation detail of the
// heartbeat, not something every caller must remember to construct. A nil
// channel would make every heartbeat look unacknowledged, which would declare a
// healthy Server unhealthy after one window, so the channel must never be nil
// when the heartbeat runs. Allocation is guarded by the same mutex that protects
// the connection, so two goroutines cannot create two different channels.
func (c *EndpointClient) heartbeatAckChannel() chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.heartbeatAck == nil {
		c.heartbeatAck = make(chan struct{}, 1)
	}
	return c.heartbeatAck
}

// AcknowledgeHeartbeat records that the Server answered one heartbeat.
//
// It is called from the channel loop, which is the only reader of the
// connection. The heartbeat sender must never read the connection itself,
// because two concurrent readers on one WebSocket consume each other's frames.
// The send is non-blocking: a duplicate acknowledgement is harmless, and a
// blocked channel loop would stall every other frame.
func (c *EndpointClient) AcknowledgeHeartbeat() {
	select {
	case c.heartbeatAckChannel() <- struct{}{}:
	default:
	}
}

// RunHeartbeat maintains application liveness until the context is cancelled.
//
// A heartbeat is only evidence that the Server is alive when the Server answers
// it. Sending alone proves the local socket still accepts bytes, which stays
// true for a Server that has stopped reading, so an unacknowledged heartbeat is
// counted as a failure instead of being treated as success.
//
// Consecutive failures accumulate until UnhealthyWindow is reached, and only
// then is the Server declared unhealthy. A single missed acknowledgement is not
// enough: a busy Server can answer late, and tearing the link down on one late
// reply would turn ordinary load into a re-home. When the window is reached the
// connection is closed, which makes the channel loop's read fail and lets the
// existing reconnect path walk the configured address list from the first
// entry. That is what returns the Endpoint to a preferred Server without any
// second reconnect mechanism.
func (c *EndpointClient) RunHeartbeat(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return errors.New("heartbeat interval must be positive")
	}
	ackTimeout := c.HeartbeatAckTimeout
	if ackTimeout <= 0 {
		ackTimeout = defaultHeartbeatAckTimeout
	}
	unhealthyWindow := c.UnhealthyWindow
	if unhealthyWindow <= 0 {
		unhealthyWindow = defaultUnhealthyWindow
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var unacknowledged time.Duration
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			// A stale acknowledgement from a previous heartbeat must not satisfy
			// this one, so the buffer is drained before the frame is sent.
			c.drainHeartbeatAcks()
			if err := c.SendHeartbeat(ctx); err != nil {
				return err
			}
			if c.awaitHeartbeatAck(ctx, ackTimeout) {
				unacknowledged = 0
				continue
			}
			unacknowledged += interval
			if unacknowledged < unhealthyWindow {
				continue
			}
			c.markServerUnhealthy(unacknowledged)
			return nil
		}
	}
}

// awaitHeartbeatAck waits for one acknowledgement within limit.
func (c *EndpointClient) awaitHeartbeatAck(ctx context.Context, limit time.Duration) bool {
	ack := c.heartbeatAckChannel()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-ack:
		return true
	case <-timer.C:
		return false
	}
}

// drainHeartbeatAcks discards acknowledgements left over from earlier beats.
func (c *EndpointClient) drainHeartbeatAcks() {
	ack := c.heartbeatAckChannel()
	for {
		select {
		case <-ack:
		default:
			return
		}
	}
}

// markServerUnhealthy closes the active connection so the read fails.
//
// Closing is the whole mechanism: the channel loop already treats a read error
// as transport loss and reconnects through the ordered address list. Reporting
// the decision here and reconnecting here would create a second reconnect path
// that could race the first one.
func (c *EndpointClient) markServerUnhealthy(unacknowledged time.Duration) {
	c.mu.Lock()
	conn := c.Conn
	c.mu.Unlock()
	if c.OnServerUnhealthy != nil {
		c.OnServerUnhealthy(unacknowledged)
	}
	if conn == nil {
		return
	}
	_ = conn.CloseNow()
}

// Close closes the active channel.
func (c *EndpointClient) Close() error {
	c.mu.Lock()
	conn := c.Conn
	c.Conn = nil
	c.Generation = 0
	c.mu.Unlock()
	if conn == nil {
		return nil
	}
	return conn.Close(websocket.StatusNormalClosure, "closed")
}
