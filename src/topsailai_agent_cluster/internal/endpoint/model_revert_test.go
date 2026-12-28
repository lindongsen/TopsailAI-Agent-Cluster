package endpoint

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/adapter"
	"topsailai_agent_cluster/internal/protocol"
	endpointstorage "topsailai_agent_cluster/internal/storage/endpoint"
)

type modelRevertAdapter struct {
	adapter.Adapter
	current    string
	generation string
	found      bool
	fail       bool
	executions int
}

func (a *modelRevertAdapter) Describe(context.Context) (adapter.Descriptor, error) {
	return adapter.Descriptor{AdapterID: "a1", Capabilities: protocol.CapabilityDescriptor{Revision: "model-r2", Capabilities: []protocol.Capability{{Name: protocol.OperationAgentModelSelect, Version: protocol.ModelSelectTemporaryPayloadVersion}}}}, nil
}
func (a *modelRevertAdapter) Inspect(context.Context, adapter.InspectRequest) (adapter.InspectResult, error) {
	return adapter.InspectResult{Found: a.found, Live: a.found, ProviderGeneration: a.generation}, nil
}
func (a *modelRevertAdapter) ModelCatalog(context.Context, protocol.ModelCatalogQuery) (protocol.ModelCatalog, error) {
	if !a.found {
		return protocol.ModelCatalog{}, errors.New("session is closed")
	}
	return protocol.ModelCatalog{CurrentProfileID: a.current, ObservedAtMS: 1, Profiles: []protocol.ModelProfile{{ModelProfileID: "mp-0", Available: true}, {ModelProfileID: "mp-1", Available: true}, {ModelProfileID: "mp-2", Available: true}}}, nil
}
func (a *modelRevertAdapter) Execute(_ context.Context, request adapter.ExecuteRequest) (adapter.ExecuteResult, error) {
	a.executions++
	if a.fail {
		return adapter.ExecuteResult{}, errors.New("model is unavailable")
	}
	selection, err := protocol.ValidateModelSelectPayloadVersion(request.Intent.Payload, request.Intent.OperationVersion, time.Now().UnixMilli())
	if err != nil {
		return adapter.ExecuteResult{}, err
	}
	a.current = selection.ModelProfileID
	return adapter.ExecuteResult{Receipt: protocol.ExecutionReceipt{CommandID: request.Intent.CommandID, Outcome: "selected", DeliveryBoundary: protocol.DeliverySubmitted, EffectCertainty: protocol.EffectAcknowledged}}, nil
}

type modelRevertFixture struct {
	executor   *Executor
	store      *endpointstorage.Store
	adapter    *modelRevertAdapter
	now        time.Time
	resourceID string
}

