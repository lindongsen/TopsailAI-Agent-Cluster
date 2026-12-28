package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// modelSelectStub serves one session whose inventory generation is configurable,
// and records the catalog reads and admitted intents so a test can prove what the
// standalone surface did before it asked the operator anything.
type modelSelectStub struct {
	generation    string
	catalogReads  []string
	intents       []protocol.ImmutableIntent
	inventoryErr  error
	catalogErr    error
	profiles      []protocol.ModelProfile
	capabilities  []protocol.Capability
	admittedCount int
	// providerSessionID and providerPID are the provider's own identity the
	// inventory reports for the session. They are recorded on every catalog read
	// because that identity is what lets the provider address the exact row
	// instead of reverse-resolving the opaque mapping key.
	providerSessionID string
	providerPID       int64
	providerTarget    string
	catalogIdentities []string
}

// ListEndpoints returns one endpoint so the model command has a target.
func (s *modelSelectStub) ListEndpoints(context.Context) ([]protocol.Endpoint, error) {
	return []protocol.Endpoint{{EndpointID: "ep"}}, nil
}

// GetInventory returns one session carrying the configured generation and the
// configured provider identity.
func (s *modelSelectStub) GetInventory(context.Context, string) (protocol.InventoryReport, error) {
	if s.inventoryErr != nil {
		return protocol.InventoryReport{}, s.inventoryErr
	}
	return protocol.InventoryReport{
		ReportComplete:   true,
		CollectionStatus: protocol.CollectionSucceeded,
		Sessions: []protocol.Session{{
			ClusterSessionID:   "session",
			ProviderSessionID:  s.providerSessionID,
			ProviderPID:        s.providerPID,
			ProviderTarget:     s.providerTarget,
			AdapterID:          "adapter-1",
			ProviderGeneration: s.generation,
			State:              "running",
			CollectionStatus:   protocol.CollectionSucceeded,
		}},
	}, nil
}

// GetCapabilities advertises the model select operation so preflight can pass.
func (s *modelSelectStub) GetCapabilities(context.Context, string) (protocol.CapabilityDescriptor, error) {
	capabilities := s.capabilities
	if capabilities == nil {
		capabilities = []protocol.Capability{{Name: protocol.OperationAgentModelSelect}}
	}
	return protocol.CapabilityDescriptor{Revision: "rev-1", Capabilities: capabilities}, nil
}

// GetCommand returns an immediate terminal result.
func (s *modelSelectStub) GetCommand(context.Context, string) (map[string]any, error) {
	return map[string]any{"status": "finished"}, nil
}

// ListCommands returns no history.
func (s *modelSelectStub) ListCommands(context.Context, string, string, int) ([]map[string]any, error) {
	return nil, nil
}

// GetOutput returns an empty bounded snapshot.
func (s *modelSelectStub) GetOutput(context.Context, string, string, string, int, int) (protocol.OutputSnapshotResponse, error) {
	return protocol.OutputSnapshotResponse{}, nil
}

// AdmitCommand records the intent and returns a durable command identifier.
func (s *modelSelectStub) AdmitCommand(_ context.Context, intent protocol.ImmutableIntent) (map[string]any, error) {
	s.intents = append(s.intents, intent)
	s.admittedCount++
	return map[string]any{"command_id": "cmd-1"}, nil
}

// GetModelCatalog records the generation and the provider identity it was asked
// with, so a test can prove the catalog read already carried both.
func (s *modelSelectStub) GetModelCatalog(_ context.Context, _ string, query protocol.ModelCatalogQuery) (protocol.ModelCatalog, error) {
	s.catalogReads = append(s.catalogReads, query.Target.ProviderGeneration)
	s.catalogIdentities = append(s.catalogIdentities, query.Target.ProviderTarget)
	if s.catalogErr != nil {
		return protocol.ModelCatalog{}, s.catalogErr
	}
	profiles := s.profiles
	if profiles == nil {
		profiles = []protocol.ModelProfile{{ModelProfileID: "mp-1", ProviderDisplayName: "first", Available: true}}
	}
	return protocol.ModelCatalog{Profiles: profiles, ObservedAtMS: 1700000000000}, nil
}

