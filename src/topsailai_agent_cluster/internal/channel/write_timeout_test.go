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

// stalledWriteServer accepts one Endpoint-initiated connection, completes the
// handshake, and then stops reading from the socket.
//
// This is the shape the write bound exists for. A Server that exits closes its
// socket, so the Endpoint's next write fails immediately and the reconnect path
// runs even with no bound at all. A Server that keeps its socket open and stops
// reading produces no error: the Endpoint's writes fill the transport buffer and
// then block, and because the heartbeat travels the same path, the Server's
// liveness window expires the peer while the Endpoint is still inside a single
// write call. A test that stops a Server therefore cannot prove the bound works.
func stalledWriteServer(t *testing.T) (string, func()) {
	t.Helper()
	handler := func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		var hello Frame
		if err := wsjson.Read(r.Context(), conn, &hello); err != nil {
			return
		}
		ack := Frame{Type: FrameHelloAck, ProtocolVersion: ProtocolVersion, ConnectionGeneration: "1", EndpointID: hello.EndpointID}
		if err := wsjson.Write(r.Context(), conn, ack); err != nil {
			return
		}
		var attached Frame
		if err := wsjson.Read(r.Context(), conn, &attached); err != nil {
			return
		}
		// The handshake is complete and the socket stays open, but nothing is
		// read from here on. The Endpoint's writes therefore fill the transport
		// buffer and block, which is exactly a peer whose process is alive but
		// whose application stopped consuming.
		<-r.Context().Done()
		_ = conn.CloseNow()
	}
	server := httptest.NewServer(http.HandlerFunc(handler))
	return websocketAddress(server.URL), server.Close
}

// dialStalledClient connects a client to the stalled server and returns it.
func dialStalledClient(t *testing.T, writeTimeout time.Duration) *EndpointClient {
	t.Helper()
	address, closeServer := stalledWriteServer(t)
	t.Cleanup(closeServer)
	client := &EndpointClient{EndpointID: "e1", InstanceID: "i1", WriteTimeout: writeTimeout}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Dial(ctx, address); err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// TestBoundedWriteFailsWhenThePeerStopsReading pins the defect this bound
// exists for: a write to a peer that keeps its socket open but stops consuming
// must fail within the configured bound instead of blocking until the kernel
// gives up on the path.
//
// The assertion is on the elapsed time, not only on the error, because an
// unbounded write also eventually fails. What distinguishes the two is when it
// fails: the bound must fail it well before the Server's liveness window, so the
// reconnect path runs first.
func TestBoundedWriteFailsWhenThePeerStopsReading(t *testing.T) {
	const writeTimeout = 300 * time.Millisecond
	client := dialStalledClient(t, writeTimeout)
	// A payload large enough to exceed the transport buffer, so the write cannot
	// complete from the socket's own buffer and must actually block.
	payload := make([]byte, 8<<20)
	frame := Frame{Type: FrameInventory, ProtocolVersion: ProtocolVersion, Payload: string(payload)}
	started := time.Now()
	err := client.SendFrame(context.Background(), frame)
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("bounded write to a stalled peer succeeded, so the bound did not apply")
	}
	// The bound is the only thing that can end this write early, so a duration
	// far above it means the bound was not in force. The upper limit is generous
	// because a loaded machine can delay the timer, but it stays far below the
	// kernel's own timeout, which is what the defect was.
	if elapsed > 5*time.Second {
		t.Fatalf("write took %s, want it bounded near %s", elapsed, writeTimeout)
	}
}

// TestBoundedWriteReportsSlowSuccessfulWrite pins the diagnostic half: a write
// that succeeds but takes longer than the threshold is reported once, with the
// frame type and the measured duration.
//
// The threshold is set to zero-plus-one-nanosecond rather than to a realistic
// value, because the point is to prove the callback is wired and receives the
// right frame type, not to measure a real link. A realistic threshold would make
// the test depend on machine speed.
func TestBoundedWriteReportsSlowSuccessfulWrite(t *testing.T) {
	address, closeServer := stalledWriteServer(t)
	t.Cleanup(closeServer)
	var mu sync.Mutex
	var reported []string
	var reportedElapsed []time.Duration
	client := &EndpointClient{
		EndpointID:         "e1",
		InstanceID:         "i1",
		WriteTimeout:       5 * time.Second,
		SlowWriteThreshold: time.Nanosecond,
		OnSlowWrite: func(frameType string, elapsed time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			reported = append(reported, frameType)
			reportedElapsed = append(reportedElapsed, elapsed)
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Dial(ctx, address); err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	// A small frame completes from the socket buffer, so this write succeeds and
	// the callback is the only observable effect.
	if err := client.SendHeartbeat(context.Background()); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reported) != 1 {
		t.Fatalf("slow write reports = %d, want 1", len(reported))
	}
	if reported[0] != FrameHeartbeat {
		t.Fatalf("reported frame type = %q, want %q", reported[0], FrameHeartbeat)
	}
	if reportedElapsed[0] <= 0 {
		t.Fatalf("reported elapsed = %s, want a positive duration", reportedElapsed[0])
	}
}

// TestBoundedWriteStaysSilentBelowThreshold pins the other side of the
// diagnostic: a healthy write must not produce a report.
//
// Without this case the callback test above would pass for an implementation
// that reports every write, which would turn the diagnostic into noise on a
// healthy link and hide the slow writes it exists to reveal.
func TestBoundedWriteStaysSilentBelowThreshold(t *testing.T) {
	address, closeServer := stalledWriteServer(t)
	t.Cleanup(closeServer)
	var mu sync.Mutex
	reports := 0
	client := &EndpointClient{
		EndpointID:         "e1",
		InstanceID:         "i1",
		WriteTimeout:       5 * time.Second,
		SlowWriteThreshold: time.Hour,
		OnSlowWrite: func(string, time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			reports++
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Dial(ctx, address); err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.SendHeartbeat(context.Background()); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if reports != 0 {
		t.Fatalf("slow write reports = %d, want 0 for a write below the threshold", reports)
	}
}

// TestBoundedWriteUsesDefaultWhenUnset pins the fallback: a client built without
// a configured bound still gets one, so a caller that forgets the field cannot
// silently restore the unbounded write.
func TestBoundedWriteUsesDefaultWhenUnset(t *testing.T) {
	client := dialStalledClient(t, 0)
	payload := make([]byte, 8<<20)
	frame := Frame{Type: FrameInventory, ProtocolVersion: ProtocolVersion, Payload: string(payload)}
	started := time.Now()
	err := client.SendFrame(context.Background(), frame)
	elapsed := time.Since(started)
	if err == nil {
		t.Fatal("write to a stalled peer succeeded with no configured bound")
	}
	// The default is 10s, so a write that ends far sooner proves a bound was in
	// force. The limit is generous because the assertion is "a bound exists",
	// not "the bound is exactly 10s".
	if elapsed > 15*time.Second {
		t.Fatalf("write took %s, want the default bound near %s", elapsed, defaultWriteTimeout)
	}
}
