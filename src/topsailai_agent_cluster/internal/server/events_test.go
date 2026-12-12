package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/channel"
	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/security"
)

// eventsStreamer is a streaming transport double for the events route. It
// records the request it received and replays a fixed event sequence.
//
// It also implements OutputRequester because the handler holds its transport in
// the Output field, which is typed OutputRequester, and asserts EventsStreamer
// from it. That is the same wiring the follow route already uses, so the double
// satisfies both interfaces rather than the handler gaining a second field.
type eventsStreamer struct {
	events   []channel.EventsEvent
	err      error
	gotReq   protocol.EventsStreamRequest
	gotEP    string
	callSeen bool
}

func (e *eventsStreamer) RequestOutput(context.Context, string, protocol.OutputSnapshotRequest) (protocol.OutputSnapshotResponse, error) {
	return protocol.OutputSnapshotResponse{}, nil
}

func (e *eventsStreamer) RequestEvents(_ context.Context, endpointID string, req protocol.EventsStreamRequest) (<-chan channel.EventsEvent, error) {
	e.callSeen = true
	e.gotEP = endpointID
	e.gotReq = req
	if e.err != nil {
		return nil, e.err
	}
	events := make(chan channel.EventsEvent, len(e.events))
	for _, event := range e.events {
		events <- event
	}
	close(events)
	return events, nil
}

// eventsHandler builds a handler whose output transport is the given double.
func eventsHandler(streamer any) *Handler {
	h := &Handler{Authenticator: security.BearerAuthenticator{Token: "secret"}}
	if s, ok := streamer.(OutputRequester); ok {
		h.Output = s
	}
	return h
}

// callEvents issues one authenticated events request and returns the recorder.
func callEvents(t *testing.T, h *Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestEventStreamForwardsEveryRequestField verifies the route translates the
// query into the standard request without dropping or reinterpreting a field.
//
// A dropped field is invisible in a diff because every remaining line is
// correct, so the assertion names each field rather than checking that the
// request is non-empty.
func TestEventStreamForwardsEveryRequestField(t *testing.T) {
	streamer := &eventsStreamer{events: []channel.EventsEvent{
		{End: &protocol.EventsEnd{ObservedAtMS: 30}},
	}}
	h := eventsHandler(streamer)
	rec := callEvents(t, h, "/api/v1/event-stream?endpoint_id=e1&resource_id=res_1"+
		"&provider_generation=g1&provider_target=pt"+
		"&max_events=7&max_bytes=2048"+
		"&event_types=tool_call.start,tool_call.end"+
		"&exclude_event_types=noise"+
		"&quiet=true&follow=true")

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !streamer.callSeen {
		t.Fatal("the transport was never called")
	}
	if streamer.gotEP != "e1" {
		t.Fatalf("endpoint %q", streamer.gotEP)
	}
	got := streamer.gotReq
	if got.ResourceID != "res_1" || got.ProviderGeneration != "g1" || got.ProviderTarget != "pt" {
		t.Fatalf("target fields lost: %+v", got)
	}
	if got.MaxEvents != 7 || got.MaxBytes != 2048 {
		t.Fatalf("bounds lost: max_events=%d max_bytes=%d", got.MaxEvents, got.MaxBytes)
	}
	if len(got.EventTypes) != 2 || got.EventTypes[0] != "tool_call.start" || got.EventTypes[1] != "tool_call.end" {
		t.Fatalf("inclusion filter lost: %v", got.EventTypes)
	}
	if len(got.ExcludeEventTypes) != 1 || got.ExcludeEventTypes[0] != "noise" {
		t.Fatalf("exclusion filter lost: %v", got.ExcludeEventTypes)
	}
	if !got.Quiet || !got.Follow {
		t.Fatalf("view flags lost: quiet=%v follow=%v", got.Quiet, got.Follow)
	}
}

// TestEventStreamRepeatsQuietOnTheTerminalRecord verifies the quiet view is
// reported to a machine consumer.
//
// The human-facing notice is a terminal line, which a script never sees. A
// stream that does not say it was filtered is a silent truncation, so the fact
// must travel in the document as well.
func TestEventStreamRepeatsQuietOnTheTerminalRecord(t *testing.T) {
	streamer := &eventsStreamer{events: []channel.EventsEvent{
		{Chunk: &protocol.EventsChunk{Events: []protocol.Event{{EventType: "tool_call.warning"}}, ObservedAtMS: 10}},
		{End: &protocol.EventsEnd{ObservedAtMS: 20, Quiet: true}},
	}}
	h := eventsHandler(streamer)
	rec := callEvents(t, h, "/api/v1/event-stream?endpoint_id=e1&resource_id=res_1&quiet=true")

	records := decodeRecords(t, rec.Body.String())
	if len(records) != 2 {
		t.Fatalf("records %d: %s", len(records), rec.Body.String())
	}
	if records[1]["type"] != "end" {
		t.Fatalf("terminal record type %v", records[1]["type"])
	}
	if records[1]["quiet"] != true {
		t.Fatalf("terminal record did not repeat the quiet view: %v", records[1])
	}
}

// TestEventStreamReportsCapacityAsItsOwnCode verifies a Server-side capacity
// refusal is not reported as an unreachable Endpoint.
//
// Reporting it as endpoint_offline told the operator the Endpoint was down while
// it was healthy and answering, which sent every investigation to the transport
// instead of to the limit.
func TestEventStreamReportsCapacityAsItsOwnCode(t *testing.T) {
	streamer := &eventsStreamer{err: channel.ErrEventsCapacity}
	h := eventsHandler(streamer)
	rec := callEvents(t, h, "/api/v1/event-stream?endpoint_id=e1&resource_id=res_1")

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, protocol.EventsTooManyStreams) {
		t.Fatalf("capacity refusal lost its own code: %s", body)
	}
	if strings.Contains(body, "endpoint_offline") {
		t.Fatalf("capacity refusal was reported as an offline Endpoint: %s", body)
	}
}

