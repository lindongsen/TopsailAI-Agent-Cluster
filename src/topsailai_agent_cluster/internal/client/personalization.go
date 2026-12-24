package client

import (
	"context"
	"net/url"

	"topsailai_agent_cluster/internal/protocol"
)

// GetPersonalization reads the personalization markdown one Endpoint injects.
//
// It addresses the machine, so it takes no resource identifier and sends no target.
// The Endpoint token travels with the request because the Endpoint authorizes the
// read, exactly as it authorizes every other live read.
func (c *APIClient) GetPersonalization(ctx context.Context, endpointID string) (protocol.Personalization, error) {
	var result protocol.Personalization
	path := "/api/v1/personalization?endpoint_id=" + url.QueryEscape(endpointID)
	err := c.get(c.withEndpointOperation(ctx, endpointID, protocol.OperationPersonalizationRead), path, &result)
	return result, c.explainRefusal(err, endpointID)
}
