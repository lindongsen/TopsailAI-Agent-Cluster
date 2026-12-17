package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// resolveRequest builds one resolve request for a provider session identifier.
func resolveRequest(handle string) request {
	value := validRequest(functionResolve)
	value.Payload = json.RawMessage(`{"handle":"` + handle + `"}`)
	return value
}

// sessionScopedTarget returns a target that names the session rather than a row.
func sessionScopedTarget(t *testing.T, sessionID string) *target {
	t.Helper()
	key, err := sessionProviderKey(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return &target{ResourceKind: resourceSession, ProviderResourceKey: key}
}

// TestResolveMintsSessionScopedKeyWithoutCallingTheProvider proves resolving a
// handle is local bookkeeping: the key is minted from the identifier alone and the
// provider CLI is never asked whether the session exists.
func TestResolveMintsSessionScopedKeyWithoutCallingTheProvider(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{}}
	response := fixedProvider(runner).dispatch(context.Background(), resolveRequest("s-1"))
	if !response.OK || response.Resolution == nil {
		t.Fatalf("response=%+v", response)
	}
	want, err := sessionProviderKey("s-1")
	if err != nil {
		t.Fatal(err)
	}
	if response.Resolution.ProviderResourceKey != want {
		t.Fatalf("key=%q want %q", response.Resolution.ProviderResourceKey, want)
	}
	if response.Resolution.ResourceKind != resourceSession {
		t.Fatalf("kind=%q", response.Resolution.ResourceKind)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("resolve invoked the provider CLI: %v", runner.calls)
	}
}

// TestSessionProviderKeyIsStableAndDistinctFromARowKey proves the session selector
// is stable for one identifier and cannot collide with a row key, which names one
// workspace row rather than the session.
func TestSessionProviderKeyIsStableAndDistinctFromARowKey(t *testing.T) {
	first, err := sessionProviderKey("s-1")
	if err != nil {
		t.Fatal(err)
	}
	again, err := sessionProviderKey("s-1")
	if err != nil {
		t.Fatal(err)
	}
	other, err := sessionProviderKey("s-2")
	if err != nil {
		t.Fatal(err)
	}
	row, err := providerSessionKey(workspaceItem{SessionID: "s-1", ProviderRowKey: "row"})
	if err != nil {
		t.Fatal(err)
	}
	history, err := historySessionKey("s-1")
	if err != nil {
		t.Fatal(err)
	}
	if first != again {
		t.Fatalf("session key is not stable: %q != %q", first, again)
	}
	if first == other {
		t.Fatalf("two sessions share key %q", first)
	}
	if first == row {
		t.Fatalf("session key collides with a row key: %q", first)
	}
	// A history row names a session, so it must share the session identity: one
	// session on one resource ID, whether the operator typed the handle or picked
	// the row from history.
	if history != first {
		t.Fatalf("history key %q is a second identity for session %q", history, first)
	}
	if !strings.HasPrefix(first, sessionProviderKeyPrefix) {
		t.Fatalf("session key prefix=%q", first)
	}
	if len(first) > maxProviderKeyLength {
		t.Fatalf("key length=%d", len(first))
	}
}

// TestResolveRejectsEmptyAndMalformedHandles proves a handle that names nothing is
// a rejection rather than a key minted from an empty identity.
func TestResolveRejectsEmptyAndMalformedHandles(t *testing.T) {
	tests := map[string]string{
		"empty":         `{"handle":""}`,
		"blank":         `{"handle":"   "}`,
		"missing":       `{}`,
		"null document": `null`,
		"unknown field": `{"handle":"s-1","cluster_id":"c"}`,
	}
	for name, payload := range tests {
		t.Run(name, func(t *testing.T) {
			runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{}}
			value := validRequest(functionResolve)
			value.Payload = json.RawMessage(payload)
			response := fixedProvider(runner).dispatch(context.Background(), value)
			if response.OK || response.Error == nil || response.Error.Code != "invalid_request" {
				t.Fatalf("response=%+v", response)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("rejected resolve invoked the provider CLI: %v", runner.calls)
			}
		})
	}
}

