package protocol

import "fmt"

const (
	OperationMessageSend        = "message.send"
	OperationContextInject      = "context.inject"
	OperationExecutionInterrupt = "execution.interrupt"
	OperationAgentStart         = "agent.start"
	OperationAgentResume        = "agent.resume"
	OperationAgentStop          = "agent.stop"
	OperationAgentDriveStart    = "agent.drive.start"
	OperationAgentDriveStop     = "agent.drive.stop"
	// OperationWorkspaceClean removes provider-owned expired artifacts for one
	// exact session target. Provider selectors and retention rules stay private
	// to the adapter.
	OperationWorkspaceClean = "workspace.clean"
	OperationOutputRead     = "output.read"
	// OperationOutputFollow streams output records until the consumer stops. It
	// is a separate capability from OperationOutputRead: a snapshot is one
	// bounded read, while a follow stays open. Advertising them separately lets a
	// provider that cannot stream report the gap instead of degrading a follow
	// into a snapshot that never updates.
	OperationOutputFollow = "output.follow"
	// OperationEventsStream streams one live process's provider events.
	//
	// It is one capability rather than two, because the provider's bounded and
	// follow forms differ only in their termination condition: a bounded stream
	// ends after a record count and a follow stream ends when the process exits.
	// Both are live streams over the same channel, so advertising them separately
	// would describe one mechanism twice.
	//
	// There is deliberately no events read operation. In this project a `.read`
	// suffix means persisted data that can be read again, which is what
	// output.read, messages.read and detail.read all are. An event channel cannot
	// be read again: a subscriber receives only what is published after it
	// subscribes, so naming this operation `.read` would promise a history the
	// provider does not keep.
	//
	// It is a separate capability from OperationOutputFollow because the two read
	// different sources. Output is what the agent printed to its stdout file,
	// which outlives the process and can be read again. Events are what the
	// process published on its own channel, which exists only while it runs. A
	// provider may implement one and not the other, and an operator may be
	// permitted to read one and not the other, because an event payload carries
	// tool arguments and model input that a stdout line does not.
	OperationEventsStream = "events.stream"
	OperationDiscover     = "discover"
	// OperationCommandExec runs one allowlisted argv array in a session working
	// directory. It is a bounded standard operation, not a remote shell.
	OperationCommandExec = "command.exec"
	// OperationAgentModelList reads the model profiles a session can select. It
	// is a read-only operation: it never changes provider state, so it is
	// advertised with SafetyClassReadOnly and needs only the view scope.
	OperationAgentModelList = "agent.model.list"
	// OperationAgentModelSelect switches one session to a model profile. It
	// changes live agent behaviour, so it is advertised with SafetyClassMutating
	// and needs the control scope.
	OperationAgentModelSelect = "agent.model.select"
	// OperationAgentModelPending reads one Endpoint-owned temporary restore slot.
	OperationAgentModelPending = "agent.model.pending"
	// OperationAgentModelRegistry reads the models one Endpoint offers to launches,
	// together with the selection a launch from that machine would use now.
	//
	// It is a separate operation from OperationAgentModelList rather than the same
	// operation with an optional target, because the two answer different questions
	// about different subjects: a catalog answers "which profiles can this session
	// select", while a registry answers "which profiles does this machine offer".
	// It is a frame-level read and therefore never appears in an immutable intent.
	OperationAgentModelRegistry = "agent.model.registry"
	// OperationPersonalizationRead returns the personalization markdown one
	// Endpoint injects into the agents it starts.
	//
	// It is a frame-level read served by the Endpoint's own configuration rather
	// than by a provider, so it never appears in an immutable intent and no
	// adapter implements it. It is a separate operation from
	// OperationAgentModelRegistry because the two answer different questions
	// about the same machine: a registry describes what a launch would use, while
	// personalization describes what the machine adds to an agent's prompt.
	OperationPersonalizationRead = "personalization.read"
	// OperationAgentModelSet declares which model a launch from one Endpoint
	// should use. It changes a machine-wide declaration rather than a running
	// process, so it carries no target: the thing it changes is not a live
	// resource, exactly as project.add carries none because the resource it
	// creates does not exist yet.
	//
	// It is a separate operation from OperationAgentModelSelect rather than the
	// same operation with an optional target, because the two change different
	// subjects. A select switches one live session and needs a generation; a set
	// changes what a future launch would use on a machine that may have no
	// session at all. Reusing the session operation would force a caller to name
	// a session that has nothing to do with the change.
	OperationAgentModelSet = "agent.model.set"
	// OperationProjectList reads the managed project catalog on one Endpoint.
	// It is a frame-level read and therefore never appears in an immutable intent.
	OperationProjectList = "project.list"
	// OperationProjectAdd registers one provider-managed project directory on an
	// Endpoint. It is the only standard mutation that carries no target, because
	// the resource it creates does not exist yet and therefore has no identity to
	// address. The folder is confined to the Endpoint-local project root, so a
	// remote caller can only register a directory an operator already opened.
	OperationProjectAdd = "project.add"
	// OperationProjectRemove unregisters one provider-managed project directory.
	// It addresses the opaque Cluster project ID and never deletes the directory,
	// because registration is a registry entry rather than ownership of the
	// operator's files.
	OperationProjectRemove = "project.remove"

	// The five names below are policy identifiers for the frame-level read
	// queries that travel as their own frame type rather than as an immutable
	// intent. They never appear on the wire as an operation field, but they are
	// still operation names: an access policy grants or refuses them, and a
	// signed Endpoint credential covers the name of the operation it authorizes.
	//
	// They live here rather than beside the policy loader because two independent
	// components must agree on the exact string. The Endpoint verifies a signature
	// over the name, and the operator client signs it, so a second definition in
	// either component would let the two disagree and every signed read would fail
	// with a message that blames the caller's secret.
	//
	// OperationLaunchQuery reads the start-capable adapter catalog and one
	// adapter's managed projects.
	OperationLaunchQuery = "launch.query"
	// OperationHistoryRead reads provider session history.
	OperationHistoryRead = "history.read"
	// OperationMessagesRead reads one session's conversation context.
	OperationMessagesRead = "messages.read"
	// OperationMetricsRead reads one session's current message counts. It is a
	// live observation of a running session, so it is a separate permission from
	// messages.read: an operator may be allowed to see how much context a session
	// holds without being allowed to read the conversation itself.
	OperationMetricsRead = "metrics.read"
	// OperationDetailRead reads one session's provider metadata and runtime
	// document. The metadata is the provider's own session record, so it is a
	// separate permission from messages.read for the same reason.
	OperationDetailRead = "detail.read"
)

