package channel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// handshakeBudget is the attempt budget the handshake tests configure. It is
// short so the tests stay fast, and it is far below the liveness window so a
// test that accidentally relied on the silent-peer sweep would be obvious.
const handshakeBudget = 300 * time.Millisecond

// handshakeSlack is how long past the budget a test waits before declaring the
// handshake unbounded. A loaded machine can delay a timer, so the limit is
// generous, but it stays far below the kernel's own timeout, which is the
// behaviour the bound replaced.
const handshakeSlack = 5 * time.Second

// waitForClose polls until done is closed or the slack expires.
//
// The assertion is on the handler returning, not on a client read failing,
// because a client read also fails when the test's own deadline expires. Only
// the handler returning proves the Server stopped waiting on its own budget.
func waitForClose(t *testing.T, done <-chan struct{}, what string) time.Duration {
	t.Helper()
	started := time.Now()
	select {
	case <-done:
		return time.Since(started)
	case <-time.After(handshakeSlack):
		t.Fatalf("%s never finished, so the handshake attempt budget did not apply", what)
		return 0
	}
}

// assertNoPeer fails when the Server still holds an authoritative peer.
func assertNoPeer(t *testing.T, server *Server, endpointID string) {
	t.Helper()
	server.Mu.RLock()
	_, ok := server.Active[endpointID]
	server.Mu.RUnlock()
	if ok {
		t.Fatalf("peer %s is still authoritative after the handshake budget expired", endpointID)
	}
}

// TestServerHandlerDiscardsPeerThatNeverSendsHello pins the first unbounded
// handshake step: a client that completes the WebSocket upgrade and then sends
// nothing must not hold the handler open.
//
// Nothing is installed in this case, so the silent-peer sweep cannot see it.
// The attempt budget is the only bound, which is why the assertion is on the
// handler returning rather than on a peer being removed.
func TestServerHandlerDiscardsPeerThatNeverSendsHello(t *testing.T) {
	server := NewServer(nil)
	server.HandshakeTimeout = handshakeBudget

	done := make(chan struct{})
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.Handler(w, r)
		close(done)
	}))
	t.Cleanup(httpServer.Close)

	ctx, cancel := context.WithTimeout(context.Background(), handshakeSlack)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, websocketAddress(httpServer.URL), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })

	// The client deliberately sends no hello frame.
	elapsed := waitForClose(t, done, "handler waiting for hello")
	if elapsed > handshakeSlack {
		t.Fatalf("handler took %s, want it bounded near %s", elapsed, handshakeBudget)
	}
	assertNoPeer(t, server, "endpoint-silent")
}

// TestServerHandlerDiscardsPeerThatStallsAfterAck pins the second unbounded
// handshake step: the peer is installed before the acknowledgement is written,
// so a client that reads the acknowledgement and then never confirms must be
// removed rather than left authoritative.
//
// This is the case the removed routability gate tried to cover. The budget
// covers it instead, and the peer is removed rather than merely unroutable.
func TestServerHandlerDiscardsPeerThatStallsAfterAck(t *testing.T) {
	const endpointID = "endpoint-stalls-after-ack"
	server := NewServer(nil)
	server.HandshakeTimeout = handshakeBudget

	done := make(chan struct{})
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		server.Handler(w, r)
		close(done)
	}))
	t.Cleanup(httpServer.Close)

	ctx, cancel := context.WithTimeout(context.Background(), handshakeSlack)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, websocketAddress(httpServer.URL), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })

	if err := wsjson.Write(ctx, conn, Frame{Type: FrameHello, ProtocolVersion: ProtocolVersion, EndpointID: endpointID, InstanceID: "instance-" + endpointID, Initiator: InitiatorEndpoint}); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	var ack Frame
	if err := wsjson.Read(ctx, conn, &ack); err != nil {
		t.Fatalf("read hello ack: %v", err)
	}
	if ack.Type != FrameHelloAck {
		t.Fatalf("hello ack type = %q, want %q", ack.Type, FrameHelloAck)
	}

	// The peer is installed at this point, so it must be visible before the
	// budget expires. Waiting for it proves the test exercises the installed
	// state rather than racing the install.
	waitForPeer(t, server, endpointID)

	// The client deliberately never sends hello_attached.
	elapsed := waitForClose(t, done, "handler waiting for hello attached")
	if elapsed > handshakeSlack {
		t.Fatalf("handler took %s, want it bounded near %s", elapsed, handshakeBudget)
	}
	assertNoPeer(t, server, endpointID)
}

// TestDialEndpointIsBoundedWhenPeerNeverAcknowledges pins the worse case: a
// Server-initiated dial that completes the WebSocket upgrade and then never
// receives hello_ack.
//
// Before the attempt budget this reused the caller's context, which is the
// service lifetime, so the dial held open until the process exited. Nothing is
// installed during a dial, so the silent-peer sweep could not see it either.
func TestDialEndpointIsBoundedWhenPeerNeverAcknowledges(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	// The peer accepts the upgrade and then answers nothing, which is exactly a
	// peer that is reachable at the transport layer but not at the protocol layer.
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		<-release
	}))
	t.Cleanup(silent.Close)

	server := NewServer(nil)
	server.HandshakeTimeout = handshakeBudget

	started := time.Now()
	peer, err := server.DialEndpoint(context.Background(), "endpoint-silent-dial", websocketAddress(silent.URL), nil)
	elapsed := time.Since(started)
	if err == nil {
		if peer != nil {
			_ = peer.Conn.CloseNow()
		}
		t.Fatal("dial to a peer that never acknowledged succeeded, so the attempt budget did not apply")
	}
	if elapsed > handshakeSlack {
		t.Fatalf("dial took %s, want it bounded near %s", elapsed, handshakeBudget)
	}
	assertNoPeer(t, server, "endpoint-silent-dial")
}