// TestValidateSessionTargetAcceptsBothSessionSelectors proves the row selector and
// the session selector are both valid targets while a history key is not.
func TestValidateSessionTargetAcceptsBothSessionSelectors(t *testing.T) {
	rowKey, err := providerSessionKey(workspaceItem{SessionID: "s-1", ProviderRowKey: "row"})
	if err != nil {
		t.Fatal(err)
	}
	sessionKey, err := sessionProviderKey("s-1")
	if err != nil {
		t.Fatal(err)
	}
	historyKey, err := historySessionKey("s-1")
	if err != nil {
		t.Fatal(err)
	}
	accepted := map[string]*target{
		"row selector":     {ResourceKind: resourceSession, ProviderResourceKey: rowKey},
		"session selector": {ResourceKind: resourceSession, ProviderResourceKey: sessionKey},
	}
	for name, value := range accepted {
		t.Run(name, func(t *testing.T) {
			if _, err := validateSessionTarget(value); err != nil {
				t.Fatalf("accepted selector rejected: %v", err)
			}
		})
	}
	// A history key is the session key, so it must be accepted rather than rejected:
	// a resume from history addresses the same resource as a resume by handle.
	if historyKey != sessionKey {
		t.Fatalf("history key %q is not the session key %q", historyKey, sessionKey)
	}
	rejected := map[string]*target{
		"empty key":  {ResourceKind: resourceSession},
		"wrong kind": {ResourceKind: resourceLaunchProfile, ProviderResourceKey: sessionKey},
		"no target":  nil,
	}
	for name, value := range rejected {
		t.Run(name, func(t *testing.T) {
			if _, err := validateSessionTarget(value); err == nil {
				t.Fatal("invalid selector was accepted")
			}
		})
	}
}

// TestInspectReadsAcrossHosts proves inspect does not pass --local.
//
// Resume authorizes on the absence of a live target, so a --local read would
// report a session recorded on another host as missing and refuse the resume the
// operator asked for. The assertion is on the recorded argv rather than on the
// answer key, because a wrong answer key would fail as an unexpected call and
// would not say which flag was wrong.
func TestInspectReadsAcrossHosts(t *testing.T) {
	document := `{"items":[{"session_id":"s-1","filename":"row","pid":42,"process_generation":7}]}`
	// Both spellings are answered so the assertion, not an unexpected-call failure,
	// is the only thing that can reject a --local read.
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		inspectCall:   answer(document),
		authorityCall: answer(document),
	}}
	value := validRequest(functionInspect)
	value.Target = sessionTarget(t)
	if response := fixedProvider(runner).dispatch(context.Background(), value); !response.OK {
		t.Fatalf("response=%+v", response)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("inspect made %d calls: %v", len(runner.calls), runner.calls)
	}
	for _, token := range runner.calls[0].args {
		if token == "--local" {
			t.Fatalf("inspect passed --local, which hides another host's session: %v", runner.calls[0].args)
		}
	}
}

// TestDiscoverAndAuthorityStayLocal proves the cross-host read is limited to
// inspect: discovery and the mutation authority read must keep --local, because
// they address what this Endpoint can control.
//
// The two reads are asserted separately because they protect different boundaries.
// Discovery decides what the inventory lists. The authority read decides what a
// mutation may touch, so dropping --local there would widen a destructive operation
// from "rows this host can see" to every row in a shared task directory. A test that
// asserted only one of them would leave the other unpinned while its name claimed
// both, which is what this test did before: it dispatched only discover and never
// reached workspaceAuthority.
func TestDiscoverAndAuthorityStayLocal(t *testing.T) {
	t.Run("discover", func(t *testing.T) {
		document := `{"items":[{"session_id":"s-1","filename":"row","pid":42,"process_generation":7}]}`
		runner := &scriptedRunner{t: t, answers: withLLMStats(map[string][]runnerAnswer{
			discoverCall: answer(document),
			// The unscoped read is answered as well, so a read that dropped
			// --local still completes and the assertion below reports the
			// consequence. Without this answer the fixture would fail first
			// with "unexpected CLI call", which names the argv but not the
			// behaviour that broke.
			inspectCall: answer(document),
		}, "s-1", 42, false)}
		if response := fixedProvider(runner).dispatch(context.Background(), validRequest(functionDiscover)); !response.OK {
			t.Fatalf("response=%+v", response)
		}
		// Discovery also makes one control call per live row for its LLM
		// activity, so the assertion counts the workspace reads: a second one
		// would mean the inventory was fetched twice.
		discoverReads := 0
		for _, call := range runner.calls {
			if len(call.args) > 1 && call.args[0] == "workspace" && call.args[1] == "list" {
				discoverReads++
			}
		}
		if discoverReads != 1 {
			t.Fatalf("discover made %d workspace reads: %v", discoverReads, runner.calls)
		}
		assertLocalAuthorityRead(t, "discover", runner.calls[0].args)
	})

	t.Run("mutation authority", func(t *testing.T) {
		// workspace.clean is a non-live operation, so it routes through
		// requireNonLiveRecord into workspaceAuthority. Reaching the read through
		// the dispatch path proves it is reachable, not merely callable.
		runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
			authorityCall: answer(dormantWorkspaceDocument()),
			inspectCall:   answer(dormantWorkspaceDocument()),
			strings.Join([]string{"workspace", "clean", "-s", "s-1", "-p", "42", "--yes", "--json"}, "\x00"): answer(`{"ok":true}`),
		}}
		value := mutationRequest(operationWorkspaceClean, sessionTarget(t), `{}`)
		if response := fixedProvider(runner).dispatch(context.Background(), value); !response.OK {
			t.Fatalf("response=%+v", response)
		}
		if len(runner.calls) == 0 {
			t.Fatal("the mutation authority read was never made")
		}
		assertLocalAuthorityRead(t, "the mutation authority read", runner.calls[0].args)
	})
}

