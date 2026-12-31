package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// ActionRequest describes one immutable operator action.
type ActionRequest struct {
	Operation      string
	OperationLabel string
	EndpointID     string
	ResourceID     string
	// TargetQualifier narrows a target token that matches several inventory rows
	// to the rows carrying this provider session qualifier. It is a local
	// disambiguator only: it never travels in the immutable intent, because the
	// resolved cluster resource ID is what the Endpoint routes by.
	TargetQualifier    string
	ProviderGeneration string
	Payload            json.RawMessage
	Confirmed          bool
	WaitTimeoutMS      int64
	Profile            string
	ProfileRevision    string
	Folder             string
	// DisplayName is the reported session name, used only to describe the target
	// in progress output. It is presentation data: it never participates in
	// routing, authorization or the immutable intent.
	ProviderDisplayName string
	// ProviderSessionID is the provider's own key for the session, used only to
	// describe the target in progress output. Like DisplayName it is presentation
	// data and never participates in routing or the immutable intent.
	ProviderSessionID string
	// ProviderTarget is opaque Provider addressing evidence from the selected inventory row.
	ProviderTarget string
	// ProviderSessionHandle names a target the operator identified by the
	// provider's own session identifier instead of a cluster resource ID. It is
	// forwarded into the immutable intent so the Endpoint can mint the durable
	// mapping; the client never looks the session up and never decides whether it
	// exists.
	ProviderSessionHandle string
	// ConfirmationHint replaces the fixed "rerun with --yes" advice when the
	// caller can explain why the flag the operator supplied did not confirm the
	// command. It is presentation only: it never participates in routing, the
	// immutable intent or the confirmation decision itself.
	ConfirmationHint string
}

// ActionResult contains the durable result and command identifier.
type ActionResult struct {
	CommandID string
	Value     map[string]any
}

// confirmationTargetLabel names the target a confirmation question is about.
//
// A target can be named by a cluster resource ID, by a provider session handle,
// or by nothing at all when the operation addresses the Endpoint itself. The
// handle form has no resource ID, and a target-less operation has neither, so
// reporting only the resource ID printed "target=" and asked the operator to
// confirm a mutating command without being told what it would reach. The label
// states whichever identity the request actually carries, and names the handle
// explicitly so the two resource forms are never confused in the question. A
// target-less request names the machine, because that is the only thing the
// command can act on.
func confirmationTargetLabel(request ActionRequest) string {
	if request.ResourceID != "" {
		return request.ResourceID
	}
	if request.ProviderSessionHandle != "" {
		return "session=" + request.ProviderSessionHandle
	}
	if request.EndpointID != "" {
		return "endpoint=" + request.EndpointID
	}
	return ""
}

// RequireActionConfirmation applies the shared mutation confirmation rule
// without performing capability or inventory I/O. Standalone callers use it
// before automatic target resolution so an unconfirmed command never contacts
// the Server merely to discover the generation it would have submitted.
func RequireActionConfirmation(request ActionRequest) error {
	label := request.OperationLabel
	if label == "" {
		label = request.Operation
	}
	return RequireConfirmation(request.Confirmed, label, confirmationTargetLabel(request), string(request.Payload), request.ConfirmationHint)
}

