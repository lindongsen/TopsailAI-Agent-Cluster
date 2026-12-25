package tui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// modelSetStub adds the endpoint model registry seam and the model-set capability to
// the shared interactive fixture, so the set form can be driven through the real REPL.
//
// It counts registry reads because the two behaviours worth proving are "was the
// registry read to resolve this selector" and "was it read at all": a row number must
// resolve locally, while an identifier must be resolved against a fresh read.
type modelSetStub struct {
	*interactiveStub
	registryCalls int
	endpointsRead []string
	registry      protocol.ModelRegistry
	// commandResult is the durable receipt the wait loop observes. A nil value
	// keeps the shared fixture's finished receipt, so a test that only cares about
	// the submitted intent is unaffected; a test about the reported outcome sets
	// the effect certainty it wants to prove.
	commandResult map[string]any
}

// GetCommand serves the receipt the model-set wait loop observes.
//
// The success sentence is a claim about the machine, so the receipt's effect
// certainty decides whether it is printed. A fixture that always reported a
// finished command could not express the case where the provider never confirmed
// the write.
func (s *modelSetStub) GetCommand(context.Context, string) (map[string]any, error) {
	if s.commandResult != nil {
		return s.commandResult, nil
	}
	return map[string]any{"status": string(protocol.StatusFinished), "effect_certainty": string(protocol.EffectAcknowledged)}, nil
}

// GetCapabilities advertises the registry read and the model-set mutation.
func (s *modelSetStub) GetCapabilities(context.Context, string) (protocol.CapabilityDescriptor, error) {
	return protocol.CapabilityDescriptor{Revision: "r1", Capabilities: []protocol.Capability{
		{Name: protocol.OperationAgentModelRegistry},
		{Name: protocol.OperationAgentModelSet, Version: protocol.ModelSetPayloadVersion},
	}}, nil
}

// GetModelRegistry serves one deterministic registry and records the endpoint.
func (s *modelSetStub) GetModelRegistry(_ context.Context, endpointID string) (protocol.ModelRegistry, error) {
	s.registryCalls++
	s.endpointsRead = append(s.endpointsRead, endpointID)
	return s.registry, nil
}

// modelSetFixture serves three models on the first endpoint: one selected, one plain,
// and one disabled, so a render and a refusal both have a row to distinguish.
func modelSetFixture() *modelSetStub {
	return &modelSetStub{
		interactiveStub: scopeStub(),
		registry: protocol.ModelRegistry{
			Entries: []protocol.ModelRegistryEntry{
				{ModelProfileID: "mp_alpha", ProviderDisplayName: "Alpha", Available: true},
				{ModelProfileID: "mp_beta", ProviderDisplayName: "Beta", Available: true},
				{ModelProfileID: "mp_gamma", ProviderDisplayName: "Gamma", Available: false, UnavailableReason: "disabled"},
			},
			CurrentProfileID: "mp_alpha",
			CurrentSource:    protocol.ModelSourceWorkspace,
			ObservedAtMS:     1794470400000,
		},
	}
}

// modelSetPayloadOf decodes the payload of the single admitted intent.
func modelSetPayloadOf(t *testing.T, stub *modelSetStub) protocol.ModelSetPayload {
	t.Helper()
	if stub.admit != 1 {
		t.Fatalf("admitted=%d, want 1", stub.admit)
	}
	payload, err := protocol.ValidateModelSetPayload(stub.intents[0].Payload)
	if err != nil {
		t.Fatalf("admitted payload is not a valid model set payload: %v", err)
	}
	return payload
}

// TestModelSetResolvesARenderedRowLocally proves a row number addresses the model the
// operator saw, carries the opaque identifier rather than the number, and never
// re-reads the registry to resolve a number.
func TestModelSetResolvesARenderedRowLocally(t *testing.T) {
	stub := modelSetFixture()
	output, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel\nmodel set 2\ny\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if stub.registryCalls != 1 {
		t.Fatalf("registry reads=%d, want 1 (the render only)", stub.registryCalls)
	}
	payload := modelSetPayloadOf(t, stub)
	if payload.ModelProfileID != "mp_beta" {
		t.Fatalf("model_profile_id=%q, want mp_beta", payload.ModelProfileID)
	}
	intent := stub.intents[0]
	if intent.Operation != protocol.OperationAgentModelSet {
		t.Fatalf("operation=%q, want %q", intent.Operation, protocol.OperationAgentModelSet)
	}
	if intent.EndpointID != "endpoint-1" {
		t.Fatalf("endpoint=%q, want endpoint-1", intent.EndpointID)
	}
	// The operation addresses the machine, so it must carry no target at all. A
	// target here would make the request address a session that has nothing to do
	// with the change.
	if intent.Target != nil {
		t.Fatalf("model set must be target-less, got target %+v", *intent.Target)
	}
	if !strings.Contains(output, "is now the launch default") {
		t.Fatalf("the change is not reported: %q", output)
	}
}

