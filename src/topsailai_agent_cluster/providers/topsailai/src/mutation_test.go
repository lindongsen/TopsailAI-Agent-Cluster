package main

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

// authorityCall is the single workspace read every session authority check makes.
const authorityCall = "workspace\x00list\x00--json\x00--local"

// discoverCall is the workspace read discovery makes. It is authorityCall plus
// --include-runtime, because the periodic report carries the message counts a
// table renders. Keeping it a separate constant makes the difference explicit:
// discovery asks for more than an authority check needs, and a mutation must not
// inherit that extra work.
const discoverCall = "workspace\x00list\x00--json\x00--local\x00--include-runtime"

// inspectCall is the workspace read inspect makes. It deliberately omits --local,
// because resume authorizes on the absence of a live target and a --local read
// would report another host's session as missing.
const inspectCall = "workspace\x00list\x00--json"

// sessionAuthorityCall is the session registry read resume makes for a
// session-scoped target. It is deliberately not authorityCall: the workspace list
// cannot see a session that has no workspace row, so resume must read the registry
// the history query reads.
const sessionAuthorityCall = "project\x00list_sessions\x00--json"

// registryDocument reports one session registry entry.
func registryDocument(sessionID, status string) string {
	return `[{"session_id":"` + sessionID + `","status":"` + status + `"}]`
}

// mutationRequest builds one execute request for a standard operation.
func mutationRequest(operation string, target *target, payload string) request {
	value := validRequest(functionExecute)
	value.InvocationID = "invocation-1"
	value.Operation = &namedContract{Name: operation, Version: operationVersion}
	value.Target = target
	value.Payload = json.RawMessage(payload)
	return value
}

// liveSessionTarget returns the shared session target with one generation.
func liveSessionTarget(t *testing.T, generation string) *target {
	t.Helper()
	value := sessionTarget(t)
	value.ExpectedGeneration = generation
	return value
}

// launchProfileTarget returns the frozen launch profile target.
func launchProfileTarget(revision string) *target {
	return &target{ResourceKind: resourceLaunchProfile, ProviderResourceKey: launchProfileKey, ExpectedGeneration: revision}
}

// liveTaskWorkspaceDocument reports a task agent row as a live process.
//
// A task agent is a separate process from the manager and writes its own
// `{session}.{pid}.task.stdout`, so it reports a different PID and
// `is_task:true` under the same session identifier. The provider derives the
// input pipe and the injection file from that PID, which is why a session-only
// selector reaches the manager and never the task agent.
func liveTaskWorkspaceDocument(generation string) string {
	return `{"items":[{"session_id":"s-1","filename":"task-row","pid":77,"is_task":true,"process_generation":` + generation + `}]}`
}

// liveTaskSessionTarget returns the task agent row target with one generation.
func liveTaskSessionTarget(t *testing.T, generation string) *target {
	t.Helper()
	key, err := providerSessionKey(workspaceItem{SessionID: "s-1", ProviderRowKey: "task-row", PID: 77, IsTask: true})
	if err != nil {
		t.Fatal(err)
	}
	return &target{ResourceKind: resourceSession, ProviderResourceKey: key, ExpectedGeneration: generation}
}

// managerRowTarget returns the resolved manager row the argv builders address.
//
// The PID and the stdout kind are part of the address, so a builder test needs a
// target that carries both. This helper keeps the fixture in one place: a test that
// spelled its own target could assert a selector the production path never builds.
func managerRowTarget() providerSessionTarget {
	return providerSessionTarget{SessionID: "s-1", PID: 42}
}

// liveWorkspaceDocument reports the shared session row as a live process.
func liveWorkspaceDocument(generation string) string {
	return `{"items":[{"session_id":"s-1","filename":"row","pid":42,"process_generation":` + generation + `}]}`
}

// dormantWorkspaceDocument reports the shared session row without a generation.
func dormantWorkspaceDocument() string {
	return `{"items":[{"session_id":"s-1","filename":"row","pid":42}]}`
}

// exitErrorFromProcess returns a real *exec.ExitError so the outcome classifier is
// exercised with the error type a finished-but-failed child actually produces.
func exitErrorFromProcess(t *testing.T) error {
	t.Helper()
	err := exec.Command("sh", "-c", "exit 3").Run()
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) {
		t.Fatalf("expected an exit error, got %v", err)
	}
	return exitError
}