// TestModelSelectResolvesTheGenerationBeforeAskingForConfirmation proves the
// generation is resolved from the inventory before the catalog read and before
// the confirmation question, so an operator never answers a question and then
// receives a late generation_required rejection.
func TestModelSelectResolvesTheGenerationBeforeAskingForConfirmation(t *testing.T) {
	stub := &modelSelectStub{generation: "gen-7"}
	var output, diagnostics strings.Builder
	err := modelSelectWithProgress(context.Background(), stub, &output, &diagnostics, "ep", "session", "mp-1", "", true, false, 0, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stub.catalogReads) != 1 {
		t.Fatalf("expected one catalog read, got %d", len(stub.catalogReads))
	}
	if stub.catalogReads[0] != "gen-7" {
		t.Fatalf("the catalog read must already carry the resolved generation, got %q", stub.catalogReads[0])
	}
	if len(stub.intents) != 1 {
		t.Fatalf("expected one admitted intent, got %d", len(stub.intents))
	}
	if got := stub.intents[0].Target.ProviderGeneration; got != "gen-7" {
		t.Fatalf("the admitted intent must carry the resolved generation, got %q", got)
	}
}

// TestModelSelectCarriesTheProviderIdentity proves the catalog read carries the
// provider's own session identifier and process identifier, taken from the same
// inventory read that supplied the generation.
//
// The identity is the whole point of the field: without it the provider
// reverse-resolves the opaque mapping key by scanning every workspace row, which
// is an extra provider call for a value the caller already held. A read that
// dropped it would still render a correct catalog, so only an assertion on the
// wire can tell the two apart.
func TestModelSelectCarriesTheProviderIdentity(t *testing.T) {
	stub := &modelSelectStub{generation: "gen-7", providerSessionID: "wa-abc", providerPID: 4242, providerTarget: `{"private":"wa-abc/4242"}`}
	var output, diagnostics strings.Builder
	err := modelSelectWithProgress(context.Background(), stub, &output, &diagnostics, "ep", "session", "mp-1", "", true, false, 0, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stub.catalogIdentities) != 1 {
		t.Fatalf("expected one catalog read, got %d", len(stub.catalogIdentities))
	}
	if stub.catalogIdentities[0] != `{"private":"wa-abc/4242"}` {
		t.Fatalf("the catalog read must carry the provider identity, got %q", stub.catalogIdentities[0])
	}
}

// TestModelSelectRefusesAnUnresolvableGenerationBeforeConfirmation proves an
// inventory that reports no verified generation fails immediately, with a reason
// that names the real cause, instead of submitting and letting the Endpoint
// reject the command after the operator already confirmed.
func TestModelSelectRefusesAnUnresolvableGenerationBeforeConfirmation(t *testing.T) {
	stub := &modelSelectStub{generation: ""}
	var output, diagnostics strings.Builder
	err := modelSelectWithProgress(context.Background(), stub, &output, &diagnostics, "ep", "session", "mp-1", "", true, false, 0, "")
	if err == nil {
		t.Fatal("expected an error when the inventory reports no verified generation")
	}
	if !strings.Contains(err.Error(), "no verified generation") {
		t.Fatalf("the error must name the real cause, got %q", err.Error())
	}
	if len(stub.catalogReads) != 0 {
		t.Fatalf("the catalog must not be read when the generation cannot be resolved, got %d reads", len(stub.catalogReads))
	}
	if stub.admittedCount != 0 {
		t.Fatalf("no command may be admitted when the generation cannot be resolved, got %d", stub.admittedCount)
	}
}

// TestModelSelectKeepsAnExplicitGeneration proves an explicit --generation skips
// the inventory read entirely, so the new resolution adds no cost to the path
// that already supplied the value.
func TestModelSelectKeepsAnExplicitGeneration(t *testing.T) {
	stub := &modelSelectStub{generation: "gen-from-inventory"}
	var output, diagnostics strings.Builder
	err := modelSelectWithProgress(context.Background(), stub, &output, &diagnostics, "ep", "session", "mp-1", "", true, false, 0, "gen-explicit")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(stub.catalogReads) != 1 || stub.catalogReads[0] != "gen-explicit" {
		t.Fatalf("the explicit generation must be used unchanged, got %v", stub.catalogReads)
	}
	if len(stub.intents) != 1 || stub.intents[0].Target.ProviderGeneration != "gen-explicit" {
		t.Fatalf("the admitted intent must carry the explicit generation, got %v", stub.intents)
	}
}

// TestResolveSessionGenerationReportsAnAbsentSessionAsEmpty proves the shared
// lookup distinguishes "the inventory does not list this session" from an error,
// so each caller can apply its own policy instead of the helper guessing.
func TestResolveSessionGenerationReportsAnAbsentSessionAsEmpty(t *testing.T) {
	stub := &modelSelectStub{generation: "gen-1"}
	generation, err := resolveSessionGeneration(context.Background(), stub, "ep", "another-session")
	if err != nil {
		t.Fatalf("an absent session is not an error, got %v", err)
	}
	if generation != "" {
		t.Fatalf("an absent session must report an empty generation, got %q", generation)
	}
}

