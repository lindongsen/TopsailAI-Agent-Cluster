package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// memberModelTarget builds the exact-row target of one member (task) agent.
//
// The provider key includes the stdout kind, so a member row must be minted with
// IsTask true. A fixture that minted the key without it would describe a manager
// row and would pass for the wrong reason.
func memberModelTarget(t *testing.T) *target {
	t.Helper()
	key, err := providerSessionKey(workspaceItem{SessionID: "s-1", ProviderRowKey: "row", PID: 77, IsTask: true})
	if err != nil {
		t.Fatal(err)
	}
	slot, err := encodeProviderTarget(providerSessionTarget{SessionID: "s-1", PID: 77, ProviderRowKey: "row", IsTask: true})
	if err != nil {
		t.Fatal(err)
	}
	return &target{ResourceKind: resourceSession, ProviderResourceKey: key, ProviderTarget: slot}
}

// TestModelCatalogAddressesAMemberAgentWithIsTask proves the catalog instruction
// carries the stdout kind for a member agent.
//
// A member agent writes only `.task.stdout`, and the provider resolves the target
// by scanning the kind it was told to expect. Without `--is-task` the provider
// reports `target_not_found` for a row that exists and is alive, which is exactly
// the failure an operator saw as an opaque 502. The assertion is on the exact argv,
// because a test that only checks the session-only form cannot see the omission.
func TestModelCatalogAddressesAMemberAgentWithIsTask(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"runtime\x00control\x00call_instruction\x00-s\x00s-1\x00-p\x0077\x00--is-task\x00-a\x00{\"instruction\":\"agent.models\",\"kwargs\":{\"json\":\"1\"}}\x00--json": answer(`{"ok":true,"response":{"status":"ok","result":"{\"ok\":true,\"current_model\":\"fast\",\"models\":[{\"name\":\"fast\",\"current\":true}]}"}}`),
	}}
	result, err := fixedProvider(runner).models(context.Background(), memberModelTarget(t), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("models: %v", err)
	}
	if len(result.Profiles) != 1 || result.Profiles[0].CurrentState != modelCurrentYes {
		t.Fatalf("result = %+v, want one current profile", result)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls = %d, want exactly one agent.models call", len(runner.calls))
	}
	want := []string{"runtime", "control", "call_instruction", "-s", "s-1", "-p", "77", "--is-task", "-a", `{"instruction":"agent.models","kwargs":{"json":"1"}}`, "--json"}
	got := runner.calls[0].args
	if len(got) != len(want) {
		t.Fatalf("argv = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("argv = %v, want %v", got, want)
		}
	}
}

// TestModelCatalogOmitsIsTaskForAManagerRow proves the flag is not passed
// unconditionally.
//
// Passing it for every target would address the task stdout family for a manager
// row, which is a different file than the evidence came from. The two cases are
// asserted together so neither can be satisfied by a constant answer.
func TestModelCatalogOmitsIsTaskForAManagerRow(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"runtime\x00control\x00call_instruction\x00-s\x00s-1\x00-p\x0077\x00-a\x00{\"instruction\":\"agent.models\",\"kwargs\":{\"json\":\"1\"}}\x00--json": answer(`{"ok":true,"response":{"status":"ok","result":"{\"ok\":true,\"current_model\":\"fast\",\"models\":[{\"name\":\"fast\",\"current\":true}]}"}}`),
	}}
	slot, err := encodeProviderTarget(providerSessionTarget{SessionID: "s-1", PID: 77, ProviderRowKey: "row"})
	if err != nil {
		t.Fatal(err)
	}
	target := sessionTarget(t)
	target.ProviderTarget = slot
	if _, err := fixedProvider(runner).models(context.Background(), target, json.RawMessage(`{}`)); err != nil {
		t.Fatalf("models: %v", err)
	}
	for _, arg := range runner.calls[0].args {
		if arg == "--is-task" {
			t.Fatalf("argv = %v, want no --is-task for a manager row", runner.calls[0].args)
		}
	}
}

// TestModelCatalogFallsBackWhenTheTargetProcessHasExited proves a dead row still
// answers with a menu.
//
// A row whose process exited keeps a positive PID from the last committed
// inventory, so the online instruction is attempted and the provider reports
// `stale_target`. That is a normal outcome of a read, not a fault, so the offline
// catalog answers instead of the operator receiving a provider failure.
func TestModelCatalogFallsBackWhenTheTargetProcessHasExited(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"runtime\x00control\x00call_instruction\x00-s\x00s-1\x00-p\x0077\x00--is-task\x00-a\x00{\"instruction\":\"agent.models\",\"kwargs\":{\"json\":\"1\"}}\x00--json": {
			{stdout: `{"ok":false,"exit_code":3,"action":"control","delivery_state":"not_delivered","error_code":"stale_target","message":"Runtime operation failed"}`, err: errors.New("exit status 3")},
		},
		"models\x00list\x00--json":         answer(`[{"name":"fast","protocol":"openai-compatible"}]`),
		"session\x00info\x00s-1\x00--json": answer(`{"model_name":"fast"}`),
	}}
	result, err := fixedProvider(runner).models(context.Background(), memberModelTarget(t), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("models: %v", err)
	}
	if len(result.Profiles) != 1 || result.Profiles[0].CurrentState != modelCurrentYes {
		t.Fatalf("result = %+v, want the offline catalog", result)
	}
	if len(runner.calls) != 3 {
		t.Fatalf("calls = %d, want the online attempt plus the two offline reads", len(runner.calls))
	}
}

// TestModelCatalogReportsARealProviderFaultWithoutFallingBack proves the fallback
// is limited to a target that is gone.
//
// A provider that fails for any other reason is a real fault. Falling back would
// hide it behind a menu that looks healthy, and the operator would never learn that
// the live read is broken.
func TestModelCatalogReportsARealProviderFaultWithoutFallingBack(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"runtime\x00control\x00call_instruction\x00-s\x00s-1\x00-p\x0077\x00--is-task\x00-a\x00{\"instruction\":\"agent.models\",\"kwargs\":{\"json\":\"1\"}}\x00--json": {
			{stdout: `{"ok":false,"exit_code":6,"error_code":"control_rejected","message":"Runtime operation failed","response":{"status":"error","error":"instruction failed: boom"}}`, err: errors.New("exit status 6")},
		},
	}}
	_, err := fixedProvider(runner).models(context.Background(), memberModelTarget(t), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("models succeeded, want the provider fault to be reported")
	}
	if code := errorCode(err); code != "provider_error" {
		t.Fatalf("code = %q, want provider_error", code)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls = %d, want no fallback after a real fault", len(runner.calls))
	}
}
