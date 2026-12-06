package tui

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// eventsStub serves a scripted event stream and records the request it received.
// It embeds interactiveStub so a test can also drive the interactive path, which
// needs the store reads that resolve a target.
type eventsStub struct {
	interactiveStub
	records   []protocol.EventsStreamRecord
	startErr  error
	requests  []protocol.EventsStreamRequest
	mu        sync.Mutex
	started   int
	blockOpen bool
}

// StreamEvents implements the optional streaming seam.
func (s *eventsStub) StreamEvents(ctx context.Context, request protocol.EventsStreamRequest) (<-chan protocol.EventsStreamRecord, error) {
	s.mu.Lock()
	s.started++
	s.requests = append(s.requests, request)
	startErr := s.startErr
	records := append([]protocol.EventsStreamRecord(nil), s.records...)
	blockOpen := s.blockOpen
	s.mu.Unlock()
	if startErr != nil {
		return nil, startErr
	}
	channel := make(chan protocol.EventsStreamRecord, len(records)+1)
	for _, record := range records {
		channel <- record
	}
	if !blockOpen {
		close(channel)
	}
	return channel, nil
}

// startCount reports how many streams were opened.
func (s *eventsStub) startCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

// eventRequests returns the recorded requests so a test can assert the exact
// target, generation and view a stream was opened with.
func (s *eventsStub) eventRequests() []protocol.EventsStreamRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]protocol.EventsStreamRequest(nil), s.requests...)
}

// TestParseEventsArgsDefaultsToTheQuietView proves the default hides tool-call
// payload events, because that is the view the operator asked for. A default that
// silently showed everything would make the common case noisy, and a default that
// was applied at render time instead of here would break the event count.
func TestParseEventsArgsDefaultsToTheQuietView(t *testing.T) {
	request, err := parseEventsArgs("", protocol.DefaultMaxEvents, 1024)
	if err != nil {
		t.Fatalf("parseEventsArgs: %v", err)
	}
	if !request.Quiet {
		t.Fatal("the default view is not quiet")
	}
	if request.MaxEvents != protocol.DefaultMaxEvents || request.MaxBytes != 1024 {
		t.Fatalf("bounds=%d/%d", request.MaxEvents, request.MaxBytes)
	}
	if request.Follow {
		t.Fatal("the default form follows")
	}
}

// TestParseEventsArgsAllClearsTheQuietView proves --all is the one spelling that
// shows every event, so an operator who wants the full stream has a way to ask.
func TestParseEventsArgsAllClearsTheQuietView(t *testing.T) {
	request, err := parseEventsArgs("--all", protocol.DefaultMaxEvents, 1024)
	if err != nil {
		t.Fatalf("parseEventsArgs: %v", err)
	}
	if request.Quiet {
		t.Fatal("--all did not clear the quiet view")
	}
}

// TestParseEventsArgsInclusionReplacesTheQuietView proves an explicit inclusion
// filter replaces the default rather than intersecting with it. Intersecting the
// two could legitimately produce zero events, which an operator would read as an
// idle agent rather than as an empty filter.
func TestParseEventsArgsInclusionReplacesTheQuietView(t *testing.T) {
	request, err := parseEventsArgs("--event-types tool_call.start", protocol.DefaultMaxEvents, 1024)
	if err != nil {
		t.Fatalf("parseEventsArgs: %v", err)
	}
	if request.Quiet {
		t.Fatal("an explicit inclusion filter kept the quiet default, so the two would intersect")
	}
	if len(request.EventTypes) != 1 || request.EventTypes[0] != "tool_call.start" {
		t.Fatalf("event types=%v", request.EventTypes)
	}
}

// TestParseEventsArgsExclusionComposesWithTheQuietView proves an exclusion list
// does not clear the quiet default, because the two are additive: the operator
// asked to hide more, not to show everything.
func TestParseEventsArgsExclusionComposesWithTheQuietView(t *testing.T) {
	request, err := parseEventsArgs("--exclude-event-types llm.request", protocol.DefaultMaxEvents, 1024)
	if err != nil {
		t.Fatalf("parseEventsArgs: %v", err)
	}
	if !request.Quiet {
		t.Fatal("an exclusion list cleared the quiet default, so the two would not compose")
	}
	if len(request.ExcludeEventTypes) != 1 || request.ExcludeEventTypes[0] != "llm.request" {
		t.Fatalf("excluded types=%v", request.ExcludeEventTypes)
	}
}