// TestModelSetResolvesAnIdentifierAgainstAFreshRead proves an identifier is resolved
// against a fresh registry read, because the operator may name a model the current
// table does not show.
func TestModelSetResolvesAnIdentifierAgainstAFreshRead(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set mp_beta\ny\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if stub.registryCalls != 1 {
		t.Fatalf("registry reads=%d, want 1 (the identifier resolution)", stub.registryCalls)
	}
	if payload := modelSetPayloadOf(t, stub); payload.ModelProfileID != "mp_beta" {
		t.Fatalf("model_profile_id=%q, want mp_beta", payload.ModelProfileID)
	}
}

// TestModelSetRefusesARowWithoutARenderedRegistry proves a row number is never
// guessed: without a table the operator saw, a number has no meaning.
func TestModelSetRefusesARowWithoutARenderedRegistry(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set 2\nexit\n", ColorPolicy{})
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if !strings.Contains(diagnostics, "no model registry has been rendered") {
		t.Fatalf("the refusal does not name the missing table: %q", diagnostics)
	}
}

// TestModelSetRefusesARowOutsideTheRenderedTable proves a number that was not printed
// is refused instead of being retried as an identifier.
func TestModelSetRefusesARowOutsideTheRenderedTable(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel\nmodel set 9\nexit\n", ColorPolicy{})
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if !strings.Contains(diagnostics, "no such row in the rendered registry") {
		t.Fatalf("the refusal does not name the missing row: %q", diagnostics)
	}
}

// TestModelSetRefusesAnUnavailableModelBeforeConfirming proves the registry's own
// availability answer is reused, so the operator is not asked to confirm a change the
// provider would then refuse.
func TestModelSetRefusesAnUnavailableModelBeforeConfirming(t *testing.T) {
	stub := modelSetFixture()
	output, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel\nmodel set 3\nexit\n", ColorPolicy{})
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if !strings.Contains(diagnostics, "is unavailable (disabled)") {
		t.Fatalf("the refusal does not repeat the registry reason: %q", diagnostics)
	}
	if strings.Contains(output, "Confirm") {
		t.Fatalf("an unavailable model must not reach a confirmation: %q", output)
	}
}

// TestModelSetRefusesAnUnknownIdentifier proves an identifier the registry does not
// contain is refused, so a typo cannot become a provider-side guess.
func TestModelSetRefusesAnUnknownIdentifier(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set mp_nope\nexit\n", ColorPolicy{})
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if !strings.Contains(diagnostics, "is not in the current registry") {
		t.Fatalf("the refusal does not name the unknown identifier: %q", diagnostics)
	}
}

// TestModelSetRefusesAnAmbiguousDisplayName proves a display name shared by several
// entries is refused rather than resolved to the first, because selecting the first
// would apply a model the operator did not choose.
func TestModelSetRefusesAnAmbiguousDisplayName(t *testing.T) {
	stub := modelSetFixture()
	stub.registry.Entries = append(stub.registry.Entries, protocol.ModelRegistryEntry{
		ModelProfileID: "mp_beta_two", ProviderDisplayName: "Beta", Available: true,
	})
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set Beta\nexit\n", ColorPolicy{})
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if !strings.Contains(diagnostics, "is ambiguous") {
		t.Fatalf("the refusal does not name the ambiguity: %q", diagnostics)
	}
	if !strings.Contains(diagnostics, "mp_beta") || !strings.Contains(diagnostics, "mp_beta_two") {
		t.Fatalf("the refusal does not name the colliding identifiers: %q", diagnostics)
	}
}

// TestModelSetPromptsForAnEndpointInWorkspaceScope proves workspace scope asks which
// machine to change, because a launch default belongs to one machine.
func TestModelSetPromptsForAnEndpointInWorkspaceScope(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "model set mp_beta\n1\ny\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if len(stub.endpointsRead) != 1 || stub.endpointsRead[0] != "endpoint-1" {
		t.Fatalf("read endpoints=%v, want [endpoint-1]", stub.endpointsRead)
	}
	if intent := stub.intents[0]; intent.EndpointID != "endpoint-1" {
		t.Fatalf("endpoint=%q, want endpoint-1", intent.EndpointID)
	}
}

