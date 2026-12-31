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
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "wa-111", "")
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
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "res_aaa", "")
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
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "wa-shared", "")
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
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "wa-missing", "")
	if resolution.Found || resolution.Ambiguous {
		t.Fatalf("resolution = %#v, want an unresolved token", resolution)
	}
	if resolution.ResourceID != "wa-missing" {
		t.Fatalf("resource ID = %q, want the caller's token unchanged", resolution.ResourceID)
	}
}

// TestResolveActionTargetQualifierSelectsOneRow proves a qualifier narrows an
// ambiguous provider session ID to the single row carrying it, so the operator
// can address a task row without looking up its cluster resource ID.
func TestResolveActionTargetQualifierSelectsOneRow(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		{ClusterSessionID: "res_main", ProviderSessionID: "wa-shared", ProviderSessionQualifier: "", State: "running"},
		{ClusterSessionID: "res_task", ProviderSessionID: "wa-shared", ProviderSessionQualifier: "task", State: "unknown"},
	}}}
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "wa-shared", "task")
	if !resolution.Found || resolution.Ambiguous || resolution.Refusal != nil {
		t.Fatalf("resolution = %#v, want the task row selected", resolution)
	}
	if resolution.ResourceID != "res_task" {
		t.Fatalf("resource ID = %q, want the task row res_task", resolution.ResourceID)
	}
}

// TestResolveActionTargetQualifierStillAmbiguous proves a qualifier that leaves
// several rows is still refused with the rows that remain, so the caller is
// never handed an arbitrary pick.
func TestResolveActionTargetQualifierStillAmbiguous(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		{ClusterSessionID: "res_task_a", ProviderSessionID: "wa-shared", ProviderSessionQualifier: "task", State: "running"},
		{ClusterSessionID: "res_task_b", ProviderSessionID: "wa-shared", ProviderSessionQualifier: "task", State: "unknown"},
	}}}
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "wa-shared", "task")
	if resolution.Found || !resolution.Ambiguous {
		t.Fatalf("resolution = %#v, want an ambiguous refusal", resolution)
	}
	if len(resolution.Candidates) != 2 {
		t.Fatalf("candidates = %#v, want both task rows", resolution.Candidates)
	}
}

// TestResolveActionTargetQualifierRefusesUnknownValue proves a qualifier no row
// carries is refused with the rows that exist, so the operator sees which
// qualifiers are available instead of guessing.
func TestResolveActionTargetQualifierRefusesUnknownValue(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		{ClusterSessionID: "res_main", ProviderSessionID: "wa-shared", ProviderSessionQualifier: "", State: "running"},
		{ClusterSessionID: "res_task", ProviderSessionID: "wa-shared", ProviderSessionQualifier: "task", State: "unknown"},
	}}}
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "wa-shared", "member")
	if resolution.Found || resolution.Ambiguous {
		t.Fatalf("resolution = %#v, want a qualifier refusal", resolution)
	}
	if resolution.Refusal == nil {
		t.Fatalf("resolution = %#v, want a refusal naming the qualifier", resolution)
	}
	message := resolution.Refusal.Error()
	for _, want := range []string{"wa-shared", "ep-1", "member", "res_main", "res_task", "[task]"} {
		if !strings.Contains(message, want) {
			t.Fatalf("qualifier refusal %q missing %q", message, want)
		}
	}
}

// TestResolveActionTargetQualifierRefusesContradiction proves a qualifier that
// contradicts an already exact cluster resource ID row is refused rather than
// ignored, because silently dropping it would address a row the operator did
// not ask for.
func TestResolveActionTargetQualifierRefusesContradiction(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		{ClusterSessionID: "res_main", ProviderSessionID: "wa-shared", ProviderSessionQualifier: "", State: "running"},
	}}}
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "res_main", "task")
	if resolution.Found || resolution.Refusal == nil {
		t.Fatalf("resolution = %#v, want a refusal for the contradicting qualifier", resolution)
	}
	if !strings.Contains(resolution.Refusal.Error(), "task") {
		t.Fatalf("refusal %q does not name the requested qualifier", resolution.Refusal.Error())
	}
}

// TestResolveActionTargetQualifierKeepsUniqueMatch proves a qualifier that
// agrees with the single matching row keeps the previous resolution, so the
// flag is harmless when the target was never ambiguous.
func TestResolveActionTargetQualifierKeepsUniqueMatch(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		{ClusterSessionID: "res_task", ProviderSessionID: "wa-111", ProviderSessionQualifier: "task", State: "running"},
	}}}
	resolution := ResolveActionTarget(context.Background(), api, "ep-1", "wa-111", "task")
	if !resolution.Found || resolution.ResourceID != "res_task" {
		t.Fatalf("resolution = %#v, want the single matching row", resolution)
	}
}