// TestEventStreamRefusesWithoutStreamingTransport verifies a transport that
// cannot stream reports unsupported instead of degrading into a bounded read.
//
// A bounded read presented as a stream looks complete while silently missing
// everything after it.
func TestEventStreamRefusesWithoutStreamingTransport(t *testing.T) {
	h := eventsHandler(snapshotOnlyRequester{})
	rec := callEvents(t, h, "/api/v1/event-stream?endpoint_id=e1&resource_id=res_1")

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "unsupported") {
		t.Fatalf("expected unsupported: %s", rec.Body.String())
	}
}

// TestEventStreamRequiresAnExactTarget verifies the route refuses a request that
// names no resource, because an events stream addresses one process.
func TestEventStreamRequiresAnExactTarget(t *testing.T) {
	streamer := &eventsStreamer{}
	h := eventsHandler(streamer)
	rec := callEvents(t, h, "/api/v1/event-stream?endpoint_id=e1")

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if streamer.callSeen {
		t.Fatal("the transport was called for a request with no target")
	}
}

// TestEventStreamClampsTheByteBudget verifies a caller cannot request a bound
// above the documented ceiling.
func TestEventStreamClampsTheByteBudget(t *testing.T) {
	streamer := &eventsStreamer{events: []channel.EventsEvent{
		{End: &protocol.EventsEnd{ObservedAtMS: 1}},
	}}
	h := eventsHandler(streamer)
	callEvents(t, h, "/api/v1/event-stream?endpoint_id=e1&resource_id=res_1&max_bytes=99999999")

	if streamer.gotReq.MaxBytes != protocol.MaxEventsBytesCeiling {
		t.Fatalf("max_bytes %d, want the ceiling %d", streamer.gotReq.MaxBytes, protocol.MaxEventsBytesCeiling)
	}
}

