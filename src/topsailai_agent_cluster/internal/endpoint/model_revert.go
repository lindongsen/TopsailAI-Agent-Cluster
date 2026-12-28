package endpoint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"topsailai_agent_cluster/internal/adapter"
	"topsailai_agent_cluster/internal/channel"
	"topsailai_agent_cluster/internal/protocol"
	endpointstorage "topsailai_agent_cluster/internal/storage/endpoint"
)

const modelRevertExecutionBudget = 30 * time.Second

// ProcessDueModelReverts executes one bounded expiry batch. Repeated calls drain
// larger backlogs without one sweep monopolizing Endpoint work.
func (e *Executor) ProcessDueModelReverts(ctx context.Context, limit int) error {
	if err := e.reconcileModelRevertPreparations(ctx, limit); err != nil {
		return err
	}
	nowMS := e.now().UnixMilli()
	rows, err := e.store.ListDueModelReverts(ctx, nowMS, limit)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := e.processModelRevert(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) reconcileModelRevertPreparations(ctx context.Context, limit int) error {
	preparations, err := e.store.ListModelRevertPreparations(ctx, limit)
	if err != nil {
		return err
	}
	for _, preparation := range preparations {
		entry, journalErr := e.store.GetJournal(ctx, preparation.CommandID)
		if journalErr != nil {
			return journalErr
		}
		if entry.Phase == protocol.PhaseAccepted {
			continue
		}
		if entry.Phase == protocol.PhaseReceiptRecorded {
			receipt, receiptErr := decodeReceipt(entry.ReceiptJSON)
			if receiptErr != nil {
				return receiptErr
			}
			switch receipt.EffectCertainty {
			case protocol.EffectAcknowledged:
				if err := e.store.PromotePreparedModelRevert(ctx, preparation.CommandID, e.now().UnixMilli()); err != nil {
					return err
				}
				continue
			case protocol.EffectNotApplied:
				if err := e.store.DeleteModelRevertPreparation(ctx, preparation.CommandID); err != nil {
					return err
				}
				continue
			}
		}
		row := preparation.Row
		mapping, mappingErr := e.store.LookupResourceID(ctx, row.SessionResourceID)
		if mappingErr != nil || mapping.AdapterID != row.AdapterID {
			if err := e.store.DeleteModelRevertPreparation(ctx, preparation.CommandID); err != nil {
				return err
			}
			continue
		}
		instance, release, ok := e.registry.Acquire(row.AdapterID)
		if !ok {
			return fmt.Errorf("adapter %q is not configured", row.AdapterID)
		}
		target := protocol.CommandTarget{Kind: protocol.ResourceSession, ResourceID: row.SessionResourceID, ProviderGeneration: row.ProviderGeneration, ProviderTarget: row.ProviderTarget}
		inspection, inspectErr := instance.Inspect(ctx, adapter.InspectRequest{Target: target})
		if inspectErr != nil {
			release()
			return inspectErr
		}
		if !inspection.Found || inspection.ProviderGeneration != row.ProviderGeneration {
			release()
			if err := e.store.DeleteModelRevertPreparation(ctx, preparation.CommandID); err != nil {
				return err
			}
			continue
		}
		handler, ok := instance.(adapter.ModelCatalogHandler)
		if !ok {
			release()
			return adapter.ErrUnsupported
		}
		catalog, catalogErr := handler.ModelCatalog(ctx, protocol.ModelCatalogQuery{Target: target})
		release()
		if catalogErr != nil {
			return catalogErr
		}
		if catalog.CurrentProfileID == row.SelectedProfileID {
			if err := e.store.PromotePreparedModelRevert(ctx, preparation.CommandID, e.now().UnixMilli()); err != nil {
				return err
			}
			continue
		}
		if err := e.store.DeleteModelRevertPreparation(ctx, preparation.CommandID); err != nil {
			return err
		}
	}
	return nil
}

func (e *Executor) processModelRevert(ctx context.Context, row endpointstorage.PendingModelRevert) error {
	target := protocol.CommandTarget{Kind: protocol.ResourceSession, ResourceID: row.SessionResourceID, ProviderGeneration: row.ProviderGeneration, ProviderTarget: row.ProviderTarget}
	mapping, err := e.store.LookupResourceID(ctx, row.SessionResourceID)
	if err != nil || mapping.AdapterID != row.AdapterID {
		return e.completeModelRevert(ctx, row, protocol.ModelRevertSkipped, "session mapping is no longer available")
	}
	instance, release, ok := e.registry.Acquire(row.AdapterID)
	if !ok {
		return e.completeModelRevert(ctx, row, protocol.ModelRevertFailed, "adapter is not configured")
	}
	descriptor, describeErr := instance.Describe(ctx)
	release()
	if describeErr != nil {
		return e.completeModelRevert(ctx, row, protocol.ModelRevertFailed, describeErr.Error())
	}
	payload, _ := json.Marshal(protocol.ModelSelectRequest{ModelProfileID: row.PreviousProfileID})
	commandID := fmt.Sprintf("model-revert-%s-%d", row.SessionResourceID, row.UpdatedAtMS)
	intent := protocol.ImmutableIntent{HashVersion: "v1", CommandID: commandID, IssuerID: "endpoint-model-revert", Scope: "internal", EndpointID: e.EndpointID, Target: &target, Operation: protocol.OperationAgentModelSelect, OperationVersion: protocol.ModelSelectTemporaryPayloadVersion, CapabilityRevision: descriptor.Capabilities.Revision, PayloadSchemaVersion: protocol.ModelSelectTemporaryPayloadVersion, Payload: payload, ExecuteBeforeAtMS: e.now().Add(modelRevertExecutionBudget).UnixMilli(), Budget: protocol.Budget{CLITimeoutMS: modelRevertExecutionBudget.Milliseconds()}}
	requestHash, hashErr := protocol.CanonicalHash(intent)
	if hashErr != nil {
		return e.completeModelRevert(ctx, row, protocol.ModelRevertFailed, hashErr.Error())
	}
	revertCtx := context.WithValue(ctx, modelRevertExpectationKey{}, modelRevertExpectation{selectedProfileID: row.SelectedProfileID})
	receipt, executeErr := e.execute(revertCtx, intent, requestHash, false)
	if receipt.ErrorCode == "target_not_found" || receipt.ErrorCode == "target_generation_mismatch" {
		return e.completeModelRevert(ctx, row, protocol.ModelRevertSkipped, receipt.ErrorCode)
	}
	if receipt.ErrorCode == "model_revert_superseded" {
		return e.completeModelRevert(ctx, row, protocol.ModelRevertSuperseded, "current profile differs from the temporary selection")
	}
	if executeErr != nil || receipt.EffectCertainty != protocol.EffectAcknowledged {
		message := receipt.ErrorMessage
		if executeErr != nil {
			message = executeErr.Error()
		}
		return e.completeModelRevert(ctx, row, protocol.ModelRevertFailed, message)
	}
	verified, verifyErr := e.modelCatalogForAdapter(ctx, row.AdapterID, protocol.ModelCatalogQuery{Target: target})
	if verifyErr != nil || verified.CurrentProfileID != row.PreviousProfileID {
		if verifyErr != nil {
			return e.completeModelRevert(ctx, row, protocol.ModelRevertFailed, verifyErr.Error())
		}
		return e.completeModelRevert(ctx, row, protocol.ModelRevertFailed, "restored profile was not observed")
	}
	return e.completeModelRevert(ctx, row, protocol.ModelRevertFired, "")
}

func (e *Executor) modelCatalogForAdapter(ctx context.Context, adapterID string, query protocol.ModelCatalogQuery) (protocol.ModelCatalog, error) {
	instance, release, ok := e.registry.Acquire(adapterID)
	if !ok {
		return protocol.ModelCatalog{}, fmt.Errorf("adapter %q is not configured", adapterID)
	}
	defer release()
	handler, ok := instance.(adapter.ModelCatalogHandler)
	if !ok {
		return protocol.ModelCatalog{}, adapter.ErrUnsupported
	}
	return handler.ModelCatalog(ctx, query)
}

func (e *Executor) completeModelRevert(ctx context.Context, row endpointstorage.PendingModelRevert, status, message string) error {
	_, err := e.store.CompleteModelRevert(ctx, row.SessionResourceID, row.UpdatedAtMS, status, message, e.now().UnixMilli())
	return err
}

// ModelPending returns one bounded public projection from Endpoint storage.
func (e *Executor) ModelPending(ctx context.Context, query protocol.ModelPendingQuery) (protocol.ModelPendingResult, error) {
	if query.SessionResourceID == "" {
		return protocol.ModelPendingResult{ErrorCode: "invalid_target"}, fmt.Errorf("session resource ID is required")
	}
	row, err := e.store.GetModelRevert(ctx, query.SessionResourceID)
	if errors.Is(err, endpointstorage.ErrModelRevertNotFound) {
		return protocol.ModelPendingResult{Found: false}, nil
	}
	if err != nil {
		return protocol.ModelPendingResult{ErrorCode: "storage_error"}, err
	}
	public := row.Public()
	return protocol.ModelPendingResult{Found: true, Revert: &public}, nil
}

func (s *Service) modelPendingFrame(ctx context.Context, frame channel.Frame) {
	if err := s.permitOperation(frame, protocol.OperationAgentModelPending); err != nil {
		result := protocol.ModelPendingResult{ErrorCode: s.refuseFrame(ctx, frame, protocol.OperationAgentModelPending, err)}
		if sendErr := s.channel.SendFrame(ctx, channel.Frame{Type: channel.FrameModelPendingResponse, ProtocolVersion: channel.ProtocolVersion, RequestID: frame.RequestID, ModelPendingResult: &result}); sendErr != nil {
			s.logError("publish model pending refusal", sendErr)
		}
		return
	}
	result := protocol.ModelPendingResult{ErrorCode: "unavailable"}
	if reader, ok := s.executor.(interface {
		ModelPending(context.Context, protocol.ModelPendingQuery) (protocol.ModelPendingResult, error)
	}); ok && frame.ModelPendingQuery != nil {
		var err error
		result, err = reader.ModelPending(ctx, *frame.ModelPendingQuery)
		if err != nil {
			s.logError("read model pending", err)
			if result.ErrorCode == "" {
				result.ErrorCode = "storage_error"
			}
		}
	}
	if err := s.channel.SendFrame(ctx, channel.Frame{Type: channel.FrameModelPendingResponse, ProtocolVersion: channel.ProtocolVersion, RequestID: frame.RequestID, ModelPendingResult: &result}); err != nil {
		s.logError("publish model pending", err)
	}
}