// assertLocalAuthorityRead proves a read stayed host-scoped.
//
// The assertion is on the --local token rather than on the whole argv, because
// the property this test protects is reach, not spelling. Discovery also asks for
// runtime counts, so pinning the complete argv here would make an unrelated
// addition to the discover call look like a scope regression, and the failure
// message would name the wrong boundary.
func assertLocalAuthorityRead(t *testing.T, label string, args []string) {
	t.Helper()
	for _, token := range args {
		if token == "--local" {
			return
		}
	}
	t.Fatalf("%s read %v without --local: dropping it widens its reach to rows recorded on another host", label, args)
}

// TestInspectReportsLiveWhenAnyRowOfTheSessionIsLive proves the scan does not stop
// at the first matching row: a dormant sibling must not hide a live one, because
// that would let resume target a session that is still running.
func TestInspectReportsLiveWhenAnyRowOfTheSessionIsLive(t *testing.T) {
	document := `{"items":[{"session_id":"s-1","filename":"manager.stdout","pid":42},{"session_id":"s-1","filename":"task.stdout","pid":99,"process_generation":9,"is_task":true},{"session_id":"s-2","filename":"row","pid":7,"process_generation":3}]}`
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{inspectCall: answer(document)}}
	value := validRequest(functionInspect)
	value.Target = sessionScopedTarget(t, "s-1")
	response := fixedProvider(runner).dispatch(context.Background(), value)
	if !response.OK || response.Inspection == nil {
		t.Fatalf("response=%+v", response)
	}
	if !response.Inspection.Found || !response.Inspection.Live {
		t.Fatalf("inspection=%+v", response.Inspection)
	}
	if response.Inspection.Observation.ProviderGeneration != "9" {
		t.Fatalf("observation=%+v", response.Inspection.Observation)
	}
	if response.Inspection.Observation.Attributes == nil {
		t.Fatal("live observation carries no attributes")
	}
}

// TestInspectReportsDormantSessionAsFoundNotLive proves a session with no live row
// is reported as found and not live rather than as missing.
func TestInspectReportsDormantSessionAsFoundNotLive(t *testing.T) {
	document := `{"items":[{"session_id":"s-1","filename":"manager.stdout","pid":42},{"session_id":"s-1","filename":"task.stdout","pid":99,"is_task":true}]}`
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{inspectCall: answer(document)}}
	value := validRequest(functionInspect)
	value.Target = sessionScopedTarget(t, "s-1")
	response := fixedProvider(runner).dispatch(context.Background(), value)
	if !response.OK || response.Inspection == nil {
		t.Fatalf("response=%+v", response)
	}
	if !response.Inspection.Found || response.Inspection.Live {
		t.Fatalf("inspection=%+v", response.Inspection)
	}
}

// TestInspectReportsUnknownSessionAsMissing proves a session selector that matches
// no row is reported as not found.
func TestInspectReportsUnknownSessionAsMissing(t *testing.T) {
	document := `{"items":[{"session_id":"s-2","filename":"row","pid":7,"process_generation":3}]}`
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{inspectCall: answer(document)}}
	value := validRequest(functionInspect)
	value.Target = sessionScopedTarget(t, "s-1")
	response := fixedProvider(runner).dispatch(context.Background(), value)
	if !response.OK || response.Inspection == nil {
		t.Fatalf("response=%+v", response)
	}
	if response.Inspection.Found || response.Inspection.Live {
		t.Fatalf("inspection=%+v", response.Inspection)
	}
}

// TestInspectStillRejectsDuplicateRowsForARowScopedKey proves the session selector
// did not weaken the row selector: two rows claiming one row key stay ambiguous.
func TestInspectStillRejectsDuplicateRowsForARowScopedKey(t *testing.T) {
	document := `{"items":[{"session_id":"s-1","filename":"row","pid":42},{"session_id":"s-1","filename":"row","pid":42}]}`
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{inspectCall: answer(document)}}
	value := validRequest(functionInspect)
	value.Target = sessionTarget(t)
	response := fixedProvider(runner).dispatch(context.Background(), value)
	if response.OK || response.Error == nil {
		t.Fatalf("duplicate row was accepted: %+v", response)
	}
}