// TestModelSetCancelledPromptChangesNothing proves cancelling the endpoint prompt
// performs no read and admits nothing, because cancelling is a decision rather than a
// failure.
func TestModelSetCancelledPromptChangesNothing(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "model set mp_beta\n\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if stub.registryCalls != 0 {
		t.Fatalf("registry reads=%d, want 0", stub.registryCalls)
	}
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
}

// TestModelSetRefusedInSessionScope proves the set form is refused where "model
// <number>" already applies a profile to the session, so two similar spellings cannot
// do different things with the same number.
func TestModelSetRefusedInSessionScope(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1/res-1\nmodel set 2\nexit\n", ColorPolicy{})
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if !strings.Contains(diagnostics, "available outside session scope") {
		t.Fatalf("the refusal does not name the scope restriction: %q", diagnostics)
	}
	if !strings.Contains(diagnostics, "model <profile>") {
		t.Fatalf("the refusal does not name the correct form: %q", diagnostics)
	}
}

// TestModelSetDropsTheRegistryNamespaceAfterAChange proves the numbers rendered before
// a successful change are dropped, because the table no longer describes the machine.
func TestModelSetDropsTheRegistryNamespaceAfterAChange(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel\nmodel set 2\ny\nmodel set 2\nexit\n", ColorPolicy{})
	if stub.admit != 1 {
		t.Fatalf("admitted=%d, want 1", stub.admit)
	}
	if !strings.Contains(diagnostics, "no model registry has been rendered") {
		t.Fatalf("the stale namespace survived the change: %q", diagnostics)
	}
}

// TestModelSetRejectsAnOption proves an option is refused before any read, because the
// interactive surface never accepts a flag.
func TestModelSetRejectsAnOption(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set 2 --json\nexit\n", ColorPolicy{})
	if stub.registryCalls != 0 || stub.admit != 0 {
		t.Fatalf("registry reads=%d admitted=%d, want 0 and 0", stub.registryCalls, stub.admit)
	}
	if !strings.Contains(diagnostics, "available only in non-interactive mode") {
		t.Fatalf("the refusal does not name the option restriction: %q", diagnostics)
	}
}

// TestModelSetPayloadCarriesOnlyTheIdentifier pins the wire shape, so a provider name
// or index can never be added to the payload without this test failing.
func TestModelSetPayloadCarriesOnlyTheIdentifier(t *testing.T) {
	payload, err := ModelSetPayload("mp_beta")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("payload is not JSON: %v", err)
	}
	if len(decoded) != 1 {
		t.Fatalf("payload carries %d keys, want exactly 1: %s", len(decoded), payload)
	}
	if decoded["model_profile_id"] != "mp_beta" {
		t.Fatalf("payload does not carry the identifier: %s", payload)
	}
}

// TestModelSetWithoutASelectorRendersAndAsks proves the no-argument form renders the
// registry and asks which model to declare, so the operator sees what the machine
// offers before choosing instead of having to run two commands for one decision.
func TestModelSetWithoutASelectorRendersAndAsks(t *testing.T) {
	stub := modelSetFixture()
	output, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set\n2\ny\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	// The table is rendered by the same helper the bare read uses, so the operator
	// reads the same columns and the same current-model marker.
	if !strings.Contains(output, "Alpha") || !strings.Contains(output, "Beta") {
		t.Fatalf("the registry was not rendered before the question: %q", output)
	}
	if !strings.Contains(output, "select model [1-3]") {
		t.Fatalf("the question does not name the rendered range: %q", output)
	}
	if stub.registryCalls != 1 {
		t.Fatalf("registry reads=%d, want 1 (the render only)", stub.registryCalls)
	}
	if payload := modelSetPayloadOf(t, stub); payload.ModelProfileID != "mp_beta" {
		t.Fatalf("model_profile_id=%q, want mp_beta", payload.ModelProfileID)
	}
	if intent := stub.intents[0]; intent.Target != nil {
		t.Fatalf("model set must be target-less, got target %+v", *intent.Target)
	}
	if !strings.Contains(output, "is now the launch default") {
		t.Fatalf("the change is not reported: %q", output)
	}
}

// TestModelSetWithoutASelectorKeepsTheDefaultOnAnEmptyAnswer proves an empty answer is
// a decision rather than a failure: the operator looked and kept the current default.
func TestModelSetWithoutASelectorKeepsTheDefaultOnAnEmptyAnswer(t *testing.T) {
	stub := modelSetFixture()
	output, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set\n\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if !strings.Contains(output, "launch default unchanged") {
		t.Fatalf("the unchanged default is not reported: %q", output)
	}
}