// TestMutationArgvMatchesFixedProviderCommands pins every standard operation onto
// the exact provider argv the Cluster adapter already uses.
//
// Two spellings of one provider invocation would be two behaviours to keep in step,
// so the argv is asserted element by element rather than by prefix.
func TestMutationArgvMatchesFixedProviderCommands(t *testing.T) {
	session := liveSessionTarget(t, "7")
	tests := []struct {
		name      string
		operation string
		target    *target
		payload   string
		answers   map[string][]runnerAnswer
		want      []string
	}{
		{
			name:      "message send",
			operation: operationMessageSend,
			target:    session,
			payload:   `{"text":"hello"}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("7"))},
			want:      []string{"runtime", "send", "-s", "s-1", "-p", "42", "-m=hello", "--json"},
		},
		{
			name:      "context inject",
			operation: operationContextInject,
			target:    session,
			payload:   `{"message":"side context"}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("7"))},
			want:      []string{"runtime", "btw", "-s", "s-1", "-p", "42", "-m=side context", "--json"},
		},
		{
			name:      "agent stop",
			operation: operationAgentStop,
			target:    session,
			payload:   `{}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("7"))},
			want:      []string{"runtime", "stop", "-s", "s-1", "-p", "42", "--json"},
		},
		{
			name:      "drive start",
			operation: operationAgentDriveStart,
			target:    session,
			payload:   `{}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("7"))},
			want:      []string{"workspace", "driver", "start", "-s", "s-1", "--json"},
		},
		{
			name:      "drive stop",
			operation: operationAgentDriveStop,
			target:    session,
			payload:   `{}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(dormantWorkspaceDocument())},
			want:      []string{"workspace", "driver", "stop", "-s", "s-1", "--json"},
		},
		{
			name:      "agent resume",
			operation: operationAgentResume,
			target:    session,
			payload:   `{}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(dormantWorkspaceDocument())},
			want:      []string{"workspace", "resume", "-s", "s-1", "--background", "--json"},
		},
		{
			// A session-scoped target names the session, not one workspace row, so
			// resume must read the session registry. The workspace list cannot see a
			// session that has no workspace row, and reading it here is what reported
			// a resumable session as not found.
			name:      "agent resume by session handle",
			operation: operationAgentResume,
			target:    sessionScopedTarget(t, "s-1"),
			payload:   `{}`,
			answers:   map[string][]runnerAnswer{sessionAuthorityCall: answer(registryDocument("s-1", "Idle"))},
			want:      []string{"workspace", "resume", "-s", "s-1", "--background", "--json"},
		},
		{
			name:      "workspace clean",
			operation: operationWorkspaceClean,
			target:    session,
			payload:   `{}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(dormantWorkspaceDocument())},
			want:      []string{"workspace", "clean", "-s", "s-1", "-p", "42", "--yes", "--json"},
		},
		{
			name:      "agent start",
			operation: operationAgentStart,
			target:    launchProfileTarget(launchProfileRevision),
			payload:   `{"folder":"/work/demo","task":"do it"}`,
			answers:   map[string][]runnerAnswer{},
			want:      []string{"workspace", "agent", "/work/demo", "--background", "--json", "--non-interactive", "--task=do it"},
		},
		{
			name:      "model select",
			operation: operationAgentModelSelect,
			target:    session,
			payload:   `{"provider_resource_key":"model:fast"}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("7"))},
			want:      []string{"runtime", "control", "call_instruction", "-s", "s-1", "-p", "42", "-a", `{"args":["fast"],"instruction":"agent.models"}`, "--json"},
		},
		{
			name:      "hard interrupt",
			operation: operationExecutionInterrupt,
			target:    session,
			payload:   `{"action":"hard_interrupt"}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("7"))},
			want:      []string{"runtime", "control", "hard_interrupt", "-s", "s-1", "-p", "42", "-a", "{}", "--json"},
		},
		{
			name:      "soft interrupt with message",
			operation: operationExecutionInterrupt,
			target:    session,
			payload:   `{"action":"soft_interrupt","message":"wrap up"}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("7"))},
			want:      []string{"runtime", "control", "soft_interrupt", "-s", "s-1", "-p", "42", "-a", `{"message":"wrap up"}`, "--json"},
		},
		{
			name:      "soft interrupt without message",
			operation: operationExecutionInterrupt,
			target:    session,
			payload:   `{"action":"soft_interrupt"}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("7"))},
			want:      []string{"runtime", "control", "soft_interrupt", "-s", "s-1", "-p", "42", "-a", "{}", "--json"},
		},
		{
			// A member agent writes only `.task.stdout`, so the provider cannot
			// resolve it unless `--is-task` is passed. Without the flag the
			// provider resolves the manager row, which means an interrupt aimed
			// at a member agent would signal the manager instead of failing
			// visibly. This case is what distinguishes the complete selector
			// from the session-only one: every other interrupt case uses a
			// manager row, where the flag is legitimately absent.
			name:      "hard interrupt on a member agent",
			operation: operationExecutionInterrupt,
			target:    liveTaskSessionTarget(t, "7"),
			payload:   `{"action":"hard_interrupt"}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveTaskWorkspaceDocument("7"))},
			want:      []string{"runtime", "control", "hard_interrupt", "-s", "s-1", "-p", "77", "--is-task", "-a", "{}", "--json"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			answers := map[string][]runnerAnswer{}
			for key, value := range test.answers {
				answers[key] = value
			}
			answers[strings.Join(test.want, "\x00")] = answer(`{"ok":true}`)
			runner := &scriptedRunner{t: t, answers: answers}
			got := fixedProvider(runner).dispatch(context.Background(), mutationRequest(test.operation, test.target, test.payload))
			if !got.OK || got.Result == nil {
				t.Fatalf("response=%+v", got)
			}
			if len(runner.calls) == 0 {
				t.Fatal("no provider command ran")
			}
			last := runner.calls[len(runner.calls)-1].args
			if !reflect.DeepEqual(last, test.want) {
				t.Fatalf("argv=%v want %v", last, test.want)
			}
			if got.Result.ProviderOutcome != "succeeded" || got.Result.EffectCertainty != effectAcknowledged || got.Result.DeliveryBoundary != deliverySubmitted {
				t.Fatalf("result=%+v", got.Result)
			}
			if got.Result.ProviderRequestRef != "invocation-1" {
				t.Fatalf("provider_request_ref=%q", got.Result.ProviderRequestRef)
			}
		})
	}
}

