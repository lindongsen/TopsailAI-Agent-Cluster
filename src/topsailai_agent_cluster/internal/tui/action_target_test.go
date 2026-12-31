package tui

import (
	"context"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// TestResolveActionTargetAcceptsProviderSessionID proves an operator may name a
// session by the provider session ID the list renders, and that the resolution
// adopts the row's cluster resource ID because the Endpoint routes only by the
// opaque cluster identity.
func TestResolveActionTargetAcceptsProviderSessionID(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		identitySession("res_aaa", "wa-111", "target-a", "gen-a"),
	}}}
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "wa-111")
	if !resolution.Found || resolution.Ambiguous {
		t.Fatalf("resolution = %#v, want a single found row", resolution)
	}
	if resolution.ResourceID != "res_aaa" {
		t.Fatalf("resource ID = %q, want the resolved cluster ID res_aaa", resolution.ResourceID)
	}
	if resolution.ProviderSessionID != "wa-111" || resolution.ProviderTarget != "target-a" || resolution.Generation != "gen-a" {
		t.Fatalf("resolution = %#v, want the row's own provider evidence and generation", resolution)
	}
}

// TestResolveActionTargetKeepsClusterResourceID proves the cluster resource ID
// namespace keeps precedence, so a token that already is a routing identity is
// returned unchanged.
func TestResolveActionTargetKeepsClusterResourceID(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		identitySession("res_aaa", "wa-111", "target-a", "gen-a"),
	}}}
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "res_aaa")
	if !resolution.Found || resolution.ResourceID != "res_aaa" {
		t.Fatalf("resolution = %#v, want the cluster resource ID unchanged", resolution)
	}
}

// TestResolveActionTargetRefusesAmbiguousProviderSessionID proves one provider
// session ID that owns several rows (a main session plus one row per task) is
// refused with the candidate rows rather than guessed.
func TestResolveActionTargetRefusesAmbiguousProviderSessionID(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		{ClusterSessionID: "res_main", ProviderSessionID: "wa-shared", ProviderSessionQualifier: "", State: "running"},
		{ClusterSessionID: "res_task", ProviderSessionID: "wa-shared", ProviderSessionQualifier: "task", State: "unknown"},
	}}}
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "wa-shared")
	if resolution.Found || !resolution.Ambiguous {
		t.Fatalf("resolution = %#v, want an ambiguous refusal", resolution)
	}
	if len(resolution.Candidates) != 2 {
		t.Fatalf("candidates = %#v, want both matched rows", resolution.Candidates)
	}
	err := ActionTargetAmbiguityError("wa-shared", "ep-1", resolution.Candidates)
	message := err.Error()
	for _, want := range []string{"wa-shared", "2 sessions", "ep-1", "res_main", "res_task", "[task]", "unknown"} {
		if !strings.Contains(message, want) {
			t.Fatalf("ambiguity error %q missing %q", message, want)
		}
	}
}

// TestResolveActionTargetReportsMissingToken proves a token that matches no row
// keeps the caller's token unchanged, so the existing "is not an exact row"
// refusal still names what the operator wrote.
func TestResolveActionTargetReportsMissingToken(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		identitySession("res_aaa", "wa-111", "target-a", "gen-a"),
	}}}
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "wa-missing")
	if resolution.Found || resolution.Ambiguous {
		t.Fatalf("resolution = %#v, want an unresolved token", resolution)
	}
	if resolution.ResourceID != "wa-missing" {
		t.Fatalf("resource ID = %q, want the caller's token unchanged", resolution.ResourceID)
	}
}