// TestParseEventsArgsRefusesCountWithFollow proves the two termination modes are
// mutually exclusive, because one says "stop after N" and the other says "never
// stop"; a caller who passed both expected neither.
func TestParseEventsArgsRefusesCountWithFollow(t *testing.T) {
	_, err := parseEventsArgs("--max-events 5 -f", protocol.DefaultMaxEvents, 1024)
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("err=%v", err)
	}
}

// TestParseEventsArgsFollowDropsTheCount proves a follow stream carries no count,
// because forwarding one would ask the provider to apply a bound the operator did
// not request.
func TestParseEventsArgsFollowDropsTheCount(t *testing.T) {
	request, err := parseEventsArgs("-f", protocol.DefaultMaxEvents, 1024)
	if err != nil {
		t.Fatalf("parseEventsArgs: %v", err)
	}
	if !request.Follow {
		t.Fatal("follow was not recorded")
	}
	if request.MaxEvents != 0 {
		t.Fatalf("follow kept a count: %d", request.MaxEvents)
	}
}

// TestParseEventsArgsRejectsAnEmptyTypeEntry proves a trailing comma is refused
// rather than skipped, because skipping it would silently drop a filter the
// operator believed they had set.
func TestParseEventsArgsRejectsAnEmptyTypeEntry(t *testing.T) {
	if _, err := parseEventsArgs("--event-types a,,b", protocol.DefaultMaxEvents, 1024); err == nil {
		t.Fatal("an empty type entry was accepted")
	}
}

// TestParseEventsArgsRejectsAnUnknownOption proves an unrecognised option is a
// usage error rather than a positional, so a typo cannot silently become a target.
func TestParseEventsArgsRejectsAnUnknownOption(t *testing.T) {
	if _, err := parseEventsArgs("--nope", protocol.DefaultMaxEvents, 1024); err == nil {
		t.Fatal("an unknown option was accepted")
	}
}

// TestParseEventsArgsRejectsTwoTargets proves the grammar accepts at most one
// session token, so an ambiguous command line is refused instead of resolved to
// whichever token happened to come first.
func TestParseEventsArgsRejectsTwoTargets(t *testing.T) {
	if _, err := parseEventsArgs("res-1 res-2", protocol.DefaultMaxEvents, 1024); err == nil {
		t.Fatal("two targets were accepted")
	}
}

// TestParseEventsArgsRejectsACountAboveTheCeiling proves the count is bounded, so
// a caller cannot request a stream larger than the contract permits.
func TestParseEventsArgsRejectsACountAboveTheCeiling(t *testing.T) {
	raw := "--max-events " + itoa(protocol.MaxEventsCeiling+1)
	if _, err := parseEventsArgs(raw, protocol.DefaultMaxEvents, 1024); err == nil {
		t.Fatal("a count above the ceiling was accepted")
	}
}

// TestRenderEventsQuietNoticeNamesTheFlag proves the reduced view is stated and
// names the way out. A stream that silently omits records is a filtered view
// presented as a complete one, which is the same defect as an unlabelled
// truncation.
func TestRenderEventsQuietNoticeNamesTheFlag(t *testing.T) {
	notice := renderEventsQuietNotice(ColorPolicy{}, false)
	if !strings.Contains(notice, "quiet view") {
		t.Fatalf("notice does not name the view: %q", notice)
	}
	if !strings.Contains(notice, "--all") {
		t.Fatalf("notice does not name the way out: %q", notice)
	}
	if !strings.HasPrefix(notice, eventsStatusPrefix) {
		t.Fatalf("notice lost its prefix: %q", notice)
	}
}

// TestRenderEventsStatusNeverLeaksPresentationIntoJSON proves a JSON consumer
// receives neither the prefix nor an escape sequence, because either one would
// corrupt the stream it is decoding.
func TestRenderEventsStatusNeverLeaksPresentationIntoJSON(t *testing.T) {
	got := renderEventsStatus("events ended", ansiDim, ColorPolicy{Enabled: true}, true)
	if strings.Contains(got, eventsStatusPrefix) || strings.Contains(got, "\x1b") {
		t.Fatalf("json status carried presentation: %q", got)
	}
}