func newModelRevertFixture(t *testing.T) *modelRevertFixture {
	t.Helper()
	ctx := context.Background()
	store, err := endpointstorage.Open(ctx, filepath.Join(t.TempDir(), "endpoint.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	instance := &modelRevertAdapter{current: "mp-0", generation: "g1", found: true}
	registry := adapter.NewRegistry()
	if err := registry.RegisterType("fixture", func(context.Context, adapter.Config) (adapter.Adapter, error) { return instance, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Configure(ctx, adapter.Config{AdapterID: "a1", ProviderType: "fixture"}); err != nil {
		t.Fatal(err)
	}
	mapping, err := store.GetOrCreateResourceID(ctx, "a1", protocol.ResourceSession, "provider-session", 1)
	if err != nil {
		t.Fatal(err)
	}
	executor, err := NewExecutor(store, registry)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &modelRevertFixture{executor: executor, store: store, adapter: instance, now: time.Now().Truncate(time.Millisecond), resourceID: mapping.ResourceID}
	executor.now = func() time.Time { return fixture.now }
	executor.EndpointID = "e1"
	return fixture
}

func (f *modelRevertFixture) temporaryIntent(t *testing.T, commandID string) protocol.ImmutableIntent {
	t.Helper()
	payload, err := json.Marshal(protocol.ModelSelectRequest{ModelProfileID: "mp-1", DurationMS: 60_000, ExpiresAtMS: f.now.Add(time.Minute).UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	return protocol.ImmutableIntent{HashVersion: "v1", CommandID: commandID, EndpointID: "e1", Target: &protocol.CommandTarget{Kind: protocol.ResourceSession, ResourceID: f.resourceID, ProviderGeneration: "g1"}, Operation: protocol.OperationAgentModelSelect, OperationVersion: protocol.ModelSelectTemporaryPayloadVersion, CapabilityRevision: "model-r2", PayloadSchemaVersion: protocol.ModelSelectTemporaryPayloadVersion, Payload: payload, ExecuteBeforeAtMS: f.now.Add(30 * time.Second).UnixMilli()}
}

// TestTemporaryModelSelectionSchedulesAndFires proves acknowledged selection is
// persisted and catch-up restores and re-observes the previous profile.
func TestTemporaryModelSelectionSchedulesAndFires(t *testing.T) {
	f := newModelRevertFixture(t)
	ctx := context.Background()
	receipt, err := f.executor.Execute(ctx, f.temporaryIntent(t, "temporary-1"), "hash-1")
	if err != nil || receipt.EffectCertainty != protocol.EffectAcknowledged {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	row, err := f.store.GetModelRevert(ctx, f.resourceID)
	if err != nil || row.PreviousProfileID != "mp-0" || row.SelectedProfileID != "mp-1" || f.adapter.current != "mp-1" {
		t.Fatalf("row=%+v current=%q err=%v", row, f.adapter.current, err)
	}
	f.now = f.now.Add(time.Minute)
	if err := f.executor.ProcessDueModelReverts(ctx, 32); err != nil {
		t.Fatal(err)
	}
	row, err = f.store.GetModelRevert(ctx, f.resourceID)
	if err != nil || row.Status != protocol.ModelRevertFired || f.adapter.current != "mp-0" {
		t.Fatalf("row=%+v current=%q err=%v", row, f.adapter.current, err)
	}
}

// TestTemporaryModelSelectionSupersedesOlderTimer proves a newer human choice wins.
func TestTemporaryModelSelectionSupersedesOlderTimer(t *testing.T) {
	f := newModelRevertFixture(t)
	ctx := context.Background()
	if _, err := f.executor.Execute(ctx, f.temporaryIntent(t, "temporary-2"), "hash-2"); err != nil {
		t.Fatal(err)
	}
	f.adapter.current = "mp-2"
	before := f.adapter.executions
	f.now = f.now.Add(time.Minute)
	if err := f.executor.ProcessDueModelReverts(ctx, 32); err != nil {
		t.Fatal(err)
	}
	row, _ := f.store.GetModelRevert(ctx, f.resourceID)
	if row.Status != protocol.ModelRevertSuperseded || f.adapter.current != "mp-2" || f.adapter.executions != before {
		t.Fatalf("row=%+v current=%q executions=%d", row, f.adapter.current, f.adapter.executions)
	}
}

// TestTemporaryModelSelectionSkipsClosedSession proves an expired row cannot
// address a session that no longer exists.
func TestTemporaryModelSelectionSkipsClosedSession(t *testing.T) {
	f := newModelRevertFixture(t)
	ctx := context.Background()
	if _, err := f.executor.Execute(ctx, f.temporaryIntent(t, "temporary-3"), "hash-3"); err != nil {
		t.Fatal(err)
	}
	f.adapter.found = false
	f.now = f.now.Add(time.Minute)
	if err := f.executor.ProcessDueModelReverts(ctx, 32); err != nil {
		t.Fatal(err)
	}
	row, _ := f.store.GetModelRevert(ctx, f.resourceID)
	if row.Status != protocol.ModelRevertSkipped {
		t.Fatalf("row=%+v", row)
	}
}

// TestTemporaryModelSelectionRetainsRevertFailure proves an unavailable previous
// model becomes visible failed evidence rather than disappearing.
func TestTemporaryModelSelectionRetainsRevertFailure(t *testing.T) {
	f := newModelRevertFixture(t)
	ctx := context.Background()
	if _, err := f.executor.Execute(ctx, f.temporaryIntent(t, "temporary-4"), "hash-4"); err != nil {
		t.Fatal(err)
	}
	f.adapter.fail = true
	f.now = f.now.Add(time.Minute)
	if err := f.executor.ProcessDueModelReverts(ctx, 32); err != nil {
		t.Fatal(err)
	}
	row, _ := f.store.GetModelRevert(ctx, f.resourceID)
	if row.Status != protocol.ModelRevertFailed || row.LastError == "" {
		t.Fatalf("row=%+v", row)
	}
}

// TestTemporaryModelSelectionSkipsReplacementGeneration proves an expired timer
// cannot mutate a new process that reused the same session identity.
func TestTemporaryModelSelectionSkipsReplacementGeneration(t *testing.T) {
	f := newModelRevertFixture(t)
	ctx := context.Background()
	if _, err := f.executor.Execute(ctx, f.temporaryIntent(t, "temporary-generation"), "hash-generation"); err != nil {
		t.Fatal(err)
	}
	before := f.adapter.executions
	f.adapter.generation = "g2"
	f.now = f.now.Add(time.Minute)
	if err := f.executor.ProcessDueModelReverts(ctx, 32); err != nil {
		t.Fatal(err)
	}
	row, err := f.store.GetModelRevert(ctx, f.resourceID)
	if err != nil || row.Status != protocol.ModelRevertSkipped || f.adapter.executions != before {
		t.Fatalf("row=%+v executions=%d err=%v", row, f.adapter.executions, err)
	}
}

// TestTemporaryModelPreparationRecoversAfterRestart proves a crash after the
// Provider effect but before activation cannot lose the automatic restore timer.
func TestTemporaryModelPreparationRecoversAfterRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "endpoint.sqlite")
	store, err := endpointstorage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	mapping, err := store.GetOrCreateResourceID(ctx, "a1", protocol.ResourceSession, "provider-session", 1)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	payload, err := json.Marshal(protocol.ModelSelectRequest{ModelProfileID: "mp-1", DurationMS: 60_000, ExpiresAtMS: now.Add(time.Minute).UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	intent := protocol.ImmutableIntent{HashVersion: "v1", CommandID: "crashed-selection", EndpointID: "e1", Target: &protocol.CommandTarget{Kind: protocol.ResourceSession, ResourceID: mapping.ResourceID, ProviderGeneration: "g1"}, Operation: protocol.OperationAgentModelSelect, OperationVersion: protocol.ModelSelectTemporaryPayloadVersion, CapabilityRevision: "model-r2", PayloadSchemaVersion: protocol.ModelSelectTemporaryPayloadVersion, Payload: payload, ExecuteBeforeAtMS: now.Add(30 * time.Second).UnixMilli()}
	if _, _, err := store.AdmitJournal(ctx, intent, "crashed-hash", now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	prepared := endpointstorage.PendingModelRevert{SessionResourceID: mapping.ResourceID, AdapterID: "a1", ProviderGeneration: "g1", PreviousProfileID: "mp-0", SelectedProfileID: "mp-1", ExpiresAtMS: now.Add(time.Minute).UnixMilli(), Status: protocol.ModelRevertPending, CreatedAtMS: now.UnixMilli(), UpdatedAtMS: now.UnixMilli()}
	if err := store.PrepareModelRevert(ctx, intent.CommandID, prepared); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkInvocationStarted(ctx, intent.CommandID, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkEndpointAdmitted(ctx, intent.CommandID, now.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = endpointstorage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	instance := &modelRevertAdapter{current: "mp-1", generation: "g1", found: true}
	registry := adapter.NewRegistry()
	if err := registry.RegisterType("fixture", func(context.Context, adapter.Config) (adapter.Adapter, error) { return instance, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Configure(ctx, adapter.Config{AdapterID: "a1", ProviderType: "fixture"}); err != nil {
		t.Fatal(err)
	}
	executor, err := NewExecutor(store, registry)
	if err != nil {
		t.Fatal(err)
	}
	executor.EndpointID = "e1"
	executor.now = func() time.Time { return now }
	if err := executor.ProcessDueModelReverts(ctx, 32); err != nil {
		t.Fatal(err)
	}
	row, err := store.GetModelRevert(ctx, mapping.ResourceID)
	if err != nil || row.Status != protocol.ModelRevertPending || row.PreviousProfileID != "mp-0" {
		t.Fatalf("recovered row=%+v err=%v", row, err)
	}
}

// TestTemporaryCapabilityAcceptsLegacyPermanentSelection preserves old callers.
func TestTemporaryCapabilityAcceptsLegacyPermanentSelection(t *testing.T) {
	descriptor := protocol.CapabilityDescriptor{Capabilities: []protocol.Capability{{Name: protocol.OperationAgentModelSelect, Version: protocol.ModelSelectTemporaryPayloadVersion}}}
	for _, version := range []string{protocol.ModelSelectPayloadVersion, "v1", protocol.ModelSelectTemporaryPayloadVersion} {
		if !supports(descriptor, protocol.OperationAgentModelSelect, version) {
			t.Fatalf("model select version %q was not accepted", version)
		}
	}
}
