// Package genericcli implements the provider-neutral Endpoint Adapter for an
// independently built Provider CLI executable.
package genericcli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
	"unicode/utf8"

	"topsailai_agent_cluster/internal/adapter"
	"topsailai_agent_cluster/internal/commandexec"
	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/providercli"
)

// Config contains local-only Generic CLI Adapter configuration.
type Config struct {
	AdapterID   string
	DisplayName string
	Executable  string
	Args        []string
	Environment []string
	Timeout     time.Duration
	// FollowTimeout bounds one streaming follow, separately from Timeout. A
	// follow is a live tail whose lifetime is decided by the operator, so the
	// one-shot budget is the wrong bound for it: with Timeout applied, every
	// follow ended at the configured call timeout and reported `cancelled`,
	// which read as "someone stopped it" while nobody had. A zero value falls
	// back to Timeout so an Adapter configured without a follow budget keeps a
	// working bound instead of an unbounded stream.
	FollowTimeout  time.Duration
	MaxStdinBytes  int64
	MaxStdoutBytes int64
	MaxStderrBytes int64
	MaxRecords     int64
	EndpointLimits providercli.ConcurrencyLimits
	AdapterLimits  providercli.ConcurrencyLimits
	// ReadLimit bounds concurrent operator reads (inspect, resolve, read output,
	// query, describe) for this Adapter instance. It is Endpoint-local scheduling
	// policy, not a Provider capability, so it is deliberately absent from
	// providercli.ConcurrencyLimits and from the wire descriptor schema. Reads get
	// their own class so the Endpoint's periodic collection can never delay a
	// command the operator is waiting for.
	ReadLimit    int
	Capabilities protocol.CapabilityDescriptor
	Mapper       adapter.ResourceMapper
	Now          func() time.Time
	// MaxDetailBytes bounds one provider detail document. It is Endpoint
	// configuration rather than a package constant because a provider's session
	// record is provider detail: one provider's records may be far larger than
	// another's, and the operator who installed that provider is the one who knows
	// the right bound. A zero value falls back to the protocol default so an
	// Endpoint that configures nothing still has a working bound.
	MaxDetailBytes int
	// TaskMaxBytes bounds one initial task on agent.start. It is Endpoint
	// configuration rather than a package constant because how large a task a
	// deployment accepts is an operator decision. A zero value falls back to the
	// protocol default so an Endpoint that configures nothing still has a bound.
	TaskMaxBytes int
	// CommandRunner executes one allowlisted argv array on the Endpoint itself.
	// It is a field rather than a package-level call so a test can observe the
	// exact argv, directory and executable without running a real program.
	CommandRunner commandexec.Runner
	// CommandDir is the Endpoint-local working directory for a command.exec
	// request that carries no session target. It is Endpoint configuration rather
	// than provider evidence, because endpoint scope has no session to ask. An
	// empty value disables that form: the adapter refuses the request instead of
	// running in the Endpoint process working directory, which is a location the
	// operator never selected.
	CommandDir string
	// ProjectRoot is the Endpoint-local directory that bounds every folder a
	// remote project.add may register, and every folder project.remove may
	// address. It is Endpoint configuration for the same reason as CommandDir:
	// the confinement decision belongs to the machine that owns the filesystem.
	// An empty value disables remote project registration entirely, because a
	// default root would silently grant a remote caller the authority to register
	// folders inside a location no operator chose.
	ProjectRoot string
	// PersonalizationFiles is the ordered list of Endpoint-local personalization
	// markdown files injected into every agent this Endpoint starts. It is
	// Endpoint configuration for the same reason as CommandDir and ProjectRoot:
	// the files live on the machine that owns the filesystem, and a remote caller
	// must never be able to name a path. An empty value disables the feature, so
	// a node whose operator wrote no personalization injects nothing.
	//
	// The order is the order the files are injected in, so it is preserved rather
	// than sorted.
	PersonalizationFiles []string
}

type cliRunner interface {
	invoke(context.Context, providercli.Request) (providercli.Response, error)
	invokeStream(context.Context, providercli.Request, func(providercli.StreamFrame) error) error
}

// Adapter invokes one configured Provider CLI and owns its independent scheduler.
type Adapter struct {
	config     Config
	runner     cliRunner
	commands   commandexec.Runner
	scheduler  *scheduler
	descriptor providercli.Descriptor
	version    providercli.Version
	capability protocol.CapabilityDescriptor
}

