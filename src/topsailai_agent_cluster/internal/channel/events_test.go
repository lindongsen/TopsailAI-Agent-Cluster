package channel

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// eventsRequest builds one standard events stream request for a resource
// generation.
func eventsRequest(resourceID string) protocol.EventsStreamRequest {
	return protocol.EventsStreamRequest{
		EndpointID:         "endpoint-1",
		ResourceID:         resourceID,
		ProviderGeneration: "generation-1",
		MaxEvents:          20,
		MaxBytes:           4096,
	}
}

// dialEventsEndpoint connects one Endpoint client to a test Server and returns
// the client together with a cleanup function.
func dialEventsEndpoint(t *testing.T, server *Server) (*EndpointClient, context.Context, context.CancelFunc) {
	t.Helper()
	httpServer := httptest.NewServer(http.HandlerFunc(server.Handler))
	t.Cleanup(httpServer.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	client := &EndpointClient{EndpointID: "endpoint-1", InstanceID: "events"}
	if err := client.Dial(ctx, websocketAddress(httpServer.URL)); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client, ctx, cancel
}

// TestRequestEventsDeliversChunksThenEnd proves a stream delivers every batch
// before exactly one terminal end event, so a consumer can tell a finished
// stream from an interrupted one.
func TestRequestEventsDeliversChunksThenEnd(t *testing.T) {
	server := NewServer(nil)
	client, ctx, _ := dialEventsEndpoint(t, server)
	reply := make(chan error, 1)
	go func() {
		frame, err := client.Read(ctx)
		if err != nil {
			reply <- err
			return
		}
		if frame.Type != FrameEventsStreamRequest || frame.RequestID == "" {
			reply <- errors.New("unexpected events request frame")
			return
		}
		for _, eventType := range []string{"tool_call.start", "tool_call.end"} {
			chunk := protocol.EventsChunk{
				Events:       []protocol.Event{{EventType: eventType, ObservedAtMS: 1000}},
				ObservedAtMS: 1000,
			}
			if err := client.SendFrame(ctx, Frame{Type: FrameEventsChunk, ProtocolVersion: ProtocolVersion, RequestID: frame.RequestID, EventsChunk: &chunk}); err != nil {
				reply <- err
				return
			}
		}
		end := protocol.EventsEnd{ObservedAtMS: 2000}
		reply <- client.SendFrame(ctx, Frame{Type: FrameEventsEnd, ProtocolVersion: ProtocolVersion, RequestID: frame.RequestID, EventsEnd: &end})
	}()
	events, err := server.RequestEvents(ctx, "endpoint-1", eventsRequest("res-1"))
	if err != nil {
		t.Fatalf("request events: %v", err)
	}
	if err := <-reply; err != nil {
		t.Fatalf("endpoint reply: %v", err)
	}
	var types []string
	for event := range events {
		if event.End != nil {
			if event.End.ErrorCode != "" {
				t.Fatalf("unexpected end code %q", event.End.ErrorCode)
			}
			break
		}
		if event.Chunk == nil {
			t.Fatal("event carried neither chunk nor end")
		}
		for _, one := range event.Chunk.Events {
			types = append(types, one.EventType)
		}
	}
	if len(types) != 2 || types[0] != "tool_call.start" || types[1] != "tool_call.end" {
		t.Fatalf("event types=%v", types)
	}
	server.Mu.Lock()
	pending := len(server.pendingEvents)
	server.Mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending events entries=%d", pending)
	}
}

// TestRequestEventsCancellationEndsStream proves cancelling the caller context
// releases the pending entry and terminates the stream, so a provider child is
// never left streaming into a queue nobody reads.
func TestRequestEventsCancellationEndsStream(t *testing.T) {
	server := NewServer(nil)
	client, ctx, _ := dialEventsEndpoint(t, server)
	requested := make(chan struct{}, 1)
	go func() {
		if _, err := client.Read(ctx); err != nil {
			return
		}
		requested <- struct{}{}
		// Keep reading so the cancel frame is observed rather than buffered.
		for {
			if _, err := client.Read(ctx); err != nil {
				return
			}
		}
	}()
	streamCtx, cancelStream := context.WithCancel(ctx)
	events, err := server.RequestEvents(streamCtx, "endpoint-1", eventsRequest("res-1"))
	if err != nil {
		t.Fatalf("request events: %v", err)
	}
	select {
	case <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("endpoint never received the stream request")
	}
	cancelStream()
	var end *protocol.EventsEnd
	deadline := time.After(5 * time.Second)
	for end == nil {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatal("events channel closed without a terminal event")
			}
			if event.End != nil {
				end = event.End
			}
		case <-deadline:
			t.Fatal("stream did not terminate after cancellation")
		}
	}
	if end.ErrorCode != "cancelled" {
		t.Fatalf("end code=%q want cancelled", end.ErrorCode)
	}
	server.Mu.Lock()
	pending := len(server.pendingEvents)
	server.Mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending events entries=%d", pending)
	}
}

