package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// personalizationSurfaceRecorder serves the endpoints list and records every
// personalization path the standalone surface requests.
type personalizationSurfaceRecorder struct {
	mu    sync.Mutex
	paths []string
}

func (r *personalizationSurfaceRecorder) record(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = append(r.paths, path)
}

// personalizationSurfaceServer serves one online endpoint and answers the
// personalization read with one readable file and one unreadable file, so a
// command reaches its read instead of failing on the endpoint lookup.
func personalizationSurfaceServer(t *testing.T) (*httptest.Server, *personalizationSurfaceRecorder) {
	t.Helper()
	recorder := &personalizationSurfaceRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder.record(r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer test-token" {
			writeListTestEnvelope(w, http.StatusUnauthorized, "unauthorized", nil)
			return
		}
		switch r.URL.Path {
		case "/api/v1/endpoints":
			writeListTestEnvelope(w, http.StatusOK, "success", []protocol.Endpoint{
				{EndpointID: "endpoint-1", DisplayName: "endpoint-1", ConnectionState: "online"},
			})
		case "/api/v1/personalization":
			writeListTestEnvelope(w, http.StatusOK, "success", protocol.Personalization{
				Files: []protocol.PersonalizationFile{
					{Path: "/p/ac.endpoint-1.md", SizeBytes: 11, Readable: true, Content: "# personalization\n"},
					{Path: "/p/absent.md", SizeBytes: -1, ReadError: "no such file"},
				},
				ObservedAtMS: 1794470400000,
			})
		default:
			writeListTestEnvelope(w, http.StatusNotFound, "not found", nil)
		}
	}))
	t.Cleanup(server.Close)
	return server, recorder
}

// runPersonalizationSurface executes one standalone invocation against the fixture.
func runPersonalizationSurface(t *testing.T, server *httptest.Server, args ...string) (string, error) {
	t.Helper()
	var output, diagnostics strings.Builder
	full := append([]string{"--server-url", server.URL, "--token", "test-token", "--auth-mode", "bearer"}, args...)
	err := runWithIO(full, strings.NewReader(""), &output, &diagnostics, false, nil)
	return output.String(), err
}

// TestPersonalizationReadsThePersonalizationSeam proves the standalone command
// reaches the personalization route rather than any other Endpoint-scoped read.
func TestPersonalizationReadsThePersonalizationSeam(t *testing.T) {
	server, recorder := personalizationSurfaceServer(t)
	if _, err := runPersonalizationSurface(t, server, "personalization", "endpoint-1"); err != nil {
		t.Fatalf("personalization failed: %v", err)
	}
	found := false
	for _, path := range recorder.paths {
		if path == "/api/v1/personalization" {
			found = true
		}
	}
	if !found {
		t.Fatalf("personalization did not read the personalization seam; requested paths: %v", recorder.paths)
	}
}

// TestPersonalizationRendersTableAndBodies proves the rendered bytes carry both
// the configured files and the body of the readable one.
func TestPersonalizationRendersTableAndBodies(t *testing.T) {
	server, _ := personalizationSurfaceServer(t)
	output, err := runPersonalizationSurface(t, server, "personalization", "endpoint-1")
	if err != nil {
		t.Fatalf("personalization failed: %v", err)
	}
	for _, want := range []string{"PATH", "READABLE", "/p/ac.endpoint-1.md", "/p/absent.md", "# personalization"} {
		if !strings.Contains(output, want) {
			t.Fatalf("rendered output omits %q:\n%s", want, output)
		}
	}
}

// TestPersonalizationJSONCarriesTheDocument proves --json keeps the machine-readable
// form, including the unreadable entry and its reason.
func TestPersonalizationJSONCarriesTheDocument(t *testing.T) {
	server, _ := personalizationSurfaceServer(t)
	output, err := runPersonalizationSurface(t, server, "--json", "personalization", "endpoint-1")
	if err != nil {
		t.Fatalf("personalization --json failed: %v", err)
	}
	for _, want := range []string{`"path": "/p/ac.endpoint-1.md"`, `"readable": true`, `"read_error": "no such file"`} {
		if !strings.Contains(output, want) {
			t.Fatalf("json output omits %s:\n%s", want, output)
		}
	}
}

// TestPersonalizationRequiresAnEndpoint proves the command refuses a missing
// endpoint rather than guessing one, because personalization belongs to one machine.
func TestPersonalizationRequiresAnEndpoint(t *testing.T) {
	server, _ := personalizationSurfaceServer(t)
	if _, err := runPersonalizationSurface(t, server, "personalization"); err == nil {
		t.Fatal("personalization accepted an invocation with no endpoint")
	}
}