// TestRenderEventsStatusUsesItsOwnPrefix proves the events prefix is distinct
// from the follow prefix, because the two streams carry different data and one
// prefix for both would make the terminal unable to say which produced a line.
func TestRenderEventsStatusUsesItsOwnPrefix(t *testing.T) {
	got := renderEventsStatus("events ended", ansiDim, ColorPolicy{}, false)
	if !strings.HasPrefix(got, "events>") {
		t.Fatalf("got=%q", got)
	}
	if strings.Contains(got, followStatusPrefix) {
		t.Fatalf("events status used the follow prefix: %q", got)
	}
}

// TestRenderEventSanitizesThePayload proves a streamed payload cannot carry a
// terminal control sequence into the operator's terminal, because the payload is
// provider data no matter how it arrives.
func TestRenderEventSanitizesThePayload(t *testing.T) {
	var buffer bytes.Buffer
	renderEvent(&buffer, protocol.Event{EventType: "tool_call.start", Payload: `{"text":"safe\u001b[2Jtext"}`}, ColorPolicy{})
	if strings.Contains(buffer.String(), "\x1b[2J") {
		t.Fatalf("clear-screen sequence survived: %q", buffer.String())
	}
}

// TestRenderEventPrintsTheTypeVerbatim proves the provider's own event type is
// printed unchanged, because the cluster does not interpret it and a renamed type
// would make the operator's filter and the rendered line disagree.
func TestRenderEventPrintsTheTypeVerbatim(t *testing.T) {
	var buffer bytes.Buffer
	renderEvent(&buffer, protocol.Event{EventType: "tool_call.denied"}, ColorPolicy{})
	if !strings.Contains(buffer.String(), "tool_call.denied") {
		t.Fatalf("type lost: %q", buffer.String())
	}
}

// TestRenderEventMarksATruncatedPayload proves a shortened payload is labelled,
// so a partial record is never presented as a complete one.
func TestRenderEventMarksATruncatedPayload(t *testing.T) {
	var buffer bytes.Buffer
	renderEvent(&buffer, protocol.Event{EventType: "x", Payload: `{"a":1}`, Truncated: true}, ColorPolicy{})
	if !strings.Contains(buffer.String(), "payload truncated") {
		t.Fatalf("truncation unlabelled: %q", buffer.String())
	}
}

// TestRenderEventsRecordReportsEndState proves a clean end and a failed end are
// distinguishable, so an interrupted stream never looks like a finished one.
func TestRenderEventsRecordReportsEndState(t *testing.T) {
	cases := []struct {
		name      string
		errorCode string
		want      string
	}{
		{name: "clean end", errorCode: "", want: "events> events ended\n"},
		{name: "provider error", errorCode: "provider_error", want: "events> events ended: provider_error\n"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var buffer bytes.Buffer
			if err := renderEventsRecord(&buffer, protocol.EventsStreamRecord{End: true, ErrorCode: testCase.errorCode}, ColorPolicy{}, false); err != nil {
				t.Fatalf("renderEventsRecord: %v", err)
			}
			if buffer.String() != testCase.want {
				t.Fatalf("got=%q want=%q", buffer.String(), testCase.want)
			}
		})
	}
}

// TestRenderEventsRecordJSONIsOneDocumentPerLine proves the machine-readable form
// stays newline-delimited, so a caller can decode it incrementally.
func TestRenderEventsRecordJSONIsOneDocumentPerLine(t *testing.T) {
	var buffer bytes.Buffer
	record := protocol.EventsStreamRecord{Events: []protocol.Event{{EventType: "x", ObservedAtMS: 7}}}
	if err := renderEventsRecord(&buffer, record, ColorPolicy{}, true); err != nil {
		t.Fatalf("renderEventsRecord: %v", err)
	}
	rendered := buffer.String()
	if strings.Count(rendered, "\n") != 1 || !strings.HasSuffix(rendered, "\n") {
		t.Fatalf("not one document per line: %q", rendered)
	}
	// The observation time lives on the event, whose tag is observed_at_ms; the
	// record's own field carries no tag. Asserting the record-level spelling would
	// pass only if the renderer emitted a field it does not have.
	if !strings.Contains(rendered, `"observed_at_ms":7`) {
		t.Fatalf("observation time lost: %q", rendered)
	}
}

