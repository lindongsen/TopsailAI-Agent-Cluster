package endpoint

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/adapter"
	"topsailai_agent_cluster/internal/channel"
	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/security"
)

// eventsExecutor is a CommandExecutor that also streams events. It lets a test
// drive chunk delivery and termination without a provider child process.
type eventsExecutor struct {
	coverageExecutor
	chunks    []protocol.EventsChunk
	streamErr error
	block     bool
	started   chan struct{}
	once      sync.Once
	// received records the request the Endpoint forwarded, so a test can assert
	// that Quiet and the filters reached the adapter unchanged instead of being
	// interpreted by the Endpoint.
	received *protocol.EventsStreamRequest
}

func (e *eventsExecutor) StreamEvents(ctx context.Context, request protocol.EventsStreamRequest, emit func(protocol.EventsChunk) error) error {
	e.received = &request
	if e.started != nil {
		e.once.Do(func() { close(e.started) })
	}
	for _, chunk := range e.chunks {
		if err := emit(chunk); err != nil {
			return err
		}
	}
	if e.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return e.streamErr
}

func newEventsService(t *testing.T, executor CommandExecutor) (*Service, *serviceChannel) {
	t.Helper()
	store := openCoverageStore(t)
	t.Cleanup(func() { store.Close() })
	transport := newServiceChannel()
	service, err := NewService(ServiceDeps{Collector: &serviceCollector{}, Channel: transport, Storage: store, Executor: executor})
	if err != nil {
		t.Fatal(err)
	}
	return service, transport
}

// eventsFrame builds one events stream request frame for a verified target.
func eventsFrame(requestID string, request protocol.EventsStreamRequest) channel.Frame {
	return channel.Frame{
		Type:                channel.FrameEventsStreamRequest,
		ProtocolVersion:     channel.ProtocolVersion,
		RequestID:           requestID,
		EventsStreamRequest: &request,
	}
}