// PrepareAction validates and constructs an immutable intent.
func (r CommandRunner) PrepareAction(ctx context.Context, request ActionRequest) (protocol.ImmutableIntent, error) {
	if err := RequireActionConfirmation(request); err != nil {
		return protocol.ImmutableIntent{}, err
	}
	descriptor, err := PreflightCapability(ctx, r.API, request.EndpointID, request.Operation)
	if err != nil {
		return protocol.ImmutableIntent{}, err
	}
	if err := protocol.ValidateFolder(request.Folder); err != nil {
		return protocol.ImmutableIntent{}, err
	}
	if !json.Valid(request.Payload) {
		return protocol.ImmutableIntent{}, fmt.Errorf("payload must be valid JSON")
	}
	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	id := fmt.Sprintf("tui-%d", now.UnixNano())
	if r.NewID != nil {
		id = r.NewID()
	}
	// The Endpoint matches a capability on both name and version, so the intent
	// must carry the advertised version. A hardcoded default would make an
	// advertised operation such as command.exec (version "1") unreachable.
	operationVersion, err := CapabilityVersion(descriptor, request.Operation)
	if err != nil {
		return protocol.ImmutableIntent{}, err
	}
	intent := protocol.ImmutableIntent{HashVersion: "v1", CommandID: id, IssuerID: "operator", Scope: "operator", EndpointID: request.EndpointID, Operation: request.Operation, OperationVersion: operationVersion, CapabilityRevision: descriptor.Revision, PayloadSchemaVersion: "v1", Folder: request.Folder, Payload: request.Payload, Budget: protocol.Budget{WaitTimeoutMS: request.WaitTimeoutMS}, ExecuteBeforeAtMS: now.UnixMilli() + 5*60*1000}
	if request.Operation != "agent.start" {
		// A command.exec request that names no session addresses the Endpoint
		// itself, so it carries no target at all. The Endpoint runs the command
		// on this machine and resolves the working directory from its own
		// configuration, so inventing a target here would make the request
		// address a session that does not exist. Every other operation keeps its
		// target, because a missing target for them is a defect the Endpoint must
		// report rather than a form the client may produce.
		if request.Operation == protocol.OperationCommandExec && request.ResourceID == "" && request.ProviderSessionHandle == "" {
			return intent, nil
		}
		// A project registration names a folder, not a resource, because the
		// project does not exist yet: the Endpoint mints its identity when the
		// registry entry is written. Carrying a target here would address a
		// project that cannot exist, so this is the second operation that is
		// target-less by contract rather than by omission.
		if request.Operation == protocol.OperationProjectAdd {
			return intent, nil
		}
		// An environment model change declares which model a launch from this
		// machine should use. It addresses the Endpoint, not a resource on it, so
		// it carries no target: the profile it names travels in the payload as an
		// opaque Cluster identifier, and the Endpoint resolves that identifier to
		// the adapter that minted it. Attaching a session target here would make
		// the request address a session that has nothing to do with the change,
		// and would let the answer depend on which session happened to be chosen.
		if request.Operation == protocol.OperationAgentModelSet {
			return intent, nil
		}
		// A project removal addresses the opaque Cluster project ID, and it
		// carries no generation: a project is a registry entry, not a live
		// process, so there is no generation to prove. The provider path travels
		// in the opaque slot because the Endpoint mapping key is a digest and
		// cannot be reversed; the caller already holds the path from the catalog
		// it rendered.
		if request.Operation == protocol.OperationProjectRemove {
			intent.Target = &protocol.CommandTarget{Kind: "project", ResourceID: request.ResourceID, ProviderTarget: request.ProviderTarget}
			return intent, nil
		}
		// A target named by a provider session handle carries no resource ID: the
		// Endpoint mints the mapping when the command arrives, so the client must
		// not look the session up first. Exactly one of the two is set, because
		// carrying both would leave the Endpoint choosing between two names for a
		// target that could be different sessions.
		intent.Target = &protocol.CommandTarget{Kind: "session", ResourceID: request.ResourceID, ProviderGeneration: request.ProviderGeneration, ProviderSessionHandle: request.ProviderSessionHandle, ProviderTarget: request.ProviderTarget}
	}
	if request.Operation == "agent.start" {
		if request.Profile == "" || request.ProfileRevision == "" {
			return protocol.ImmutableIntent{}, fmt.Errorf("start requires --profile and --profile-revision")
		}
		intent.LaunchProfileID, intent.ProfileRevision = request.Profile, request.ProfileRevision
	}
	return intent, nil
}

// SubmitAction admits one immutable intent without retrying ambiguous failures.
func (r CommandRunner) SubmitAction(ctx context.Context, intent protocol.ImmutableIntent) (ActionResult, error) {
	result, err := r.API.AdmitCommand(ctx, intent)
	if err != nil {
		return ActionResult{CommandID: intent.CommandID}, err
	}
	commandID, _ := result["command_id"].(string)
	if commandID == "" {
		commandID = intent.CommandID
	}
	return ActionResult{CommandID: commandID, Value: result}, nil
}

// WaitAction polls the durable command result within the requested local budget.
func (r CommandRunner) WaitAction(ctx context.Context, action ActionResult, budget protocol.Budget) (map[string]any, error) {
	return r.WaitActionWithProgress(ctx, action, budget, nil)
}

// WaitActionWithProgress polls the durable command result and reports each
// observed lifecycle stage to progress. The reporter is presentation only, so a
// nil reporter keeps the previous behaviour exactly.
func (r CommandRunner) WaitActionWithProgress(ctx context.Context, action ActionResult, budget protocol.Budget, progress *ActionProgress) (map[string]any, error) {
	waitCtx, cancel := WaitContext(context.WithoutCancel(ctx), budget)
	defer cancel()
	return WaitForTerminalWithProgress(waitCtx, r.API, action.CommandID, 100*time.Millisecond, progress)
}

