package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// eventsRequest builds one follow_events request for the shared session fixture.
//
// The target comes from sessionTarget rather than a hand-built key, because
// resolveReadTarget proves a row-scoped key from filenames or discovery, and a
// fixture that cannot be resolved would fail before the code under test ran.
func eventsRequest(t *testing.T, payload string) request {
	t.Helper()
	value := validRequest(functionFollowEvents)
	value.Target = sessionTarget(t)
	value.Payload = json.RawMessage(payload)
	return value
}

// eventsProvider returns a provider whose discovery answers the shared fixture.
func eventsProvider(runner *fakeStreamRunner) *provider {
	return fixedProvider(runner)
}

// TestEventsArgvCarriesTheCompleteRowAddress proves the argv addresses one exact
// agent rather than a session.
//
// The fixture is a member agent on purpose. A manager row would pass without the
// kind flag, because the provider defaults to the session kind, so a fixture that
// cannot express the failure mode would certify nothing.
func TestEventsArgvCarriesTheCompleteRowAddress(t *testing.T) {
	argv, err := runtimeEventsArgs(providerSessionTarget{SessionID: "sess-1", PID: 77, IsTask: true}, eventsPayload{MaxEvents: 5})
	if err != nil {
		t.Fatalf("argv error = %v", err)
	}
	want := []string{"runtime", "events", "-s", "sess-1", "-p", "77", "--is-task", "--max-events", "5"}
	if !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv = %v want %v", argv, want)
	}
}

// TestEventsArgvNeverPassesJSON proves the stream never asks for the JSON envelope.
//
// The provider rejects `--json` together with the event stream, because the stream
// is already one JSON object per line. Passing it would turn a working invocation
// into a usage error, and the operator would read a usage failure as a Provider
// defect.
func TestEventsArgvNeverPassesJSON(t *testing.T) {
	for _, payload := range []eventsPayload{
		{MaxEvents: 5},
		{Follow: true},
		{Follow: true, Quiet: true},
		{MaxEvents: 5, EventTypes: []string{"tool_call.*"}},
	} {
		argv, err := runtimeEventsArgs(providerSessionTarget{SessionID: "sess-1", PID: 77}, payload)
		if err != nil {
			t.Fatalf("argv error = %v", err)
		}
		for _, token := range argv {
			if token == "--json" {
				t.Fatalf("argv = %v must not carry --json", argv)
			}
		}
	}
}

// TestEventsArgvRefusesAMissingPID proves a session-only selector is refused.
//
// Falling back to a session-only argv would silently resolve the manager row and
// return a successful stream for an agent the operator never addressed, which is a
// wrong-target success rather than an error.
func TestEventsArgvRefusesAMissingPID(t *testing.T) {
	_, err := runtimeEventsArgs(providerSessionTarget{SessionID: "sess-1"}, eventsPayload{MaxEvents: 5})
	if err == nil {
		t.Fatal("a target without a PID was accepted")
	}
	if !errors.Is(err, errInvalidRequest) || !strings.Contains(err.Error(), "exact PID") {
		t.Fatalf("error = %v", err)
	}
}

// TestEventsArgvMapsQuietToTheProviderShorthand proves Quiet stays a Provider
// decision.
//
// The cluster sends one boolean and never a list of event types, because which
// types are high-volume payload events is Provider detail. The shorthand is what
// keeps tool_call.warning visible, which is the Provider's own judgement.
func TestEventsArgvMapsQuietToTheProviderShorthand(t *testing.T) {
	argv, err := runtimeEventsArgs(providerSessionTarget{SessionID: "sess-1", PID: 77}, eventsPayload{Follow: true, Quiet: true})
	if err != nil {
		t.Fatalf("argv error = %v", err)
	}
	if !containsToken(argv, "--no-tool-calls") {
		t.Fatalf("argv = %v must carry --no-tool-calls", argv)
	}
	for _, token := range argv {
		if strings.HasPrefix(token, "tool_call") {
			t.Fatalf("argv = %v must not spell a provider event type", argv)
		}
	}
}

// TestEventsArgvForwardsFiltersVerbatim proves the filters reach the provider
// unchanged.
//
// The cluster does not translate, merge or reorder them: an inclusion filter is a
// server-side decision and an exclusion filter is a client-side one, and only the
// provider knows the difference.
func TestEventsArgvForwardsFiltersVerbatim(t *testing.T) {
	argv, err := runtimeEventsArgs(providerSessionTarget{SessionID: "sess-1", PID: 77}, eventsPayload{
		MaxEvents:         5,
		EventTypes:        []string{"tool_call.*", "llm.*"},
		ExcludeEventTypes: []string{"tool_call.end"},
	})
	if err != nil {
		t.Fatalf("argv error = %v", err)
	}
	if !containsPair(argv, "--event-types", "tool_call.*,llm.*") {
		t.Fatalf("argv = %v lost the inclusion filter", argv)
	}
	if !containsPair(argv, "--exclude-event-types", "tool_call.end") {
		t.Fatalf("argv = %v lost the exclusion filter", argv)
	}
}

