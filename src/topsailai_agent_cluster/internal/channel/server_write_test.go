package channel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// dialRawPeer completes the Endpoint-initiated handshake and returns the client
// connection without starting any reader.
//
// The connection is deliberately left unread by the caller, because the defect
// this file covers is a peer that keeps its socket open but stops consuming: a
// closed socket fails a write immediately, so a test that closes the peer cannot
// prove the bound exists.
func dialRawPeer(t *testing.T, address, endpointID string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, address, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", endpointID, err)
	}
	if err := wsjson.Write(ctx, conn, Frame{Type: FrameHello, ProtocolVersion: ProtocolVersion, EndpointID: endpointID, InstanceID: "instance-" + endpointID, Initiator: InitiatorEndpoint}); err != nil {
		t.Fatalf("write hello %s: %v", endpointID, err)
	}
	var ack Frame
	if err := wsjson.Read(ctx, conn, &ack); err != nil {
		t.Fatalf("read hello ack %s: %v", endpointID, err)
	}
	if ack.Type != FrameHelloAck {
		t.Fatalf("hello ack type %s = %q, want %q", endpointID, ack.Type, FrameHelloAck)
	}
	if err := wsjson.Write(ctx, conn, Frame{Type: FrameHelloAttached, ProtocolVersion: ProtocolVersion, EndpointID: endpointID, ConnectionGeneration: ack.ConnectionGeneration, Initiator: InitiatorEndpoint}); err != nil {
		t.Fatalf("write hello attached %s: %v", endpointID, err)
	}
	return conn
}

// waitForPeer polls until the Server holds an authoritative peer for endpointID.
func waitForPeer(t *testing.T, server *Server, endpointID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		server.Mu.RLock()
		_, ok := server.Active[endpointID]
		server.Mu.RUnlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("peer %s never became authoritative", endpointID)
}

// waitForPeerRemoval polls until the Server no longer holds endpointID.
//
// The removal is performed by the peer's own read loop after the failed write
// closes the connection, so it is a different goroutine from the writer. A single
// read would race that cleanup and fail intermittently.
func waitForPeerRemoval(t *testing.T, server *Server, endpointID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		server.Mu.RLock()
		_, ok := server.Active[endpointID]
		server.Mu.RUnlock()
		if !ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("peer %s was never removed after the failed write", endpointID)
}

// TestServerBoundedWriteFailsWhenPeerStopsReading pins the defect this bound
// exists for: a write to a peer that keeps its socket open but stops consuming
// must fail within the configured bound instead of blocking until the kernel
// gives up on the path.
//
// The assertion is on the elapsed time, not only on the error, because an
// unbounded write also eventually fails. What distinguishes the two is when it
// fails: the bound must fail it well before the liveness window, so the
// reconnect path runs first.
func TestServerBoundedWriteFailsWhenPeerStopsReading(t *testing.T) {
	const writeTimeout = 300 * time.Millisecond
	server := NewServer(nil)
	server.WriteTimeout = writeTimeout
	httpServer := httptest.NewServer(http.HandlerFunc(server.Handler))
	t.Cleanup(httpServer.Close)
	address := websocketAddress(httpServer.URL)

	stalled := dialRawPeer(t, address, "endpoint-a")
	t.Cleanup(func() { _ = stalled.CloseNow() })
	waitForPeer(t, server, "endpoint-a")

	// A payload large enough to exceed the transport buffer, so the write cannot
	// complete from the socket's own buffer and must actually block.
	payload := make([]byte, 8<<20)
	started := time.Now()
	err := server.SendCommand(context.Background(), "endpoint-a", Frame{Type: FrameInventory, ProtocolVersion: ProtocolVersion, Payload: string(payload)})
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("bounded write to a stalled peer succeeded, so the bound did not apply")
	}
	// The bound is the only thing that can end this write early, so a duration far
	// above it means the bound was not in force. The upper limit is generous
	// because a loaded machine can delay the timer, but it stays far below the
	// kernel's own timeout, which is what the defect was.
	if elapsed > 5*time.Second {
		t.Fatalf("write took %s, want it bounded near %s", elapsed, writeTimeout)
	}
	waitForPeerRemoval(t, server, "endpoint-a")
}