// TestRenderEventsRecordJSONCarriesTheQuietFact proves the terminal record states
// the reduced view as a field. A human sees the dim notice, but a machine consumer
// cannot, so a stream that does not state what it filtered is a silent truncation
// for exactly the caller least able to notice.
func TestRenderEventsRecordJSONCarriesTheQuietFact(t *testing.T) {
	var buffer bytes.Buffer
	if err := renderEventsRecord(&buffer, protocol.EventsStreamRecord{End: true, Quiet: true}, ColorPolicy{}, true); err != nil {
		t.Fatalf("renderEventsRecord: %v", err)
	}
	if !strings.Contains(buffer.String(), `"Quiet":true`) {
		t.Fatalf("the quiet view was not carried on the terminal record: %q", buffer.String())
	}
}

// TestStreamEventsStreamsUntilEnd proves the standalone path writes every record
// and stops on the terminal record instead of waiting for the channel to close.
func TestStreamEventsStreamsUntilEnd(t *testing.T) {
	stub := &eventsStub{records: []protocol.EventsStreamRecord{
		{Events: []protocol.Event{{EventType: "first"}}},
		{Events: []protocol.Event{{EventType: "second"}}},
		{End: true},
	}}
	var out bytes.Buffer
	runner := CommandRunner{API: stub}
	request := eventsRequest{EndpointID: "endpoint-1", ResourceID: "res-1", ProviderGeneration: "generation-1", MaxEvents: 10, MaxBytes: 1024, Quiet: true}
	if err := runner.StreamEvents(context.Background(), &out, request, false, ColorPolicy{}); err != nil {
		t.Fatalf("StreamEvents: %v", err)
	}
	rendered := out.String()
	for _, want := range []string{"first", "second", "events ended"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("missing %q in %q", want, rendered)
		}
	}
	got := stub.eventRequests()[0]
	if got.EndpointID != "endpoint-1" || got.ResourceID != "res-1" || got.ProviderGeneration != "generation-1" {
		t.Fatalf("request=%+v", got)
	}
}

// TestStreamEventsNoticesTheQuietViewOnce proves the notice is printed once per
// stream rather than on every record, because a repeated notice would bury the
// events it is describing.
func TestStreamEventsNoticesTheQuietViewOnce(t *testing.T) {
	stub := &eventsStub{records: []protocol.EventsStreamRecord{
		{Events: []protocol.Event{{EventType: "a"}}, Quiet: true},
		{Events: []protocol.Event{{EventType: "b"}}, Quiet: true},
		{End: true, Quiet: true},
	}}
	var out bytes.Buffer
	runner := CommandRunner{API: stub}
	request := eventsRequest{EndpointID: "endpoint-1", ResourceID: "res-1", ProviderGeneration: "generation-1", MaxEvents: 10, MaxBytes: 1024, Quiet: true}
	if err := runner.StreamEvents(context.Background(), &out, request, false, ColorPolicy{}); err != nil {
		t.Fatalf("StreamEvents: %v", err)
	}
	if count := strings.Count(out.String(), "quiet view"); count != 1 {
		t.Fatalf("quiet notice printed %d times: %q", count, out.String())
	}
}

// TestStreamEventsReportsInterruptedStream proves a channel that closes without a
// terminal record is reported as interrupted, never as a clean finish.
func TestStreamEventsReportsInterruptedStream(t *testing.T) {
	stub := &eventsStub{records: []protocol.EventsStreamRecord{{Events: []protocol.Event{{EventType: "only"}}}}}
	var out bytes.Buffer
	runner := CommandRunner{API: stub}
	request := eventsRequest{EndpointID: "endpoint-1", ResourceID: "res-1", ProviderGeneration: "generation-1", MaxEvents: 10, MaxBytes: 1024}
	if err := runner.StreamEvents(context.Background(), &out, request, false, ColorPolicy{}); err != nil {
		t.Fatalf("StreamEvents: %v", err)
	}
	if !strings.Contains(out.String(), "stream_interrupted") {
		t.Fatalf("interruption unlabelled: %q", out.String())
	}
}

