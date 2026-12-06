// Package adapter defines the Endpoint-private provider adapter contract.
package adapter

import (
	"context"
	"errors"

	"topsailai_agent_cluster/internal/protocol"
)

// ErrUnsupported indicates that an adapter does not implement a requested capability.
var ErrUnsupported = errors.New("adapter capability unsupported")

// ErrBusy reports that an adapter could not obtain the capacity it needs within
// the caller's budget, so the requested observation never happened.
//
// It is deliberately distinct from a provider failure. A busy adapter says
// nothing about the target: the same intent may succeed unchanged once the
// competing invocation finishes, so a caller must be able to tell "retry" from
// "the target cannot be observed". The sentinel lives here rather than in a
// concrete adapter package because the Endpoint owns this contract and must not
// import an implementation to recognise the condition.
var ErrBusy = errors.New("adapter capacity unavailable")

// ErrOutputLimit reports that a streamed read stopped because a local byte budget
// was exhausted, not because the provider failed.
//
// It is deliberately distinct from a provider failure. The provider wrote valid
// frames and the Endpoint refused to buffer more of them, so the operator must be
// told that the local bound was reached rather than sent to investigate a provider
// that behaved correctly. A record count is not part of this condition: a live
// follow is bounded by bytes and by its deadline, because a record count would
// truncate a healthy stream whose only fault is being long.
//
// The sentinel lives here rather than in a concrete adapter package because the
// Endpoint owns this contract and must not import an implementation to recognise
// the condition.
var ErrOutputLimit = errors.New("adapter output budget exhausted")

// StreamError carries the Provider's own error code across the adapter boundary.
//
// It exists because a flattened message destroys the classification. The
// Endpoint decides how to report a stream failure by matching sentinel errors,
// so an adapter that reduced every Provider failure to one formatted string made
// all of them indistinguishable: a Provider that correctly reported `cancelled`
// was reported to the operator as `provider_error`, which sent the investigation
// to a Provider that had behaved correctly. The code is the only field that
// carries the classification, so it must survive the boundary instead of being
// folded into prose.
//
// It lives in this contract package rather than in a concrete adapter package
// because the Endpoint owns this contract and must not import an implementation
// to recognise the condition. That is the same reason ErrBusy and ErrOutputLimit
// live here.
//
// Code is the Provider's own vocabulary, not a Cluster code. A caller must map
// the values it recognises onto Cluster codes and must not forward an unknown
// value as if it were part of the closed Cluster vocabulary.
type StreamError struct {
	Code    string
	Message string
}

// Error renders the Provider's message, prefixed with its code when one exists.
//
// The code is included because a message alone cannot be classified by a reader
// of the log, and the two fields are recorded separately by the caller anyway.
func (e *StreamError) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// Descriptor identifies one configured adapter instance and its capabilities.
type Descriptor struct {
	AdapterID    string
	ProviderType string
	DisplayName  string
	Version      string
	Capabilities protocol.CapabilityDescriptor
}

// DiscoverRequest bounds one provider inventory operation.
type DiscoverRequest struct {
	TimeoutMS int64
}

// DiscoverResult contains provider-neutral session observations.
type DiscoverResult struct {
	Sessions         []protocol.Session
	Complete         bool
	CollectionStatus string
	ErrorCode        string
	ErrorMessage     string
	LastAttemptAtMS  int64
	LastSuccessAtMS  int64
	DataKnown        bool
	Stale            bool
}

// InspectRequest identifies a resource for provider verification.
type InspectRequest struct {
	Target protocol.CommandTarget
}

// InspectResult contains bounded provider-neutral target evidence.
type InspectResult struct {
	// Found reports that the provider still lists the record.
	Found bool
	// Live reports that the provider also proved a process holds the record, so
	// the target is currently active. It is deliberately separate from Found: a
	// record can be listed while its liveness is unverified, and an operation that
	// authorizes on the absence of a live target must read Live, not Found.
	Live               bool
	ProviderGeneration string
	State              string
	// ProviderProjectWorkspace is the workspace the provider reports for this
	// record. It is the only trustworthy source for the working directory of an
	// operator command, because the Endpoint never invents a directory: falling
	// back to its own working directory would run the command somewhere the
	// operator never selected.
	ProviderProjectWorkspace string
	// ProviderPwd is the directory the provider reports the session was started
	// from. It is the second candidate for an operator command, used only when the
	// project workspace does not resolve on this host, so a session whose project
	// lives elsewhere stays runnable instead of being refused.
	ProviderPwd string
}

// ExecuteRequest carries a validated standard operation.
type ExecuteRequest struct {
	Intent protocol.ImmutableIntent
}

// ExecuteResult contains the strongest provider handoff evidence available.
type ExecuteResult struct {
	Receipt protocol.ExecutionReceipt
}

