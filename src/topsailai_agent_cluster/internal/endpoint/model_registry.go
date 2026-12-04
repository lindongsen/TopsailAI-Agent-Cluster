package endpoint

import (
	"context"
	"errors"
	"fmt"
	"time"

	"topsailai_agent_cluster/internal/adapter"
	"topsailai_agent_cluster/internal/channel"
	"topsailai_agent_cluster/internal/protocol"
)

// modelRegistryBudget bounds one model-registry read. It matches the model-catalog
// budget, because both are bounded read-only provider calls on the same channel.
const modelRegistryBudget = 10 * time.Second

// ModelRegistry reads the models one Endpoint offers to launches.
//
// The read is a live provider query, not a persisted projection, so it is served by
// the adapter that can answer it rather than from the stored inventory. An Endpoint
// with no registry-capable adapter reports the capability as absent instead of
// returning an empty registry, because an empty registry would read as "this machine
// offers no model", which is a different claim from "this adapter cannot answer".
//
// Unlike ModelCatalog, this read is not addressed by a session, so it does not select
// an adapter by target. It asks every capable adapter and combines the answers, the
// same way ProjectCatalog does, because a machine may host several Adapter instances
// and each one contributes its own models. Combining is what makes the answer describe
// the machine rather than whichever adapter happened to be configured first.
func (e *Executor) ModelRegistry(ctx context.Context, query protocol.ModelRegistryQuery) (protocol.ModelRegistry, error) {
	result := protocol.ModelRegistry{Entries: []protocol.ModelRegistryEntry{}, CurrentSource: protocol.ModelSourceUnknown}
	instances, release := e.registry.AcquireAll()
	defer release()
	found := false
	// selectionConflict records that two capable adapters reported different
	// machine-level selections. It is a property of the combined answer, so it
	// is detected here rather than in AcquireAll, which is a registry accessor
	// and must keep returning every instance. selectionCount names how many
	// adapters reported a selection, so the conflict message can state the
	// disagreement instead of only its symptom.
	selectionConflict := false
	selectionCount := 0
	for _, instance := range instances {
		handler, ok := instance.(adapter.ModelRegistryHandler)
		if !ok {
			continue
		}
		registry, err := handler.ModelRegistry(ctx, query)
		if errors.Is(err, adapter.ErrUnsupported) {
			continue
		}
		found = true
		if err != nil {
			result.ErrorCode = readFailureCode(err, registry.ErrorCode, protocol.ModelRegistryProviderError)
			return result, err
		}
		if len(result.Entries)+len(registry.Entries) > protocol.MaxModelRegistryEntries {
			result.Entries = []protocol.ModelRegistryEntry{}
			result.ErrorCode = protocol.ModelRegistryTooLarge
			return result, errors.New("combined model registry exceeds the entry count bound")
		}
		result.Entries = append(result.Entries, registry.Entries...)
		result.ProjectOverrides = append(result.ProjectOverrides, registry.ProjectOverrides...)
		if registry.ObservedAtMS > result.ObservedAtMS {
			result.ObservedAtMS = registry.ObservedAtMS
		}
		result.Truncated = result.Truncated || registry.Truncated
		// The current selection is a machine-level fact, so two adapters that
		// disagree about it are a real disagreement rather than something to
		// resolve silently. Picking a winner would make the answer depend on
		// iteration order, which is a scheduling outcome: the same read could
		// report a different model on consecutive invocations with no
		// configuration change. The conflict is therefore reported, and the
		// entries list is still returned because two adapters disagreeing about
		// the selection does not make their model lists invalid.
		if registry.CurrentProfileID != "" {
			selectionCount++
			switch {
			case result.CurrentProfileID == "":
				result.CurrentProfileID = registry.CurrentProfileID
				result.CurrentSource = registry.CurrentSource
			case result.CurrentProfileID != registry.CurrentProfileID || result.CurrentSource != registry.CurrentSource:
				selectionConflict = true
			}
		}
	}
	if !found {
		return protocol.ModelRegistry{Entries: []protocol.ModelRegistryEntry{}, CurrentSource: protocol.ModelSourceUnknown, ErrorCode: protocol.ModelRegistryUnsupported}, adapter.ErrUnsupported
	}
	// A conflicting selection is reported rather than resolved. The entries list
	// is kept, because the model lists are valid even when the selection is not,
	// and dropping them would turn a selection conflict into an unusable
	// registry. The message names the conflict instead of the symptom, because
	// the fact the operator must act on is that two adapters disagree.
	if selectionConflict {
		result.CurrentProfileID = ""
		result.CurrentSource = protocol.ModelSourceUnknown
		result.ErrorCode = protocol.ModelRegistrySelectionInvalid
		return result, fmt.Errorf("adapters disagree about the current model selection: %d capable adapters reported different selections", selectionCount)
	}
	if err := protocol.ValidateModelRegistry(result); err != nil {
		result.Entries = []protocol.ModelRegistryEntry{}
		result.ErrorCode = protocol.ModelRegistryProviderError
		return result, err
	}
	return result, nil
}

// modelRegistryFrame answers one bounded Endpoint-scoped model-registry read.
func (s *Service) modelRegistryFrame(ctx context.Context, frame channel.Frame) {
	// The policy check runs before the adapter is consulted, so a refused caller
	// cannot infer whether this Endpoint can list models at all.
	if err := s.permitOperation(frame, protocol.OperationAgentModelRegistry); err != nil {
		result := protocol.ModelRegistry{Entries: []protocol.ModelRegistryEntry{}, CurrentSource: protocol.ModelSourceUnknown, ErrorCode: s.refuseFrame(ctx, frame, protocol.OperationAgentModelRegistry, err)}
		if sendErr := s.channel.SendFrame(ctx, channel.Frame{Type: channel.FrameModelRegistryResponse, ProtocolVersion: channel.ProtocolVersion, RequestID: frame.RequestID, ModelRegistry: &result}); sendErr != nil {
			s.logError("publish model registry refusal", sendErr)
		}
		return
	}
	result := protocol.ModelRegistry{Entries: []protocol.ModelRegistryEntry{}, CurrentSource: protocol.ModelSourceUnknown, ErrorCode: protocol.ModelRegistryUnsupported}
	reader, ok := s.executor.(interface {
		ModelRegistry(context.Context, protocol.ModelRegistryQuery) (protocol.ModelRegistry, error)
	})
	if ok && frame.ModelRegistryQuery != nil {
		queryCtx, cancel := context.WithTimeout(ctx, modelRegistryBudget)
		defer cancel()
		var err error
		result, err = reader.ModelRegistry(queryCtx, *frame.ModelRegistryQuery)
		if err != nil {
			s.logError("query adapter model registry", err)
			result.ErrorCode = readFailureCode(err, result.ErrorCode, protocol.ModelRegistryProviderError)
		}
	}
	if err := s.channel.SendFrame(ctx, channel.Frame{Type: channel.FrameModelRegistryResponse, ProtocolVersion: channel.ProtocolVersion, RequestID: frame.RequestID, ModelRegistry: &result}); err != nil {
		s.logError("publish model registry result", err)
	}
}