// TestEventStreamDefaultsTheBounds verifies an absent bound keeps the documented
// default rather than becoming zero, which would end the stream immediately.
func TestEventStreamDefaultsTheBounds(t *testing.T) {
	streamer := &eventsStreamer{events: []channel.EventsEvent{
		{End: &protocol.EventsEnd{ObservedAtMS: 1}},
	}}
	h := eventsHandler(streamer)
	callEvents(t, h, "/api/v1/event-stream?endpoint_id=e1&resource_id=res_1")

	if streamer.gotReq.MaxEvents != protocol.DefaultMaxEvents {
		t.Fatalf("max_events %d, want the default %d", streamer.gotReq.MaxEvents, protocol.DefaultMaxEvents)
	}
	if streamer.gotReq.MaxBytes != protocol.DefaultMaxEventsBytes {
		t.Fatalf("max_bytes %d, want the default %d", streamer.gotReq.MaxBytes, protocol.DefaultMaxEventsBytes)
	}
}

// TestEventStreamFollowCarriesNoInventedCount verifies a follow request reaches
// the Endpoint with no count.
//
// A follow stream has no count, so the bounded default must not be invented for
// it. The two options are contradictory: one says "stop after N" and the other
// says "never stop". The adapter refuses that pair before any Provider process
// starts, and the Endpoint can only report the refusal as a generic
// provider_error, which is what the operator saw as "events does not work".
//
// This test drives the request through the Server route, because the defect lived
// exactly in the seam between two individually correct behaviours: the Server
// applied a default to an absent count, and the adapter refused a count beside a
// follow. A test of either side alone cannot see the disagreement.
func TestEventStreamFollowCarriesNoInventedCount(t *testing.T) {
	streamer := &eventsStreamer{events: []channel.EventsEvent{
		{End: &protocol.EventsEnd{ObservedAtMS: 1}},
	}}
	h := eventsHandler(streamer)
	callEvents(t, h, "/api/v1/event-stream?endpoint_id=e1&resource_id=res_1&follow=true")

	if !streamer.gotReq.Follow {
		t.Fatal("follow was not forwarded, so this test would not exercise the defect")
	}
	if streamer.gotReq.MaxEvents != 0 {
		t.Fatalf("max_events %d on a follow request, want 0 because a follow has no count",
			streamer.gotReq.MaxEvents)
	}
}

// TestEventStreamFollowKeepsAnExplicitCount verifies the Server does not silently
// discard a count the caller really sent.
//
// The adapter still refuses a positive count beside a follow, and that refusal is
// correct: a caller who passed both expected neither. The Server's job is to stop
// inventing a count, not to hide one the caller supplied.
func TestEventStreamFollowKeepsAnExplicitCount(t *testing.T) {
	streamer := &eventsStreamer{events: []channel.EventsEvent{
		{End: &protocol.EventsEnd{ObservedAtMS: 1}},
	}}
	h := eventsHandler(streamer)
	callEvents(t, h, "/api/v1/event-stream?endpoint_id=e1&resource_id=res_1&follow=true&max_events=7")

	if streamer.gotReq.MaxEvents != 7 {
		t.Fatalf("max_events %d, want the caller's own 7", streamer.gotReq.MaxEvents)
	}
}

// TestEventStreamRejectsNonGet verifies the route is read-only.
func TestEventStreamRejectsNonGet(t *testing.T) {
	h := eventsHandler(&eventsStreamer{})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/event-stream?endpoint_id=e1&resource_id=res_1", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
}

// TestEventStreamPropagatesTransportFailure verifies a transport error other
// than capacity is reported as an unreachable Endpoint.
func TestEventStreamPropagatesTransportFailure(t *testing.T) {
	streamer := &eventsStreamer{err: errors.New("dial failed")}
	h := eventsHandler(streamer)
	rec := callEvents(t, h, "/api/v1/event-stream?endpoint_id=e1&resource_id=res_1")

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "endpoint_offline") {
		t.Fatalf("expected endpoint_offline: %s", rec.Body.String())
	}
}

// TestSplitCSVDropsEmptyEntries verifies the list parser yields no filter for an
// absent value and no empty filter for a trailing comma.
func TestSplitCSVDropsEmptyEntries(t *testing.T) {
	if got := splitCSV(""); len(got) != 0 {
		t.Fatalf("empty value produced %v", got)
	}
	if got := splitCSV("a, ,b,"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("split produced %v", got)
	}
}