// OutputRequest requests a bounded output snapshot.
// MaxBytes bounds the returned payload; MaxLines bounds the provider line count
// and zero keeps the provider default.
type OutputRequest struct {
	Target   protocol.CommandTarget
	MaxBytes int
	MaxLines int
}

// OutputResult contains a bounded output snapshot.
type OutputResult struct {
	Lines        []string
	Truncated    bool
	ScanLimited  bool
	ObservedAtMS int64
}

// ErrFollowStopped reports that the consumer ended the follow on purpose, for
// example because the operator pressed a key. It is a normal termination, not a
// provider failure, so a caller must not report it as an error.
var ErrFollowStopped = errors.New("output follow stopped by consumer")

// OutputFollower is an optional adapter capability that streams output records.
//
// It is deliberately separate from Adapter rather than a method on it: a
// provider that cannot stream keeps compiling and reports the capability as
// unsupported, instead of silently degrading a follow request into a snapshot
// that never updates. The callback receives each chunk as it arrives and returns
// ErrFollowStopped to end the stream early; any other returned error is a real
// failure. FollowOutput returns only after the stream ended, so the caller knows
// the provider child has been reaped.
//
// The request and chunk types are the protocol types rather than adapter-local
// copies, so the Endpoint can forward a frame to this method without translating
// it and without the adapter package depending on the Endpoint.
type OutputFollower interface {
	FollowOutput(context.Context, protocol.OutputFollowRequest, func(protocol.OutputChunk) error) error
}

// EventsStreamer is an optional adapter capability that streams provider events.
//
// It is separate from Adapter for the same reason OutputFollower is: a provider
// that cannot stream events keeps compiling and reports the capability as
// unsupported, instead of silently degrading an events request into an empty
// stream. An empty stream is the worst possible degradation here, because it is
// indistinguishable from "the agent was idle while I watched", which is a
// complete answer to a question nobody asked.
//
// It is also separate from OutputFollower rather than a mode of it, because the
// two read different things. Output is a file that outlives its process and can be
// read again; events are a live channel that exists only while a process holds it.
// One interface for both would have to carry the union of their preconditions, and
// the stricter half would silently apply to the looser one.
//
// The callback receives each batch as it arrives and returns ErrFollowStopped to
// end the stream early; any other returned error is a real failure. StreamEvents
// returns only after the stream ended, so the caller knows the provider child has
// been reaped.
type EventsStreamer interface {
	StreamEvents(context.Context, protocol.EventsStreamRequest, func(protocol.EventsChunk) error) error
}

// HandleResolver is an optional adapter capability that turns a provider session
// handle into a durable resource mapping.
//
// It exists for the case where an operator names a session by the provider's own
// identifier before the Endpoint has ever discovered it, so no mapping exists
// yet. The Endpoint selects the single configured adapter that implements this
// interface and asks it to mint the mapping; an adapter that does not implement
// it cannot address a handle and is never asked. Minting is local bookkeeping and
// must not query the provider, because the operator already named the target and
// the Endpoint must not decide whether that session exists. The provider remains
// the only party that answers existence, when the operation reaches it.
//
// The adapter mints the mapping through the same durable mapper it uses for
// discovery, so the resolved resource ID is stable and identical to the one a
// later discovery would produce. Provider-specific spelling never leaves the
// adapter: the Endpoint only passes the handle through and receives a mapping.
type HandleResolver interface {
	ResolveProviderSessionHandle(context.Context, string) (ResourceMapping, error)
}

// CommandQuery requests provider-side status for an opaque request reference.
type CommandQuery struct {
	ProviderRequestRef string
}

// CommandResult contains a provider command status when supported.
type CommandResult struct {
	Receipt protocol.ExecutionReceipt
}

// ResourceMapping binds one typed provider-native key to a durable opaque resource ID.
type ResourceMapping struct {
	AdapterID           string
	ResourceKind        string
	ProviderResourceKey string
	ResourceID          string
}

// ResourceMapper persists and resolves Endpoint resource ownership.
type ResourceMapper interface {
	GetOrCreateResourceID(context.Context, string, string, string, int64) (ResourceMapping, error)
	LookupResourceID(context.Context, string) (ResourceMapping, error)
}

// Adapter is the Endpoint-private interface implemented by provider bindings.
type Adapter interface {
	Describe(context.Context) (Descriptor, error)
	Discover(context.Context, DiscoverRequest) (DiscoverResult, error)
	Inspect(context.Context, InspectRequest) (InspectResult, error)
	Execute(context.Context, ExecuteRequest) (ExecuteResult, error)
	ReadOutput(context.Context, OutputRequest) (OutputResult, error)
	QueryCommand(context.Context, CommandQuery) (CommandResult, error)
	Close() error
}