// TestEventsArgvUsesFollowInsteadOfACount proves the two modes are exclusive.
func TestEventsArgvUsesFollowInsteadOfACount(t *testing.T) {
	argv, err := runtimeEventsArgs(providerSessionTarget{SessionID: "sess-1", PID: 77}, eventsPayload{Follow: true})
	if err != nil {
		t.Fatalf("argv error = %v", err)
	}
	if !containsToken(argv, "-f") {
		t.Fatalf("argv = %v must carry -f", argv)
	}
	if containsToken(argv, "--max-events") {
		t.Fatalf("argv = %v must not carry a count in follow mode", argv)
	}
}

// TestEventsRejectsCountAndFollowTogether proves the contradiction is refused
// rather than resolved.
//
// One option says "stop after N" and the other says "never stop", so a caller who
// passed both expected neither. Silently picking one would answer a question the
// caller did not ask.
func TestEventsRejectsCountAndFollowTogether(t *testing.T) {
	runner := &fakeStreamRunner{t: t}
	err := eventsProvider(runner).runEvents(context.Background(), eventsRequest(t, `{"max_events":5,"follow":true}`), newEventsBatcher(nil, "req", fixedProvider(runner).now, new(int64)))
	if err == nil {
		t.Fatal("max_events with follow was accepted")
	}
	if !errors.Is(err, errInvalidRequest) {
		t.Fatalf("error = %v", err)
	}
	if runner.args != nil {
		t.Fatalf("the provider CLI was started with %v", runner.args)
	}
}

// TestEventsRejectsAnOversizedBudget proves the bound is refused, not narrowed.
//
// A narrowed bound would present a shortened payload as a complete one, which is
// the defect the bound exists to prevent.
func TestEventsRejectsAnOversizedBudget(t *testing.T) {
	runner := &fakeStreamRunner{t: t}
	err := eventsProvider(runner).runEvents(context.Background(), eventsRequest(t, `{"max_bytes":2097153}`), newEventsBatcher(nil, "req", fixedProvider(runner).now, new(int64)))
	if err == nil {
		t.Fatal("an oversized byte budget was accepted")
	}
	if runner.args != nil {
		t.Fatalf("the provider CLI was started with %v", runner.args)
	}
}

// TestEventsEmitsOneRecordPerBatchAndOneTerminalFrame proves the frame lifecycle.
func TestEventsEmitsOneRecordPerBatchAndOneTerminalFrame(t *testing.T) {
	runner := &fakeStreamRunner{t: t, rows: []followRecord{
		{Line: `{"event_type":"tool_call.start","timestamp":"2026-12-06T10:00:00+08:00","payload":{"tool":"read"}}`},
		{Line: `{"event_type":"tool_call.end","timestamp":"2026-12-06T10:00:01+08:00","payload":{"ok":true}}`},
	}}
	var out strings.Builder
	if err := eventsProvider(runner).followEvents(context.Background(), eventsRequest(t, `{"max_events":2}`), &out); err != nil {
		t.Fatalf("followEvents error = %v", err)
	}
	frames := decodeFrames(t, []byte(out.String()))
	if len(frames) != 3 {
		t.Fatalf("frames = %d want 3: %s", len(frames), out.String())
	}
	if frames[0].Type != frameStarted || frames[1].Type != frameRecord || frames[2].Type != frameEnd {
		t.Fatalf("frame types = %s/%s/%s", frames[0].Type, frames[1].Type, frames[2].Type)
	}
	if frames[2].Error != nil {
		t.Fatalf("terminal error = %+v", frames[2].Error)
	}
	var record eventsRecord
	if err := json.Unmarshal(frames[1].Record, &record); err != nil {
		t.Fatalf("decode record: %v", err)
	}
	if len(record.Events) != 2 {
		t.Fatalf("events = %d want 2", len(record.Events))
	}
	if record.Events[0].EventType != "tool_call.start" {
		t.Fatalf("event type = %q", record.Events[0].EventType)
	}
}

// TestEventsForwardsThePayloadVerbatim proves the payload is not re-encoded.
//
// A typed round trip would drop every member the cluster does not model, and the
// operator would read a trimmed event as the whole one.
func TestEventsForwardsThePayloadVerbatim(t *testing.T) {
	runner := &fakeStreamRunner{t: t, rows: []followRecord{
		{Line: `{"event_type":"tool_call.start","payload":{"nested":{"deep":[1,2,3]},"unmodelled":"kept"}}`},
	}}
	var out strings.Builder
	if err := eventsProvider(runner).followEvents(context.Background(), eventsRequest(t, `{"max_events":1}`), &out); err != nil {
		t.Fatalf("followEvents error = %v", err)
	}
	frames := decodeFrames(t, []byte(out.String()))
	var record eventsRecord
	if err := json.Unmarshal(frames[1].Record, &record); err != nil {
		t.Fatalf("decode record: %v", err)
	}
	if len(record.Events) != 1 {
		t.Fatalf("events = %d want 1", len(record.Events))
	}
	if !strings.Contains(record.Events[0].Payload, `"unmodelled":"kept"`) {
		t.Fatalf("payload = %s lost an unmodelled member", record.Events[0].Payload)
	}
	if !strings.Contains(record.Events[0].Payload, `"deep":[1,2,3]`) {
		t.Fatalf("payload = %s lost nesting", record.Events[0].Payload)
	}
}