// PolicyDenied is the single refusal code for every operation an Endpoint access
// policy refuses.
//
// One code covers every operation rather than one code per operation, because a
// refusal is one decision: this caller may not exercise this operation on this
// machine. A per-operation vocabulary would grow with every operation added and
// force a client to learn each new name, while telling the caller nothing it did
// not already know, since it asked for that operation. The refused operation is
// named in the message instead.
//
// It lives here rather than in the Endpoint package because the Server must
// recognise the code to report it as a refusal instead of a provider failure, and
// two literals in two packages would drift.
const PolicyDenied = "policy_denied"

// CredentialRejected reports that the Endpoint could not authenticate the caller,
// so the request was refused before the access policy was consulted.
//
// It is deliberately distinct from PolicyDenied, because the two refusals have
// different remedies and the same code would hide which one happened. A policy
// refusal means the credential was proven and its grants do not cover the
// operation, so the operator edits the policy file. A credential rejection means
// the credential could not be proven at all, so the operator fixes the credential
// itself: a missing signature, a wrong key identifier, a clock outside the
// accepted window, a replayed nonce or a credential form the configured mode does
// not accept. Reporting the second as the first sends the operator to a policy
// file that is already correct.
//
// The distinction is also a security property, not only a diagnostic one. The
// policy is consulted only after the credential is proven, so a caller that
// cannot prove possession never learns which operations exist or which are
// granted. Collapsing the two codes would let an unauthenticated caller infer a
// grant decision from the answer it received.
//
// It lives here rather than in the Endpoint package because the Server must
// recognise the code to report it as an authentication failure instead of a
// provider failure, and two literals in two packages would drift.
const CredentialRejected = "credential_rejected"