// TestRequestEventsRejectsOfflineEndpoint proves a stream for an Endpoint with
// no live link fails immediately instead of waiting for a deadline, because the
// Server never queues a request for an offline Endpoint.
func TestRequestEventsRejectsOfflineEndpoint(t *testing.T) {
	server := NewServer(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := server.RequestEvents(ctx, "endpoint-1", eventsRequest("res-1")); !errors.Is(err, ErrOffline) {
		t.Fatalf("err=%v want ErrOffline", err)
	}
	server.Mu.Lock()
	pending := len(server.pendingEvents)
	server.Mu.Unlock()
	if pending != 0 {
		t.Fatalf("a refused request left %d pending entries", pending)
	}
}

// TestRequestEventsBoundsConcurrentStreams proves the Server refuses an excess
// stream with its own capacity error rather than an offline one, so the operator
// is not sent to investigate a healthy transport.
func TestRequestEventsBoundsConcurrentStreams(t *testing.T) {
	server := NewServer(nil)
	client, ctx, _ := dialEventsEndpoint(t, server)
	go func() {
		for {
			if _, err := client.Read(ctx); err != nil {
				return
			}
		}
	}()
	server.Mu.Lock()
	for i := 0; i < maxPendingEvents; i++ {
		server.pendingEvents[string(rune('a'+i%26))+string(rune('a'+i/26))] = pendingEventsRequest{endpointID: "endpoint-1", events: make(chan EventsEvent, 1), done: make(chan struct{})}
	}
	server.Mu.Unlock()
	if _, err := server.RequestEvents(ctx, "endpoint-1", eventsRequest("res-1")); !errors.Is(err, ErrEventsCapacity) {
		t.Fatalf("err=%v want ErrEventsCapacity", err)
	}
}

// TestEventsOverflowEndsStreamWithExplicitCode proves a consumer that falls
// behind learns that data was lost instead of reading a truncated stream as a
// complete one.
func TestEventsOverflowEndsStreamWithExplicitCode(t *testing.T) {
	server := NewServer(nil)
	client, ctx, _ := dialEventsEndpoint(t, server)
	requested := make(chan string, 1)
	go func() {
		frame, err := client.Read(ctx)
		if err != nil {
			return
		}
		requested <- frame.RequestID
		for {
			if _, err := client.Read(ctx); err != nil {
				return
			}
		}
	}()
	events, err := server.RequestEvents(ctx, "endpoint-1", eventsRequest("res-1"))
	if err != nil {
		t.Fatalf("request events: %v", err)
	}
	var requestID string
	select {
	case requestID = <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("endpoint never received the stream request")
	}
	// Fill the consumer queue without draining it, then offer one more batch.
	// The Server must terminate the stream rather than block the read loop.
	chunk := protocol.EventsChunk{Events: []protocol.Event{{EventType: "tool_call.start"}}, ObservedAtMS: 1000}
	for i := 0; i < eventsChunkBuffer+1; i++ {
		if err := client.SendFrame(ctx, Frame{Type: FrameEventsChunk, ProtocolVersion: ProtocolVersion, RequestID: requestID, EventsChunk: &chunk}); err != nil {
			t.Fatalf("send chunk %d: %v", i, err)
		}
	}
	// Wait for the read loop to consume every frame and detect the overflow
	// before draining. Draining first would let the consumer keep up with the
	// read loop, so the buffer would never fill and the overflow would never be
	// exercised: the test would then pass while proving nothing.
	overflowDeadline := time.Now().Add(5 * time.Second)
	for {
		server.Mu.Lock()
		pending := len(server.pendingEvents)
		server.Mu.Unlock()
		if pending == 0 {
			break
		}
		if time.Now().After(overflowDeadline) {
			t.Fatal("overflow was not detected")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var end *protocol.EventsEnd
	chunks := 0
	for event := range events {
		if event.End != nil {
			end = event.End
			break
		}
		chunks++
	}
	if end == nil {
		t.Fatal("overflow did not terminate the stream")
	}
	if end.ErrorCode != "consumer_overflow" {
		t.Fatalf("end code=%q want consumer_overflow", end.ErrorCode)
	}
	// The end event must be delivered even though the queue was full, so the
	// consumer never mistakes a truncated stream for a finished one.
	if chunks > eventsChunkBuffer {
		t.Fatalf("chunks=%d buffer=%d", chunks, eventsChunkBuffer)
	}
}

// TestDisconnectFailsPendingEvents proves a disconnected Endpoint never leaves a
// consumer waiting for batches that can no longer arrive, and that the reported
// code names the link rather than the stream.
func TestDisconnectFailsPendingEvents(t *testing.T) {
	server := NewServer(nil)
	client, ctx, _ := dialEventsEndpoint(t, server)
	requested := make(chan struct{}, 1)
	go func() {
		if _, err := client.Read(ctx); err != nil {
			return
		}
		requested <- struct{}{}
	}()
	events, err := server.RequestEvents(ctx, "endpoint-1", eventsRequest("res-1"))
	if err != nil {
		t.Fatalf("request events: %v", err)
	}
	select {
	case <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("endpoint never received the stream request")
	}
	server.Mu.Lock()
	peers := make([]*Peer, 0, len(server.Active))
	for _, peer := range server.Active {
		peers = append(peers, peer)
	}
	server.Mu.Unlock()
	if len(peers) != 1 {
		t.Fatalf("active peers=%d", len(peers))
	}
	server.remove(peers[0])
	var end *protocol.EventsEnd
	deadline := time.After(5 * time.Second)
	for end == nil {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatal("events channel closed without a terminal event")
			}
			if event.End != nil {
				end = event.End
			}
		case <-deadline:
			t.Fatal("disconnect did not terminate the stream")
		}
	}
	if end.ErrorCode != "endpoint_offline" {
		t.Fatalf("end code=%q want endpoint_offline", end.ErrorCode)
	}
}

// TestEventsChunkDoesNotFillTheBusinessQueue proves a batch burst never enters
// the bounded business queue, because a full queue closes the connection and
// would turn a healthy stream into an endpoint_offline failure.
func TestEventsChunkDoesNotFillTheBusinessQueue(t *testing.T) {
	server := NewServer(nil)
	client, ctx, _ := dialEventsEndpoint(t, server)
	requested := make(chan string, 1)
	go func() {
		frame, err := client.Read(ctx)
		if err != nil {
			return
		}
		requested <- frame.RequestID
		for {
			if _, err := client.Read(ctx); err != nil {
				return
			}
		}
	}()
	events, err := server.RequestEvents(ctx, "endpoint-1", eventsRequest("res-1"))
	if err != nil {
		t.Fatalf("request events: %v", err)
	}
	var requestID string
	select {
	case requestID = <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("endpoint never received the stream request")
	}
	// Drain concurrently so the consumer never overflows, and offer far more
	// batches than the business queue holds.
	// The drainer records how the stream ended. The exact number of delivered
	// batches is deliberately not asserted: the events buffer holds
	// eventsChunkBuffer batches, so a drainer that lags behind an unpaced burst
	// legitimately ends the stream with consumer_overflow. That is the designed
	// bound rather than a defect, and asserting a count would assert that the
	// consumer wins a scheduling race.
	type drainedStream struct {
		count int
		code  string
	}
	drained := make(chan drainedStream, 1)
	go func() {
		count := 0
		for event := range events {
			if event.End != nil {
				drained <- drainedStream{count: count, code: event.End.ErrorCode}
				return
			}
			count++
		}
		drained <- drainedStream{count: count, code: "stream_closed_without_end"}
	}()
	chunk := protocol.EventsChunk{Events: []protocol.Event{{EventType: "tool_call.start"}}, ObservedAtMS: 1000}
	const batches = 64
	for i := 0; i < batches; i++ {
		if err := client.SendFrame(ctx, Frame{Type: FrameEventsChunk, ProtocolVersion: ProtocolVersion, RequestID: requestID, EventsChunk: &chunk}); err != nil {
			t.Fatalf("send chunk %d: %v", i, err)
		}
	}
	end := protocol.EventsEnd{ObservedAtMS: 2000}
	if err := client.SendFrame(ctx, Frame{Type: FrameEventsEnd, ProtocolVersion: ProtocolVersion, RequestID: requestID, EventsEnd: &end}); err != nil {
		t.Fatalf("send end: %v", err)
	}
	select {
	case got := <-drained:
		// The property under test is that event batches never enter the business
		// queue: a batch that did would overflow it and close the connection,
		// which the active-peer check below catches. A consumer that cannot keep
		// up is bounded by consumer_overflow instead, so both endings are correct
		// and only a transport failure is not.
		if got.code != "" && got.code != "consumer_overflow" {
			t.Fatalf("stream ended with %q, want a clean end or consumer_overflow", got.code)
		}
		if got.count == 0 {
			t.Fatal("no event batch was delivered, so this test proved nothing")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not finish")
	}
	// The connection must still be alive: a queue overflow would have closed it.
	server.Mu.Lock()
	active := len(server.Active)
	server.Mu.Unlock()
	if active != 1 {
		t.Fatalf("active peers=%d after a batch burst, want 1", active)
	}
}

// TestEventsAndFollowUseIndependentCapacity proves one capability's saturation
// does not refuse the other, because the two are authorized separately.
func TestEventsAndFollowUseIndependentCapacity(t *testing.T) {
	server := NewServer(nil)
	client, ctx, _ := dialEventsEndpoint(t, server)
	go func() {
		for {
			if _, err := client.Read(ctx); err != nil {
				return
			}
		}
	}()
	server.Mu.Lock()
	for i := 0; i < maxPendingFollow; i++ {
		server.pendingFollow[string(rune('a'+i%26))+string(rune('a'+i/26))] = pendingFollowRequest{endpointID: "endpoint-1", events: make(chan FollowEvent, 1), done: make(chan struct{})}
	}
	server.Mu.Unlock()
	events, err := server.RequestEvents(ctx, "endpoint-1", eventsRequest("res-1"))
	if err != nil {
		t.Fatalf("events stream refused while only follows were saturated: %v", err)
	}
	if events == nil {
		t.Fatal("events stream returned no channel")
	}
}