// TestStreamEventsStopsOnCancellation proves the standalone stream ends when the
// caller cancels, so an operator interrupt is a normal stop rather than a hang.
func TestStreamEventsStopsOnCancellation(t *testing.T) {
	stub := &eventsStub{blockOpen: true}
	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer
	runner := CommandRunner{API: stub}
	request := eventsRequest{EndpointID: "endpoint-1", ResourceID: "res-1", ProviderGeneration: "generation-1", MaxEvents: 10, MaxBytes: 1024}
	done := make(chan error, 1)
	go func() {
		done <- runner.StreamEvents(ctx, &out, request, false, ColorPolicy{})
	}()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("StreamEvents: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("StreamEvents did not stop after cancellation")
	}
	if !strings.Contains(out.String(), "events stopped") {
		t.Fatalf("stop unlabelled: %q", out.String())
	}
}

// TestStreamEventsRefusesClientWithoutStreaming proves a client without the seam
// refuses events explicitly instead of degrading into something that looks like a
// stream, because an event channel has no persisted form to fall back to.
func TestStreamEventsRefusesClientWithoutStreaming(t *testing.T) {
	stub := &interactiveStub{endpoints: []protocol.Endpoint{{EndpointID: "endpoint-1"}}, reports: map[string]protocol.InventoryReport{"endpoint-1": testInventory()}}
	var out bytes.Buffer
	runner := CommandRunner{API: stub}
	request := eventsRequest{EndpointID: "endpoint-1", ResourceID: "res-1", ProviderGeneration: "generation-1", MaxEvents: 10, MaxBytes: 1024}
	err := runner.StreamEvents(context.Background(), &out, request, false, ColorPolicy{})
	if err == nil || !strings.Contains(err.Error(), "does not support streaming events") {
		t.Fatalf("err=%v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected output: %q", out.String())
	}
}

