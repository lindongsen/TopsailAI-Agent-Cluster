package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/tui"
)

// briefColumnsServer serves one online endpoint whose session carries a
// distinctive model name, so the rendered brief table can be asserted by header
// and by value: a header check alone would pass for a column that never reached
// the renderer, and a value check alone would pass for a value printed in another
// column.
func briefColumnsServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			writeListTestEnvelope(w, http.StatusUnauthorized, "unauthorized", nil)
			return
		}
		switch r.URL.Path {
		case "/api/v1/endpoints":
			writeListTestEnvelope(w, http.StatusOK, "success", []protocol.Endpoint{
				{EndpointID: "endpoint-1", DisplayName: "endpoint-1", Hostname: "brief-columns-host", ConnectionState: "online"},
			})
		case "/api/v1/endpoints/endpoint-1/session-state":
			report := listTestInventory("A1")
			report.Sessions[0].ModelName = briefColumnsModel
			report.Sessions[0].CurrentTurnMS = briefColumnsTurnMS()
			writeListTestEnvelope(w, http.StatusOK, "success", report)
		default:
			writeListTestEnvelope(w, http.StatusNotFound, "not found", nil)
		}
	}))
}

// briefColumnsModel is a distinctive model name, so a brief table that prints the
// MODEL column is detectable by value as well as by header.
const briefColumnsModel = "brief-columns-model-name"

// briefColumnsTurnMS is a distinctive turn runtime, so a brief table that prints
// the CTS column is detectable by value as well as by header.
func briefColumnsTurnMS() *int64 {
	value := int64(654000)
	return &value
}

// briefColumnsHeader returns the rendered header line, so a test asserts the
// printed column set instead of the layout decision that produced it.
func briefColumnsHeader(t *testing.T, output string) string {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "NO") && strings.Contains(line, "SESSION_NAME") {
			return line
		}
	}
	t.Fatalf("no header line in output: %q", output)
	return ""
}

// runBriefColumns renders one standalone list spelling against the fixture server.
func runBriefColumns(t *testing.T, serverURL string, tail ...string) string {
	t.Helper()
	args := append([]string{"--server-url", serverURL, "--token", "test-token", "--auth-mode", "bearer"}, tail...)
	var output, diagnostics strings.Builder
	if err := runWithIO(args, strings.NewReader(""), &output, &diagnostics, false, nil); err != nil {
		t.Fatalf("%v failed: %v diagnostics=%q", tail, err, diagnostics.String())
	}
	return output.String()
}

// TestStandaloneBriefOmitsModelAndEndpointByDefault proves the standalone brief
// table drops MODEL and ENDPOINT, so the default matches the interactive surface.
// CTS is asserted present by header and by value, because the turn runtime is a
// runtime fact the brief set carries.
func TestStandaloneBriefOmitsModelAndEndpointByDefault(t *testing.T) {
	server := briefColumnsServer(t)
	defer server.Close()
	output := runBriefColumns(t, server.URL, tui.ListBriefAlias)
	header := briefColumnsHeader(t, output)
	for _, unwanted := range []string{"MODEL", "ENDPOINT"} {
		if strings.Contains(header, unwanted) {
			t.Fatalf("brief header %q still prints %q", header, unwanted)
		}
	}
	if !strings.Contains(header, "CTS") {
		t.Fatalf("brief header %q is missing CTS", header)
	}
	if strings.Contains(output, briefColumnsModel) {
		t.Fatalf("brief table printed the model value by default: %q", output)
	}
	if !strings.Contains(output, "654s") {
		t.Fatalf("brief table did not print the reported turn runtime: %q", output)
	}
}

// TestStandaloneBriefModelFlagRestoresTheModelColumn proves the human's --model
// spelling reaches the standalone renderer, and that ENDPOINT stays absent because
// it was not asked for.
func TestStandaloneBriefModelFlagRestoresTheModelColumn(t *testing.T) {
	server := briefColumnsServer(t)
	defer server.Close()
	output := runBriefColumns(t, server.URL, tui.ListBriefAlias, "--model")
	header := briefColumnsHeader(t, output)
	if !strings.Contains(header, "MODEL") {
		t.Fatalf("brief --model header %q is missing MODEL", header)
	}
	if strings.Contains(header, "ENDPOINT") {
		t.Fatalf("brief --model header %q printed ENDPOINT without asking for it", header)
	}
	if !strings.Contains(output, briefColumnsModel) {
		t.Fatalf("brief --model table did not print the model name: %q", output)
	}
}

// TestStandaloneBriefShowEndpointFlagRestoresTheEndpointColumn proves the
// ENDPOINT column is opt-in through --show-endpoint, the spelling chosen because
// the global --endpoint <id> option already selects one endpoint.
func TestStandaloneBriefShowEndpointFlagRestoresTheEndpointColumn(t *testing.T) {
	server := briefColumnsServer(t)
	defer server.Close()
	output := runBriefColumns(t, server.URL, tui.ListBriefAlias, "--show-endpoint")
	header := briefColumnsHeader(t, output)
	if !strings.Contains(header, "ENDPOINT") {
		t.Fatalf("brief --show-endpoint header %q is missing ENDPOINT", header)
	}
	if strings.Contains(header, "MODEL") {
		t.Fatalf("brief --show-endpoint header %q printed MODEL without asking for it", header)
	}
	if !strings.Contains(output, "brief-columns-host") {
		t.Fatalf("brief --show-endpoint table did not print the endpoint hostname: %q", output)
	}
}

// TestStandaloneBriefJSONIsUnchangedByTheColumnFlags proves the opt-in flags are a
// rendering choice only: the JSON document still carries the model name and the
// endpoint, because a machine consumer reads fields rather than columns.
func TestStandaloneBriefJSONIsUnchangedByTheColumnFlags(t *testing.T) {
	server := briefColumnsServer(t)
	defer server.Close()
	output := runBriefColumns(t, server.URL, tui.ListBriefAlias, "--json")
	var document []map[string]any
	if err := json.Unmarshal([]byte(output), &document); err != nil {
		t.Fatalf("brief --json is not a JSON document: %v output=%q", err, output)
	}
	if len(document) != 1 {
		t.Fatalf("brief --json rows=%d want=1 output=%q", len(document), output)
	}
	if !strings.Contains(output, briefColumnsModel) {
		t.Fatalf("brief --json dropped the model name: %q", output)
	}
	if !strings.Contains(output, "endpoint-1") {
		t.Fatalf("brief --json dropped the endpoint identity: %q", output)
	}
}