// TestServerBoundedWriteRetiresOnlyTheStalledPeer proves the failure is isolated:
// one blocked connection must not remove or disturb another Endpoint.
func TestServerBoundedWriteRetiresOnlyTheStalledPeer(t *testing.T) {
	server := NewServer(nil)
	server.WriteTimeout = 300 * time.Millisecond
	httpServer := httptest.NewServer(http.HandlerFunc(server.Handler))
	t.Cleanup(httpServer.Close)
	address := websocketAddress(httpServer.URL)

	stalled := dialRawPeer(t, address, "endpoint-a")
	t.Cleanup(func() { _ = stalled.CloseNow() })
	healthy := dialRawPeer(t, address, "endpoint-b")
	t.Cleanup(func() { _ = healthy.CloseNow() })
	waitForPeer(t, server, "endpoint-a")
	waitForPeer(t, server, "endpoint-b")

	payload := make([]byte, 8<<20)
	if err := server.SendCommand(context.Background(), "endpoint-a", Frame{Type: FrameInventory, ProtocolVersion: ProtocolVersion, Payload: string(payload)}); err == nil {
		t.Fatal("write to the stalled peer succeeded, so the bound did not apply")
	}
	waitForPeerRemoval(t, server, "endpoint-a")

	// The healthy peer must still be authoritative and still accept a write.
	server.Mu.RLock()
	_, stillThere := server.Active["endpoint-b"]
	server.Mu.RUnlock()
	if !stillThere {
		t.Fatal("the healthy peer was removed by the stalled peer's failure")
	}
	if err := server.SendCommand(context.Background(), "endpoint-b", Frame{Type: FrameHeartbeatAck, ProtocolVersion: ProtocolVersion}); err != nil {
		t.Fatalf("write to the healthy peer failed after the other peer was retired: %v", err)
	}
}