// InvalidTarget reports that a request named an identity the addressed surface
// cannot accept, so the request was rejected before any provider process started.
//
// It is deliberately distinct from a provider failure. The caller supplied the
// wrong kind of identity, so the remedy is to supply the right one; reporting it
// as a provider failure sends the operator to investigate a provider that was
// never invoked. The Server already uses this code for a missing selector, so one
// vocabulary covers both a missing identity and a wrong one.
//
// It lives here rather than in the Endpoint package because the Server must
// recognise the code to report it as a caller error instead of a provider
// failure, and two literals in two packages would drift.
const InvalidTarget = "invalid_target"

// AdapterBusy reports that an adapter could not obtain the capacity it needs
// within the caller's budget, so the requested provider call never happened.
//
// It is deliberately distinct from a provider failure. A busy adapter says
// nothing about the target and nothing about the provider: the same request may
// succeed unchanged once the competing invocation finishes, so the operator must
// be told to retry rather than to investigate a provider that was never invoked.
// The Endpoint's own periodic collection is the usual competitor, which is why
// this condition is transient rather than a fault.
//
// It lives here rather than in the Endpoint package because the Server must
// recognise the code to report it as a transient condition instead of a provider
// failure, and two literals in two packages would drift.
const AdapterBusy = "adapter_busy"

// OutputLimit reports that a streamed read stopped because a local byte budget was
// exhausted, so the provider was not at fault.
//
// It is deliberately distinct from a provider failure. The provider wrote valid
// frames and the Endpoint refused to buffer more of them, so the operator must be
// told that the local bound was reached rather than sent to investigate a provider
// that behaved correctly. A record count is not part of this condition: a live
// follow is bounded by bytes and by its deadline, because a record count truncates
// a healthy stream whose only fault is being long.
//
// It lives here rather than in the Endpoint package because the Server and the TUI
// must recognise the code to report it as a local bound instead of a provider
// failure, and two literals in two packages would drift.
const OutputLimit = "output_limit"

// Standard safety classes. The vocabulary is closed, because the value decides
// whether an operator must confirm an operation and which scope a credential must
// hold. A read-only listing advertised as mutating is a contract lie: it forces a
// confirmation and a stronger scope onto an operation that changes nothing, while
// hiding the operations that really do change state behind the same label.
const (
	// SafetyClassReadOnly marks an operation that never changes provider state.
	SafetyClassReadOnly = "read_only"
	// SafetyClassMutating marks an operation that may change provider state.
	SafetyClassMutating = "mutating"
)

// ValidateSafetyClass rejects a safety class outside the closed vocabulary
// instead of guessing what an unknown value was meant to mean.
func ValidateSafetyClass(value string) error {
	switch value {
	case SafetyClassReadOnly, SafetyClassMutating:
		return nil
	default:
		return fmt.Errorf("invalid safety class %q", value)
	}
}

// Capability describes one standard operation supported by an Endpoint.
type Capability struct {
	Name               string   `json:"name"`
	Version            string   `json:"version"`
	TargetKinds        []string `json:"target_kinds"`
	PayloadSchema      string   `json:"payload_schema"`
	SafetyClass        string   `json:"safety_class"`
	RequiredPermission string   `json:"required_permission"`
}

// CapabilityDescriptor is the versioned standard capability declaration.
type CapabilityDescriptor struct {
	Revision     string       `json:"revision"`
	Capabilities []Capability `json:"capabilities"`
}
