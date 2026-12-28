package channel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
	"topsailai_agent_cluster/internal/protocol"
)

// TestModelPendingPeerIsolation proves only the exact asked connection can answer.
func TestModelPendingPeerIsolation(t *testing.T) {
	s := NewServer(nil)
	owner := &Peer{EndpointID: "a", ConnectionGeneration: 1}
	other := &Peer{EndpointID: "b", ConnectionGeneration: 1}
	response := make(chan protocol.ModelPendingResult, 1)
	s.pendingModelPending = map[string]pendingModelPendingRequest{"r": {peer: owner, response: response}}
	frame := Frame{RequestID: "r", ModelPendingResult: &protocol.ModelPendingResult{Found: true}}
	s.deliverModelPending(other, frame)
	s.deliverModelPending(&Peer{EndpointID: "a", ConnectionGeneration: 2}, frame)
	if len(response) != 0 || len(s.pendingModelPending) != 1 {
		t.Fatal("foreign response accepted")
	}
	s.deliverModelPending(owner, frame)
	if len(response) != 1 || len(s.pendingModelPending) != 0 {
		t.Fatal("owner response lost")
	}
}

// TestModelPendingChannelRoundTrip proves the query and response cross real frames.
func TestModelPendingChannelRoundTrip(t *testing.T) {
	s := NewServer(nil)
	httpServer := httptest.NewServer(http.HandlerFunc(s.Handler))
	defer httpServer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	endpoint := &EndpointClient{EndpointID: "e", InstanceID: "i"}
	if err := endpoint.Dial(ctx, websocketAddress(httpServer.URL)); err != nil {
		t.Fatal(err)
	}
	defer endpoint.Close()
	result := make(chan error, 1)
	go func() {
		var frame Frame
		if err := wsjson.Read(ctx, endpoint.Conn, &frame); err != nil {
			result <- err
			return
		}
		if frame.ModelPendingQuery == nil || frame.ModelPendingQuery.SessionResourceID != "s-1" {
			result <- context.Canceled
			return
		}
		pending := protocol.ModelPendingRevert{SessionResourceID: "s-1", Status: protocol.ModelRevertPending}
		result <- endpoint.SendFrame(ctx, Frame{Type: FrameModelPendingResponse, RequestID: frame.RequestID, ModelPendingResult: &protocol.ModelPendingResult{Found: true, Revert: &pending}})
	}()
	pending, err := s.RequestModelPending(ctx, "e", protocol.ModelPendingQuery{SessionResourceID: "s-1"})
	if err != nil || !pending.Found || pending.Revert == nil || pending.Revert.SessionResourceID != "s-1" {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

// TestModelPendingDisconnectAndCapacityBound proves waiters are bounded and released.
func TestModelPendingDisconnectAndCapacityBound(t *testing.T) {
	s := NewServer(nil)
	response := make(chan protocol.ModelPendingResult, 1)
	s.pendingModelPending = map[string]pendingModelPendingRequest{"r": {peer: &Peer{EndpointID: "a", ConnectionGeneration: 1}, response: response}}
	s.failPendingModelPending("b")
	if len(response) != 0 {
		t.Fatal("foreign endpoint failed")
	}
	s.failPendingModelPending("a")
	if result := <-response; result.ErrorCode != "endpoint_unavailable" {
		t.Fatalf("unexpected code %q", result.ErrorCode)
	}
	s.pendingModelPending = make(map[string]pendingModelPendingRequest, maxPendingModelPending)
	for index := 0; index < maxPendingModelPending; index++ {
		s.pendingModelPending[string(rune(index+1))] = pendingModelPendingRequest{peer: &Peer{EndpointID: "a", ConnectionGeneration: 1}, response: make(chan protocol.ModelPendingResult, 1)}
	}
	s.Active["a"] = &Peer{EndpointID: "a", ConnectionGeneration: 1}
	if _, err := s.RequestModelPending(context.Background(), "a", protocol.ModelPendingQuery{}); err == nil {
		t.Fatal("capacity bound ignored")
	}
}
