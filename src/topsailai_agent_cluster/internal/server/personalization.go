package server

import (
	"context"
	"net/http"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// PersonalizationRequester forwards a bounded personalization read to an Endpoint.
type PersonalizationRequester interface {
	RequestPersonalization(context.Context, string, protocol.PersonalizationQuery) (protocol.Personalization, error)
}

// personalization serves the personalization markdown one Endpoint injects.
//
// The route requires only endpoint_id. It deliberately does not accept a resource_id,
// because personalization describes the machine rather than one session: accepting a
// resource identifier would let a caller believe the answer was about that resource,
// and the Endpoint would have to ignore it.
func (h *Handler) personalization(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		h.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET required")
		return
	}
	endpointID := r.URL.Query().Get("endpoint_id")
	if endpointID == "" {
		h.writeError(w, http.StatusBadRequest, "invalid_target", "endpoint_id is required")
		return
	}
	requester, ok := h.Output.(PersonalizationRequester)
	if !ok {
		h.writeError(w, http.StatusServiceUnavailable, "unavailable", "personalization channel unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	result, err := requester.RequestPersonalization(ctx, endpointID, protocol.PersonalizationQuery{})
	if err != nil {
		h.writePersonalizationFailure(w, r, endpointID, err)
		return
	}
	if result.ErrorCode != "" {
		h.writePersonalizationResultFailure(w, result)
		return
	}
	h.write(w, http.StatusOK, 0, "success", result)
}

// writePersonalizationFailure separates an unknown endpoint identifier from a
// reachability failure, because a router that cannot tell "no such address" from
// "address unreachable" has not verified the address.
func (h *Handler) writePersonalizationFailure(w http.ResponseWriter, r *http.Request, endpointID string, err error) {
	if h.Store != nil {
		_, known, lookupErr := h.Store.GetEndpoint(r.Context(), endpointID)
		if lookupErr == nil && !known {
			h.writeError(w, http.StatusNotFound, "endpoint_not_found", "endpoint "+endpointID+" is not registered")
			return
		}
	}
	h.writeError(w, http.StatusServiceUnavailable, "endpoint_unavailable", "personalization query failed: "+err.Error())
}

// writePersonalizationResultFailure maps an Endpoint-reported failure onto a stable
// HTTP status.
func (h *Handler) writePersonalizationResultFailure(w http.ResponseWriter, result protocol.Personalization) {
	switch result.ErrorCode {
	case protocol.PersonalizationTooLarge:
		h.writeError(w, http.StatusBadGateway, result.ErrorCode, "endpoint personalization exceeded the configured bound")
	case "endpoint_unavailable":
		h.writeError(w, http.StatusServiceUnavailable, result.ErrorCode, "personalization query failed: endpoint is not connected")
	case protocol.CredentialRejected:
		h.writeCredentialRejected(w, protocol.OperationPersonalizationRead)
	case protocol.PolicyDenied:
		h.writeError(w, http.StatusForbidden, result.ErrorCode, "operation personalization.read is not permitted for this endpoint token")
	default:
		h.writeError(w, http.StatusBadGateway, result.ErrorCode, "endpoint personalization read failed")
	}
}
