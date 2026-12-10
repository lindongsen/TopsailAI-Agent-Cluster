package tui

import (
	"context"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// identityStubAPI answers one inventory read so the resolver can be tested without
// a Server. It records how many reads happened, because the resolver's contract is
// one lookup per call.
type identityStubAPI struct {
	report protocol.InventoryReport
	calls  int
}

func (s *identityStubAPI) ListEndpoints(context.Context) ([]protocol.Endpoint, error) {
	return nil, nil
}

func (s *identityStubAPI) GetInventory(context.Context, string) (protocol.InventoryReport, error) {
	s.calls++
	return s.report, nil
}

func (s *identityStubAPI) GetCapabilities(context.Context, string) (protocol.CapabilityDescriptor, error) {
	return protocol.CapabilityDescriptor{}, nil
}

func (s *identityStubAPI) GetCommand(context.Context, string) (map[string]any, error) {
	return nil, nil
}

func (s *identityStubAPI) ListCommands(context.Context, string, string, int) ([]map[string]any, error) {
	return nil, nil
}

func (s *identityStubAPI) GetOutput(context.Context, string, string, string, int, int) (protocol.OutputSnapshotResponse, error) {
	return protocol.OutputSnapshotResponse{}, nil
}

func (s *identityStubAPI) AdmitCommand(context.Context, protocol.ImmutableIntent) (map[string]any, error) {
	return nil, nil
}

// identitySession builds one inventory row with the identity fields the resolver
// returns.
func identitySession(clusterID, providerID, providerTarget, generation string) protocol.Session {
	return protocol.Session{
		ClusterSessionID:    clusterID,
		ProviderSessionID:   providerID,
		ProviderPID:         4242,
		ProviderTarget:      providerTarget,
		ProviderGeneration:  generation,
		ProviderDisplayName: "worker",
	}
}

// TestSessionReadIdentityResolvesProviderSessionID proves the identifier `list`
// renders is accepted by a session-addressed read.
//
// The defect this covers: `model <endpoint> <provider-session-id>` was documented to
// accept either identifier form, but the resolver matched only the opaque cluster
// resource ID, so the documented form was forwarded as a routing identity the
// Endpoint could not resolve and the failure surfaced as a provider error.
func TestSessionReadIdentityResolvesProviderSessionID(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		identitySession("res_aaa", "wa-111", "target-a", "gen-a"),
	}}}
	identity := SessionReadIdentity(context.Background(), api, "ep-1", "wa-111")
	if identity.ResourceID != "res_aaa" {
		t.Fatalf("resource ID = %q, want the resolved cluster ID res_aaa", identity.ResourceID)
	}
	if identity.ProviderSessionID != "wa-111" {
		t.Fatalf("provider session ID = %q", identity.ProviderSessionID)
	}
	if identity.ProviderTarget != "target-a" || identity.Generation != "gen-a" {
		t.Fatalf("identity = %#v, want the row's own target and generation", identity)
	}
	if api.calls != 1 {
		t.Fatalf("inventory reads = %d, want exactly one", api.calls)
	}
}

// TestSessionReadIdentityPrefersClusterResourceID proves the opaque form keeps its
// precedence when the two namespaces collide.
//
// The precedence is the project's existing rule: the cluster resource ID is the
// routing identity, so it must win. A resolver that searched the provider namespace
// first would silently address a different session.
func TestSessionReadIdentityPrefersClusterResourceID(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		identitySession("res_aaa", "wa-111", "target-a", "gen-a"),
		identitySession("res_bbb", "res_aaa", "target-b", "gen-b"),
	}}}
	identity := SessionReadIdentity(context.Background(), api, "ep-1", "res_aaa")
	if identity.ResourceID != "res_aaa" || identity.ProviderTarget != "target-a" {
		t.Fatalf("identity = %#v, want the cluster-ID row to win", identity)
	}
}

// TestSessionReadIdentityForwardsUnresolvedToken proves a token that matches no row
// is returned unchanged.
//
// The Endpoint owns the judgment that a target does not exist. A client-side miss
// must not become a client-side refusal, because the Endpoint's own rejection names
// the real reason and the client cannot know whether the row is merely not yet
// collected.
func TestSessionReadIdentityForwardsUnresolvedToken(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		identitySession("res_aaa", "wa-111", "target-a", "gen-a"),
	}}}
	identity := SessionReadIdentity(context.Background(), api, "ep-1", "wa-999")
	if identity.ResourceID != "wa-999" {
		t.Fatalf("resource ID = %q, want the unresolved token forwarded unchanged", identity.ResourceID)
	}
	if identity.ProviderTarget != "" || identity.Generation != "" {
		t.Fatalf("identity = %#v, want no invented evidence", identity)
	}
}

// TestSessionReadIdentityRefusesAmbiguousProviderSessionID proves an ambiguous
// provider session ID is not guessed.
//
// One provider session can own several rows, so picking one would address a session
// the token does not name. The token is forwarded unchanged and the Endpoint reports
// the ambiguity, which is the same rule the interactive resolver applies.
func TestSessionReadIdentityRefusesAmbiguousProviderSessionID(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		identitySession("res_aaa", "wa-111", "target-a", "gen-a"),
		identitySession("res_bbb", "wa-111", "target-b", "gen-b"),
	}}}
	identity := SessionReadIdentity(context.Background(), api, "ep-1", "wa-111")
	if identity.ResourceID != "wa-111" {
		t.Fatalf("resource ID = %q, want the ambiguous token forwarded unchanged", identity.ResourceID)
	}
	if identity.ProviderTarget != "" {
		t.Fatalf("identity = %#v, want no arbitrary row picked", identity)
	}
}

// TestSessionReadIdentityIgnoresEmptyProviderSessionID proves an unverified row
// never matches an empty token.
//
// An unverified row carries no provider session ID, so an empty token would
// otherwise match every such row and turn "no identifier" into a target.
func TestSessionReadIdentityIgnoresEmptyProviderSessionID(t *testing.T) {
	api := &identityStubAPI{report: protocol.InventoryReport{Sessions: []protocol.Session{
		identitySession("res_aaa", "", "", ""),
	}}}
	identity := SessionReadIdentity(context.Background(), api, "ep-1", "")
	if identity.ResourceID != "" || identity.ProviderTarget != "" {
		t.Fatalf("identity = %#v, want the empty token to resolve to nothing", identity)
	}
	if api.calls != 0 {
		t.Fatalf("inventory reads = %d, want none for an empty token", api.calls)
	}
}
