package main

import (
	"context"
	"io"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/tui"
)

// qualifierInventory returns the two rows one provider session ID owns in team
// mode: the main session and one row per task, the task row carrying the
// qualifier that distinguishes it.
func qualifierInventory() protocol.InventoryReport {
	return protocol.InventoryReport{ReportComplete: true, CollectionStatus: protocol.CollectionSucceeded, Sessions: []protocol.Session{
		{ClusterSessionID: "res_main", ProviderSessionID: "wa-shared", ProviderGeneration: "gen-main", State: "running"},
		{ClusterSessionID: "res_task", ProviderSessionID: "wa-shared", ProviderSessionQualifier: "task", ProviderGeneration: "gen-task", State: "unknown"},
	}}
}

// TestResolveStandaloneGenerationQualifierSelectsTaskRow proves --qualifier
// narrows an ambiguous provider session ID to the row carrying it, so the caller
// addresses a task row without looking up its cluster resource ID.
func TestResolveStandaloneGenerationQualifierSelectsTaskRow(t *testing.T) {
	stub := ctlExecStubFor()
	stub.report = qualifierInventory()
	request := tuiActionRequest("ctl.heartbeat", "ctl heartbeat")
	request.ResourceID = "wa-shared"
	request.ProviderGeneration = ""
	request.TargetQualifier = "task"
	resolved, err := resolveStandaloneGeneration(context.Background(), stub, request)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.ResourceID != "res_task" {
		t.Fatalf("resource_id=%q want=res_task", resolved.ResourceID)
	}
	if resolved.ProviderGeneration != "gen-task" {
		t.Fatalf("generation=%q want=gen-task", resolved.ProviderGeneration)
	}
}

// TestResolveStandaloneGenerationQualifierRefusesUnknownValue proves a qualifier
// no row carries is refused with the rows that exist, so the caller sees which
// qualifiers are available instead of guessing.
func TestResolveStandaloneGenerationQualifierRefusesUnknownValue(t *testing.T) {
	stub := ctlExecStubFor()
	stub.report = qualifierInventory()
	request := tuiActionRequest("ctl.heartbeat", "ctl heartbeat")
	request.ResourceID = "wa-shared"
	request.ProviderGeneration = ""
	request.TargetQualifier = "member"
	_, err := resolveStandaloneGeneration(context.Background(), stub, request)
	if err == nil {
		t.Fatal("want a qualifier refusal")
	}
	for _, want := range []string{"wa-shared", "member", "res_main", "res_task", "[task]"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error=%v want substring %q", err, want)
		}
	}
}

// TestActionQualifierSelectsTaskRow proves the standalone send path carries the
// qualifier into resolution and submits the task row's cluster resource ID, so
// the flag works end to end rather than only in the resolver.
func TestActionQualifierSelectsTaskRow(t *testing.T) {
	stub := ctlExecStubFor(protocol.Capability{Name: protocol.OperationMessageSend})
	stub.report = qualifierInventory()
	var output strings.Builder
	args := []string{"send", "ep", "wa-shared", "hello"}
	if err := action(context.Background(), stub, &output, strings.NewReader(""), io.Discard, tui.ColorPolicy{}, args, true, false, 100, "", "", "", "", "", "", "task"); err != nil {
		t.Fatalf("action: %v", err)
	}
	if len(stub.intents) != 1 {
		t.Fatalf("intents = %d, want 1", len(stub.intents))
	}
	intent := stub.intents[0]
	if intent.Target == nil || intent.Target.ResourceID != "res_task" {
		t.Fatalf("target = %+v, want the task row res_task", intent.Target)
	}
	if intent.Target.ProviderGeneration != "gen-task" {
		t.Fatalf("generation = %q, want gen-task", intent.Target.ProviderGeneration)
	}
}

// TestActionQualifierRefusalAdmitsNothing proves a qualifier that selects no row
// stops before admission, so a refusal never becomes a command against a row the
// caller did not name.
func TestActionQualifierRefusalAdmitsNothing(t *testing.T) {
	stub := ctlExecStubFor(protocol.Capability{Name: protocol.OperationMessageSend})
	stub.report = qualifierInventory()
	var output strings.Builder
	args := []string{"send", "ep", "wa-shared", "hello"}
	err := action(context.Background(), stub, &output, strings.NewReader(""), io.Discard, tui.ColorPolicy{}, args, true, false, 100, "", "", "", "", "", "", "member")
	if err == nil || !strings.Contains(err.Error(), "member") {
		t.Fatalf("error = %v, want a qualifier refusal naming the value", err)
	}
	if len(stub.intents) != 0 {
		t.Fatalf("a refused qualifier admitted %d commands", len(stub.intents))
	}
}

// TestDriveStatusRejectsQualifier proves the persisted read refuses a qualifier,
// because it reads the inventory rather than resolving a live target row.
func TestDriveStatusRejectsQualifier(t *testing.T) {
	stub := &drivePathStub{}
	err := drive(context.Background(), stub, &strings.Builder{}, []string{"status", "ep", "session"}, false, false, 100, "", "task")
	if err == nil || !strings.Contains(err.Error(), "drive status takes no qualifier") {
		t.Fatalf("error = %v, want a qualifier refusal", err)
	}
	if len(stub.intents) != 0 {
		t.Fatalf("rejected read admitted %d commands", len(stub.intents))
	}
}

// TestExecEndpointFormRejectsQualifier proves the endpoint form refuses a
// qualifier, because it addresses no session row to narrow.
func TestExecEndpointFormRejectsQualifier(t *testing.T) {
	stub := ctlExecStubFor(protocol.Capability{Name: protocol.OperationCommandExec, Version: protocol.CommandExecPayloadVersion})
	err := execCommand(context.Background(), stub, &strings.Builder{}, []string{"exec", "ep", "--", "ls"}, true, false, 100, "", "task")
	if err == nil || !strings.Contains(err.Error(), "takes no qualifier") {
		t.Fatalf("error = %v, want a qualifier refusal", err)
	}
	if len(stub.intents) != 0 {
		t.Fatalf("a qualifier on the endpoint form admitted %d commands", len(stub.intents))
	}
}

// TestQualifierFlagIsHoistedAfterTheSubcommand proves --qualifier written after
// the command word reaches the flag set, so the documented spelling works in the
// position an operator naturally writes it.
func TestQualifierFlagIsHoistedAfterTheSubcommand(t *testing.T) {
	got := hoistTrailingFlags([]string{"send", "ep", "wa-shared", "hello", "--qualifier", "task"})
	want := []string{"--qualifier", "task", "send", "ep", "wa-shared", "hello"}
	if len(got) != len(want) {
		t.Fatalf("hoistTrailingFlags=%v want=%v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("hoistTrailingFlags=%v want=%v", got, want)
		}
	}
}
