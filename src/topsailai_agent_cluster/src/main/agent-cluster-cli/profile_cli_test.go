package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// launchProfileRecorder serves the endpoints list and records every path the
// standalone surface requests.
//
// The endpoints list is served because the profile command resolves its endpoint
// first, so an unreachable Server would fail before the interesting request. The
// recorded paths are the evidence that the command reached the launch catalog rather
// than some other read with the same arity.
type launchProfileRecorder struct {
	mu    sync.Mutex
	paths []string
}

func (r *launchProfileRecorder) record(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = append(r.paths, path)
}

// requested reports whether any recorded path contains the given fragment.
func (r *launchProfileRecorder) requested(fragment string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, path := range r.paths {
		if strings.Contains(path, fragment) {
			return true
		}
	}
	return false
}

// launchProfileServer serves one online endpoint and answers the launch catalog with
// the given document.
//
// The catalog is served from a parameter rather than a constant so one fixture can
// express a populated catalog, an empty catalog and a refusal without a second server.
func launchProfileServer(t *testing.T, options protocol.LaunchOptions) (*httptest.Server, *launchProfileRecorder) {
	t.Helper()
	recorder := &launchProfileRecorder{}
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
		case "/api/v1/launch-options":
			writeListTestEnvelope(w, http.StatusOK, "success", options)
		default:
			writeListTestEnvelope(w, http.StatusNotFound, "not found", nil)
		}
	}))
	t.Cleanup(server.Close)
	return server, recorder
}

// runLaunchProfileSurface executes one standalone invocation against the fixture.
func runLaunchProfileSurface(t *testing.T, server *httptest.Server, args ...string) (string, error) {
	t.Helper()
	var output, diagnostics strings.Builder
	full := append([]string{"--server-url", server.URL, "--token", "test-token", "--auth-mode", "bearer"}, args...)
	err := runWithIO(full, strings.NewReader(""), &output, &diagnostics, false, nil)
	return output.String(), err
}

// populatedLaunchCatalog is the catalog a start-capable endpoint answers with.
func populatedLaunchCatalog() protocol.LaunchOptions {
	return protocol.LaunchOptions{Handlers: []protocol.LaunchHandler{{
		AdapterID:       "topsailai-local",
		LaunchProfileID: "res_5e008617bdff66ddb4a97da1741921de",
		DisplayName:     "TopsailAI",
		Revision:        "topsailai-launch-v1",
	}}}
}

// TestProfileReadsTheLaunchCatalog proves "profile" reaches the launch catalog read.
//
// The command exists because start requires a launch profile identifier that no other
// surface reported, so a dispatcher that accepted the word but read something else
// would leave the gap open while looking fixed. Only the requested path distinguishes
// the catalog read from any other endpoint read.
func TestProfileReadsTheLaunchCatalog(t *testing.T) {
	server, recorder := launchProfileServer(t, populatedLaunchCatalog())
	if _, err := runLaunchProfileSurface(t, server, "profile", "endpoint-1"); err != nil {
		t.Fatalf("profile failed: %v", err)
	}
	if !recorder.requested("/api/v1/launch-options") {
		t.Fatalf("profile did not read the launch catalog; requested paths: %v", recorder.paths)
	}
}

// TestProfileRendersTheIdentifierAndRevision proves the rendered table carries the
// pair start requires.
//
// The identifier is the answer, not an internal detail, so it must be visible in the
// human table as well as in JSON. A table that omitted it would force the operator to
// re-run the command with --json to obtain the value the command exists to report.
func TestProfileRendersTheIdentifierAndRevision(t *testing.T) {
	server, _ := launchProfileServer(t, populatedLaunchCatalog())
	output, err := runLaunchProfileSurface(t, server, "profile", "endpoint-1")
	if err != nil {
		t.Fatalf("profile failed: %v", err)
	}
	if !strings.Contains(output, "LAUNCH_PROFILE_ID") {
		t.Fatalf("profile did not render the identifier column:\n%s", output)
	}
	if !strings.Contains(output, "res_5e008617bdff66ddb4a97da1741921de") {
		t.Fatalf("profile did not render the launch profile identifier:\n%s", output)
	}
	if !strings.Contains(output, "topsailai-launch-v1") {
		t.Fatalf("profile did not render the revision start requires:\n%s", output)
	}
	if !strings.Contains(output, "TopsailAI") {
		t.Fatalf("profile did not render the display name:\n%s", output)
	}
}