// RenderAction writes the policy-specific action result.
func (r CommandRunner) RenderAction(out io.Writer, result map[string]any) error {
	if r.Policy == LegacyPolicy {
		return RenderJSON(out, result)
	}
	return RenderReceipt(out, result)
}

// RenderReceipt writes the human-readable receipt for one durable command
// result: the conservative status label, the receipt fields and the provider's
// own return document as a readable section.
//
// Both surfaces render through this function, so the standalone command and the
// interactive REPL cannot disagree about which fields are shown or how the
// provider document is presented. The document is printed as its own section
// instead of inside a JSON envelope, because an escaped document is not the
// provider's answer: the operator asked for the provider's result, not for a
// quoted copy of it. The section renders a structured document as readable text,
// while the stored document and the --json envelope keep the provider's bytes.
func RenderReceipt(out io.Writer, result map[string]any) error {
	receipt := ReceiptForStatus(result)
	if _, err := fmt.Fprintln(out, StatusLabel(protocol.CommandStatus(stringValue(result, "status")), receipt)); err != nil {
		return err
	}
	return renderReceiptDetails(out, receipt)
}

// renderReceiptDetails prints the durable receipt fields carried by a result.
// Absent fields are skipped so a minimal response keeps its previous output.
func renderReceiptDetails(out io.Writer, receipt protocol.ExecutionReceipt) error {
	pairs := [][2]string{
		{"command_id", receipt.CommandID},
		{"phase", string(receipt.Phase)},
		{"delivery_boundary", string(receipt.DeliveryBoundary)},
		{"effect_certainty", string(receipt.EffectCertainty)},
		{"outcome", receipt.Outcome},
		{"error_code", receipt.ErrorCode},
		{"error_message", receipt.ErrorMessage},
	}
	for _, pair := range pairs {
		if pair[1] == "" {
			continue
		}
		if _, err := fmt.Fprintf(out, "%s: %s\n", pair[0], pair[1]); err != nil {
			return err
		}
	}
	return renderProviderResponse(out, receipt.ProviderResponse, receipt.ProviderResponseTruncated, receipt.Warnings)
}

// renderProviderResponse prints the provider's own return document as a separate
// section, so the operator can distinguish this service's receipt from the
// provider's raw answer. An absent document prints nothing, which keeps the
// previous output byte-identical for providers that return no document.
//
// A document that is one JSON object or array is rendered as readable text through
// renderStructuredBody, because raw JSON is not something an operator can read: a
// first-level value that is itself an object or a list arrives as one long line of
// braces and quotes. The rendering is generic and names no provider field, so a new
// provider needs no renderer change.
//
// The rendering is display-only. The stored document and the --json envelope keep
// the provider's own bytes, so choosing the human form never loses evidence. A
// document that is not one JSON value, such as provider stderr or a truncated
// answer, is printed verbatim: re-encoding it would either fail or drop the part
// that did not parse, and that part is the only diagnostic the operator has.
//
// Escape sequences are not stripped here: the terminal boundary already does that,
// and the stored document must stay faithful to what the provider returned.
func renderProviderResponse(out io.Writer, response string, truncated bool, warnings []string) error {
	// Warnings print before the provider document, because they describe what this
	// invocation could not honour and the operator needs that before reading the
	// provider's own answer. A warning is never a failure: the command ran, so the
	// section is labelled as a warning rather than an error.
	if err := renderWarnings(out, warnings); err != nil {
		return err
	}
	if response == "" {
		return nil
	}
	if _, err := fmt.Fprintf(out, "provider_response:\n%s\n", renderStructuredBody(response)); err != nil {
		return err
	}
	if !truncated {
		return nil
	}
	_, err := fmt.Fprintf(out, "provider_response_truncated: true (limit %d bytes)\n", protocol.MaxProviderResponseBytes)
	return err
}

// renderWarnings prints the provider's non-fatal findings as their own section.
//
// The section is separate from provider_response because the two answer different
// questions: a warning says what this invocation could not honour, while the
// provider document is the provider's own answer. Merging them would make a
// Cluster-authored sentence part of the provider's document, which the Cluster
// must never do.
//
// An empty list prints nothing, so a provider that reports no warning keeps the
// previous output byte-identical.
func renderWarnings(out io.Writer, warnings []string) error {
	if len(warnings) == 0 {
		return nil
	}
	if _, err := fmt.Fprintf(out, "warnings:\n"); err != nil {
		return err
	}
	for _, warning := range warnings {
		if _, err := fmt.Fprintf(out, "  - %s\n", warning); err != nil {
			return err
		}
	}
	return nil
}