// TestModelSetWithoutASelectorAcceptsADisplayName proves the guided answer can name a
// model instead of counting rows, resolved against the table that was just printed.
func TestModelSetWithoutASelectorAcceptsADisplayName(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set\nBeta\ny\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if payload := modelSetPayloadOf(t, stub); payload.ModelProfileID != "mp_beta" {
		t.Fatalf("model_profile_id=%q, want mp_beta", payload.ModelProfileID)
	}
}

// TestModelSetWithoutASelectorRefusesAnUnavailableRow proves the guided answer reuses
// the registry's availability answer, so the operator is not asked to confirm a change
// the provider would then refuse.
func TestModelSetWithoutASelectorRefusesAnUnavailableRow(t *testing.T) {
	stub := modelSetFixture()
	output, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set\n3\nexit\n", ColorPolicy{})
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if !strings.Contains(diagnostics, "is unavailable (disabled)") {
		t.Fatalf("the refusal does not repeat the registry reason: %q", diagnostics)
	}
	if strings.Contains(output, "Confirm") {
		t.Fatalf("an unavailable model must not reach a confirmation: %q", output)
	}
}

// TestModelSetWithoutASelectorRefusesAnUnprintedNumber proves a number outside the
// rendered table is refused instead of being retried as an identifier.
func TestModelSetWithoutASelectorRefusesAnUnprintedNumber(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set\n9\nexit\n", ColorPolicy{})
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if !strings.Contains(diagnostics, "no such row in the rendered registry") {
		t.Fatalf("the refusal does not name the missing row: %q", diagnostics)
	}
}

// TestModelSetWithoutASelectorStatesAnEmptyRegistry proves an endpoint that offers no
// model is stated plainly and no question is asked, because there is nothing to choose.
func TestModelSetWithoutASelectorStatesAnEmptyRegistry(t *testing.T) {
	stub := modelSetFixture()
	stub.registry.Entries = nil
	stub.registry.CurrentProfileID = ""
	output, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if !strings.Contains(output, "offers no model to launches") {
		t.Fatalf("the empty registry is not stated: %q", output)
	}
	if strings.Contains(output, "select model") {
		t.Fatalf("an empty registry must not ask a question: %q", output)
	}
}

// TestModelSetWithoutASelectorStatesAnAllUnavailableRegistry proves a registry where
// every row is unavailable states that no default can be declared, instead of asking a
// question whose every answer the endpoint would reject.
func TestModelSetWithoutASelectorStatesAnAllUnavailableRegistry(t *testing.T) {
	stub := modelSetFixture()
	stub.registry.Entries = []protocol.ModelRegistryEntry{
		{ModelProfileID: "mp_gamma", ProviderDisplayName: "Gamma", Available: false, UnavailableReason: "disabled"},
	}
	stub.registry.CurrentProfileID = ""
	output, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if !strings.Contains(output, "offers no usable model") {
		t.Fatalf("the all-unavailable registry is not stated: %q", output)
	}
	if strings.Contains(output, "select model") {
		t.Fatalf("an all-unavailable registry must not ask a question: %q", output)
	}
}

// TestModelSetWithoutASelectorPromptsForAnEndpointInWorkspaceScope proves workspace
// scope asks which machine to change before rendering, because a launch default
// belongs to one machine.
func TestModelSetWithoutASelectorPromptsForAnEndpointInWorkspaceScope(t *testing.T) {
	stub := modelSetFixture()
	output, diagnostics := runScope(t, stub, "model set\n1\n2\ny\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if len(stub.endpointsRead) != 1 || stub.endpointsRead[0] != "endpoint-1" {
		t.Fatalf("read endpoints=%v, want [endpoint-1]", stub.endpointsRead)
	}
	if !strings.Contains(output, "select model [1-3]") {
		t.Fatalf("the registry was not rendered after the endpoint was chosen: %q", output)
	}
	if payload := modelSetPayloadOf(t, stub); payload.ModelProfileID != "mp_beta" {
		t.Fatalf("model_profile_id=%q, want mp_beta", payload.ModelProfileID)
	}
}

// TestModelSetWithoutASelectorCancelledEndpointPromptChangesNothing proves cancelling
// the endpoint prompt performs no read and asks no question, because cancelling is a
// decision rather than a failure.
func TestModelSetWithoutASelectorCancelledEndpointPromptChangesNothing(t *testing.T) {
	stub := modelSetFixture()
	output, diagnostics := runScope(t, stub, "model set\n\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if stub.registryCalls != 0 {
		t.Fatalf("registry reads=%d, want 0", stub.registryCalls)
	}
	if stub.admit != 0 {
		t.Fatalf("admitted=%d, want 0", stub.admit)
	}
	if strings.Contains(output, "select model") {
		t.Fatalf("a cancelled endpoint prompt must not ask a model question: %q", output)
	}
}