func TestStartEventsStreamsChunksAndOneEnd(t *testing.T) {
	executor := &eventsExecutor{chunks: []protocol.EventsChunk{
		{Events: []protocol.Event{{EventType: "tool_call.start", Payload: `{"a":1}`}}},
		{Events: []protocol.Event{{EventType: "tool_call.end"}}},
	}}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("req-1", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if got := transport.count(channel.FrameEventsChunk); got != 2 {
		t.Fatalf("chunks=%d want=2", got)
	}
	end := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd
	if end.ErrorCode != "" {
		t.Fatalf("error_code=%q want empty", end.ErrorCode)
	}
}

// TestEventsStreamRepeatsQuietInTerminalFrame proves the quiet view travels in the
// document. A script cannot see the terminal's dim notice, so a stream that omitted
// records without saying so would present a filtered view as a complete one.
func TestEventsStreamRepeatsQuietInTerminalFrame(t *testing.T) {
	executor := &eventsExecutor{}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("req-q", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g", Quiet: true}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if !lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.Quiet {
		t.Fatal("terminal frame did not repeat the quiet view")
	}
	if executor.received == nil || !executor.received.Quiet {
		t.Fatal("quiet did not reach the adapter")
	}
}

// TestEventsStreamForwardsFiltersVerbatim proves the Endpoint does not interpret
// the filters. The cluster does not know which event types exist, so translating or
// applying them here would make the count disagree with what the operator saw.
func TestEventsStreamForwardsFiltersVerbatim(t *testing.T) {
	executor := &eventsExecutor{}
	service, transport := newEventsService(t, executor)
	request := protocol.EventsStreamRequest{
		ResourceID:         "r",
		ProviderGeneration: "g",
		EventTypes:         []string{"tool_call.start"},
		ExcludeEventTypes:  []string{"heartbeat"},
		MaxEvents:          7,
		MaxBytes:           1024,
	}
	service.startEventsStream(context.Background(), eventsFrame("req-f", request))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	got := executor.received
	if got == nil {
		t.Fatal("adapter was never invoked")
	}
	if len(got.EventTypes) != 1 || got.EventTypes[0] != "tool_call.start" {
		t.Fatalf("event_types=%v want [tool_call.start]", got.EventTypes)
	}
	if len(got.ExcludeEventTypes) != 1 || got.ExcludeEventTypes[0] != "heartbeat" {
		t.Fatalf("exclude_event_types=%v want [heartbeat]", got.ExcludeEventTypes)
	}
	if got.MaxEvents != 7 || got.MaxBytes != 1024 {
		t.Fatalf("bounds=%d/%d want 7/1024", got.MaxEvents, got.MaxBytes)
	}
}

func TestEventsStreamNilRequestEndsWithInvalidRequest(t *testing.T) {
	service, transport := newEventsService(t, &eventsExecutor{})
	service.startEventsStream(context.Background(), channel.Frame{Type: channel.FrameEventsStreamRequest, RequestID: "nil"})
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != "invalid_request" {
		t.Fatalf("error_code=%q want invalid_request", code)
	}
}

// TestEventsStreamWithoutStreamerReportsUnsupported proves an adapter that cannot
// stream events is reported as a capability answer. Degrading it into an empty
// stream would present "not supported" as "nothing happened".
func TestEventsStreamWithoutStreamerReportsUnsupported(t *testing.T) {
	service, transport := newEventsService(t, &coverageExecutor{})
	service.startEventsStream(context.Background(), eventsFrame("req-unsup", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != protocol.EventsUnsupported {
		t.Fatalf("error_code=%q want %q", code, protocol.EventsUnsupported)
	}
}

// TestEventsStreamRejectsBeyondSlotBound proves the bound rejects instead of
// queueing. A queued stream would start late while the operator already believes it
// is live, and an events stream that starts late has already missed the events it
// was started to observe.
func TestEventsStreamRejectsBeyondSlotBound(t *testing.T) {
	executor := &eventsExecutor{block: true, started: make(chan struct{})}
	service, transport := newEventsService(t, executor)
	for i := 0; i < maxConcurrentEventsStreams; i++ {
		service.startEventsStream(context.Background(), eventsFrame("req-"+string(rune('a'+i)), protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	}
	<-executor.started
	service.startEventsStream(context.Background(), eventsFrame("overflow", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != protocol.EventsTooManyStreams {
		t.Fatalf("error_code=%q want %q", code, protocol.EventsTooManyStreams)
	}
	service.stopEventsStreams()
}

// TestEventsStreamAndFollowUseIndependentSlots proves the two stream families do
// not starve each other. A shared pool would let abandoned log tails deny every
// event stream with a capacity error that names the wrong capability.
func TestEventsStreamAndFollowUseIndependentSlots(t *testing.T) {
	executor := &bothStreamExecutor{eventsBlock: true, followBlock: true}
	service, transport := newEventsService(t, executor)
	// Saturate the follow pool completely.
	for i := 0; i < maxConcurrentFollows; i++ {
		service.startFollow(context.Background(), channel.Frame{
			Type:                channel.FrameOutputFollowRequest,
			RequestID:           "f-" + string(rune('a'+i)),
			OutputFollowRequest: &protocol.OutputFollowRequest{ResourceID: "r"},
		})
	}
	// An events stream must still be admitted.
	service.startEventsStream(context.Background(), eventsFrame("e-1", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	time.Sleep(50 * time.Millisecond)
	if got := transport.count(channel.FrameEventsEnd); got != 0 {
		t.Fatalf("events stream was refused while only follows were saturated: %d end frames", got)
	}
	service.stopFollows()
	service.stopEventsStreams()
}

// bothStreamExecutor can stream both families, so a test can saturate one pool and
// observe the other.
type bothStreamExecutor struct {
	coverageExecutor
	eventsBlock bool
	followBlock bool
}

func (e *bothStreamExecutor) StreamEvents(ctx context.Context, _ protocol.EventsStreamRequest, _ func(protocol.EventsChunk) error) error {
	if e.eventsBlock {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (e *bothStreamExecutor) FollowOutput(ctx context.Context, _ protocol.OutputFollowRequest, _ func(protocol.OutputChunk) error) error {
	if e.followBlock {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func TestEventsStreamDuplicateRequestIsRefused(t *testing.T) {
	executor := &eventsExecutor{block: true, started: make(chan struct{})}
	service, transport := newEventsService(t, executor)
	frame := eventsFrame("dup", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"})
	service.startEventsStream(context.Background(), frame)
	<-executor.started
	service.startEventsStream(context.Background(), frame)
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != "duplicate_request" {
		t.Fatalf("error_code=%q want duplicate_request", code)
	}
	service.stopEventsStreams()
}

// TestEventsStreamCancelStopsTheStream proves a consumer that stops watching
// releases the slot instead of holding it until the budget expires.
func TestEventsStreamCancelStopsTheStream(t *testing.T) {
	executor := &eventsExecutor{block: true, started: make(chan struct{})}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("cancel", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	<-executor.started
	service.cancelEventsStream("cancel")
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != "cancelled" {
		t.Fatalf("error_code=%q want cancelled", code)
	}
}

func TestEventsStreamCancelUnknownRequestIsNotAnError(t *testing.T) {
	service, _ := newEventsService(t, &eventsExecutor{})
	// The stream may have already sent its terminal frame, so this race is a
	// correct sequence and must not panic or log a failure.
	service.cancelEventsStream("never-started")
}

// TestEventsStreamStampsObservationTime proves the Endpoint stamps an observation
// time when the adapter supplied none, so a consumer can order events from
// different providers.
func TestEventsStreamStampsObservationTime(t *testing.T) {
	executor := &eventsExecutor{chunks: []protocol.EventsChunk{{Events: []protocol.Event{{EventType: "x"}}}}}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("stamp", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	chunk := lastFrameOfType(t, transport, channel.FrameEventsChunk).EventsChunk
	if chunk.ObservedAtMS == 0 {
		t.Fatal("chunk observation time was not stamped")
	}
}

// TestEventsStreamProviderGenerationRequiredKeepsItsCode proves a refusal with a
// real cause keeps that cause. Reporting it as provider_error would send the
// operator to investigate a provider that refused correctly, and it would hide the
// one fact that explains the empty stream.
func TestEventsStreamProviderGenerationRequiredKeepsItsCode(t *testing.T) {
	executor := &eventsExecutor{streamErr: &adapter.StreamError{Code: protocol.EventsGenerationRequired, Message: "no generation"}}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("gen", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != protocol.EventsGenerationRequired {
		t.Fatalf("error_code=%q want %q", code, protocol.EventsGenerationRequired)
	}
}

// TestEventsStreamLocalInvalidRequestIsNotProviderError proves a request the
// adapter refuses locally is reported as a request fault, not a Provider fault.
//
// The adapter refuses a positive count beside a follow, because one option says
// "stop after N" and the other says "never stop". That refusal used to be a plain
// error, so it fell through this switch to the provider_error default and told the
// operator the Provider had failed while the Provider was never started. The
// adapter now reports it as a StreamError carrying invalid_request, which is the
// same code the Provider returns for the same pair, so the classification survives
// the boundary and the operator is sent to the request instead of the Provider.
func TestEventsStreamLocalInvalidRequestIsNotProviderError(t *testing.T) {
	executor := &eventsExecutor{streamErr: &adapter.StreamError{Code: "invalid_request", Message: "max_events and follow are mutually exclusive"}}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("local-invalid", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != "invalid_request" {
		t.Fatalf("error_code=%q want invalid_request, because the request was wrong and the Provider never ran", code)
	}
}

func TestEventsStreamProviderTimeoutIsNotCancelled(t *testing.T) {
	executor := &eventsExecutor{streamErr: context.DeadlineExceeded}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("timeout", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != "follow_timeout" {
		t.Fatalf("error_code=%q want follow_timeout", code)
	}
}

func TestEventsStreamProviderBusyIsNotProviderError(t *testing.T) {
	executor := &eventsExecutor{streamErr: adapter.ErrBusy}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("busy", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != protocol.AdapterBusy {
		t.Fatalf("error_code=%q want %q", code, protocol.AdapterBusy)
	}
}

func TestEventsStreamProviderOutputLimitIsNotProviderError(t *testing.T) {
	executor := &eventsExecutor{streamErr: adapter.ErrOutputLimit}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("limit", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != protocol.OutputLimit {
		t.Fatalf("error_code=%q want %q", code, protocol.OutputLimit)
	}
}

func TestEventsStreamUnknownFailureIsProviderError(t *testing.T) {
	executor := &eventsExecutor{streamErr: errors.New("boom")}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("unknown", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != "provider_error" {
		t.Fatalf("error_code=%q want provider_error", code)
	}
}

// TestEventsStreamTruncationIsLabelled proves a shortened batch is never presented
// as a complete one.
func TestEventsStreamTruncationIsLabelled(t *testing.T) {
	executor := &eventsExecutor{chunks: []protocol.EventsChunk{{Events: []protocol.Event{{EventType: "x"}}, Truncated: true}}}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("trunc", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if !lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.Truncated {
		t.Fatal("terminal frame did not report truncation")
	}
}

// TestEventsStreamRefusesWithoutPermission proves the policy check runs before the
// streamer is consulted, so a refused caller cannot infer whether this Endpoint can
// stream events.
func TestEventsStreamRefusesWithoutPermission(t *testing.T) {
	service, transport, executor := newPolicyService(t, "ep-1", map[string]string{
		"denied.conf": "token denied-token\ndeny-all\n",
	})
	frame := eventsFrame("denied", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"})
	frame.EndpointCredential = &security.EndpointCredential{Token: "denied-token"}
	service.startEventsStream(context.Background(), frame)
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != "policy_denied" {
		t.Fatalf("error_code=%q want policy_denied", code)
	}
	// The counting executor does not implement EventsStreamer, so reaching it would
	// have produced events_unsupported instead of policy_denied. The code above is
	// therefore the proof that the policy ran first.
	_ = executor
}

// TestEventsStreamEndIsSentOnAdapterFailure proves the terminal frame is sent on
// every exit path, so a consumer never waits forever for a stream that already died.
func TestEventsStreamEndIsSentOnAdapterFailure(t *testing.T) {
	executor := &eventsExecutor{streamErr: errors.New("adapter died")}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("fail", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if got := transport.count(channel.FrameEventsEnd); got != 1 {
		t.Fatalf("end frames=%d want exactly 1", got)
	}
}

// TestEventsStreamSlotReleasedAfterEnd proves the slot is returned, so a later
// stream is admitted instead of being refused by a leak.
func TestEventsStreamSlotReleasedAfterEnd(t *testing.T) {
	executor := &eventsExecutor{}
	service, transport := newEventsService(t, executor)
	for i := 0; i < maxConcurrentEventsStreams+2; i++ {
		service.startEventsStream(context.Background(), eventsFrame("seq-"+string(rune('a'+i)), protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
		waitForFrames(t, transport, channel.FrameEventsEnd, i+1)
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	for _, frame := range transport.frames {
		if frame.Type == channel.FrameEventsEnd && frame.EventsEnd.ErrorCode == protocol.EventsTooManyStreams {
			t.Fatal("a completed stream leaked its slot")
		}
	}
}

// TestEventsStreamShutdownCancelsActiveStreams proves shutdown does not leave a
// provider child subscribed after the Endpoint stops serving.
func TestEventsStreamShutdownCancelsActiveStreams(t *testing.T) {
	executor := &eventsExecutor{block: true, started: make(chan struct{})}
	service, transport := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("shutdown", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	<-executor.started
	service.stopEventsStreams()
	waitForFrames(t, transport, channel.FrameEventsEnd, 1)
	if code := lastFrameOfType(t, transport, channel.FrameEventsEnd).EventsEnd.ErrorCode; code != "cancelled" {
		t.Fatalf("error_code=%q want cancelled", code)
	}
}

// TestEventsStreamWaitsForGoroutine proves the service wait group tracks the stream,
// so shutdown waits for in-flight work instead of returning while a goroutine still
// writes to a closed channel.
func TestEventsStreamWaitsForGoroutine(t *testing.T) {
	executor := &eventsExecutor{block: true, started: make(chan struct{})}
	service, _ := newEventsService(t, executor)
	service.startEventsStream(context.Background(), eventsFrame("wg", protocol.EventsStreamRequest{ResourceID: "r", ProviderGeneration: "g"}))
	<-executor.started
	service.stopEventsStreams()
	done := make(chan struct{})
	go func() {
		service.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("wait group did not settle after cancelling the stream")
	}
}
