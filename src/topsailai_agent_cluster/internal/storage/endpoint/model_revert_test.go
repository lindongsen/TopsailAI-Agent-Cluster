package endpointstorage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

func modelRevertFixture(session, previous, selected string, expiresAtMS, updatedAtMS int64) PendingModelRevert {
	return PendingModelRevert{SessionResourceID: session, AdapterID: "adapter-1", ProviderGeneration: "generation-1", ProviderTarget: "opaque", PreviousProfileID: previous, SelectedProfileID: selected, ExpiresAtMS: expiresAtMS, Status: protocol.ModelRevertPending, CreatedAtMS: updatedAtMS, UpdatedAtMS: updatedAtMS}
}

// TestPendingModelRevertSurvivesRestart proves the Endpoint database, not the
// process or Server, owns the timer.
func TestPendingModelRevertSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "endpoint.sqlite")
	store := openStoreAt(t, ctx, path)
	if err := store.PutPendingModelRevert(ctx, modelRevertFixture("session-1", "mp-0", "mp-1", 20, 10)); err != nil {
		t.Fatalf("put pending revert: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	store = openStoreAt(t, ctx, path)
	defer func() { _ = store.Close() }()
	rows, err := store.ListDueModelReverts(ctx, 20, 10)
	if err != nil || len(rows) != 1 || rows[0].PreviousProfileID != "mp-0" {
		t.Fatalf("due rows after restart = %+v, %v", rows, err)
	}
}

// TestPendingModelRevertLastWins proves one active slot exists per session.
func TestPendingModelRevertLastWins(t *testing.T) {
	ctx := context.Background()
	store := openStoreAt(t, ctx, filepath.Join(t.TempDir(), "endpoint.sqlite"))
	defer func() { _ = store.Close() }()
	if err := store.PutPendingModelRevert(ctx, modelRevertFixture("session-1", "mp-0", "mp-1", 20, 10)); err != nil {
		t.Fatal(err)
	}
	if err := store.PutPendingModelRevert(ctx, modelRevertFixture("session-1", "mp-1", "mp-2", 40, 30)); err != nil {
		t.Fatal(err)
	}
	row, err := store.GetModelRevert(ctx, "session-1")
	if err != nil || row.PreviousProfileID != "mp-1" || row.SelectedProfileID != "mp-2" || row.ExpiresAtMS != 40 {
		t.Fatalf("last row = %+v, %v", row, err)
	}
}

// TestCompleteModelRevertCannotOverwriteNewerTimer pins optimistic ownership.
func TestCompleteModelRevertCannotOverwriteNewerTimer(t *testing.T) {
	ctx := context.Background()
	store := openStoreAt(t, ctx, filepath.Join(t.TempDir(), "endpoint.sqlite"))
	defer func() { _ = store.Close() }()
	if err := store.PutPendingModelRevert(ctx, modelRevertFixture("session-1", "mp-1", "mp-2", 40, 30)); err != nil {
		t.Fatal(err)
	}
	changed, err := store.CompleteModelRevert(ctx, "session-1", 10, protocol.ModelRevertFired, "", 50)
	if err != nil || changed {
		t.Fatalf("stale completion changed=%v err=%v", changed, err)
	}
}

// TestExpireTerminalModelRevertsKeepsPendingRows proves retention cannot delete
// active timers and returns deletion evidence for logging.
func TestExpireTerminalModelRevertsKeepsPendingRows(t *testing.T) {
	ctx := context.Background()
	store := openStoreAt(t, ctx, filepath.Join(t.TempDir(), "endpoint.sqlite"))
	defer func() { _ = store.Close() }()
	for _, row := range []PendingModelRevert{modelRevertFixture("pending", "mp-0", "mp-1", 20, 10), modelRevertFixture("failed", "mp-0", "mp-1", 20, 11)} {
		if err := store.PutPendingModelRevert(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if changed, err := store.CompleteModelRevert(ctx, "failed", 11, protocol.ModelRevertFailed, strings.Repeat("x", protocol.MaxModelRevertErrorBytes+10), 12); err != nil || !changed {
		t.Fatalf("complete failed row changed=%v err=%v", changed, err)
	}
	expired, err := store.ExpireTerminalModelReverts(ctx, 13, 10)
	if err != nil || len(expired) != 1 || expired[0].SessionResourceID != "failed" || len(expired[0].LastError) != protocol.MaxModelRevertErrorBytes {
		t.Fatalf("expired rows = %+v, %v", expired, err)
	}
	if _, err := store.GetModelRevert(ctx, "pending"); err != nil {
		t.Fatalf("pending row was removed: %v", err)
	}
}