// TestModelSetWithoutASelectorDropsTheNamespaceAfterAChange proves the numbers from the
// guided render are dropped after a successful change, because the table no longer
// describes the machine.
func TestModelSetWithoutASelectorDropsTheNamespaceAfterAChange(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set\n2\ny\nmodel set 2\nexit\n", ColorPolicy{})
	if stub.admit != 1 {
		t.Fatalf("admitted=%d, want 1", stub.admit)
	}
	if !strings.Contains(diagnostics, "no model registry has been rendered") {
		t.Fatalf("the stale namespace survived the change: %q", diagnostics)
	}
}

// TestModelSetWithoutASelectorRejectsAnOption proves an option is refused before any
// read, because the interactive surface never accepts a flag.
func TestModelSetWithoutASelectorRejectsAnOption(t *testing.T) {
	stub := modelSetFixture()
	_, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel set --json\nexit\n", ColorPolicy{})
	if stub.registryCalls != 0 || stub.admit != 0 {
		t.Fatalf("registry reads=%d admitted=%d, want 0 and 0", stub.registryCalls, stub.admit)
	}
	if !strings.Contains(diagnostics, "available only in non-interactive mode") {
		t.Fatalf("the refusal does not name the option restriction: %q", diagnostics)
	}
}

// TestModelSetDoesNotClaimSuccessWithoutEffectEvidence proves the success sentence
// is printed only when the receipt carries positive effect evidence.
//
// The receipt the operator saw in the field reported Status executing with
// EffectCertainty unknown, because the provider refused the request before any
// write happened. The REPL still printed "is now the launch default", so the
// operator read a claim about the machine that the receipt contradicted and the
// registry still showed the old default. The assertion is that an unconfirmed
// receipt names the uncertainty and the command ID to query instead of claiming
// the change.
//
// The receipt is terminal, because a wait that ends before a terminal state is
// reported as a wait timeout instead of an outcome: the unconfirmed outcome is
// the durable answer the provider gave, not a local wait that ran out.
func TestModelSetDoesNotClaimSuccessWithoutEffectEvidence(t *testing.T) {
	stub := modelSetFixture()
	stub.commandResult = map[string]any{
		"status":            string(protocol.StatusUnconfirmed),
		"delivery_boundary": string(protocol.DeliveryNotStarted),
		"effect_certainty":  string(protocol.EffectUnknown),
	}
	output, diagnostics := runScope(t, stub, "cd host-one/endpoint-1\nmodel\nmodel set 2\ny\nexit\n", ColorPolicy{})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if stub.admit != 1 {
		t.Fatalf("admitted=%d, want 1", stub.admit)
	}
	if strings.Contains(output, "is now the launch default") {
		t.Fatalf("an unconfirmed receipt must not claim the change: %q", output)
	}
	if !strings.Contains(output, "was not confirmed as the launch default") {
		t.Fatalf("the unconfirmed outcome is not reported: %q", output)
	}
	if !strings.Contains(output, "run status ") {
		t.Fatalf("the unconfirmed outcome does not name the query command: %q", output)
	}
}

// TestModelSetWaitTimeoutNamesTheQueryCommand proves a wait that ends before the
// command reaches a terminal state says so, instead of leaving the intermediate
// receipt to be read as the final answer.
func TestModelSetWaitTimeoutNamesTheQueryCommand(t *testing.T) {
	stub := modelSetFixture()
	stub.commandResult = map[string]any{
		"status":            string(protocol.StatusExecuting),
		"delivery_boundary": string(protocol.DeliveryNotStarted),
		"effect_certainty":  string(protocol.EffectUnknown),
	}
	output, diagnostics := runScopeWithOptions(t, stub, "cd host-one/endpoint-1\nmodel\nmodel set 2\ny\nexit\n", InteractiveOptions{WaitTimeoutMS: 50})
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if strings.Contains(output, "is now the launch default") {
		t.Fatalf("a timed-out wait must not claim the change: %q", output)
	}
	if !strings.Contains(output, "wait timed out after 50ms") {
		t.Fatalf("the timed-out wait is not reported: %q", output)
	}
	if !strings.Contains(output, "run status cmd-1 to query") {
		t.Fatalf("the timed-out wait does not name the query command: %q", output)
	}
}
