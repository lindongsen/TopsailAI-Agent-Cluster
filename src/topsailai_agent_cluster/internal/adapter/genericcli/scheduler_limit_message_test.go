package genericcli

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/adapter"
	"topsailai_agent_cluster/internal/providercli"
)

// holdFollowSlots acquires every follow slot the scheduler has and returns the
// releases, so a test can then observe the refusal that follows.
func holdFollowSlots(t *testing.T, scheduler *scheduler, count int) []func() {
	t.Helper()
	releases := make([]func(), 0, count)
	for i := 0; i < count; i++ {
		release, err := scheduler.acquire(classFollow)
		if err != nil {
			t.Fatalf("acquire follow slot %d of %d: %v", i+1, count, err)
		}
		releases = append(releases, release)
	}
	return releases
}

// TestCapacityRefusalNamesTheClassLimit proves a refusal states the bound that
// refused it.
//
// The effective limit is the minimum of the Endpoint, the Adapter and the
// Provider declarations, so a bare code left the operator unable to tell which
// one won. The reported symptom was `follow ended: adapter_busy` with no number,
// and the pool was really two slots while every capacity estimate started from
// eight.
func TestCapacityRefusalNamesTheClassLimit(t *testing.T) {
	scheduler := mustScheduler(t, providercli.ConcurrencyLimits{Total: 8, Discovery: 1, Mutation: 1, Follow: 2})
	for _, release := range holdFollowSlots(t, scheduler, 2) {
		defer release()
	}

	_, err := scheduler.acquire(classFollow)
	if !errors.Is(err, ErrCapacity) {
		t.Fatalf("third follow error = %v, want ErrCapacity", err)
	}
	// The class and its size are both asserted, because a message that named only
	// the class would still leave the pool size invisible.
	if !strings.Contains(err.Error(), "follow limit 2") {
		t.Fatalf("error = %q, want it to name the follow limit 2", err.Error())
	}
}

// TestBudgetExpiryNamesTheClassLimit proves the waited-out path names the limit
// too, because that is the path the operator actually hit.
//
// The observed Endpoint log read `provider adapter capacity exhausted: follow
// after 5s`: it reported the duration and left the pool size invisible, so the
// operator could not tell a two-slot pool from a broken provider.
func TestBudgetExpiryNamesTheClassLimit(t *testing.T) {
	scheduler := mustScheduler(t, providercli.ConcurrencyLimits{Total: 8, Discovery: 1, Mutation: 1, Follow: 2})
	for _, release := range holdFollowSlots(t, scheduler, 2) {
		defer release()
	}

	_, err := scheduler.acquireWithinBudget(context.Background(), classFollow, 20*time.Millisecond)
	if !errors.Is(err, ErrCapacity) {
		t.Fatalf("budget expiry error = %v, want it to wrap ErrCapacity", err)
	}
	if !strings.Contains(err.Error(), "follow limit 2") {
		t.Fatalf("error = %q, want it to name the follow limit 2", err.Error())
	}
	// The duration stays, because it tells the operator how long the wait was.
	if !strings.Contains(err.Error(), "after") {
		t.Fatalf("error = %q, want it to keep the waited duration", err.Error())
	}
}

// TestCapacityRefusalStaysBusyForTheEndpoint proves the detail did not replace
// the sentinel the Endpoint classifies on.
//
// The Endpoint maps adapter.ErrBusy to adapter_busy, so a message-only change
// that stopped wrapping the sentinel would silently turn every capacity refusal
// back into provider_error.
func TestCapacityRefusalStaysBusyForTheEndpoint(t *testing.T) {
	scheduler := mustScheduler(t, providercli.ConcurrencyLimits{Total: 8, Discovery: 1, Mutation: 1, Follow: 1})
	for _, release := range holdFollowSlots(t, scheduler, 1) {
		defer release()
	}

	_, err := scheduler.acquire(classFollow)
	if !errors.Is(err, adapter.ErrBusy) {
		t.Fatalf("capacity error = %v, want it to keep wrapping adapter.ErrBusy", err)
	}
}