// TestEventsDropsAnUndecodableLineWithoutEndingTheStream proves one bad line is
// not a Provider failure.
//
// Ending the stream would report a failure for what is only one non-event line,
// and the operator would lose every event written after it.
func TestEventsDropsAnUndecodableLineWithoutEndingTheStream(t *testing.T) {
	runner := &fakeStreamRunner{t: t, rows: []followRecord{
		{Line: `not json at all`},
		{Line: `{"event_type":"tool_call.end","payload":{}}`},
	}}
	var out strings.Builder
	if err := eventsProvider(runner).followEvents(context.Background(), eventsRequest(t, `{"max_events":2}`), &out); err != nil {
		t.Fatalf("followEvents error = %v", err)
	}
	frames := decodeFrames(t, []byte(out.String()))
	if frames[len(frames)-1].Error != nil {
		t.Fatalf("terminal error = %+v, so one bad line ended the stream", frames[len(frames)-1].Error)
	}
	var record eventsRecord
	if err := json.Unmarshal(frames[1].Record, &record); err != nil {
		t.Fatalf("decode record: %v", err)
	}
	if len(record.Events) != 1 || record.Events[0].EventType != "tool_call.end" {
		t.Fatalf("events = %+v", record.Events)
	}
}

// TestEventsLabelsATruncatedEvent proves a dropped event is never silent.
//
// The adapter forwards Truncated on record frames only, so a truncated-only batch
// must still be emitted: an unlabelled drop would reach the operator as a complete
// stream that silently lost an event.
func TestEventsLabelsATruncatedEvent(t *testing.T) {
	runner := &fakeStreamRunner{t: t, rows: []followRecord{
		{Line: `{"event_type":"tool_call.start","payload":{}}`, Truncated: true},
	}}
	var out strings.Builder
	if err := eventsProvider(runner).followEvents(context.Background(), eventsRequest(t, `{"max_events":1,"max_bytes":64}`), &out); err != nil {
		t.Fatalf("followEvents error = %v", err)
	}
	frames := decodeFrames(t, []byte(out.String()))
	if len(frames) != 3 {
		t.Fatalf("frames = %d want 3: %s", len(frames), out.String())
	}
	if frames[1].Type != frameRecord || !frames[1].Truncated {
		t.Fatalf("record frame = %+v, so the drop was not labelled", frames[1])
	}
}

// TestEventsReportsABudgetExpiryAsATimeout proves the terminal code distinguishes
// a bound from a decision.
//
// Reporting both as `cancelled` sends the operator looking for whoever stopped the
// stream, while nobody did and the stream reached its own bound.
func TestEventsReportsABudgetExpiryAsATimeout(t *testing.T) {
	runner := &fakeStreamRunner{t: t, err: context.DeadlineExceeded}
	var out strings.Builder
	if err := eventsProvider(runner).followEvents(context.Background(), eventsRequest(t, `{"follow":true}`), &out); err != nil {
		t.Fatalf("followEvents error = %v", err)
	}
	frames := decodeFrames(t, []byte(out.String()))
	terminal := frames[len(frames)-1]
	if terminal.Error == nil || terminal.Error.Code != "follow_timeout" {
		t.Fatalf("terminal error = %+v want follow_timeout", terminal.Error)
	}
}

// TestEventsReportsACancellationAsCancelled proves a real stop keeps its own code.
func TestEventsReportsACancellationAsCancelled(t *testing.T) {
	runner := &fakeStreamRunner{t: t, err: context.Canceled}
	var out strings.Builder
	if err := eventsProvider(runner).followEvents(context.Background(), eventsRequest(t, `{"follow":true}`), &out); err != nil {
		t.Fatalf("followEvents error = %v", err)
	}
	frames := decodeFrames(t, []byte(out.String()))
	terminal := frames[len(frames)-1]
	if terminal.Error == nil || terminal.Error.Code != "cancelled" {
		t.Fatalf("terminal error = %+v want cancelled", terminal.Error)
	}
}

// containsToken reports whether argv carries one exact token.
func containsToken(argv []string, token string) bool {
	for _, value := range argv {
		if value == token {
			return true
		}
	}
	return false
}

// containsPair reports whether argv carries a flag immediately followed by value.
func containsPair(argv []string, flag string, value string) bool {
	for index := 0; index+1 < len(argv); index++ {
		if argv[index] == flag && argv[index+1] == value {
			return true
		}
	}
	return false
}