// TestRuntimeDeliveryAddressesTheTaskAgentRow proves a delivery to a task agent
// carries the task row's own PID and the task stdout kind.
//
// A session may run a manager and several task agents at once, and all of them
// share one session identifier. The provider derives the input pipe and the
// injection file from the resolved PID, so a session-only selector always reaches
// the manager: the task agent reads `{session}.{its own pid}.task.stdout` and
// never sees a message written to the manager's file. The PID and `--is-task`
// are therefore what make the delivery reach the row the authority check accepted.
//
// The manager case is asserted in the same table, because a fix that appended
// `--is-task` unconditionally would pass a task-only test while breaking every
// manager delivery.
func TestRuntimeDeliveryAddressesTheTaskAgentRow(t *testing.T) {
	tests := []struct {
		name      string
		operation string
		target    *target
		payload   string
		document  string
		want      []string
	}{
		{
			name:      "send to a task agent",
			operation: operationMessageSend,
			target:    liveTaskSessionTarget(t, "9"),
			payload:   `{"text":"hello"}`,
			document:  liveTaskWorkspaceDocument("9"),
			want:      []string{"runtime", "send", "-s", "s-1", "-p", "77", "--is-task", "-m=hello", "--json"},
		},
		{
			name:      "inject into a task agent",
			operation: operationContextInject,
			target:    liveTaskSessionTarget(t, "9"),
			payload:   `{"message":"side context"}`,
			document:  liveTaskWorkspaceDocument("9"),
			want:      []string{"runtime", "btw", "-s", "s-1", "-p", "77", "--is-task", "-m=side context", "--json"},
		},
		{
			name:      "send to the manager",
			operation: operationMessageSend,
			target:    liveSessionTarget(t, "7"),
			payload:   `{"text":"hello"}`,
			document:  liveWorkspaceDocument("7"),
			want:      []string{"runtime", "send", "-s", "s-1", "-p", "42", "-m=hello", "--json"},
		},
		{
			name:      "stop a task agent",
			operation: operationAgentStop,
			target:    liveTaskSessionTarget(t, "9"),
			payload:   `{}`,
			document:  liveTaskWorkspaceDocument("9"),
			want:      []string{"runtime", "stop", "-s", "s-1", "-p", "77", "--json"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
				authorityCall:                   answer(test.document),
				strings.Join(test.want, "\x00"): answer(`{"ok":true}`),
			}}
			got := fixedProvider(runner).dispatch(context.Background(), mutationRequest(test.operation, test.target, test.payload))
			if !got.OK || got.Result == nil {
				t.Fatalf("response=%+v", got)
			}
			last := runner.calls[len(runner.calls)-1].args
			if !reflect.DeepEqual(last, test.want) {
				t.Fatalf("argv=%v want %v", last, test.want)
			}
		})
	}
}

// TestRuntimeDeliveryRefusesARowWithoutAPID proves a delivery never falls back to a
// session-only selector when the resolved row reports no PID.
//
// The PID is what makes a delivery reach one agent instead of the manager, so a
// missing PID cannot be silently dropped: the argv would then address the manager
// and the operator would read a successful receipt for a message the intended agent
// never received. The refusal happens before any argv exists, so no provider process
// starts and the failure is a Cluster-side rejection rather than a provider error.
func TestRuntimeDeliveryRefusesARowWithoutAPID(t *testing.T) {
	operations := []string{operationMessageSend, operationContextInject, operationAgentStop}
	for _, operation := range operations {
		_, err := mutationArgs(mutationInvocation{
			Operation:  operation,
			Generation: "7",
			Resolved:   providerSessionTarget{SessionID: "s-1"},
			Payload:    json.RawMessage(`{"text":"hi","message":"hi"}`),
		})
		if err == nil {
			t.Fatalf("operation %q accepted a row without a PID", operation)
		}
		if !strings.Contains(err.Error(), "requires an exact PID") {
			t.Fatalf("operation %q error=%v, want a PID refusal", operation, err)
		}
	}
}

