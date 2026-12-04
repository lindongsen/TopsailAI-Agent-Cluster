package channel

import (
	"context"
	"time"

	"github.com/coder/websocket/wsjson"
)

// serverWriteDirection labels every Server-to-Endpoint write in the diagnostic
// log, so one log stream can be read without guessing which side wrote a frame.
const serverWriteDirection = "server_to_endpoint"

// boundedPeerWrite writes one frame to one established peer under the configured
// write budget.
//
// The budget exists because a write to a peer that keeps its socket open but
// stops consuming does not fail: it fills the transport buffer and then blocks
// until the kernel gives up, which can take minutes. The heartbeat
// acknowledgement travels the same path, so an unbounded write makes a healthy
// Server look silent to its Endpoint and a healthy Endpoint look silent to its
// Server. The bound makes the write fail first, so the existing reconnect path
// runs instead of the liveness window expiring the peer.
//
// The write context deliberately does not inherit the caller's cancellation. An
// operator request owns its own wait, not the shared connection: cancelling one
// history read must not close a channel that other operators and background
// acknowledgements are using. Service shutdown still ends the write promptly,
// because Close closes every connection and a write on a closed connection
// returns immediately.
//
// A failed write retires only this exact peer. The connection is closed here and
// the peer's own read loop performs the authoritative removal, so a late cleanup
// can never delete a newer replacement connection.
func (s *Server) boundedPeerWrite(ctx context.Context, peer *Peer, frame Frame) error {
	timeout := s.WriteTimeout
	if timeout <= 0 {
		timeout = defaultWriteTimeout
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	started := time.Now()
	err := wsjson.Write(writeCtx, peer.Conn, frame)
	elapsed := time.Since(started)
	if err != nil {
		s.logWriteFailure(peer, frame, elapsed, timeout, err)
		// Closing the connection is what makes the failure observable to the read
		// loop, which owns the authoritative removal. Removing the peer here
		// instead would race that removal and could delete a replacement.
		_ = peer.Conn.CloseNow()
		return err
	}
	if s.SlowWriteThreshold > 0 && elapsed >= s.SlowWriteThreshold {
		s.logSlowWrite(peer, frame, elapsed)
	}
	return nil
}

// logSlowWrite records a write that succeeded but crossed the slow threshold.
//
// A successful slow write is otherwise invisible: the operator sees a gap in the
// log and cannot tell a slow path from a stalled process. The frame type is
// recorded because a heartbeat and a full inventory report have very different
// normal durations, so the elapsed value cannot be interpreted without it. No
// payload, credential, signature or provider document is ever recorded.
func (s *Server) logSlowWrite(peer *Peer, frame Frame, elapsed time.Duration) {
	if s.OnSlowWrite != nil {
		s.OnSlowWrite(peer.EndpointID, frame.Type, elapsed)
	}
	if s.Logger == nil {
		return
	}
	s.Logger.Warn("channel write was slow",
		"direction", serverWriteDirection,
		"endpoint_id", peer.EndpointID,
		"generation", peer.ConnectionGeneration,
		"frame_type", frame.Type,
		"request_id", frame.RequestID,
		"elapsed", elapsed.String(),
		"threshold", s.SlowWriteThreshold.String())
}

// logWriteFailure records a write that failed or timed out.
//
// The elapsed time and the budget are both recorded, because they are what
// distinguishes a timeout from an immediate transport error. The connection is
// reported as retired because the caller closes it, and that is the fact an
// operator needs to explain a reconnect that follows.
func (s *Server) logWriteFailure(peer *Peer, frame Frame, elapsed, timeout time.Duration, err error) {
	if s.Logger == nil {
		return
	}
	s.Logger.Warn("channel write failed",
		"direction", serverWriteDirection,
		"endpoint_id", peer.EndpointID,
		"generation", peer.ConnectionGeneration,
		"frame_type", frame.Type,
		"request_id", frame.RequestID,
		"elapsed", elapsed.String(),
		"timeout", timeout.String(),
		"connection_retired", true,
		"error", err)
}

// defaultHandshakeTimeout bounds one complete handshake attempt when no value is
// configured.
//
// It matches the write budget rather than the liveness window, because a
// handshake is a candidate connection: nothing is being kept alive yet, so the
// only question is how long to wait before discarding the candidate. Ten seconds
// is long enough for a slow TLS handshake on a loaded host and short enough that
// a stalled candidate cannot accumulate.
const defaultHandshakeTimeout = 10 * time.Second

// handshakeTimeout reports the configured handshake budget, falling back to the
// default so a Server built without configuration still bounds its handshakes.
func (s *Server) handshakeTimeout() time.Duration {
	if s.HandshakeTimeout > 0 {
		return s.HandshakeTimeout
	}
	return defaultHandshakeTimeout
}