// TestWorkspaceAuthorityPrefersTheLiveRowForASessionScopedKey proves the authority
// read addresses the live row of the named session, so a mutation cannot be
// validated against a dormant sibling.
func TestWorkspaceAuthorityPrefersTheLiveRowForASessionScopedKey(t *testing.T) {
	document := `{"items":[{"session_id":"s-1","filename":"manager.stdout","pid":42},{"session_id":"s-1","filename":"task.stdout","pid":99,"process_generation":9,"is_task":true}]}`
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{authorityCall: answer(document)}}
	target := sessionScopedTarget(t, "s-1")
	target.ExpectedGeneration = "9"
	resolved, generation, err := fixedProvider(runner).workspaceAuthority(context.Background(), target)
	if err != nil {
		t.Fatalf("authority: %v", err)
	}
	if generation != "9" || resolved.ProviderRowKey != "task.stdout" || resolved.PID != 99 || !resolved.IsTask {
		t.Fatalf("resolved=%+v generation=%q", resolved, generation)
	}
}

// TestWorkspaceAuthorityStillRejectsDuplicateRowsForARowScopedKey proves the row
// selector keeps its ambiguity rejection.
func TestWorkspaceAuthorityStillRejectsDuplicateRowsForARowScopedKey(t *testing.T) {
	document := `{"items":[{"session_id":"s-1","filename":"row","pid":42},{"session_id":"s-1","filename":"row","pid":42}]}`
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{authorityCall: answer(document)}}
	if _, _, err := fixedProvider(runner).workspaceAuthority(context.Background(), liveSessionTarget(t, "7")); err == nil {
		t.Fatal("duplicate row was accepted")
	}
}

// TestResolveKeyAddressesTheSessionTheRowKeyBelongsTo proves the two selectors
// describe one session: a session key and a row key of that session both resolve
// rows of the same session, and neither resolves another session.
func TestResolveKeyAddressesTheSessionTheRowKeyBelongsTo(t *testing.T) {
	sessionKey, err := sessionProviderKey("s-1")
	if err != nil {
		t.Fatal(err)
	}
	rowKey, err := providerSessionKey(workspaceItem{SessionID: "s-1", ProviderRowKey: "row"})
	if err != nil {
		t.Fatal(err)
	}
	ownRow := workspaceItem{SessionID: "s-1", ProviderRowKey: "row"}
	otherRow := workspaceItem{SessionID: "s-1", ProviderRowKey: "task.stdout", IsTask: true}
	foreignRow := workspaceItem{SessionID: "s-2", ProviderRowKey: "row"}
	tests := []struct {
		name string
		key  string
		item workspaceItem
		want bool
	}{
		{name: "session key matches its own row", key: sessionKey, item: ownRow, want: true},
		{name: "session key matches a sibling row", key: sessionKey, item: otherRow, want: true},
		{name: "session key rejects another session", key: sessionKey, item: foreignRow, want: false},
		{name: "row key matches its own row", key: rowKey, item: ownRow, want: true},
		{name: "row key rejects a sibling row", key: rowKey, item: otherRow, want: false},
		{name: "row key rejects another session", key: rowKey, item: foreignRow, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := matchesSessionKey(test.key, test.item)
			if err != nil {
				t.Fatalf("match: %v", err)
			}
			if got != test.want {
				t.Fatalf("matched=%v want %v", got, test.want)
			}
		})
	}
}

// TestResolveIsAdvertisedAndHasAHandler proves the descriptor and the dispatch
// switch agree on the name.
//
// Advertising a function the wire contract rejects would claim a capability no
// caller can reach, and the conformance sweep invokes every advertised function, so
// the name must appear in the descriptor only together with the schema enum that
// admits it. This guard fails the moment one side moves without the other.
func TestResolveIsAdvertisedAndHasAHandler(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{}}
	response := fixedProvider(runner).dispatch(context.Background(), resolveRequest("s-1"))
	if !response.OK || response.Resolution == nil {
		t.Fatalf("resolve has no handler: %+v", response)
	}
	advertised := false
	for _, name := range topsailaiDescriptor(controlCatalog{}, supportedPlatform).Functions {
		if name == functionResolve {
			advertised = true
		}
	}
	if !advertised {
		t.Fatal("resolve has a handler but the descriptor does not advertise it")
	}
}