// TestProfileJSONCarriesThePair proves --json carries the identifier and revision a
// script must pass to start.
//
// A script cannot read a rendered table, so the JSON document is the surface that
// closes the gap for a multiplexer-driven launch.
func TestProfileJSONCarriesThePair(t *testing.T) {
	server, _ := launchProfileServer(t, populatedLaunchCatalog())
	output, err := runLaunchProfileSurface(t, server, "--json", "profile", "endpoint-1")
	if err != nil {
		t.Fatalf("profile --json failed: %v", err)
	}
	for _, want := range []string{"res_5e008617bdff66ddb4a97da1741921de", "topsailai-launch-v1", "topsailai-local", "endpoint-1"} {
		if !strings.Contains(output, want) {
			t.Fatalf("profile --json dropped %q:\n%s", want, output)
		}
	}
}

// TestProfileStatesAnEmptyCatalogPlainly proves an endpoint that offers no launch
// profile is reported as a statement rather than an empty table.
//
// An empty table looks like a rendering fault, and the remedy is to configure an
// adapter rather than to retry, so the two outcomes must not look alike.
func TestProfileStatesAnEmptyCatalogPlainly(t *testing.T) {
	server, _ := launchProfileServer(t, protocol.LaunchOptions{Handlers: []protocol.LaunchHandler{}})
	output, err := runLaunchProfileSurface(t, server, "profile", "endpoint-1")
	if err != nil {
		t.Fatalf("profile failed on an empty catalog: %v", err)
	}
	if !strings.Contains(output, "offers no launch profile") {
		t.Fatalf("profile did not state an empty catalog plainly:\n%s", output)
	}
	if strings.Contains(output, "LAUNCH_PROFILE_ID") {
		t.Fatalf("profile rendered a table for an empty catalog:\n%s", output)
	}
}

// TestProfileReportsAnUnsupportedCatalogAsAConfigurationFact proves the unsupported
// code is reported as a configuration fact rather than a generic failure.
//
// The endpoint is healthy and simply has no adapter that can start an agent, so
// reporting a provider error would send the operator to investigate a provider that is
// behaving correctly and would hide the real remedy.
func TestProfileReportsAnUnsupportedCatalogAsAConfigurationFact(t *testing.T) {
	server, _ := launchProfileServer(t, protocol.LaunchOptions{ErrorCode: protocol.LaunchUnsupported})
	_, err := runLaunchProfileSurface(t, server, "profile", "endpoint-1")
	if err == nil {
		t.Fatal("profile accepted an unsupported catalog")
	}
	if !strings.Contains(err.Error(), "no configured adapter can start an agent") {
		t.Fatalf("profile reported an unsupported catalog with an unrelated message: %v", err)
	}
}

// TestProfileRequiresAnEndpoint proves the standalone form refuses to guess a machine.
//
// A launch profile belongs to one endpoint, so a fleet-wide answer would have to invent
// which machine the caller meant. The refusal must happen before any request, so no
// path may be recorded.
func TestProfileRequiresAnEndpoint(t *testing.T) {
	server, recorder := launchProfileServer(t, populatedLaunchCatalog())
	_, err := runLaunchProfileSurface(t, server, "profile")
	if err == nil {
		t.Fatal("profile accepted an invocation with no endpoint")
	}
	if !strings.Contains(err.Error(), "usage: profile") {
		t.Fatalf("profile refused a missing endpoint with an unrelated message: %v", err)
	}
	if recorder.requested("/api/v1/launch-options") {
		t.Fatalf("profile read a catalog without an endpoint; requested paths: %v", recorder.paths)
	}
}

// TestStartStillRequiresBothFlags proves the new surface did not relax the launch
// contract it exists to serve.
//
// The gap was that start requires a profile and a revision while nothing reported
// them. Making the catalog readable must not make start accept a launch without the
// pair, because the pair is what proves which profile the caller meant.
func TestStartStillRequiresBothFlags(t *testing.T) {
	server, _ := launchProfileServer(t, populatedLaunchCatalog())
	_, err := runLaunchProfileSurface(t, server, "--yes", "start", "endpoint-1", "/tmp/project")
	if err == nil {
		t.Fatal("start accepted a launch with no profile")
	}
	if !strings.Contains(err.Error(), "start requires --profile and --profile-revision") {
		t.Fatalf("start refused a missing profile with an unrelated message: %v", err)
	}
}