// TestServerBoundedWriteReportsSlowSuccessfulWrite pins the diagnostic half: a
// write that succeeds but takes longer than the threshold is reported once, with
// the Endpoint identity and the frame type.
//
// The threshold is set to one nanosecond rather than a realistic value, because
// the point is to prove the callback is wired and receives the right frame type,
// not to measure a real link. A realistic threshold would make the test depend on
// machine speed.
func TestServerBoundedWriteReportsSlowSuccessfulWrite(t *testing.T) {
	server := NewServer(nil)
	server.WriteTimeout = 5 * time.Second
	server.SlowWriteThreshold = time.Nanosecond
	var mu sync.Mutex
	var reportedEndpoints []string
	var reportedFrames []string
	var reportedElapsed []time.Duration
	server.OnSlowWrite = func(endpointID, frameType string, elapsed time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		reportedEndpoints = append(reportedEndpoints, endpointID)
		reportedFrames = append(reportedFrames, frameType)
		reportedElapsed = append(reportedElapsed, elapsed)
	}
	httpServer := httptest.NewServer(http.HandlerFunc(server.Handler))
	t.Cleanup(httpServer.Close)
	address := websocketAddress(httpServer.URL)

	peer := dialRawPeer(t, address, "endpoint-a")
	t.Cleanup(func() { _ = peer.CloseNow() })
	waitForPeer(t, server, "endpoint-a")

	// A small frame completes from the socket buffer, so this write succeeds and
	// the callback is the only observable effect.
	if err := server.SendCommand(context.Background(), "endpoint-a", Frame{Type: FrameHeartbeatAck, ProtocolVersion: ProtocolVersion}); err != nil {
		t.Fatalf("write: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reportedEndpoints) != 1 {
		t.Fatalf("slow write reports = %d, want 1", len(reportedEndpoints))
	}
	if reportedEndpoints[0] != "endpoint-a" {
		t.Fatalf("reported endpoint = %q, want endpoint-a", reportedEndpoints[0])
	}
	if reportedFrames[0] != FrameHeartbeatAck {
		t.Fatalf("reported frame type = %q, want %q", reportedFrames[0], FrameHeartbeatAck)
	}
	if reportedElapsed[0] <= 0 {
		t.Fatalf("reported elapsed = %s, want a positive duration", reportedElapsed[0])
	}
}

// TestServerBoundedWriteStaysSilentBelowThreshold pins the other side of the
// diagnostic: a healthy write must not produce a report.
//
// Without this case the callback test above would pass for an implementation that
// reports every write, which would turn the diagnostic into noise on a healthy
// link and hide the slow writes it exists to reveal.
func TestServerBoundedWriteStaysSilentBelowThreshold(t *testing.T) {
	server := NewServer(nil)
	server.WriteTimeout = 5 * time.Second
	server.SlowWriteThreshold = time.Hour
	var mu sync.Mutex
	reports := 0
	server.OnSlowWrite = func(string, string, time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		reports++
	}
	httpServer := httptest.NewServer(http.HandlerFunc(server.Handler))
	t.Cleanup(httpServer.Close)
	address := websocketAddress(httpServer.URL)

	peer := dialRawPeer(t, address, "endpoint-a")
	t.Cleanup(func() { _ = peer.CloseNow() })
	waitForPeer(t, server, "endpoint-a")

	if err := server.SendCommand(context.Background(), "endpoint-a", Frame{Type: FrameHeartbeatAck, ProtocolVersion: ProtocolVersion}); err != nil {
		t.Fatalf("write: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if reports != 0 {
		t.Fatalf("slow write reports = %d, want 0 for a write below the threshold", reports)
	}
}

// TestServerWriteIgnoresCallerCancellation proves the ownership rule: an operator
// request owns its own wait, not the shared connection. Cancelling the caller's
// context must not shorten the connection's own write budget, because the
// library closes the whole WebSocket when the context it was handed expires.
//
// The write must actually block for this to be observable. A small frame
// completes from the socket buffer before any cancellation hook can fire, so a
// test built on a small frame passes under both implementations and proves
// nothing. The peer here never reads, and the payload exceeds the transport
// buffer, so the write is still in flight when the caller is cancelled.
//
// The assertion is on elapsed time: the write must run to its own budget rather
// than ending at the moment of cancellation.
func TestServerWriteIgnoresCallerCancellation(t *testing.T) {
	const writeTimeout = 2 * time.Second
	server := NewServer(nil)
	server.WriteTimeout = writeTimeout
	httpServer := httptest.NewServer(http.HandlerFunc(server.Handler))
	t.Cleanup(httpServer.Close)
	address := websocketAddress(httpServer.URL)

	peer := dialRawPeer(t, address, "endpoint-a")
	t.Cleanup(func() { _ = peer.CloseNow() })
	waitForPeer(t, server, "endpoint-a")

	callerCtx, cancelCaller := context.WithCancel(context.Background())
	defer cancelCaller()
	payload := make([]byte, 8<<20)
	started := time.Now()
	done := make(chan error, 1)
	go func() {
		done <- server.SendCommand(callerCtx, "endpoint-a", Frame{Type: FrameInventory, ProtocolVersion: ProtocolVersion, Payload: string(payload)})
	}()

	// Cancel while the write is still blocked, so the two implementations differ:
	// inheriting the caller's context ends the write here, while the connection's
	// own budget keeps it running.
	time.Sleep(200 * time.Millisecond)
	cancelCaller()

	select {
	case err := <-done:
		elapsed := time.Since(started)
		if err == nil {
			t.Fatal("write to a stalled peer succeeded, so the write did not block")
		}
		if elapsed < writeTimeout/2 {
			t.Fatalf("write ended after %s, so the caller's cancellation shortened the connection's own budget", elapsed)
		}
	case <-time.After(writeTimeout + 5*time.Second):
		t.Fatal("write never returned, so the connection's own budget did not apply")
	}
}

// TestServerWriteKeepsHealthyPeerAfterCallerCancellation pins the isolation
// property this unit exists for: a cancelled operator request must not close a
// shared Endpoint channel that other operators and background acknowledgements
// are still using.
//
// The peer here is healthy and consuming, which is what distinguishes this test
// from TestServerWriteIgnoresCallerCancellation. That test uses a stalled peer
// and proves the write keeps its own budget; this one proves the connection
// survives at all. Without context.WithoutCancel the library's context.AfterFunc
// closes the whole WebSocket when the caller cancels, so the peer would be
// removed and the follow-up write would fail.
func TestServerWriteKeepsHealthyPeerAfterCallerCancellation(t *testing.T) {
	const writeTimeout = 5 * time.Second
	server := NewServer(nil)
	server.WriteTimeout = writeTimeout
	httpServer := httptest.NewServer(http.HandlerFunc(server.Handler))
	t.Cleanup(httpServer.Close)
	address := websocketAddress(httpServer.URL)

	peer := dialRawPeer(t, address, "endpoint-a")
	t.Cleanup(func() { _ = peer.CloseNow() })
	// Production raises the read limit on every connection, so the test client
	// must do the same or its reader dies on the first large frame and the write
	// then blocks for a reason that has nothing to do with cancellation.
	peer.SetReadLimit(channelReadLimit)
	waitForPeer(t, server, "endpoint-a")

	// Drain every frame so the write completes instead of blocking on a full
	// transport buffer. The goroutine ends when the peer is closed.
	go func() {
		for {
			var frame Frame
			if err := wsjson.Read(context.Background(), peer, &frame); err != nil {
				return
			}
		}
	}()

	// The caller is already cancelled before the write is issued, which makes the
	// isolation property unambiguous: with context.WithoutCancel the shared
	// connection ignores the caller's cancellation and the frame is delivered,
	// while inheriting the caller's context would fail the write immediately and
	// the library's context.AfterFunc would close the whole WebSocket.
	callerCtx, cancelCaller := context.WithCancel(context.Background())
	cancelCaller()

	payload := make([]byte, 1<<20)
	if err := server.SendCommand(callerCtx, "endpoint-a", Frame{Type: FrameInventory, ProtocolVersion: ProtocolVersion, Payload: string(payload)}); err != nil {
		t.Fatalf("write with a cancelled caller failed: %v, so the caller's cancellation reached the shared connection", err)
	}

	server.Mu.RLock()
	_, ok := server.Active["endpoint-a"]
	server.Mu.RUnlock()
	if !ok {
		t.Fatal("cancelling one request removed the shared peer, so the cancellation closed a healthy channel")
	}
	if err := server.SendCommand(context.Background(), "endpoint-a", Frame{Type: FrameHeartbeatAck, ProtocolVersion: ProtocolVersion}); err != nil {
		t.Fatalf("write after a cancelled request failed: %v, so the shared channel did not survive", err)
	}
}
