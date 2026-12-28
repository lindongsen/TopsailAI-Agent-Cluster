package client

import (
	"context"
	"net/url"

	"topsailai_agent_cluster/internal/protocol"
)

// GetModelPending reads one session's Endpoint-owned pending restore state.
func (c *APIClient) GetModelPending(ctx context.Context, endpointID, sessionID string) (protocol.ModelPendingResult, error) {
	var result protocol.ModelPendingResult
	path := "/api/v1/model-pending?endpoint_id=" + url.QueryEscape(endpointID) + "&session_resource_id=" + url.QueryEscape(sessionID)
	err := c.get(c.withEndpointOperation(ctx, endpointID, protocol.OperationAgentModelPending), path, &result)
	return result, c.explainRefusal(err, endpointID)
}