// New validates the Provider descriptor and constructs one Generic CLI Adapter.
func New(ctx context.Context, config Config) (*Adapter, error) {
	if config.AdapterID == "" || config.DisplayName == "" || config.Mapper == nil {
		return nil, errors.New("adapter ID, display name and resource mapper are required")
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	runner, err := newProcessRunner(runnerConfig{
		executable: config.Executable, args: config.Args, environment: config.Environment,
		timeout: config.Timeout, followTimeout: config.FollowTimeout, maxStdinBytes: config.MaxStdinBytes,
		maxStdoutBytes: config.MaxStdoutBytes, maxStderrBytes: config.MaxStderrBytes,
		maxRecords: config.MaxRecords,
	})
	if err != nil {
		return nil, err
	}
	return newWithRunner(ctx, config, runner)
}

// defaultReadLimit bounds concurrent operator reads when a caller does not set
// Config.ReadLimit. It exists so a missing scheduling knob degrades to a working
// Adapter instead of a startup failure.
const defaultReadLimit = 4

// followAdmissionBudget bounds how long a follow waits for a follow slot before it
// is refused. A follow's own context carries no deadline, because the stream must
// stay open for as long as the operator watches, so this budget is the only bound on
// admission.
//
// It is short on purpose. A follow slot is held for the whole life of a stream, so a
// slot that is busy now is usually busy for minutes rather than milliseconds: waiting
// longer would only delay the refusal. Five seconds is long enough to absorb a slot
// released by a stream that is just finishing, and short enough that the operator
// learns the truth while still looking at the screen.
const followAdmissionBudget = 5 * time.Second

func newWithRunner(ctx context.Context, config Config, runner cliRunner) (*Adapter, error) {
	if config.AdapterID == "" || config.DisplayName == "" || config.Mapper == nil || runner == nil {
		return nil, errors.New("adapter ID, display name, resource mapper and runner are required")
	}
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.CommandRunner == nil {
		config.CommandRunner = commandexec.ExecRunner{}
	}
	if config.ReadLimit < 1 {
		// A caller that does not set ReadLimit still gets a working Adapter, so a
		// missing scheduling knob can never stop the Endpoint from starting. The
		// value matches the Endpoint's own read ceiling; a caller that wants a
		// different bound sets it explicitly.
		config.ReadLimit = defaultReadLimit
	}
	if config.MaxDetailBytes < 1 {
		// A zero bound would reject every document, so a caller that configures
		// nothing falls back to the protocol default instead of silently refusing
		// every detail read. The default lives here rather than in New because this
		// is the constructor every path shares, including the test seam.
		config.MaxDetailBytes = protocol.DefaultMaxDetailBytes
	}
	config.TaskMaxBytes = resolveTaskMaxBytes(config.TaskMaxBytes)
	bootstrap, err := newScheduler(config.AdapterLimits, config.ReadLimit)
	if err != nil {
		return nil, fmt.Errorf("bootstrap scheduler: %w", err)
	}
	candidate := &Adapter{config: config, runner: runner, commands: config.CommandRunner, scheduler: bootstrap, version: providercli.Version{Protocol: providercli.ProtocolName, Major: providercli.ProtocolMajor, Minor: providercli.ProtocolMinor}}
	descriptor, err := candidate.describeProvider(ctx)
	if err != nil {
		return nil, err
	}
	version, err := providercli.NegotiateVersion(descriptor.ProtocolRange)
	if err != nil {
		return nil, err
	}
	limits, err := effectiveConcurrency(config.EndpointLimits, config.AdapterLimits, descriptor.Concurrency)
	if err != nil {
		return nil, err
	}
	bounded, err := newScheduler(limits, config.ReadLimit)
	if err != nil {
		return nil, err
	}
	candidate.descriptor = descriptor
	candidate.version = version
	candidate.scheduler = bounded
	candidate.capability = intersectCapabilities(config.Capabilities, descriptor)
	return candidate, nil
}

// resolveTaskMaxBytes turns one configured task bound into the value this Adapter
// enforces.
//
// It is a named function rather than an inline block because the constructor is
// the only production caller but not the only thing that must agree with it: a
// test that re-implemented this rule would certify its own copy instead of the
// behaviour the Endpoint runs. A zero bound means the operator configured
// nothing, so the protocol default applies; a bound above the contract ceiling is
// clamped, because the configuration layer already refuses one and a second path
// must not widen the contract silently.
func resolveTaskMaxBytes(configured int) int {
	if configured < 1 {
		return protocol.DefaultMaxInitialTaskBytes
	}
	if configured > protocol.MaxInitialTaskCeilingBytes {
		return protocol.MaxInitialTaskCeilingBytes
	}
	return configured
}

// Describe returns the effective Cluster capability surface.
func (a *Adapter) Describe(context.Context) (adapter.Descriptor, error) {
	return adapter.Descriptor{
		AdapterID: a.config.AdapterID, ProviderType: a.descriptor.ProviderType,
		DisplayName: a.config.DisplayName, Version: a.descriptor.ProviderVersion,
		Capabilities: a.capability,
	}, nil
}

// Discover maps provider observations into opaque Cluster Session resources.
func (a *Adapter) Discover(ctx context.Context, request adapter.DiscoverRequest) (adapter.DiscoverResult, error) {
	ctx, cancel := boundedContext(ctx, request.TimeoutMS, 0)
	defer cancel()
	response, err := a.call(ctx, classDiscovery, providercli.FunctionDiscover, nil, nil, nil, "", json.RawMessage(`{}`))
	if err != nil {
		return adapter.DiscoverResult{}, err
	}
	if err := responseError(response); err != nil {
		return adapter.DiscoverResult{}, err
	}
	if response.Discovery == nil {
		return adapter.DiscoverResult{}, errors.New("provider discovery response is missing")
	}
	result := adapter.DiscoverResult{Complete: response.Discovery.Complete, CollectionStatus: protocol.CollectionSucceeded, DataKnown: true, LastAttemptAtMS: a.config.Now().UnixMilli()}
	if !response.Discovery.Complete {
		// The provider observed rows but could not complete the cycle, so the
		// result is degraded rather than successful. Reporting it as succeeded
		// would publish an incomplete inventory as complete, and reporting it as
		// failed would discard the rows that were observed.
		result.CollectionStatus = protocol.CollectionPartial
	}
	for _, observation := range response.Discovery.Observations {
		if observation.ResourceKind != protocol.ResourceSession {
			continue
		}
		session, mapErr := a.mapSession(ctx, observation)
		if mapErr != nil {
			return adapter.DiscoverResult{}, mapErr
		}
		result.Sessions = append(result.Sessions, session)
	}
	result.LastSuccessAtMS = result.LastAttemptAtMS
	return result, nil
}

// Inspect revalidates one exact provider-private target.
func (a *Adapter) Inspect(ctx context.Context, request adapter.InspectRequest) (adapter.InspectResult, error) {
	target, err := a.providerTarget(ctx, request.Target, false)
	if err != nil {
		return adapter.InspectResult{}, err
	}
	response, err := a.call(ctx, classRead, providercli.FunctionInspect, target, nil, nil, "", json.RawMessage(`{}`))
	if err != nil {
		return adapter.InspectResult{}, err
	}
	if err := responseError(response); err != nil {
		return adapter.InspectResult{}, err
	}
	if response.Inspection == nil {
		return adapter.InspectResult{}, errors.New("provider inspection response is missing")
	}
	result := adapter.InspectResult{Found: response.Inspection.Found, Live: response.Inspection.Live}
	if response.Inspection.Observation != nil {
		result.ProviderGeneration = response.Inspection.Observation.ProviderGeneration
		result.State = response.Inspection.Observation.State
		// The workspace is provider evidence, so it is read from the same
		// observation the generation came from. An operator command resolves its
		// working directory from this value, and a command that ran in the
		// Endpoint's own directory instead of the session's would be a silent
		// wrong-place execution rather than a visible failure.
		var attributes sessionAttributes
		if len(response.Inspection.Observation.Attributes) > 0 {
			if err := decodeStrictJSON(response.Inspection.Observation.Attributes, &attributes); err != nil {
				return adapter.InspectResult{}, fmt.Errorf("decode inspection attributes: %w", err)
			}
		}
		result.ProviderProjectWorkspace = attributes.ProviderProjectWorkspace
		result.ProviderPwd = attributes.ProviderPwd
	}
	return result, nil
}

// ResolveProviderSessionHandle mints the durable mapping for a provider session
// identifier the Endpoint has not discovered yet. The Provider mints the key,
// because provider-specific spelling must never leave the Provider module; the
// adapter only forwards the handle and records the returned key through the same
// mapper discovery uses, so a later discovery yields the identical resource ID.
// Minting is local bookkeeping and never asks the Provider whether the session
// exists: the operator already named the target, and existence stays the
// Provider's answer when the operation reaches it.
func (a *Adapter) ResolveProviderSessionHandle(ctx context.Context, handle string) (adapter.ResourceMapping, error) {
	if handle == "" {
		return adapter.ResourceMapping{}, errors.New("provider session handle is required")
	}
	payload, err := json.Marshal(map[string]string{"handle": handle})
	if err != nil {
		return adapter.ResourceMapping{}, fmt.Errorf("encode resolve payload: %w", err)
	}
	response, err := a.call(ctx, classRead, providercli.FunctionResolve, nil, nil, nil, "", payload)
	if err != nil {
		return adapter.ResourceMapping{}, err
	}
	if err := responseError(response); err != nil {
		return adapter.ResourceMapping{}, err
	}
	if response.Resolution == nil {
		return adapter.ResourceMapping{}, errors.New("provider resolution response is missing")
	}
	if !protocol.IsResourceKind(response.Resolution.ResourceKind) {
		return adapter.ResourceMapping{}, fmt.Errorf("provider resolved an unknown resource kind %q", response.Resolution.ResourceKind)
	}
	if response.Resolution.ProviderResourceKey == "" {
		return adapter.ResourceMapping{}, errors.New("provider resolved an empty resource key")
	}
	return a.config.Mapper.GetOrCreateResourceID(ctx, a.config.AdapterID, response.Resolution.ResourceKind, response.Resolution.ProviderResourceKey, a.config.Now().UnixMilli())
}

// The Endpoint asks any registered adapter that implements HandleResolver to
// address a provider session handle. This assertion fails the build if the
// method is ever removed, so the capability cannot silently disappear again.
var _ adapter.HandleResolver = (*Adapter)(nil)

// Execute forwards one validated standard operation and returns Provider evidence only.
func (a *Adapter) Execute(ctx context.Context, request adapter.ExecuteRequest) (adapter.ExecuteResult, error) {
	ctx, cancel := boundedContext(ctx, request.Intent.Budget.CLITimeoutMS, request.Intent.ExecuteBeforeAtMS)
	defer cancel()
	intent := request.Intent
	// command.exec is Endpoint-native by contract: the Endpoint owns the
	// allowlist, the working-directory resolution, the confinement decision, the
	// minimal environment, the timeout, the output bounds and the exact-process
	// cleanup. Forwarding it to the provider would move the execution to a
	// process that never saw the allowlist and cannot report the real exit status
	// of the operator's own program, so it returns before any provider call.
	if intent.Operation == protocol.OperationCommandExec {
		return a.executeCommand(ctx, intent)
	}
	target, err := a.executionTarget(ctx, intent)
	if err != nil {
		return projectRefusalResult(intent, err), err
	}
	payload, err := a.executionPayload(ctx, intent)
	if err != nil {
		return projectRefusalResult(intent, err), err
	}
	operationVersion := intent.OperationVersion
	if intent.Operation == protocol.OperationAgentModelSelect {
		// Timing is Endpoint-owned Cluster metadata, and legacy callers may use
		// either shipped version spelling. The Provider receives its unchanged
		// payload under the exact legacy version it advertised.
		operationVersion = a.providerOperationVersion(protocol.OperationAgentModelSelect)
	}
	operation := &providercli.NamedContract{Name: intent.Operation, Version: operationVersion}
	response, invokeErr := a.call(ctx, classMutation, providercli.FunctionExecute, target, operation, nil, intent.CommandID, payload)
	if response.Error != nil {
		result := adapter.ExecuteResult{Receipt: receiptFromProviderError(response.Error, invokeErr)}
		if invokeErr != nil {
			return result, invokeErr
		}
		return result, fmt.Errorf("provider rejected operation: %s", response.Error.Message)
	}
	if invokeErr != nil {
		return adapter.ExecuteResult{}, invokeErr
	}
	if response.Result == nil {
		return adapter.ExecuteResult{}, errors.New("provider operation result is missing")
	}
	return adapter.ExecuteResult{Receipt: receiptFromOperation(*response.Result)}, nil
}

// ReadOutput reads one bounded Provider output snapshot.
//
// The target generation is not required, because a read addresses identity rather
// than liveness: the mapping proves which provider row to read, and the Provider
// refuses an ambiguous or absent row itself. Requiring a generation here made an
// unverified session's output unreadable, which is the session an operator most
// needs to inspect.
func (a *Adapter) ReadOutput(ctx context.Context, request adapter.OutputRequest) (adapter.OutputResult, error) {
	target, err := a.providerTarget(ctx, request.Target, false)
	if err != nil {
		return adapter.OutputResult{}, err
	}
	payload, _ := json.Marshal(struct {
		MaxBytes int `json:"max_bytes"`
		MaxLines int `json:"max_lines"`
	}{request.MaxBytes, request.MaxLines})
	response, err := a.call(ctx, classRead, providercli.FunctionReadOutput, target, nil, nil, "", payload)
	if err != nil {
		return adapter.OutputResult{}, err
	}
	if err := responseError(response); err != nil {
		return adapter.OutputResult{}, outputError(response, err)
	}
	if response.Output == nil {
		return adapter.OutputResult{}, errors.New("provider output response is missing")
	}
	return adapter.OutputResult{Lines: splitOutput(response.Output.Content), Truncated: response.Output.Truncated, ObservedAtMS: response.Output.ObservedAtMS}, nil
}

// FollowOutput streams bounded Provider output records.
func (a *Adapter) FollowOutput(ctx context.Context, request protocol.OutputFollowRequest, emit func(protocol.OutputChunk) error) error {
	if !a.supportsFunction(providercli.FunctionFollowOutput) {
		return adapter.ErrUnsupported
	}
	mapping, err := a.config.Mapper.LookupResourceID(ctx, request.ResourceID)
	if err != nil {
		return err
	}
	if mapping.AdapterID != a.config.AdapterID || mapping.ResourceKind != protocol.ResourceSession {
		return errors.New("output resource is not owned by this adapter")
	}
	target := &providercli.Target{ResourceKind: mapping.ResourceKind, ProviderResourceKey: mapping.ProviderResourceKey, ExpectedGeneration: request.ProviderGeneration, ProviderTarget: request.ProviderTarget}
	payload, _ := json.Marshal(struct {
		MaxBytes int `json:"max_bytes"`
		MaxLines int `json:"max_lines"`
	}{request.MaxBytes, request.MaxLines})
	release, err := a.scheduler.acquireWithinBudget(ctx, classFollow, followAdmissionBudget)
	if err != nil {
		return err
	}
	defer release()
	providerRequest, err := a.request(ctx, providercli.FunctionFollowOutput, target, nil, nil, "", payload)
	if err != nil {
		return err
	}
	return a.runner.invokeStream(ctx, providerRequest, func(frame providercli.StreamFrame) error {
		if frame.Type != providercli.FrameRecord {
			if frame.Type == providercli.FrameEnd && frame.Error != nil {
				// The Provider's own code is preserved instead of being flattened
				// into a message. The Endpoint classifies a stream failure by
				// matching sentinel errors, so a flattened message made every
				// provider-reported condition indistinguishable: a provider that
				// reported `cancelled` was reported to the operator as
				// `provider_error`, which sent the investigation to a provider
				// that had behaved correctly. The code is the only field that
				// carries the classification, so it must survive this boundary.
				return &adapter.StreamError{Code: frame.Error.Code, Message: frame.Error.Message}
			}
			return nil
		}
		var record struct {
			Lines []string `json:"lines"`
		}
		if err := decodeStrictJSON(frame.Record, &record); err != nil {
			return fmt.Errorf("decode output record: %w", err)
		}
		return emit(protocol.OutputChunk{Lines: record.Lines, ObservedAtMS: frame.ObservedAtMS, Truncated: frame.Truncated})
	})
}

// StreamEvents streams bounded Provider event batches.
//
// It requires a verified generation, which is stricter than FollowOutput on
// purpose. A log read addresses a file that outlives its process, so an
// unverified row is still readable. An event stream addresses a live process's
// own channel, so an unverified row has no channel to subscribe to. Returning an
// empty stream instead would present "this process is not running" as "nothing
// happened while I watched", which is the failure direction that hides the real
// cause, so the refusal is explicit.
func (a *Adapter) StreamEvents(ctx context.Context, request protocol.EventsStreamRequest, emit func(protocol.EventsChunk) error) error {
	if !a.supportsFunction(providercli.FunctionFollowEvents) {
		return adapter.ErrUnsupported
	}
	if request.ProviderGeneration == "" {
		return &adapter.StreamError{Code: protocol.EventsGenerationRequired, Message: "events stream requires a verified generation"}
	}
	mapping, err := a.config.Mapper.LookupResourceID(ctx, request.ResourceID)
	if err != nil {
		return err
	}
	if mapping.AdapterID != a.config.AdapterID || mapping.ResourceKind != protocol.ResourceSession {
		return errors.New("events resource is not owned by this adapter")
	}
	target := &providercli.Target{ResourceKind: mapping.ResourceKind, ProviderResourceKey: mapping.ProviderResourceKey, ExpectedGeneration: request.ProviderGeneration, ProviderTarget: request.ProviderTarget}
	payload, err := eventsStreamPayload(request)
	if err != nil {
		return err
	}
	release, err := a.scheduler.acquireWithinBudget(ctx, classFollow, followAdmissionBudget)
	if err != nil {
		return err
	}
	defer release()
	providerRequest, err := a.request(ctx, providercli.FunctionFollowEvents, target, nil, nil, "", payload)
	if err != nil {
		return err
	}
	return a.runner.invokeStream(ctx, providerRequest, func(frame providercli.StreamFrame) error {
		if frame.Type != providercli.FrameRecord {
			if frame.Type == providercli.FrameEnd && frame.Error != nil {
				// The Provider's own code is preserved rather than flattened, for
				// the same reason FollowOutput preserves it: the Endpoint
				// classifies a stream failure by matching sentinel errors, so a
				// flattened message makes every provider-reported condition
				// indistinguishable.
				return &adapter.StreamError{Code: frame.Error.Code, Message: frame.Error.Message}
			}
			return nil
		}
		var record struct {
			Events []struct {
				EventType string `json:"event_type"`
				Payload   string `json:"payload"`
			} `json:"events"`
		}
		if err := decodeStrictJSON(frame.Record, &record); err != nil {
			return fmt.Errorf("decode events record: %w", err)
		}
		chunk := protocol.EventsChunk{ObservedAtMS: frame.ObservedAtMS, Truncated: frame.Truncated}
		for _, event := range record.Events {
			chunk.Events = append(chunk.Events, protocol.Event{
				EventType:    event.EventType,
				ObservedAtMS: frame.ObservedAtMS,
				Payload:      event.Payload,
				Truncated:    frame.Truncated,
			})
		}
		return emit(chunk)
	})
}

// eventsStreamPayload encodes the Provider request body for one events stream.
//
// The payload carries the filters and the quiet flag verbatim, because both are
// Provider-side decisions. The cluster does not translate Quiet into a list of
// event types: which types the Provider omits is Provider detail, and a cluster
// that spelled them would have to change whenever the Provider added one.
//
// A positive MaxEvents and Follow together are refused here rather than resolved,
// because one option says "stop after N" and the other says "never stop", and a
// caller who passed both expected neither.
//
// The refusal is a StreamError carrying the Provider's own code for this condition
// rather than a plain error. The Endpoint classifies a stream failure by matching
// sentinel errors and Provider codes, so a plain error falls through to its
// provider_error default and tells the operator the Provider failed when the
// request was the thing that was wrong. The Provider returns invalid_request for
// exactly this pair, so the adapter reports the same code one layer earlier and the
// Endpoint's existing invalid_request branch becomes reachable from a local refusal.
func eventsStreamPayload(request protocol.EventsStreamRequest) (json.RawMessage, error) {
	if request.Follow && request.MaxEvents > 0 {
		return nil, &adapter.StreamError{Code: "invalid_request", Message: "max_events and follow are mutually exclusive"}
	}
	return json.Marshal(struct {
		MaxEvents         int      `json:"max_events"`
		MaxBytes          int      `json:"max_bytes"`
		EventTypes        []string `json:"event_types,omitempty"`
		ExcludeEventTypes []string `json:"exclude_event_types,omitempty"`
		Quiet             bool     `json:"quiet,omitempty"`
		Follow            bool     `json:"follow,omitempty"`
	}{request.MaxEvents, request.MaxBytes, request.EventTypes, request.ExcludeEventTypes, request.Quiet, request.Follow})
}

// LaunchProfile reads and maps this Adapter instance's provider-private launch profile.
func (a *Adapter) LaunchProfile(ctx context.Context) (protocol.LaunchHandler, error) {
	result, err := a.launchOptions(ctx)
	if err != nil {
		return protocol.LaunchHandler{}, err
	}
	mapping, err := a.config.Mapper.GetOrCreateResourceID(ctx, a.config.AdapterID, protocol.ResourceLaunchProfile, result.Profile.ProviderResourceKey, a.config.Now().UnixMilli())
	if err != nil {
		return protocol.LaunchHandler{}, err
	}
	return protocol.LaunchHandler{AdapterID: a.config.AdapterID, LaunchProfileID: mapping.ResourceID, DisplayName: result.Profile.DisplayName, Revision: result.Profile.Revision}, nil
}

// ProjectCatalog maps provider-private project keys to opaque Cluster project IDs.
func (a *Adapter) ProjectCatalog(ctx context.Context, _ protocol.ProjectCatalogQuery) (protocol.ProjectCatalog, error) {
	payload, err := json.Marshal(providercli.ProjectCatalogPayload{})
	if err != nil {
		return protocol.ProjectCatalog{}, fmt.Errorf("encode project catalog payload: %w", err)
	}
	value, err := a.typedQuery(ctx, providercli.QueryProjectCatalog, nil, payload)
	if err != nil {
		return protocol.ProjectCatalog{}, err
	}
	providerResult := value.(providercli.ProjectCatalogResult)
	result := protocol.ProjectCatalog{Projects: make([]protocol.Project, 0, len(providerResult.Projects)), ObservedAtMS: providerResult.ObservedAtMS, Truncated: providerResult.Truncated}
	for _, project := range providerResult.Projects {
		mapping, mapErr := a.config.Mapper.GetOrCreateResourceID(ctx, a.config.AdapterID, protocol.ResourceProject, project.ProviderResourceKey, providerResult.ObservedAtMS)
		if mapErr != nil {
			return protocol.ProjectCatalog{}, mapErr
		}
		result.Projects = append(result.Projects, protocol.Project{ProjectID: mapping.ResourceID, Name: project.Name, Path: project.Path})
	}
	return result, nil
}

// History maps provider-private session keys to opaque Cluster resource IDs.
func (a *Adapter) History(ctx context.Context, query protocol.HistoryQuery) (protocol.HistoryResult, error) {
	payload, _ := json.Marshal(providercli.HistoryMessagesPayload{Limit: query.Limit})
	value, err := a.typedQuery(ctx, providercli.QueryHistoryMessages, nil, payload)
	if err != nil {
		return protocol.HistoryResult{}, err
	}
	providerResult := value.(providercli.HistoryMessagesResult)
	result := protocol.HistoryResult{Rows: make([]protocol.HistoryRow, 0, len(providerResult.Rows)), ObservedAtMS: providerResult.ObservedAtMS, Truncated: providerResult.Truncated}
	for _, row := range providerResult.Rows {
		mapping, mapErr := a.config.Mapper.GetOrCreateResourceID(ctx, a.config.AdapterID, protocol.ResourceSession, row.ProviderResourceKey, providerResult.ObservedAtMS)
		if mapErr != nil {
			return protocol.HistoryResult{}, mapErr
		}
		result.Rows = append(result.Rows, protocol.HistoryRow{ProviderSessionID: row.ProviderSessionID, ResourceID: mapping.ResourceID, ProviderDisplayName: row.ProviderDisplayName, ProviderProjectWorkspace: row.ProviderProjectWorkspace, Task: row.Task, ProviderStatus: row.ProviderStatus, CreatedAtMS: row.CreatedAtMS, ModifiedAtMS: row.ModifiedAtMS, ProviderNo: row.ProviderNo, Resumable: row.Resumable, ResumeBlockedReason: row.ResumeBlockedReason})
	}
	return result, nil
}

// ModelCatalog maps provider-private profile keys to opaque Cluster profile IDs.
//
// The provider identity the caller supplied travels into the payload, so the
// provider addresses the exact session instead of reverse-resolving the opaque
// mapping key. Both fields are optional: a caller with no inventory row omits them
// and the provider resolves the target itself.
func (a *Adapter) ModelCatalog(ctx context.Context, query protocol.ModelCatalogQuery) (protocol.ModelCatalog, error) {
	target, err := a.providerTarget(ctx, query.Target, false)
	if err != nil {
		return protocol.ModelCatalog{}, err
	}
	payload, err := json.Marshal(providercli.ModelCatalogPayload{})
	if err != nil {
		return protocol.ModelCatalog{}, fmt.Errorf("encode model catalog payload: %w", err)
	}
	value, err := a.typedQuery(ctx, providercli.QueryModelCatalog, target, payload)
	if err != nil {
		return protocol.ModelCatalog{}, err
	}
	providerResult := value.(providercli.ModelCatalogResult)
	result := protocol.ModelCatalog{Profiles: make([]protocol.ModelProfile, 0, len(providerResult.Profiles)), ObservedAtMS: providerResult.ObservedAtMS, Truncated: providerResult.Truncated}
	for _, profile := range providerResult.Profiles {
		mapping, mapErr := a.config.Mapper.GetOrCreateResourceID(ctx, a.config.AdapterID, protocol.ResourceModelProfile, profile.ProviderResourceKey, providerResult.ObservedAtMS)
		if mapErr != nil {
			return protocol.ModelCatalog{}, mapErr
		}
		result.Profiles = append(result.Profiles, protocol.ModelProfile{ModelProfileID: mapping.ResourceID, ProviderDisplayName: profile.ProviderDisplayName, CurrentState: profile.CurrentState, Available: profile.Available, UnavailableReason: profile.UnavailableReason})
		if profile.ProviderResourceKey == providerResult.CurrentProviderResourceKey {
			result.CurrentProfileID = mapping.ResourceID
		}
	}
	return result, nil
}

// ModelRegistry maps provider-private registry keys to opaque Cluster profile IDs.
//
// The read takes no target, because a registry describes the machine rather than one
// session. It therefore never resolves a provider target: there is no session to
// address, and inventing one would make the answer depend on whichever session
// happened to be chosen.
//
// The current selection is resolved by comparing the provider's own identifier, not
// the provider resource key. The two are different values: the key is the Cluster's
// addressing identity, while the identifier is what the provider stores in its own
// selection. Comparing keys would work only while the two happen to be spelled the
// same, which is exactly the kind of coincidence that fails silently later.
func (a *Adapter) ModelRegistry(ctx context.Context, query protocol.ModelRegistryQuery) (protocol.ModelRegistry, error) {
	payload, err := json.Marshal(providercli.ModelRegistryPayload{})
	if err != nil {
		return protocol.ModelRegistry{}, fmt.Errorf("encode model registry payload: %w", err)
	}
	value, err := a.typedQuery(ctx, providercli.QueryModelRegistry, nil, payload)
	if err != nil {
		return protocol.ModelRegistry{}, err
	}
	providerResult := value.(providercli.ModelRegistryResult)
	result := protocol.ModelRegistry{
		Entries:          make([]protocol.ModelRegistryEntry, 0, len(providerResult.Entries)),
		CurrentSource:    providerResult.CurrentSource,
		ObservedAtMS:     providerResult.ObservedAtMS,
		Truncated:        providerResult.Truncated,
		ProjectOverrides: make([]protocol.ModelProjectOverride, 0, len(providerResult.ProjectOverrides)),
	}
	// The identifier-to-Cluster-ID map is built while the entries are mapped, so an
	// override or a selection that names an entry the registry does not contain is
	// reported as unresolved instead of being given an identifier nobody minted.
	byProviderID := make(map[string]string, len(providerResult.Entries))
	for _, entry := range providerResult.Entries {
		mapping, mapErr := a.config.Mapper.GetOrCreateResourceID(ctx, a.config.AdapterID, protocol.ResourceModelProfile, entry.ProviderResourceKey, providerResult.ObservedAtMS)
		if mapErr != nil {
			return protocol.ModelRegistry{}, mapErr
		}
		result.Entries = append(result.Entries, protocol.ModelRegistryEntry{
			ModelProfileID:      mapping.ResourceID,
			ProviderDisplayName: entry.DisplayName,
			Available:           entry.Available,
			UnavailableReason:   entry.UnavailableReason,
		})
		byProviderID[entry.ProviderID] = mapping.ResourceID
	}
	result.CurrentProfileID = byProviderID[providerResult.CurrentProviderID]
	for _, override := range providerResult.ProjectOverrides {
		result.ProjectOverrides = append(result.ProjectOverrides, protocol.ModelProjectOverride{
			ProjectWorkspace: override.ProjectWorkspace,
			ModelProfileID:   byProviderID[override.ProviderID],
		})
	}
	if err := protocol.ValidateModelRegistry(result); err != nil {
		return protocol.ModelRegistry{}, err
	}
	return result, nil
}

// Messages converts one typed provider conversation result without creating a new Cluster identity.
func (a *Adapter) Messages(ctx context.Context, query protocol.MessagesQuery) (protocol.MessagesResult, error) {
	target := &providercli.Target{ResourceKind: protocol.ResourceSession, ProviderResourceKey: query.ProviderSessionID}
	payload, _ := json.Marshal(providercli.SessionMessagesPayload{MaxChars: query.MaxChars, MaxTokens: query.MaxTokens})
	value, err := a.typedQuery(ctx, providercli.QuerySessionMessages, target, payload)
	if err != nil {
		// A provider that does not know the session is reported as a missing
		// session, not as a provider failure. The distinction is the whole point
		// of the read: "this session recorded nothing" and "this session does not
		// exist" send the operator to different places, and the Server maps the
		// two to different HTTP statuses.
		var coded interface{ ErrorCode() string }
		if errors.As(err, &coded) && coded.ErrorCode() == providerSessionNotFoundCode {
			return protocol.MessagesResult{ErrorCode: protocol.MessagesSessionNotFound, ProviderSessionID: query.ProviderSessionID}, err
		}
		return protocol.MessagesResult{}, err
	}
	providerResult := value.(providercli.SessionMessagesResult)
	result := protocol.MessagesResult{ProviderSessionID: providerResult.ProviderSessionID, Messages: make([]protocol.Message, 0, len(providerResult.Messages)), MessageCount: providerResult.MessageCount, ObservedAtMS: providerResult.ObservedAtMS, Truncated: providerResult.Truncated}
	for _, message := range providerResult.Messages {
		result.Messages = append(result.Messages, protocol.Message{Role: message.Role, Content: message.Content, CreatedAtMS: message.CreatedAtMS, WordCount: message.WordCount, TokenCount: message.TokenCount})
	}
	return result, nil
}

// Metrics reads one session's current message counts.
//
// The counts are a live observation, so a provider that does not know the session
// is reported as a missing session rather than as a provider failure. The two send
// an operator to different places: one means the session is gone, the other means
// the provider call broke.
//
// The provider's own layer names are mapped onto the cluster's two positions here
// and nowhere else. The cluster contract names the roles in the conversation, so a
// second provider maps its own vocabulary onto the same two fields.
func (a *Adapter) Metrics(ctx context.Context, query protocol.SessionMetricsQuery) (protocol.SessionMetrics, error) {
	target := &providercli.Target{ResourceKind: protocol.ResourceSession, ProviderResourceKey: query.ProviderSessionID}
	payload, _ := json.Marshal(providercli.SessionMetricsPayload{})
	value, err := a.typedQuery(ctx, providercli.QuerySessionMetrics, target, payload)
	if err != nil {
		var coded interface{ ErrorCode() string }
		if errors.As(err, &coded) && coded.ErrorCode() == providerSessionNotFoundCode {
			return protocol.SessionMetrics{ErrorCode: protocol.MetricsSessionNotFound, ProviderSessionID: query.ProviderSessionID}, err
		}
		return protocol.SessionMetrics{}, err
	}
	providerResult := value.(providercli.SessionMetricsResult)
	return protocol.SessionMetrics{
		ProviderSessionID: providerResult.ProviderSessionID,
		Messages: protocol.MessageCounts{
			Inbound:  providerResult.Messages.Inbound,
			Outbound: providerResult.Messages.Outbound,
		},
		ObservedAtMS: providerResult.ObservedAtMS,
	}, nil
}

// MetricsBatch reads the current message counts of a bounded set of sessions in
// one provider call.
//
// The set is the unit of the read, because reaching a provider costs a fixed
// amount that does not depend on how many sessions are asked about. A per-session
// read therefore pays that cost once per session, while this call pays it once for
// the whole set.
//
// A member the provider could not measure is omitted from the result rather than
// reported with zero counts. The Endpoint renders an omitted member as unmeasured,
// which is the honest answer: a zero is a measured zero, and a session whose
// process is gone has no current context to measure.
//
// The provider's own layer names are mapped onto the cluster's two positions here
// and nowhere else, exactly as the single-session read does. Both reads share this
// mapping so the two wire contracts cannot report different numbers for one
// session.
func (a *Adapter) MetricsBatch(ctx context.Context, query protocol.SessionMetricsBatchQuery) (protocol.SessionMetricsBatch, error) {
	payload, err := json.Marshal(providercli.SessionMetricsBatchPayload{ProviderSessionIDs: query.ProviderSessionIDs})
	if err != nil {
		return protocol.SessionMetricsBatch{}, fmt.Errorf("encode session.metrics.batch payload: %w", err)
	}
	value, err := a.typedQuery(ctx, providercli.QuerySessionMetricsBatch, nil, payload)
	if err != nil {
		return protocol.SessionMetricsBatch{}, err
	}
	providerResult := value.(providercli.SessionMetricsBatchResult)
	result := protocol.SessionMetricsBatch{
		Results:      make([]protocol.SessionMetrics, 0, len(providerResult.Results)),
		ObservedAtMS: providerResult.ObservedAtMS,
	}
	for _, member := range providerResult.Results {
		result.Results = append(result.Results, protocol.SessionMetrics{
			ProviderSessionID: member.ProviderSessionID,
			Messages: protocol.MessageCounts{
				Inbound:  member.Messages.Inbound,
				Outbound: member.Messages.Outbound,
			},
			ObservedAtMS: member.ObservedAtMS,
		})
	}
	return result, nil
}

// The Endpoint asks any registered adapter that implements MetricsBatchHandler to
// answer a set read. This assertion fails the build if the method is ever removed,
// so the capability cannot silently disappear again.
var _ adapter.MetricsBatchHandler = (*Adapter)(nil)

// Detail reads one session's provider metadata and runtime document.
//
// Both documents are forwarded verbatim. The cluster does not model a provider's
// session record, so translating it here would make this adapter the place where
// every provider field has to be declared, and a provider that added a field would
// need an adapter change to expose it.
//
// The runtime document is left as the provider reported it, byte for byte. An
// empty value is the honest answer when the provider observed nothing: the surface
// says it was not reported, and a placeholder would claim an observation nobody
// made. A non-empty value is forwarded unchanged, because re-encoding it from the
// fields this adapter models would silently drop every field it does not name.
func (a *Adapter) Detail(ctx context.Context, query protocol.SessionDetailQuery) (protocol.SessionDetail, error) {
	target := &providercli.Target{ResourceKind: protocol.ResourceSession, ProviderResourceKey: query.ProviderSessionID, ProviderTarget: query.ProviderTarget}
	payload, _ := json.Marshal(providercli.SessionDetailPayload{})
	value, err := a.typedQuery(ctx, providercli.QuerySessionDetail, target, payload)
	if err != nil {
		var coded interface{ ErrorCode() string }
		if errors.As(err, &coded) && coded.ErrorCode() == providerSessionNotFoundCode {
			return protocol.SessionDetail{ErrorCode: protocol.DetailSessionNotFound, ProviderSessionID: query.ProviderSessionID}, err
		}
		return protocol.SessionDetail{}, err
	}
	providerResult := value.(providercli.SessionDetailResult)
	return protocol.SessionDetail{
		ProviderSessionID: providerResult.ProviderSessionID,
		ProviderMetadata:  providerResult.ProviderMetadata,
		ProviderRuntime:   providerResult.ProviderRuntime,
		ObservedAtMS:      providerResult.ObservedAtMS,
	}, nil
}

func (a *Adapter) launchOptions(ctx context.Context) (providercli.LaunchOptionsResult, error) {
	payload, _ := json.Marshal(providercli.LaunchOptionsPayload{})
	value, err := a.typedQuery(ctx, providercli.QueryLaunchOptions, nil, payload)
	if err != nil {
		return providercli.LaunchOptionsResult{}, err
	}
	return value.(providercli.LaunchOptionsResult), nil
}

func (a *Adapter) typedQuery(ctx context.Context, name string, target *providercli.Target, payload json.RawMessage) (any, error) {
	query := providercli.NamedContract{Name: name, Version: "v1"}
	if !a.supportsQuery(query) {
		return nil, adapter.ErrUnsupported
	}
	if _, err := providercli.DecodeQueryPayload(query, target, payload); err != nil {
		return nil, fmt.Errorf("validate provider query request: %w", err)
	}
	response, err := a.call(ctx, classRead, providercli.FunctionQuery, target, nil, &query, "", payload)
	if err != nil {
		return nil, err
	}
	if err := responseError(response); err != nil {
		return nil, err
	}
	value, err := providercli.DecodeQueryResult(query, response.QueryResult, a.config.MaxDetailBytes)
	if err != nil {
		return nil, fmt.Errorf("decode provider query result: %w", err)
	}
	return value, nil
}

func (a *Adapter) supportsQuery(query providercli.NamedContract) bool {
	for _, candidate := range a.descriptor.Queries {
		// Compare the identity fields rather than the whole struct: a contract
		// also carries optional capability metadata, and a provider that
		// declared any of it would stop matching a query it does serve.
		if candidate.Name == query.Name && candidate.Version == query.Version {
			return true
		}
	}
	return false
}

// QueryCommand reconciles one prior Provider invocation when supported.
func (a *Adapter) QueryCommand(ctx context.Context, query adapter.CommandQuery) (adapter.CommandResult, error) {
	response, err := a.call(ctx, classMutation, providercli.FunctionQueryCommand, nil, nil, nil, query.ProviderRequestRef, json.RawMessage(`{}`))
	if err != nil {
		return adapter.CommandResult{}, err
	}
	if response.Error != nil {
		return adapter.CommandResult{Receipt: receiptFromProviderError(response.Error, err)}, fmt.Errorf("provider command query failed: %s", response.Error.Message)
	}
	if response.Result == nil {
		return adapter.CommandResult{}, errors.New("provider command result is missing")
	}
	return adapter.CommandResult{Receipt: receiptFromOperation(*response.Result)}, nil
}

// Close releases no long-lived process; each invocation owns and reaps its child.
func (a *Adapter) Close() error { return nil }

func (a *Adapter) describeProvider(ctx context.Context) (providercli.Descriptor, error) {
	response, err := a.call(ctx, classRead, providercli.FunctionDescribe, nil, nil, nil, "", json.RawMessage(`{}`))
	if err != nil {
		return providercli.Descriptor{}, err
	}
	if err := responseError(response); err != nil {
		return providercli.Descriptor{}, err
	}
	if response.Descriptor == nil {
		return providercli.Descriptor{}, errors.New("provider descriptor is missing")
	}
	return *response.Descriptor, nil
}

func (a *Adapter) call(ctx context.Context, class invocationClass, function string, target *providercli.Target, operation, query *providercli.NamedContract, invocationID string, payload json.RawMessage) (providercli.Response, error) {
	if function != providercli.FunctionDescribe && !a.supportsFunction(function) {
		return providercli.Response{}, adapter.ErrUnsupported
	}
	// Capacity is waited for inside the caller's budget rather than refused on the
	// first collision. Each class owns its own slots, so a read never waits for the
	// Endpoint's periodic collection: they are different classes and therefore
	// different channels.
	release, err := a.scheduler.acquireWithin(ctx, class)
	if err != nil {
		return providercli.Response{}, err
	}
	defer release()
	request, err := a.request(ctx, function, target, operation, query, invocationID, payload)
	if err != nil {
		return providercli.Response{}, err
	}
	return a.runner.invoke(ctx, request)
}

func (a *Adapter) supportsFunction(function string) bool {
	for _, candidate := range a.descriptor.Functions {
		if candidate == function {
			return true
		}
	}
	return false
}

func (a *Adapter) request(ctx context.Context, function string, target *providercli.Target, operation, query *providercli.NamedContract, invocationID string, payload json.RawMessage) (providercli.Request, error) {
	requestID, err := randomID()
	if err != nil {
		return providercli.Request{}, err
	}
	deadline := a.config.Now().Add(a.budgetFor(function))
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	return providercli.Request{
		Version: a.version, RequestID: requestID, Function: function, AdapterID: a.config.AdapterID,
		InvocationID: invocationID, DeadlineAtMS: deadline.UnixMilli(),
		Budget: providercli.Budget{MaxStdoutBytes: a.config.MaxStdoutBytes, MaxStderrBytes: a.config.MaxStderrBytes, MaxRecords: a.config.MaxRecords},
		Target: target, Operation: operation, Query: query, Payload: payload,
	}, nil
}

// budgetFor returns the wall-clock budget for one Provider function.
//
// A follow is a live tail whose lifetime is decided by the operator, so it is
// bounded by FollowTimeout rather than by the one-shot Timeout. Sharing Timeout
// ended every follow at the configured call timeout and reported it as
// `cancelled`, which read as "someone stopped it" while nobody had. Every other
// function keeps the one-shot budget, because a command or a read must not be
// allowed to occupy a slot for as long as an operator happens to watch a tail.
func (a *Adapter) budgetFor(function string) time.Duration {
	if (function == providercli.FunctionFollowOutput || function == providercli.FunctionFollowEvents) && a.config.FollowTimeout > 0 {
		return a.config.FollowTimeout
	}
	return a.config.Timeout
}

// providerOperationVersion returns the exact version spelling advertised by the
// Provider. The adapter preserves it because shipped Providers use both "1" and
// "v1" for the same legacy model-selection contract.
func (a *Adapter) providerOperationVersion(name string) string {
	for _, operation := range a.descriptor.Operations {
		if operation.Name == name {
			return operation.Version
		}
	}
	return protocol.ModelSelectPayloadVersion
}

func (a *Adapter) executionPayload(ctx context.Context, intent protocol.ImmutableIntent) (json.RawMessage, error) {
	switch intent.Operation {
	case protocol.OperationAgentStart:
		return agentStartExecutionPayload(intent, a.config.TaskMaxBytes)
	case protocol.OperationProjectAdd:
		// The folder is confined to the Endpoint-local project root before the
		// Provider is started, and the payload is re-encoded with the resolved
		// path so the Provider registers the location this Endpoint approved.
		return a.projectAddExecutionPayload(intent)
	case protocol.OperationAgentModelSelect:
		selection, err := protocol.ValidateModelSelectPayloadVersion(intent.Payload, intent.OperationVersion, a.config.Now().UnixMilli())
		if err != nil {
			return nil, err
		}
		providerKey, err := a.modelProfileProviderKey(ctx, selection.ModelProfileID)
		if err != nil {
			return nil, err
		}
		return providercli.MarshalModelSelectPayload(providercli.ModelSelectPayload{ProviderResourceKey: providerKey})
	case protocol.OperationAgentModelSet:
		selection, err := protocol.ValidateModelSetPayload(intent.Payload)
		if err != nil {
			return nil, err
		}
		providerKey, err := a.modelProfileProviderKey(ctx, selection.ModelProfileID)
		if err != nil {
			return nil, err
		}
		return providercli.MarshalModelSetPayload(providercli.ModelSetPayload{ProviderResourceKey: providerKey})
	default:
		return intent.Payload, nil
	}
}

// modelProfileProviderKey resolves one opaque Cluster model profile into the
// provider-private key owned by this Adapter. Both model selection surfaces use the
// same resolution because the difference between selecting a live session profile
// and setting the launch default is the operation, not the identity being selected.
func (a *Adapter) modelProfileProviderKey(ctx context.Context, modelProfileID string) (string, error) {
	mapping, err := a.config.Mapper.LookupResourceID(ctx, modelProfileID)
	if err != nil {
		return "", fmt.Errorf("resolve model profile: %w", err)
	}
	if mapping.AdapterID != a.config.AdapterID {
		return "", errors.New("model profile is not owned by this adapter")
	}
	if mapping.ResourceKind != protocol.ResourceModelProfile {
		return "", errors.New("model profile mapping has the wrong resource kind")
	}
	return mapping.ProviderResourceKey, nil
}

func agentStartExecutionPayload(intent protocol.ImmutableIntent, taskMaxBytes int) (json.RawMessage, error) {
	if !utf8.Valid(intent.Payload) {
		return nil, errors.New("Cluster agent.start payload must be valid UTF-8")
	}
	var source struct {
		Task json.RawMessage `json:"task"`
	}
	decoder := json.NewDecoder(bytes.NewReader(intent.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&source); err != nil {
		return nil, fmt.Errorf("decode Cluster agent.start payload: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("Cluster agent.start payload contains an extra JSON document")
		}
		return nil, fmt.Errorf("decode Cluster agent.start payload trailer: %w", err)
	}
	var task string
	if len(source.Task) > 0 {
		if bytes.Equal(bytes.TrimSpace(source.Task), []byte("null")) {
			return nil, errors.New("Cluster agent.start task must not be null")
		}
		if err := json.Unmarshal(source.Task, &task); err != nil {
			return nil, fmt.Errorf("decode Cluster agent.start task: %w", err)
		}
		if task == "" {
			return nil, errors.New("Cluster agent.start task must not be empty")
		}
	}
	return providercli.MarshalAgentStartPayloadWithLimit(providercli.AgentStartPayload{Folder: intent.Folder, Task: task}, taskMaxBytes)
}

func (a *Adapter) executionTarget(ctx context.Context, intent protocol.ImmutableIntent) (*providercli.Target, error) {
	if intent.Target != nil {
		target := *intent.Target
		// project.remove addresses a registry entry, and the exact folder travels
		// in the opaque provider_target slot. The slot is confined to the
		// Endpoint-local project root and rewritten to the resolved path here, so
		// the Provider receives the path this Endpoint approved rather than the
		// text the caller typed.
		if intent.Operation == protocol.OperationProjectRemove {
			rewritten, err := a.resolveProjectRemoveTarget(target)
			if err != nil {
				return nil, err
			}
			target = rewritten
		}
		return a.providerTarget(ctx, target, providercli.OperationNeedsLiveGeneration(intent.Operation))
	}
	// project.add and agent.model.set are the two standard target-less
	// mutations. The former creates a resource that does not exist yet; the latter
	// changes the Endpoint-wide launch declaration. Both are named exceptions
	// rather than a relaxation, so every other missing target remains a defect.
	if intent.Operation == protocol.OperationProjectAdd || intent.Operation == protocol.OperationAgentModelSet {
		return nil, nil
	}
	if intent.Operation != protocol.OperationAgentStart || intent.LaunchProfileID == "" || intent.ProfileRevision == "" {
		return nil, errors.New("operation requires a target or launch profile")
	}
	mapping, err := a.config.Mapper.LookupResourceID(ctx, intent.LaunchProfileID)
	if err != nil {
		return nil, err
	}
	if mapping.AdapterID != a.config.AdapterID || mapping.ResourceKind != protocol.ResourceLaunchProfile {
		return nil, errors.New("launch profile is not owned by this adapter")
	}
	return &providercli.Target{ResourceKind: mapping.ResourceKind, ProviderResourceKey: mapping.ProviderResourceKey, ExpectedGeneration: intent.ProfileRevision}, nil
}

func (a *Adapter) providerTarget(ctx context.Context, target protocol.CommandTarget, requireGeneration bool) (*providercli.Target, error) {
	mapping, err := a.config.Mapper.LookupResourceID(ctx, target.ResourceID)
	if err != nil {
		return nil, err
	}
	if mapping.AdapterID != a.config.AdapterID || mapping.ResourceKind != target.Kind {
		return nil, errors.New("target resource is not owned by this adapter")
	}
	if requireGeneration && target.ProviderGeneration == "" {
		return nil, errors.New("target generation is required")
	}
	return &providercli.Target{ResourceKind: mapping.ResourceKind, ProviderResourceKey: mapping.ProviderResourceKey, ExpectedGeneration: target.ProviderGeneration, ProviderTarget: target.ProviderTarget}, nil
}

func (a *Adapter) mapSession(ctx context.Context, observation providercli.ProviderObservation) (protocol.Session, error) {
	mapping, err := a.config.Mapper.GetOrCreateResourceID(ctx, a.config.AdapterID, protocol.ResourceSession, observation.ProviderResourceKey, observation.ObservedAtMS)
	if err != nil {
		return protocol.Session{}, err
	}
	var attributes sessionAttributes
	if len(observation.Attributes) > 0 {
		if err := decodeStrictJSON(observation.Attributes, &attributes); err != nil {
			return protocol.Session{}, fmt.Errorf("decode session attributes: %w", err)
		}
	}
	return protocol.Session{
		ClusterSessionID: mapping.ResourceID, ProviderSessionID: attributes.ProviderSessionID,
		ProviderPID: attributes.ProviderPID, ProviderTarget: observation.ProviderTarget,
		ProviderDisplayName:      attributes.ProviderDisplayName,
		ProviderSessionQualifier: attributes.ProviderSessionQualifier,
		ProviderProjectWorkspace: attributes.ProviderProjectWorkspace,
		ProviderAgentID:          attributes.ProviderAgentID, ProviderGeneration: observation.ProviderGeneration,
		AdapterID: a.config.AdapterID, State: observation.State, StateReason: observation.StateReason,
		ObservedAtMS: observation.ObservedAtMS, Drive: attributes.Drive,
		Messages: attributes.Messages, LLMActivity: attributes.LLMActivity,
		ModelName: attributes.ModelName, CurrentTurnMS: attributes.CurrentTurnMS,
	}, nil
}

type sessionAttributes struct {
	ProviderSessionID        string                 `json:"provider_session_id,omitempty"`
	ProviderPID              int64                  `json:"provider_pid,omitempty"`
	ProviderDisplayName      string                 `json:"provider_display_name,omitempty"`
	ProviderSessionQualifier string                 `json:"provider_session_qualifier,omitempty"`
	ProviderProjectWorkspace string                 `json:"provider_project_workspace,omitempty"`
	ProviderPwd              string                 `json:"provider_pwd,omitempty"`
	ProviderAgentID          string                 `json:"provider_agent_id,omitempty"`
	Drive                    *protocol.DriveSummary `json:"drive,omitempty"`
	// Messages carries the message counts the provider reported in the same
	// discovery document. It is absent when the row could not be measured, and an
	// absent value must stay absent: rendering it as zero would state a
	// measurement nobody made.
	Messages *protocol.MessageCounts `json:"messages,omitempty"`
	// LLMActivity carries the LLM request activity the provider reported in the
	// same discovery document. It is absent when the provider could not measure
	// the session, and an absent value must stay absent: rendering it as zero
	// would state a measurement nobody made.
	LLMActivity *protocol.LLMActivity `json:"llm_activity,omitempty"`
	// ModelName carries the model name the Provider resolved for this session,
	// preferring the runtime observation over the metafile record. It is a
	// provider-neutral bounded string; the Cluster stores and forwards it without
	// interpreting the name, because which model is in use is the Provider's fact.
	ModelName string `json:"model_name,omitempty"`
	// CurrentTurnMS carries the current turn runtime the Provider reported for
	// this session, in milliseconds. It is absent when no turn is open or the
	// Provider could not measure it, and an absent value must stay absent:
	// rendering it as zero would state a turn that just started.
	CurrentTurnMS *int64 `json:"current_turn_ms,omitempty"`
}

// providerContractKind names one of the four contract lists a Provider CLI
// advertises. A Cluster capability is served by exactly one of them.
type providerContractKind int

const (
	// contractOperation is a standard mutating operation. The Provider names it
	// with the Cluster capability name, so no translation is needed.
	contractOperation providerContractKind = iota
	// contractControlAction is one provider-specific ctl.<action>. It also
	// carries the Cluster capability name.
	contractControlAction
	// contractFunction is a fixed Provider CLI function such as read_output. A
	// function carries no version, so only its name is matched.
	contractFunction
	// contractQuery is one registered read-only query such as model.catalog. A
	// query is versioned, so both name and version are matched.
	contractQuery
)

// capabilityProviderContract maps one Cluster capability onto the Provider CLI
// contract that implements it, for the capabilities whose contract is not an
// operation.
//
// The Provider advertises four separate contract lists, and a Cluster capability
// is served by exactly one of them. Operations and control actions carry the
// capability name directly, so they need no entry here. A read surface is
// different: the Cluster names the capability after what the operator asks for
// ("output.follow"), while the Provider names the function after what it does
// ("follow_output"). Comparing those two vocabularies directly matched nothing,
// so every configured read capability was dropped and the Endpoint advertised no
// output surface at all. A follow request was then refused as unsupported before
// the adapter was ever consulted, which reads as "this provider cannot stream"
// even when it can.
//
// The table lives in the adapter rather than in the protocol because translating
// a Cluster capability onto a Provider contract is exactly the adapter's job. The
// Cluster vocabulary stays closed and provider-neutral; only this file knows that
// one Cluster read is reached through a Provider function.
var capabilityProviderContract = map[string]struct {
	kind providerContractKind
	name string
}{
	protocol.OperationOutputRead:         {kind: contractFunction, name: providercli.FunctionReadOutput},
	protocol.OperationOutputFollow:       {kind: contractFunction, name: providercli.FunctionFollowOutput},
	protocol.OperationEventsStream:       {kind: contractFunction, name: providercli.FunctionFollowEvents},
	protocol.OperationAgentModelList:     {kind: contractQuery, name: providercli.QueryModelCatalog},
	protocol.OperationAgentModelRegistry: {kind: contractQuery, name: providercli.QueryModelRegistry},
	protocol.OperationProjectList:        {kind: contractQuery, name: providercli.QueryProjectCatalog},
}

// intersectCapabilities keeps only the configured capabilities the provider
// actually offers.
//
// The whole descriptor is taken rather than the individual contract lists,
// because the lists are not interchangeable and a caller that passes three of
// four silently drops the fourth. That is not hypothetical: the first version of
// this function took the operation and control action lists only, so every
// capability served by a function or a query was dropped even though the
// provider advertised it. Taking the descriptor makes a fifth contract list
// impossible to forget, because there is no argument list to extend.
//
// command.exec is the one configured capability that is not intersected. It is
// Endpoint-native by contract: the Endpoint owns the allowlist, the
// working-directory resolution, the confinement decision, the minimal
// environment, the timeout, the output bounds and the exact-process cleanup, and
// Execute returns before any provider call. A provider therefore has no handler
// for it and cannot honestly advertise it, so requiring an offer would make the
// operation unreachable on every provider that reports only what it implements.
// The configured entry is the operator's allowlist and is kept unchanged.
//
// The revision is the Provider's own descriptor revision, not the configured
// string. The Provider is the only party that knows when its implementation
// changed, so it is the only party that can honestly report a revision: a
// configured string is a label an operator writes once and never updates, which
// is why every Endpoint used to publish the same value regardless of what it
// actually served. The Provider declares this field as required, so a real
// Provider always supplies one; an empty value is left empty rather than filled
// from the configuration, because falling back would restore the second source
// of truth this change removes. Downstream already reads an empty revision as
// "unknown" instead of inventing a value.
func intersectCapabilities(configured protocol.CapabilityDescriptor, descriptor providercli.Descriptor) protocol.CapabilityDescriptor {
	allowed := make(map[string]struct{}, len(descriptor.Operations)+len(descriptor.ControlActions))
	for _, item := range descriptor.Operations {
		allowed[item.Name+"\x00"+item.Version] = struct{}{}
	}
	// A control action also describes the capability it becomes, so the provider
	// that implements it is the source of what it is. The configured descriptor
	// still decides which actions are allowed, because the catalog is the
	// operator's allowlist; the provider decides what an allowed action means.
	declared := make(map[string]providercli.NamedContract, len(descriptor.ControlActions))
	for _, item := range descriptor.ControlActions {
		allowed[item.Name+"\x00"+item.Version] = struct{}{}
		declared[item.Name+"\x00"+item.Version] = item
	}
	// A function carries no version, so it is matched by name alone. Requiring a
	// version would make every function-implemented capability unreachable,
	// because the Provider has no version to report for one.
	functions := make(map[string]struct{}, len(descriptor.Functions))
	for _, function := range descriptor.Functions {
		functions[function] = struct{}{}
	}
	queries := make(map[string]struct{}, len(descriptor.Queries))
	for _, query := range descriptor.Queries {
		queries[query.Name+"\x00"+query.Version] = struct{}{}
	}
	result := protocol.CapabilityDescriptor{Revision: descriptor.DescriptorRevision}
	for _, capability := range configured.Capabilities {
		// command.exec is executed by the Endpoint, so the provider cannot offer
		// it. Keeping the configured entry is what makes the operator's own
		// allowlisted command reachable at all.
		if capability.Name == protocol.OperationCommandExec {
			result.Capabilities = append(result.Capabilities, capability)
			continue
		}
		key := capability.Name + "\x00" + capability.Version
		if capability.Name == protocol.OperationAgentModelSelect && capability.Version == protocol.ModelSelectTemporaryPayloadVersion {
			// Temporary timing is implemented and persisted by the Endpoint. The
			// Provider only needs to prove that it serves either shipped spelling
			// of the unchanged legacy model mutation.
			_, numeric := allowed[capability.Name+"\x00"+protocol.ModelSelectPayloadVersion]
			_, prefixed := allowed[capability.Name+"\x00v1"]
			if numeric || prefixed {
				result.Capabilities = append(result.Capabilities, capability)
			}
			continue
		}
		if _, ok := allowed[key]; ok {
			if contract, isControl := declared[key]; isControl {
				capability = capabilityFromContract(capability, contract)
			}
			result.Capabilities = append(result.Capabilities, capability)
			continue
		}
		if !providerOffersCapability(capability, functions, queries) {
			continue
		}
		result.Capabilities = append(result.Capabilities, capability)
	}
	return result
}

// providerOffersCapability reports whether the provider advertises the contract
// that implements one configured capability whose contract is not an operation.
//
// A capability with no entry in the table is not offered, which keeps the
// intersection fail-closed: an unknown name is dropped rather than advertised on
// the strength of a guess.
func providerOffersCapability(capability protocol.Capability, functions, queries map[string]struct{}) bool {
	mapped, ok := capabilityProviderContract[capability.Name]
	if !ok {
		return false
	}
	switch mapped.kind {
	case contractFunction:
		_, offered := functions[mapped.name]
		return offered
	case contractQuery:
		_, offered := queries[mapped.name+"\x00"+capability.Version]
		return offered
	default:
		// An operation or control action is matched by the caller, so reaching
		// here means the table names a kind this function does not handle.
		return false
	}
}

// capabilityFromContract merges the provider-declared capability metadata into
// the configured capability.
//
// A field the provider leaves empty keeps the configured value, so a provider
// that declares only a name and a version cannot silently strip a target kind or
// a safety class and leave the Endpoint advertising a capability it cannot
// describe.
//
// RequiredPermission is deliberately not merged. Who may invoke a control action
// is an operator decision, and a provider that could declare its own permission
// could downgrade a mutating action to a read scope and hand it to a caller the
// operator never authorized. The configured value therefore always wins, and a
// provider-declared permission is ignored rather than trusted.
func capabilityFromContract(configured protocol.Capability, contract providercli.NamedContract) protocol.Capability {
	if len(contract.TargetKinds) > 0 {
		configured.TargetKinds = append([]string(nil), contract.TargetKinds...)
	}
	if contract.PayloadSchema != "" {
		configured.PayloadSchema = contract.PayloadSchema
	}
	if contract.SafetyClass != "" {
		configured.SafetyClass = contract.SafetyClass
	}
	return configured
}

func receiptFromOperation(result providercli.OperationResult) protocol.ExecutionReceipt {
	return protocol.ExecutionReceipt{
		DeliveryBoundary: protocol.DeliveryBoundary(result.DeliveryBoundary),
		EffectCertainty:  protocol.EffectCertainty(result.EffectCertainty), Outcome: result.ProviderOutcome,
		StartedAtMS: result.StartedAtMS, FinishedAtMS: result.FinishedAtMS,
		ProviderRequestRef: result.ProviderRequestRef, ProviderResponse: result.ProviderResponse,
		ProviderResponseTruncated: result.ProviderResponseTruncated,
		// The provider is the only side that can observe the exit, so its answer
		// is the sole source of this field. Leaving it unset made every
		// signal_sent operation non-terminal in the Cluster journal, because
		// storage keeps signal_sent && !exit_confirmed at "executing".
		ExitConfirmed: result.ExitConfirmed,
		// The Provider's warnings are carried through unchanged. The Cluster does
		// not author, merge or filter them: a warning describes what the Provider
		// could not honour, and only the Provider knows that.
		Warnings: result.Warnings,
	}
}

// receiptFromProviderError builds the receipt for a rejected invocation.
//
// The provider's own error document is carried as ProviderResponse, because it
// is the only evidence of why the call failed and the operator surface renders
// that field as a separate section. Leaving it empty made the section disappear
// entirely: renderProviderResponse prints nothing for an empty document, so a
// failed invocation looked like a receipt with no provider answer at all.
//
// invokeErr is the transport-level failure, and its captured stderr is the
// fallback when the provider produced no structured document. A provider that
// dies before writing a document still has a diagnostic, and discarding it would
// leave the operator with a bare error code.
func receiptFromProviderError(providerError *providercli.ProviderError, invokeErr error) protocol.ExecutionReceipt {
	document := providerErrorDocument(providerError)
	if document == "" {
		document = adapter.ProviderFailureText(invokeErr)
	}
	bounded, truncated := adapter.BoundedProviderResponse(document)
	return protocol.ExecutionReceipt{
		DeliveryBoundary: protocol.DeliveryNotStarted,
		EffectCertainty:  protocol.EffectCertainty(providerError.EffectCertainty), Outcome: "rejected",
		ErrorCode: providerError.Code, ErrorMessage: providerError.Message,
		ProviderResponse: bounded, ProviderResponseTruncated: truncated,
	}
}

// providerErrorDocument renders one provider error document as JSON.
//
// The field order is fixed by the struct, so the rendered document is stable and
// a scenario can assert its content without depending on map iteration order. An
// empty document is returned when the provider supplied no code and no message,
// which is the case where the stderr fallback is the only evidence available.
func providerErrorDocument(providerError *providercli.ProviderError) string {
	if providerError == nil || (providerError.Code == "" && providerError.Message == "") {
		return ""
	}
	document, err := json.Marshal(providerError)
	if err != nil {
		return ""
	}
	return string(document)
}

// outputError classifies a provider output rejection.
//
// A provider that answers "unsupported" is reporting a capability gap, not a
// failure: the Endpoint maps adapter.ErrUnsupported onto the standard
// "unsupported" error code and every other error onto "provider_error". Returning
// the plain error made a provider capability gap indistinguishable from a broken
// provider, so the operator was told the read failed instead of being told the
// provider cannot do it.
func outputError(response providercli.Response, err error) error {
	if response.Error != nil && response.Error.Code == providerUnsupportedCode {
		return fmt.Errorf("%w: %s", adapter.ErrUnsupported, response.Error.Message)
	}
	return err
}

// providerUnsupportedCode is the provider's own code for an unsupported
// capability. It is a provider protocol value, not a Cluster error code.
const providerUnsupportedCode = "unsupported"

// providerSessionNotFoundCode is the provider's own code for a session it does
// not know. It is a provider protocol value, not a Cluster error code, so it is
// declared here beside the other provider codes rather than in the protocol.
const providerSessionNotFoundCode = "session_not_found"

// providerError preserves the provider's own error code.
//
// The code is kept as a field rather than flattened into the message because a
// caller has to act on it: a provider that cannot find a session and a provider
// that failed to read one are different outcomes for the operator, and a single
// formatted string makes them indistinguishable once the error leaves this
// package. The message keeps the original wording so existing logs still read the
// same.
type providerError struct {
	Code    string
	Message string
}

// Error renders the provider code and message in the historical format.
func (e *providerError) Error() string {
	return fmt.Sprintf("provider %s: %s", e.Code, e.Message)
}

// ErrorCode reports the provider's own code so a caller can classify the failure.
func (e *providerError) ErrorCode() string {
	return e.Code
}

func responseError(response providercli.Response) error {
	if response.Error == nil {
		return nil
	}
	return &providerError{Code: response.Error.Code, Message: response.Error.Message}
}

func randomID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate provider request ID: %w", err)
	}
	return hex.EncodeToString(value[:]), nil
}