// TestStreamEventsReportsStartFailure proves a refusal from the seam is returned
// rather than rendered as an empty stream, because an empty stream reads as "the
// agent was idle" and hides the real reason.
func TestStreamEventsReportsStartFailure(t *testing.T) {
	stub := &eventsStub{startErr: errors.New("generation_required")}
	var out bytes.Buffer
	runner := CommandRunner{API: stub}
	request := eventsRequest{EndpointID: "endpoint-1", ResourceID: "res-1", ProviderGeneration: "generation-1", MaxEvents: 10, MaxBytes: 1024}
	err := runner.StreamEvents(context.Background(), &out, request, false, ColorPolicy{})
	if err == nil || !strings.Contains(err.Error(), "generation_required") {
		t.Fatalf("err=%v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("a failed start rendered output: %q", out.String())
	}
}

// eventsSessionState builds a session-scope state whose identity matches
// testInventory, so a test exercises the command rather than the scope refusal.
// The zero value of ScopeKind is ScopeWorkspace, where an empty target is refused
// on purpose, so a test that wants the session path must enter it explicitly.
func eventsSessionState() *interactiveState {
	state := &interactiveState{}
	state.enterSessionDetails(protocol.Endpoint{EndpointID: "endpoint-1", Hostname: "host-one"}, "session-1", "provider-session-1", "session one", "adapter-1", "generation-1", "")
	return state
}

// TestInteractiveEventsNamesItsOwnCommandInTheScopeRefusal proves the shared
// resolver names the command the operator typed. logsTarget is shared with logs,
// so a hardcoded name there would tell an operator to run a different command than
// the one they asked for, which reads as a defect in the command they used.
func TestInteractiveEventsNamesItsOwnCommandInTheScopeRefusal(t *testing.T) {
	stub := &eventsStub{interactiveStub: interactiveStub{endpoints: []protocol.Endpoint{{EndpointID: "endpoint-1"}}, reports: map[string]protocol.InventoryReport{"endpoint-1": testInventory()}}}
	// The zero value of ScopeKind is ScopeWorkspace, where an empty target is
	// refused; that refusal is the sentence under test.
	state := &interactiveState{}
	var out bytes.Buffer
	err := interactiveEvents(context.Background(), stub, state, "", 1024, &out, ColorPolicy{})
	if err == nil {
		t.Fatal("an empty target in workspace scope was accepted")
	}
	if !strings.Contains(err.Error(), "events requires a session") {
		t.Fatalf("refusal does not name events: %v", err)
	}
	if strings.Contains(err.Error(), "logs requires") {
		t.Fatalf("refusal names another command: %v", err)
	}
	if state.events != nil {
		t.Fatal("a refused command armed a stream")
	}
}

// TestInteractiveEventsRefusesAnUnverifiedSession proves the interactive gate is
// stricter than logs. An output read addresses a persisted file, so an unverified
// row is still readable; an event stream addresses a live process, so a row with
// no generation cannot be followed at all. The refusal names the real reason and
// the one command that can help, because "not found" and "generation changed" are
// both false here and both hide the only recovery step.
func TestInteractiveEventsRefusesAnUnverifiedSession(t *testing.T) {
	report := protocol.InventoryReport{ReportComplete: true, CollectionStatus: protocol.CollectionSucceeded, Adapters: []protocol.AdapterSummary{{AdapterID: "adapter-1", DataKnown: true, CollectionStatus: protocol.CollectionSucceeded}}, Sessions: []protocol.Session{{ClusterSessionID: "session-1", AdapterID: "adapter-1", ProviderGeneration: "", State: "unknown", CollectionStatus: protocol.CollectionSucceeded}}}
	stub := &eventsStub{interactiveStub: interactiveStub{endpoints: []protocol.Endpoint{{EndpointID: "endpoint-1"}}, reports: map[string]protocol.InventoryReport{"endpoint-1": report}}}
	state := eventsSessionState()
	var out bytes.Buffer
	err := interactiveEvents(context.Background(), stub, state, "", 1024, &out, ColorPolicy{})
	if err == nil {
		t.Fatal("an unverified session was accepted")
	}
	if !strings.Contains(err.Error(), "no verified generation") {
		t.Fatalf("refusal does not name the reason: %v", err)
	}
	if !strings.Contains(err.Error(), "logs") {
		t.Fatalf("refusal does not name the recovery step: %v", err)
	}
	if stub.startCount() != 0 {
		t.Fatal("a stream was opened for an unverified session")
	}
	if state.events != nil {
		t.Fatal("an unverified session armed a stream")
	}
}

// TestInteractiveEventsArmsTheResolvedTarget proves the armed intent carries the
// resolved cluster identity and the verified generation, so the stream addresses
// the exact session the operator named rather than whatever the provider reports
// later.
func TestInteractiveEventsArmsTheResolvedTarget(t *testing.T) {
	stub := &eventsStub{interactiveStub: interactiveStub{endpoints: []protocol.Endpoint{{EndpointID: "endpoint-1"}}, reports: map[string]protocol.InventoryReport{"endpoint-1": testInventory()}}}
	state := eventsSessionState()
	var out bytes.Buffer
	if err := interactiveEvents(context.Background(), stub, state, "", 1024, &out, ColorPolicy{}); err != nil {
		t.Fatalf("interactiveEvents: %v", err)
	}
	if state.events == nil {
		t.Fatal("no stream was armed")
	}
	if state.events.ResourceID != "session-1" || state.events.ProviderGeneration != "generation-1" {
		t.Fatalf("armed=%+v", *state.events)
	}
	if !state.events.Quiet {
		t.Fatal("the armed intent lost the quiet default")
	}
	if !strings.Contains(out.String(), "any key stops") {
		t.Fatalf("announcement does not state how to stop: %q", out.String())
	}
}

// TestInteractiveEventsAnnouncesTheBoundedFormIsNotHistory proves the bounded
// announcement says the stream reports what happens next. The provider channel has
// no replay, so an operator who read the bounded form as a history query would
// interpret an empty result as "nothing ever happened".
func TestInteractiveEventsAnnouncesTheBoundedFormIsNotHistory(t *testing.T) {
	stub := &eventsStub{interactiveStub: interactiveStub{endpoints: []protocol.Endpoint{{EndpointID: "endpoint-1"}}, reports: map[string]protocol.InventoryReport{"endpoint-1": testInventory()}}}
	state := eventsSessionState()
	var out bytes.Buffer
	if err := interactiveEvents(context.Background(), stub, state, "--max-events 7", 1024, &out, ColorPolicy{}); err != nil {
		t.Fatalf("interactiveEvents: %v", err)
	}
	if !strings.Contains(out.String(), "not history") {
		t.Fatalf("announcement does not state the bounded form is not history: %q", out.String())
	}
	if !strings.Contains(out.String(), "7") {
		t.Fatalf("announcement does not state the count: %q", out.String())
	}
}

// TestInteractiveEventsAnnouncesTheFollowGap proves the follow announcement states
// that a dropped link loses the events it missed. The provider channel has no
// replay, so a follow that reconnects resumes from now; an operator who believed
// the stream was seamless would read a gap as a quiet period.
func TestInteractiveEventsAnnouncesTheFollowGap(t *testing.T) {
	stub := &eventsStub{interactiveStub: interactiveStub{endpoints: []protocol.Endpoint{{EndpointID: "endpoint-1"}}, reports: map[string]protocol.InventoryReport{"endpoint-1": testInventory()}}}
	state := eventsSessionState()
	var out bytes.Buffer
	if err := interactiveEvents(context.Background(), stub, state, "-f", 1024, &out, ColorPolicy{}); err != nil {
		t.Fatalf("interactiveEvents: %v", err)
	}
	if !strings.Contains(out.String(), "loses the events it missed") {
		t.Fatalf("announcement does not state the follow gap: %q", out.String())
	}
}

// TestInteractiveEventsRefusesClientWithoutStreaming proves the interactive path
// refuses before arming, so the operator learns the capability is missing instead
// of watching a prompt that will never produce a record.
func TestInteractiveEventsRefusesClientWithoutStreaming(t *testing.T) {
	stub := &interactiveStub{endpoints: []protocol.Endpoint{{EndpointID: "endpoint-1"}}, reports: map[string]protocol.InventoryReport{"endpoint-1": testInventory()}}
	state := eventsSessionState()
	var out bytes.Buffer
	err := interactiveEvents(context.Background(), stub, state, "", 1024, &out, ColorPolicy{})
	if err == nil || !strings.Contains(err.Error(), "does not support streaming events") {
		t.Fatalf("err=%v", err)
	}
	if state.events != nil {
		t.Fatal("a stream was armed without the seam")
	}
}

// TestEventsOptionsFromFlagsIsTheSingleRuleSite proves the shared rule function
// applies every decision, so the two surfaces cannot drift. Each case states one
// rule; a second copy of any of them would be a second place to forget.
func TestEventsOptionsFromFlagsIsTheSingleRuleSite(t *testing.T) {
	cases := []struct {
		name          string
		maxEvents     int
		countExplicit bool
		types         []string
		quiet         bool
		follow        bool
		wantQuiet     bool
		wantCount     int
		wantErr       bool
	}{
		{name: "default stays quiet", maxEvents: 100, quiet: true, wantQuiet: true, wantCount: 100},
		{name: "all clears quiet", maxEvents: 100, quiet: false, wantQuiet: false, wantCount: 100},
		{name: "inclusion replaces quiet", maxEvents: 100, types: []string{"a"}, quiet: true, wantQuiet: false, wantCount: 100},
		// The default bound is not a request, so the follow form stays reachable
		// without the operator also passing a count it must not have.
		{name: "follow drops the default count", maxEvents: 100, quiet: true, follow: true, wantQuiet: true, wantCount: 0},
		{name: "follow with an explicit count is refused", maxEvents: 5, countExplicit: true, quiet: true, follow: true, wantErr: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			options, err := EventsOptionsFromFlags(testCase.maxEvents, testCase.countExplicit, testCase.types, nil, testCase.quiet, testCase.follow)
			if testCase.wantErr {
				if err == nil {
					t.Fatal("the combination was accepted")
				}
				return
			}
			if err != nil {
				t.Fatalf("EventsOptionsFromFlags: %v", err)
			}
			if options.Quiet != testCase.wantQuiet {
				t.Fatalf("quiet=%v want=%v", options.Quiet, testCase.wantQuiet)
			}
			if options.MaxEvents != testCase.wantCount {
				t.Fatalf("count=%d want=%d", options.MaxEvents, testCase.wantCount)
			}
		})
	}
}

// itoa renders a small integer without importing strconv into the test file, so
// the ceiling case reads as one expression.
func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := make([]byte, 0, 8)
	for value > 0 {
		digits = append([]byte{byte('0' + value%10)}, digits...)
		value /= 10
	}
	return string(digits)
}