// TestMutationAuthorityRejectsBeforeRunningBusinessCommand proves a rejected target
// never reaches the provider CLI.
//
// The scripted runner fails the test on any unexpected call, so a business argv that
// ran would be reported as an unexpected CLI call rather than silently passing.
func TestMutationAuthorityRejectsBeforeRunningBusinessCommand(t *testing.T) {
	tests := []struct {
		name      string
		operation string
		target    *target
		payload   string
		answers   map[string][]runnerAnswer
	}{
		{
			name:      "stale generation",
			operation: operationMessageSend,
			target:    liveSessionTarget(t, "7"),
			payload:   `{"text":"hello"}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("8"))},
		},
		{
			name:      "unverified liveness",
			operation: operationAgentStop,
			target:    liveSessionTarget(t, "7"),
			payload:   `{}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(dormantWorkspaceDocument())},
		},
		{
			name:      "missing row",
			operation: operationAgentDriveStop,
			target:    liveSessionTarget(t, "7"),
			payload:   `{}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(`{"items":[]}`)},
		},
		{
			name:      "duplicate row",
			operation: operationWorkspaceClean,
			target:    liveSessionTarget(t, "7"),
			payload:   `{}`,
			answers: map[string][]runnerAnswer{authorityCall: answer(
				`{"items":[{"session_id":"s-1","filename":"row","pid":42},{"session_id":"s-1","filename":"row","pid":42}]}`)},
		},
		{
			// A row-scoped key names one workspace row, which the session registry
			// cannot describe, so it keeps the workspace read and its live rejection.
			name:      "resume of a live row target",
			operation: operationAgentResume,
			target:    liveSessionTarget(t, "7"),
			payload:   `{}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("7"))},
		},
		{
			// A session-scoped key that the registry does not list cannot be resumed,
			// and the rejection must happen before any business argv exists.
			name:      "resume of a session absent from the registry",
			operation: operationAgentResume,
			target:    sessionScopedTarget(t, "s-1"),
			payload:   `{}`,
			answers:   map[string][]runnerAnswer{sessionAuthorityCall: answer(registryDocument("s-2", "Idle"))},
		},
		{
			// Two registry entries for one session make the target ambiguous, so the
			// request must be refused rather than resolved to the first match.
			name:      "resume of a session listed twice",
			operation: operationAgentResume,
			target:    sessionScopedTarget(t, "s-1"),
			payload:   `{}`,
			answers: map[string][]runnerAnswer{sessionAuthorityCall: answer(
				`[{"session_id":"s-1","status":"Idle"},{"session_id":"s-1","status":"Idle"}]`)},
		},
		{
			name:      "stale launch profile revision",
			operation: operationAgentStart,
			target:    launchProfileTarget("topsailai-launch-v0"),
			payload:   `{"folder":"/work/demo"}`,
			answers:   map[string][]runnerAnswer{},
		},
		{
			name:      "unknown launch profile",
			operation: operationAgentStart,
			target:    &target{ResourceKind: resourceLaunchProfile, ProviderResourceKey: "other", ExpectedGeneration: launchProfileRevision},
			payload:   `{"folder":"/work/demo"}`,
			answers:   map[string][]runnerAnswer{},
		},
		{
			name:      "agent start without folder",
			operation: operationAgentStart,
			target:    launchProfileTarget(launchProfileRevision),
			payload:   `{"task":"do it"}`,
			answers:   map[string][]runnerAnswer{},
		},
		{
			name:      "model select with a non model key",
			operation: operationAgentModelSelect,
			target:    liveSessionTarget(t, "7"),
			payload:   `{"provider_resource_key":"fast"}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("7"))},
		},
		{
			// An interrupt addresses a live process, so it must prove which
			// process it reaches before any argv exists. This case is what
			// distinguishes the live-authority path from the non-live one: an
			// explicit branch that used requireNonLiveRecord would accept a
			// stale generation and run the provider control command against a
			// replacement process, and every other interrupt test would stay
			// green because they only assert the argv shape.
			name:      "interrupt with a stale generation",
			operation: operationExecutionInterrupt,
			target:    liveSessionTarget(t, "7"),
			payload:   `{"action":"hard_interrupt"}`,
			answers:   map[string][]runnerAnswer{authorityCall: answer(liveWorkspaceDocument("8"))},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &scriptedRunner{t: t, answers: test.answers}
			got := fixedProvider(runner).dispatch(context.Background(), mutationRequest(test.operation, test.target, test.payload))
			if got.OK || got.Error == nil {
				t.Fatalf("response=%+v", got)
			}
			if got.Error.Code != "invalid_request" {
				t.Fatalf("error=%+v", got.Error)
			}
			if got.Result != nil {
				t.Fatalf("rejected request produced a result: %+v", got.Result)
			}
		})
	}
}

// TestMutationRequiresGenerationForLiveOperations pins the operation-sensitive rule.
//
// A live mutation without target evidence must be rejected before any read, because
// an empty generation cannot prove which process the operation would reach.
func TestMutationRequiresGenerationForLiveOperations(t *testing.T) {
	for _, operation := range []string{operationMessageSend, operationContextInject, operationAgentStop, operationAgentDriveStart, operationAgentModelSelect} {
		t.Run(operation, func(t *testing.T) {
			runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{}}
			got := fixedProvider(runner).dispatch(context.Background(), mutationRequest(operation, sessionTarget(t), `{}`))
			if got.OK || got.Error == nil || got.Error.Code != "invalid_request" {
				t.Fatalf("response=%+v", got)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("calls=%v", runner.calls)
			}
		})
	}
}

// TestNonLiveAuthorityOperationsArePinned pins the frozen exceptions.
//
// The list mirrors protocol/provider-cli/v1/request.schema.json. This executable is
// an independent module, so the copy is unavoidable; the test is what stops the two
// copies from drifting apart silently.
func TestNonLiveAuthorityOperationsArePinned(t *testing.T) {
	want := []string{operationAgentResume, operationAgentDriveStop, operationWorkspaceClean, operationProjectRemove}
	if got := nonLiveAuthorityOperations[:]; !reflect.DeepEqual(got, want) {
		t.Fatalf("non-live operations=%v want %v", got, want)
	}
	for _, operation := range want {
		if operationNeedsLiveGeneration(operation) {
			t.Fatalf("%s must not require a live generation", operation)
		}
	}
	for _, operation := range []string{operationAgentStart, operationMessageSend, "future.operation"} {
		if !operationNeedsLiveGeneration(operation) {
			t.Fatalf("%s must require a live generation", operation)
		}
	}
}

// TestMutationRejectsMalformedExecuteEnvelope covers the frozen request contract.
func TestMutationRejectsMalformedExecuteEnvelope(t *testing.T) {
	valid := mutationRequest(operationMessageSend, liveSessionTarget(t, "7"), `{"text":"hello"}`)
	tests := map[string]func(request) request{
		"missing invocation": func(value request) request { value.InvocationID = ""; return value },
		"missing operation":  func(value request) request { value.Operation = nil; return value },
		"missing target":     func(value request) request { value.Target = nil; return value },
		"wrong version": func(value request) request {
			value.Operation = &namedContract{Name: operationMessageSend, Version: "v2"}
			return value
		},
		"query present": func(value request) request {
			value.Query = &namedContract{Name: queryLaunchOptions, Version: queryVersion}
			return value
		},
		"unknown operation": func(value request) request {
			value.Operation = &namedContract{Name: "future.operation", Version: operationVersion}
			return value
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{}}
			got := fixedProvider(runner).dispatch(context.Background(), mutate(valid))
			if got.OK || got.Error == nil {
				t.Fatalf("response=%+v", got)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("calls=%v", runner.calls)
			}
		})
	}
}

// TestMutationOutcomeEvidence pins the effect classification.
//
// An unknown effect is never upgraded to acknowledged, and a provider document that
// arrived on a failed exit is preserved instead of being flattened.
func TestMutationOutcomeEvidence(t *testing.T) {
	tests := []struct {
		name          string
		answer        runnerAnswer
		wantBoundary  string
		wantCertainty string
		wantOutcome   string
		wantResponse  string
		wantTruncated bool
	}{
		{
			name:          "success",
			answer:        runnerAnswer{stdout: `{"ok":true}`},
			wantBoundary:  deliverySubmitted,
			wantCertainty: effectAcknowledged,
			wantOutcome:   "succeeded",
			wantResponse:  `{"ok":true}`,
		},
		{
			name:          "failed exit with a provider document",
			answer:        runnerAnswer{stdout: `{"ok":false,"error_code":"rejected"}`, stderr: "noise", err: nil},
			wantBoundary:  deliverySubmitted,
			wantCertainty: effectAcknowledged,
			wantOutcome:   "failed",
			wantResponse:  `{"ok":false,"error_code":"rejected"}`,
		},
		{
			name:          "failed exit without a provider document",
			answer:        runnerAnswer{stdout: "plain text", stderr: "boom"},
			wantBoundary:  deliverySubmitted,
			wantCertainty: effectUnknown,
			wantOutcome:   "unconfirmed",
			wantResponse:  "boom",
		},
		{
			name:          "process never started",
			answer:        runnerAnswer{stderr: "exec: not found"},
			wantBoundary:  deliveryNotStarted,
			wantCertainty: effectNotApplied,
			wantOutcome:   "failed",
			wantResponse:  "exec: not found",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			answerValue := test.answer
			if test.name == "failed exit with a provider document" || test.name == "failed exit without a provider document" {
				answerValue.err = exitErrorFromProcess(t)
			}
			if test.name == "process never started" {
				answerValue.err = errors.New("exec: not found")
			}
			runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
				authorityCall: answer(liveWorkspaceDocument("7")),
				"runtime\x00send\x00-s\x00s-1\x00-p\x0042\x00-m=hello\x00--json": {answerValue},
			}}
			got := fixedProvider(runner).dispatch(context.Background(), mutationRequest(operationMessageSend, liveSessionTarget(t, "7"), `{"text":"hello"}`))
			if !got.OK || got.Result == nil {
				t.Fatalf("response=%+v", got)
			}
			if got.Result.DeliveryBoundary != test.wantBoundary || got.Result.EffectCertainty != test.wantCertainty || got.Result.ProviderOutcome != test.wantOutcome {
				t.Fatalf("result=%+v", got.Result)
			}
			if got.Result.ProviderResponse != test.wantResponse || got.Result.ProviderResponseTruncated != test.wantTruncated {
				t.Fatalf("provider_response=%q truncated=%v", got.Result.ProviderResponse, got.Result.ProviderResponseTruncated)
			}
		})
	}
}

// TestMutationTruncatesOversizedProviderResponse proves a shortened provider answer
// is labelled instead of being presented as complete evidence.
func TestMutationTruncatesOversizedProviderResponse(t *testing.T) {
	document := `{"ok":true,"padding":"` + strings.Repeat("x", maxProviderResponseBytes) + `"}`
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		authorityCall: answer(liveWorkspaceDocument("7")),
		"runtime\x00send\x00-s\x00s-1\x00-p\x0042\x00-m=hello\x00--json": answer(document),
	}}
	got := fixedProvider(runner).dispatch(context.Background(), mutationRequest(operationMessageSend, liveSessionTarget(t, "7"), `{"text":"hello"}`))
	if !got.OK || got.Result == nil {
		t.Fatalf("response=%+v", got)
	}
	if !got.Result.ProviderResponseTruncated {
		t.Fatal("oversized provider response was not labelled")
	}
	if len(got.Result.ProviderResponse) > maxProviderResponseBytes {
		t.Fatalf("provider_response length=%d", len(got.Result.ProviderResponse))
	}
}

// TestDescriptorOperationsMatchDispatch proves the advertised surface and the
// dispatchable surface are the same set.
func TestDescriptorOperationsMatchDispatch(t *testing.T) {
	contracts := mutationOperations(supportedPlatform)
	if len(contracts) != len(supportedMutationOperations) {
		t.Fatalf("contracts=%v", contracts)
	}
	for _, contract := range contracts {
		if contract.Version != operationVersion {
			t.Fatalf("contract=%+v", contract)
		}
		if !supportedMutationOperation(contract.Name, supportedPlatform) {
			t.Fatalf("%s is advertised but not dispatchable", contract.Name)
		}
	}
	if supportedMutationOperation("future.operation", supportedPlatform) {
		t.Fatal("an unimplemented operation is dispatchable")
	}
}

// TestAgentStartArgvRequestsBackgroundCustody pins the half of the custody
// contract this repository can prove. The Provider asks the business CLI to
// detach with --background, so the handoff is a background launch rather than a
// foreground one; whether the Agent then outlives the Provider CLI is a
// provider-runtime property no test here can observe, which is why the live
// custody smoke stays open.
func TestAgentStartArgvRequestsBackgroundCustody(t *testing.T) {
	args, err := agentStartArgs(nil, json.RawMessage(`{"folder":"/work/demo","task":"do it"}`))
	if err != nil {
		t.Fatalf("agentStartArgs: %v", err)
	}
	if !containsArg(args, "--background") {
		t.Fatalf("agent.start argv = %v, want --background so the launch detaches", args)
	}
	resume, err := mutationArgs(mutationInvocation{
		Operation: operationAgentResume,
		Resolved:  providerSessionTarget{SessionID: "provider-session"},
	})
	if err != nil {
		t.Fatalf("mutationArgs resume: %v", err)
	}
	if !containsArg(resume, "--background") {
		t.Fatalf("agent.resume argv = %v, want --background so the resume detaches", resume)
	}
	resultType := reflect.TypeOf(operationResult{})
	for index := 0; index < resultType.NumField(); index++ {
		name := strings.ToLower(resultType.Field(index).Tag.Get("json"))
		for _, marker := range []string{"surviv", "durab", "liveness", "alive", "outliv", "persist"} {
			if strings.Contains(name, marker) {
				t.Fatalf("operationResult declares %q, which claims a custody property the protocol cannot carry", name)
			}
		}
	}
}

// containsArg reports whether argv carries the exact flag.
func containsArg(argv []string, flag string) bool {
	for _, value := range argv {
		if value == flag {
			return true
		}
	}
	return false
}

// TestInterruptArgsRejectsAnUnsupportedAction proves the interrupt action
// vocabulary is closed before any provider argv exists.
//
// The action names a provider instruction, so an unrecognized value would become an
// arbitrary instruction name if it were passed through. Rejecting it here keeps the
// Cluster contract the only source of accepted actions, and it means a typo is
// reported as an invalid payload instead of as a provider failure.
func TestInterruptArgsRejectsAnUnsupportedAction(t *testing.T) {
	for _, payload := range []string{
		`{"action":"clear_interrupt"}`,
		`{"action":""}`,
		`{}`,
	} {
		if _, err := interruptArgs(managerRowTarget(), json.RawMessage(payload)); err == nil {
			t.Fatalf("payload %s was accepted, want a rejection", payload)
		}
	}
}

// TestInterruptArgsRefusesATargetWithoutAPID proves an interrupt cannot be built
// for a target that carries no process identifier.
//
// An interrupt addresses a live process, so a target with no PID cannot prove which
// process it reaches. Omitting the flag instead of refusing would produce the
// session-only form, which the provider resolves to the manager row: an interrupt
// aimed at a member agent would then signal the manager, and the operator would read
// a successful receipt for a process they never addressed. Refusing here keeps the
// failure visible and keeps the provider call from happening at all.
func TestInterruptArgsRefusesATargetWithoutAPID(t *testing.T) {
	for _, action := range []string{interruptActionSoft, interruptActionHard} {
		payload := json.RawMessage(`{"action":"` + action + `"}`)
		if _, err := interruptArgs(providerSessionTarget{SessionID: "s-1"}, payload); err == nil {
			t.Fatalf("action %s with no PID was accepted, want a rejection", action)
		} else if !strings.Contains(err.Error(), "requires an exact PID") {
			t.Fatalf("action %s error = %v, want it to name the missing PID", action, err)
		}
	}
}

// TestInterruptArgsDropsTheMessageOnAHardInterrupt proves a hard interrupt with a
// message still produces the provider argv instead of being refused.
//
// The Cluster contract permits a message on either action, so refusing one here
// made a contract-legal request unreachable and reported it as an invalid payload.
// The provider has no text to carry for a hard interrupt, so the message is dropped
// and the command executes. The argv is asserted exactly, because the empty document
// is the only evidence that the text was not forwarded: a `{"message":...}` document
// would mean the provider received text it cannot use.
func TestInterruptArgsDropsTheMessageOnAHardInterrupt(t *testing.T) {
	argv, err := interruptArgs(managerRowTarget(), json.RawMessage(`{"action":"hard_interrupt","message":"not delivered"}`))
	if err != nil {
		t.Fatalf("hard interrupt with a message was refused: %v", err)
	}
	want := []string{"runtime", "control", "hard_interrupt", "-s", "s-1", "-p", "42", "-a", "{}", "--json"}
	if len(argv) != len(want) {
		t.Fatalf("argv = %v, want %v", argv, want)
	}
	for i := range want {
		if argv[i] != want[i] {
			t.Fatalf("argv[%d] = %q, want %q (full argv %v)", i, argv[i], want[i], argv)
		}
	}
}

// TestInterruptArgsSendsNoMessageDocumentWhenTheTextIsEmpty proves an empty soft
// interrupt carries no message field.
//
// An empty string has nothing to deliver, so sending `{"message":""}` would ask the
// provider to inject an empty message. Both an absent message and an empty one
// therefore produce the empty document, and the CLI already omits the field when the
// operator supplies no text.
func TestInterruptArgsSendsNoMessageDocumentWhenTheTextIsEmpty(t *testing.T) {
	for _, payload := range []string{
		`{"action":"soft_interrupt"}`,
		`{"action":"soft_interrupt","message":""}`,
	} {
		argv, err := interruptArgs(managerRowTarget(), json.RawMessage(payload))
		if err != nil {
			t.Fatalf("payload %s: %v", payload, err)
		}
		if got := argv[len(argv)-2]; got != "{}" {
			t.Fatalf("payload %s document = %q, want {}", payload, got)
		}
	}
}

// TestResumeResolvesASessionThatOnlyTheRegistryLists pins the authority source.
//
// A persisted session can exist in the provider session registry with no workspace
// row, because the workspace list reports only rows this host can see and only rows
// that still have a workspace record. Reading the workspace list for resume therefore
// reported a session the provider can resume as not found, and the operator saw
// "provider session row was not found" for a row the history list had just shown.
//
// The registry is the read the history query uses, so a row the operator saw in
// history and a handle the operator typed resolve against one source. This test
// asserts both halves: the registry is read, and the workspace list is not.
func TestResumeResolvesASessionThatOnlyTheRegistryLists(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		sessionAuthorityCall: answer(registryDocument("s-1", "Idle")),
		strings.Join([]string{"workspace", "resume", "-s", "s-1", "--background", "--json"}, "\x00"): answer(`{"ok":true}`),
	}}
	got := fixedProvider(runner).dispatch(context.Background(), mutationRequest(operationAgentResume, sessionScopedTarget(t, "s-1"), `{}`))
	if !got.OK || got.Result == nil {
		t.Fatalf("response=%+v", got)
	}
	for _, call := range runner.calls {
		if strings.Join(call.args, "\x00") == authorityCall {
			t.Fatalf("resume read the workspace list: %v", call.args)
		}
	}
	if len(runner.calls) != 2 {
		t.Fatalf("calls=%v want the registry read and the resume argv", runner.calls)
	}
	if last := runner.calls[len(runner.calls)-1].args; !reflect.DeepEqual(last, []string{"workspace", "resume", "-s", "s-1", "--background", "--json"}) {
		t.Fatalf("argv=%v", last)
	}
}

// TestResumeDoesNotDecideLivenessForASessionHandle pins the authority split.
//
// The provider revalidates liveness twice in the resume path and refuses a live
// target itself, so a cluster-side rejection would duplicate that authority and
// would refuse exactly the sessions resume exists for. A session-scoped target
// therefore reaches the provider even when the registry reports it as running, and
// the provider's own refusal is what stops it.
func TestResumeDoesNotDecideLivenessForASessionHandle(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		sessionAuthorityCall: answer(registryDocument("s-1", "Running")),
		strings.Join([]string{"workspace", "resume", "-s", "s-1", "--background", "--json"}, "\x00"): []runnerAnswer{{
			stdout: `{"ok":false,"exit_code":4,"error_code":"resume_refused","response":{"startup_reason":"already_running"}}`,
			err:    exitErrorFromProcess(t),
		}},
	}}
	got := fixedProvider(runner).dispatch(context.Background(), mutationRequest(operationAgentResume, sessionScopedTarget(t, "s-1"), `{}`))
	if got.Result == nil {
		t.Fatalf("response=%+v", got)
	}
	if got.Result.ProviderOutcome != "failed" {
		t.Fatalf("provider_outcome=%q want failed", got.Result.ProviderOutcome)
	}
	if !strings.Contains(got.Result.ProviderResponse, "resume_refused") {
		t.Fatalf("provider_response=%q want the provider refusal document", got.Result.ProviderResponse)
	}
	if len(runner.calls) != 2 {
		t.Fatalf("calls=%v want the registry read and the resume argv", runner.calls)
	}
	if last := runner.calls[len(runner.calls)-1].args; !reflect.DeepEqual(last, []string{"workspace", "resume", "-s", "s-1", "--background", "--json"}) {
		t.Fatalf("argv=%v", last)
	}
}

// TestInterruptWarningsReportsADroppedHardMessage proves the warning is emitted
// exactly when a message was dropped.
//
// The warning is the only evidence the operator gets that the text was not
// delivered, so it must appear for the case that drops text and stay absent for
// every case that delivers it. A warning on a soft interrupt would describe a loss
// that never happened, and no warning on a hard interrupt would hide a real one.
func TestInterruptWarningsReportsADroppedHardMessage(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		want    int
	}{
		{"hard with a message", `{"action":"hard_interrupt","message":"not delivered"}`, 1},
		{"hard without a message", `{"action":"hard_interrupt"}`, 0},
		{"hard with an empty message", `{"action":"hard_interrupt","message":""}`, 0},
		{"soft with a message", `{"action":"soft_interrupt","message":"delivered"}`, 0},
		{"soft without a message", `{"action":"soft_interrupt"}`, 0},
		{"malformed payload", `{`, 0},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := interruptWarnings(json.RawMessage(testCase.payload))
			if len(got) != testCase.want {
				t.Fatalf("warnings = %v, want %d entries", got, testCase.want)
			}
			if testCase.want == 1 && !strings.Contains(got[0], "not delivered") {
				t.Fatalf("warning %q does not say the message was not delivered", got[0])
			}
		})
	}
}

// siblingWorkspaceDocument reports one manager row and one member agent row under
// the same session identifier, which is the shape a real session has while it runs
// a manager and a task agent at once.
//
// The two rows differ in PID and in stdout kind, so a selector that names only the
// session cannot tell them apart. Every test that seeds this document is therefore
// proving that the address distinguishes siblings rather than merely reaching the
// session.
func siblingWorkspaceDocument(managerGeneration, memberGeneration string) string {
	return `{"items":[` +
		`{"session_id":"s-1","filename":"manager-row","pid":42,"is_task":false,"process_generation":"` + managerGeneration + `"},` +
		`{"session_id":"s-1","filename":"member-row","pid":77,"is_task":true,"process_generation":"` + memberGeneration + `"}` +
		`]}`
}

// siblingRowTarget returns the row-scoped target of one sibling in the document
// above, minted the same way discovery mints it.
func siblingRowTarget(t *testing.T, rowKey string, pid int64, isTask bool, generation string) *target {
	t.Helper()
	key, err := providerSessionKey(workspaceItem{
		SessionID: "s-1", ProviderRowKey: rowKey, PID: pid, IsTask: isTask,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &target{ResourceKind: resourceSession, ProviderResourceKey: key, ExpectedGeneration: generation}
}

// TestAgentStopAddressesOnlyTheSelectedSibling proves stop reaches the member agent
// it was given and never the manager that shares its session identifier.
//
// A session may run a manager and several task agents at once, and all of them
// share one session identifier. The row-scoped key encodes the stdout kind, so the
// authority read must select exactly one row and the argv must carry that row's own
// PID. A session-only selector would resolve the manager, and the operator would
// read a successful receipt for a process that was never signalled.
//
// Both directions are asserted from the same document, because a fix that always
// chose the member row would pass a member-only test while breaking every manager
// stop.
func TestAgentStopAddressesOnlyTheSelectedSibling(t *testing.T) {
	tests := []struct {
		name       string
		target     *target
		wantPID    string
		wantAbsent string
	}{
		{
			name:       "stop the member agent",
			target:     siblingRowTarget(t, "member-row", 77, true, "9"),
			wantPID:    "77",
			wantAbsent: "42",
		},
		{
			name:       "stop the manager",
			target:     siblingRowTarget(t, "manager-row", 42, false, "7"),
			wantPID:    "42",
			wantAbsent: "77",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			want := []string{"runtime", "stop", "-s", "s-1", "-p", test.wantPID, "--json"}
			runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
				authorityCall:              answer(siblingWorkspaceDocument("7", "9")),
				strings.Join(want, "\x00"): answer(`{"ok":true}`),
			}}
			got := fixedProvider(runner).dispatch(context.Background(), mutationRequest(operationAgentStop, test.target, `{}`))
			if !got.OK || got.Result == nil {
				t.Fatalf("response=%+v", got)
			}
			last := runner.calls[len(runner.calls)-1].args
			if !reflect.DeepEqual(last, want) {
				t.Fatalf("argv=%v want %v", last, want)
			}
			// The sibling's PID must not appear anywhere in the argv, because a
			// selector that names both processes would let the provider choose.
			for _, arg := range last {
				if arg == test.wantAbsent {
					t.Fatalf("argv=%v names the sibling PID %s", last, test.wantAbsent)
				}
			}
		})
	}
}

// TestAgentStopSessionScopedKeyResolvesTheManager documents the one shape that
// reaches the manager instead of a sibling, and why the operator surface cannot
// produce it for stop.
//
// A session-scoped key matches every row of its session, so the authority read
// returns the first live row it sees, which is the manager. That is the correct
// reading for a target the operator named by session identifier, and it is why
// resume uses this key: resume addresses a session, not a process.
//
// Stop must never use it. `ValidateStopTarget` requires a resource ID and a
// generation, and the standalone handle form is resume-only, so a stop target is
// always a row-scoped key minted by discovery. This test pins the provider-side
// behaviour so a future change that widened stop to accept a session-scoped key
// would fail here rather than silently signalling the manager.
func TestAgentStopSessionScopedKeyResolvesTheManager(t *testing.T) {
	key, err := sessionProviderKey("s-1")
	if err != nil {
		t.Fatal(err)
	}
	managerArgv := []string{"runtime", "stop", "-s", "s-1", "-p", "42", "--json"}
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		authorityCall:                     answer(siblingWorkspaceDocument("7", "9")),
		strings.Join(managerArgv, "\x00"): answer(`{"ok":true}`),
	}}
	target := &target{ResourceKind: resourceSession, ProviderResourceKey: key, ExpectedGeneration: "7"}
	got := fixedProvider(runner).dispatch(context.Background(), mutationRequest(operationAgentStop, target, `{}`))
	if !got.OK || got.Result == nil {
		t.Fatalf("response=%+v", got)
	}
	last := runner.calls[len(runner.calls)-1].args
	if !reflect.DeepEqual(last, managerArgv) {
		t.Fatalf("argv=%v want %v", last, managerArgv)
	}
	// The member agent must survive, because a session-scoped key names no process.
	for _, arg := range last {
		if arg == "77" {
			t.Fatalf("argv=%v names the member agent PID", last)
		}
	}
}
