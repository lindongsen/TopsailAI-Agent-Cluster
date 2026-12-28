package server

import (
	"context"
	"net/http"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// ModelPendingRequester forwards one Endpoint-owned pending-revert read.
type ModelPendingRequester interface {
	RequestModelPending(context.Context, string, protocol.ModelPendingQuery) (protocol.ModelPendingResult, error)
}

// modelPending exposes one session's bounded Endpoint-owned restore state.
func (h *Handler) modelPending(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		h.writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "GET required")
		return
	}
	q := r.URL.Query()
	endpointID, sessionID := q.Get("endpoint_id"), q.Get("session_resource_id")
	if endpointID == "" || sessionID == "" {
		h.writeError(w, http.StatusBadRequest, "invalid_target", "endpoint_id and session_resource_id are required")
		return
	}
	requester, ok := h.Output.(ModelPendingRequester)
	if !ok {
		h.writeError(w, http.StatusServiceUnavailable, "unavailable", "model pending channel unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	result, err := requester.RequestModelPending(ctx, endpointID, protocol.ModelPendingQuery{SessionResourceID: sessionID})
	if err != nil {
		h.writeModelPendingFailure(w, r, endpointID, err)
		return
	}
	if result.ErrorCode != "" {
		h.writeModelPendingResultFailure(w, result.ErrorCode)
		return
	}
	h.write(w, http.StatusOK, 0, "success", result)
}

func (h *Handler) writeModelPendingFailure(w http.ResponseWriter, r *http.Request, endpointID string, err error) {
	if h.Store != nil {
		_, known, lookupErr := h.Store.GetEndpoint(r.Context(), endpointID)
		if lookupErr == nil && !known {
			h.writeError(w, http.StatusNotFound, "endpoint_not_found", "endpoint "+endpointID+" is not registered")
			return
		}
	}
	h.writeError(w, http.StatusServiceUnavailable, "endpoint_unavailable", "model pending query failed: "+err.Error())
}

func (h *Handler) writeModelPendingResultFailure(w http.ResponseWriter, code string) {
	switch code {
	case "endpoint_unavailable":
		h.writeError(w, http.StatusServiceUnavailable, code, "model pending query failed: endpoint is not connected")
	case protocol.CredentialRejected:
		h.writeCredentialRejected(w, protocol.OperationAgentModelPending)
	case protocol.PolicyDenied:
		h.writeError(w, http.StatusForbidden, code, "operation agent.model.pending is not permitted for this endpoint token")
	case "invalid_target":
		h.writeError(w, http.StatusBadRequest, code, "session_resource_id is required")
	case "storage_error":
		h.writeError(w, http.StatusInternalServerError, code, "endpoint could not read pending model state")
	default:
		h.writeError(w, http.StatusBadGateway, code, "model pending query failed")
	}
}
