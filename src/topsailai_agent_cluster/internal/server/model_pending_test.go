package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/security"
	serverstorage "topsailai_agent_cluster/internal/storage/server"
)

type modelPendingRequester struct {
	result protocol.ModelPendingResult
	err    error
}

// RequestOutput preserves the Handler's existing output interface.
func (r modelPendingRequester) RequestOutput(context.Context, string, protocol.OutputSnapshotRequest) (protocol.OutputSnapshotResponse, error) {
	return protocol.OutputSnapshotResponse{}, nil
}

func (r modelPendingRequester) RequestModelPending(context.Context, string, protocol.ModelPendingQuery) (protocol.ModelPendingResult, error) {
	return r.result, r.err
}

// TestModelPendingHTTPClient proves authentication, encoding and successful decoding.
func TestModelPendingHTTPClient(t *testing.T) {
	pending := protocol.ModelPendingRevert{SessionResourceID: "s /1", Status: protocol.ModelRevertPending}
	h := &Handler{Authenticator: security.BearerAuthenticator{Token: "test"}, Output: modelPendingRequester{result: protocol.ModelPendingResult{Found: true, Revert: &pending}}}
	server := httptest.NewServer(h)
	defer server.Close()
	api := newBearerAPIClient(server.URL, "test")
	result, err := api.GetModelPending(context.Background(), "e /1", "s /1")
	if err != nil || !result.Found || result.Revert == nil || result.Revert.SessionResourceID != "s /1" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	for _, item := range []struct {
		method string
		path   string
		token  string
		status int
	}{
		{method: http.MethodGet, path: "/api/v1/model-pending?endpoint_id=e&session_resource_id=s", status: http.StatusUnauthorized},
		{method: http.MethodPost, path: "/api/v1/model-pending?endpoint_id=e&session_resource_id=s", token: "test", status: http.StatusMethodNotAllowed},
		{method: http.MethodGet, path: "/api/v1/model-pending", token: "test", status: http.StatusBadRequest},
	} {
		req := httptest.NewRequest(item.method, item.path, nil)
		req.Header.Set("Authorization", "Bearer "+item.token)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != item.status {
			t.Fatalf("%s %s status=%d want=%d body=%s", item.method, item.path, out.Code, item.status, out.Body.String())
		}
	}
}

// TestModelPendingFailureClassification proves each failure keeps its own remedy.
func TestModelPendingFailureClassification(t *testing.T) {
	for _, item := range []struct {
		code   string
		status int
	}{
		{code: protocol.CredentialRejected, status: http.StatusUnauthorized},
		{code: protocol.PolicyDenied, status: http.StatusForbidden},
		{code: "invalid_target", status: http.StatusBadRequest},
		{code: "storage_error", status: http.StatusInternalServerError},
		{code: "endpoint_unavailable", status: http.StatusServiceUnavailable},
	} {
		h := &Handler{Authenticator: security.BearerAuthenticator{Token: "test"}, Output: modelPendingRequester{result: protocol.ModelPendingResult{ErrorCode: item.code}}}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/model-pending?endpoint_id=e&session_resource_id=s", nil)
		req.Header.Set("Authorization", "Bearer test")
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != item.status || !strings.Contains(out.Body.String(), `"`+item.code+`"`) {
			t.Fatalf("code=%q status=%d body=%s", item.code, out.Code, out.Body.String())
		}
	}
}

// TestModelPendingDistinguishesUnknownEndpointFromOffline preserves target diagnostics.
func TestModelPendingDistinguishesUnknownEndpointFromOffline(t *testing.T) {
	store, err := serverstorage.Open(context.Background(), filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.UpsertEndpoint(context.Background(), protocol.Endpoint{EndpointID: "known", InstanceID: "known-1", ConnectionState: "online"}, 1000); err != nil {
		t.Fatal(err)
	}
	h := &Handler{Authenticator: security.BearerAuthenticator{Token: "test"}, Output: modelPendingRequester{err: errors.New("endpoint is offline")}, Store: store}
	for _, item := range []struct {
		endpoint string
		status   int
		code     string
	}{
		{endpoint: "missing", status: http.StatusNotFound, code: "endpoint_not_found"},
		{endpoint: "known", status: http.StatusServiceUnavailable, code: "endpoint_unavailable"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/model-pending?endpoint_id="+item.endpoint+"&session_resource_id=s", nil)
		req.Header.Set("Authorization", "Bearer test")
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != item.status || !strings.Contains(out.Body.String(), `"`+item.code+`"`) {
			t.Fatalf("endpoint=%q status=%d body=%s", item.endpoint, out.Code, out.Body.String())
		}
	}
}