// TestResolveSessionGenerationPropagatesAnInventoryFailure proves a transport
// failure is reported as an error rather than being flattened into an empty
// generation, which a caller would misread as "the session has no generation".
func TestResolveSessionGenerationPropagatesAnInventoryFailure(t *testing.T) {
	stub := &modelSelectStub{inventoryErr: context.DeadlineExceeded}
	_, err := resolveSessionGeneration(context.Background(), stub, "ep", "session")
	if err == nil {
		t.Fatal("an inventory failure must be reported as an error")
	}
	if !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("the error must preserve the cause, got %q", err.Error())
	}
}

// GetModelPending returns the Endpoint-owned state used after a temporary switch.
func (s *modelSelectStub) GetModelPending(context.Context, string, string) (protocol.ModelPendingResult, error) {
	return protocol.ModelPendingResult{Found: true, Revert: &protocol.ModelPendingRevert{SessionResourceID: "session", PreviousProfileID: "mp-0", SelectedProfileID: "mp-1", ExpiresAtMS: 1_800_000_000_000, Status: protocol.ModelRevertPending}}, nil
}

// TestModelSelectDurationBuildsVersionTwoAndShowsPendingState proves the CLI
// converts 13m into Endpoint control metadata and verifies the stored intent.
func TestModelSelectDurationBuildsVersionTwoAndShowsPendingState(t *testing.T) {
	stub := &modelSelectStub{generation: "gen-7"}
	var output, diagnostics strings.Builder
	if err := modelSelectWithProgress(context.Background(), stub, &output, &diagnostics, "ep", "session", "mp-1", "13m", true, false, 0, ""); err != nil {
		t.Fatalf("temporary model selection failed: %v", err)
	}
	if len(stub.intents) != 1 {
		t.Fatalf("intents=%d want 1", len(stub.intents))
	}
	intent := stub.intents[0]
	if intent.OperationVersion != protocol.ModelSelectTemporaryPayloadVersion {
		t.Fatalf("operation version=%q", intent.OperationVersion)
	}
	var payload protocol.ModelSelectRequest
	if err := json.Unmarshal(intent.Payload, &payload); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if payload.DurationMS != 13*time.Minute.Milliseconds() || payload.ExpiresAtMS <= time.Now().UnixMilli() {
		t.Fatalf("payload=%+v", payload)
	}
	if !strings.Contains(output.String(), "temporary model restore: status=pending previous=mp-0") {
		t.Fatalf("pending state missing from output: %q", output.String())
	}
}

// TestModelSelectDurationRejectsInvalidValues proves malformed, non-positive and
// overlong timers are refused before command admission.
func TestModelSelectDurationRejectsInvalidValues(t *testing.T) {
	for _, duration := range []string{"nope", "0s", "-1m", "721h"} {
		stub := &modelSelectStub{generation: "gen-7"}
		var output, diagnostics strings.Builder
		err := modelSelectWithProgress(context.Background(), stub, &output, &diagnostics, "ep", "session", "mp-1", duration, true, false, 0, "")
		if err == nil {
			t.Fatalf("duration %q was accepted", duration)
		}
		if stub.admittedCount != 0 {
			t.Fatalf("duration %q admitted %d commands", duration, stub.admittedCount)
		}
	}
}

// TestModelSelectRejectsSubMillisecondDuration avoids a value that rounds to zero on the wire.
func TestModelSelectRejectsSubMillisecondDuration(t *testing.T) {
	stub := &modelSelectStub{generation: "gen-7"}
	var output, diagnostics strings.Builder
	err := modelSelectWithProgress(context.Background(), stub, &output, &diagnostics, "ep", "session", "mp-1", "1ns", true, false, 0, "")
	if err == nil || !strings.Contains(err.Error(), "at least 1ms") {
		t.Fatalf("error=%v", err)
	}
	if len(stub.intents) != 0 {
		t.Fatalf("invalid duration submitted %d intents", len(stub.intents))
	}
}

// TestModelSelectJSONKeepsOneEnvelope attaches pending state to the command result.
func TestModelSelectJSONKeepsOneEnvelope(t *testing.T) {
	stub := &modelSelectStub{generation: "gen-7"}
	var output, diagnostics strings.Builder
	if err := modelSelectWithProgress(context.Background(), stub, &output, &diagnostics, "ep", "session", "mp-1", "13m", true, true, 0, ""); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(strings.NewReader(output.String()))
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode JSON output: %v; output=%q", err, output.String())
	}
	if _, ok := document["model_pending"]; !ok {
		t.Fatalf("JSON output has no model_pending: %#v", document)
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		t.Fatalf("JSON output contains a second document: %q", output.String())
	}
}
