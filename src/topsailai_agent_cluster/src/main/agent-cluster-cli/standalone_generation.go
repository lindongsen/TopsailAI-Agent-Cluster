package main

import (
	"context"
	"fmt"
	"io"

	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/tui"
)

// resolveStandaloneGeneration fills the exact Provider address from one committed
// inventory row. Live-process operations also receive that row's generation when
// the caller omitted --generation. Endpoint and Provider revalidation remain the
// authority if the row changes after this read. Targetless operations and provider
// session handles return before the inventory read because they address no row.
func resolveStandaloneGeneration(ctx context.Context, api tui.CommandAPI, request tui.ActionRequest) (tui.ActionRequest, error) {
	needsGeneration := standaloneOperationNeedsGeneration(request.Operation)
	if request.ResourceID == "" || request.ProviderSessionHandle != "" || standaloneOperationIsTargetless(request.Operation) {
		return request, nil
	}
	identity := tui.SessionReadIdentity(ctx, api, request.EndpointID, request.ResourceID)
	if identity.Err != nil {
		return request, fmt.Errorf("read endpoint %q committed inventory: %w", request.EndpointID, identity.Err)
	}
	if identity.Found && identity.ResourceID == request.ResourceID {
		request.ProviderTarget = identity.ProviderTarget
		request.ProviderSessionID = identity.ProviderSessionID
		request.ProviderDisplayName = identity.Label
	}
	if request.ProviderGeneration != "" || !needsGeneration {
		return request, nil
	}
	if !identity.Found || identity.ResourceID != request.ResourceID {
		return request, fmt.Errorf("resource %q is not an exact row in endpoint %q committed inventory; refresh the inventory or pass --generation explicitly", request.ResourceID, request.EndpointID)
	}
	if identity.Generation == "" {
		return request, fmt.Errorf("session %s has no verified generation in the committed inventory; refresh the inventory or pass --generation explicitly", identity.Label)
	}
	request.ProviderGeneration = identity.Generation
	return request, nil
}

type standaloneGenerationAuthority uint8

const (
	standaloneGenerationLive standaloneGenerationAuthority = iota
	standaloneGenerationNonLive
	standaloneGenerationTargetless
)

// standaloneOperationGenerationAuthority mirrors the protocol authority classes
// at the standalone boundary. Unknown targeted mutations remain fail-closed.
func standaloneOperationGenerationAuthority(operation string) standaloneGenerationAuthority {
	switch operation {
	case protocol.OperationAgentStart, protocol.OperationProjectAdd, protocol.OperationAgentModelSet:
		return standaloneGenerationTargetless
	case protocol.OperationAgentResume, protocol.OperationAgentDriveStop, protocol.OperationWorkspaceClean, protocol.OperationProjectRemove:
		return standaloneGenerationNonLive
	default:
		return standaloneGenerationLive
	}
}

func standaloneOperationIsTargetless(operation string) bool {
	return standaloneOperationGenerationAuthority(operation) == standaloneGenerationTargetless
}

func standaloneOperationNeedsGeneration(operation string) bool {
	return standaloneOperationGenerationAuthority(operation) == standaloneGenerationLive
}

// renderGenerationMismatchHint makes a durable stale-target refusal obvious
// without changing the established zero-exit receipt contract.
func renderGenerationMismatchHint(diagnostics io.Writer, result map[string]any, jsonMode, explicitGeneration bool) error {
	if jsonMode || diagnostics == nil {
		return nil
	}
	receipt := tui.ReceiptForStatus(result)
	if receipt.ErrorCode != "target_generation_mismatch" {
		return nil
	}
	message := "generation error: the inventory generation became stale before execution; nothing was applied. Refresh the inventory and retry."
	if explicitGeneration {
		message = "generation error: the supplied generation is stale or belongs to another process; nothing was applied. Omit --generation to resolve the current inventory generation automatically."
	}
	_, err := fmt.Fprintln(diagnostics, message)
	return err
}
