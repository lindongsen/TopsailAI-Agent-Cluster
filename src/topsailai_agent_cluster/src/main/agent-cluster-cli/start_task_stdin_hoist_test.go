package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// taskSentinelServer serves the minimum surface a standalone start needs and
// records every admitted payload, so a test can prove which task text actually
// reached the Endpoint through the real entry point.
type taskSentinelServer struct {
	mu       sync.Mutex
	payloads []string
	server   *httptest.Server
}

// newTaskSentinelServer starts the recording Server and closes it with the test.
func newTaskSentinelServer(t *testing.T) *taskSentinelServer {
	t.Helper()
	fixture := &taskSentinelServer{}
	fixture.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			writeListTestEnvelope(w, http.StatusUnauthorized, "unauthorized", nil)
			return
		}
		switch {
		case r.URL.Path == "/api/v1/endpoints/endpoint-1/capabilities":
			writeListTestEnvelope(w, http.StatusOK, "success", protocol.CapabilityDescriptor{
				Revision: "rev-1",
				Capabilities: []protocol.Capability{
					{Name: protocol.OperationAgentStart, Version: "v1"},
				},
			})
		case r.URL.Path == "/api/v1/commands" && r.Method == http.MethodPost:
			var intent protocol.ImmutableIntent
			_ = json.NewDecoder(r.Body).Decode(&intent)
			fixture.record(string(intent.Payload))
			writeListTestEnvelope(w, http.StatusAccepted, "accepted", map[string]any{
				"command_id": intent.CommandID,
				"status":     string(protocol.StatusDispatched),
			})
		case strings.HasPrefix(r.URL.Path, "/api/v1/commands/"):
			writeListTestEnvelope(w, http.StatusOK, "success", map[string]any{
				"command_id":       strings.TrimPrefix(r.URL.Path, "/api/v1/commands/"),
				"status":           string(protocol.StatusFinished),
				"effect_certainty": string(protocol.EffectAcknowledged),
			})
		case r.URL.Path == "/api/v1/endpoints/endpoint-1/session-state/refresh" && r.Method == http.MethodPost:
			writeListTestEnvelope(w, http.StatusOK, "success", listTestInventory("res-1"))
		case r.URL.Path == "/api/v1/endpoints/endpoint-1/session-state":
			writeListTestEnvelope(w, http.StatusOK, "success", listTestInventory("res-1"))
		case r.URL.Path == "/api/v1/endpoints":
			writeListTestEnvelope(w, http.StatusOK, "success", []protocol.Endpoint{
				{EndpointID: "endpoint-1", DisplayName: "endpoint-1", ConnectionState: "online"},
			})
		default:
			writeListTestEnvelope(w, http.StatusNotFound, "not found", nil)
		}
	}))
	t.Cleanup(fixture.server.Close)
	return fixture
}

// record stores one admitted payload document.
func (f *taskSentinelServer) record(payload string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.payloads = append(f.payloads, payload)
}

// recorded returns the admitted payload documents in arrival order.
func (f *taskSentinelServer) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.payloads...)
}

// TestStartTrailingTaskSentinelReadsStdin proves a trailing "--task -" reaches
// the stdin reader through the real entry point, not only through the flag set.
//
// The hoist rewrite runs before flag.Parse, so the pair must travel together.
// When "-" was read as a positional instead of the option's value, "--task" was
// hoisted alone and "-" landed in the positional task slot, and the command
// failed with the positional-conflict error instead of reading the piped block.
// The unit test that called hoistTrailingFlags directly did not exercise the
// parse that follows it, so that gap stayed invisible.
func TestStartTrailingTaskSentinelReadsStdin(t *testing.T) {
	fixture := newTaskSentinelServer(t)
	args := []string{
		"--server-url", fixture.server.URL, "--token", "test-token", "--auth-mode", "bearer",
		"--yes", "--profile", "p", "--profile-revision", "r",
		"start", "endpoint-1", "res-1", "--task", "-",
	}
	var output, diagnostics strings.Builder
	if err := runWithIO(args, strings.NewReader("block from stdin\nEOF\n"), &output, &diagnostics, false, nil); err != nil {
		t.Fatalf("start --task - failed: %v diagnostics=%q", err, diagnostics.String())
	}
	recorded := fixture.recorded()
	if len(recorded) != 1 {
		t.Fatalf("admitted payload count=%d want 1", len(recorded))
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(recorded[0]), &payload); err != nil {
		t.Fatalf("payload=%s error=%v", recorded[0], err)
	}
	if got, want := payload["task"], "block from stdin"; got != want {
		t.Fatalf("task=%q want=%q", got, want)
	}
	if !strings.Contains(output.String(), "block from stdin") {
		t.Fatalf("accepted block was not echoed: %q", output.String())
	}
}

// TestStartTrailingTaskSentinelStillRejectsPositionalTask proves the hoist fix
// did not weaken the guard that refuses two ways to state one value: a
// positional task beside a trailing "--task -" stays refused, and nothing is
// admitted.
func TestStartTrailingTaskSentinelStillRejectsPositionalTask(t *testing.T) {
	fixture := newTaskSentinelServer(t)
	args := []string{
		"--server-url", fixture.server.URL, "--token", "test-token", "--auth-mode", "bearer",
		"--yes", "--profile", "p", "--profile-revision", "r",
		"start", "endpoint-1", "res-1", "positional task", "--task", "-",
	}
	var output, diagnostics strings.Builder
	err := runWithIO(args, strings.NewReader(""), &output, &diagnostics, false, nil)
	if err == nil {
		t.Fatal("start with both a positional task and --task - unexpectedly succeeded")
	}
	if !strings.Contains(err.Error(), "start accepts either --task or a positional task") {
		t.Fatalf("error=%q want the positional-conflict refusal", err.Error())
	}
	if got := fixture.recorded(); len(got) != 0 {
		t.Fatalf("refused invocation admitted %d payloads: %v", len(got), got)
	}
}

// TestTrailingBareDashStaysPositional proves the sentinel rule is scoped to an
// option's value: a bare "-" that no option claims is still a positional, not a
// hoisted option, and the option before it does not swallow an unrelated "--yes".
func TestTrailingBareDashStaysPositional(t *testing.T) {
	got := hoistTrailingFlags([]string{"send", "ep", "res", "-", "--yes"})
	want := []string{"--yes", "send", "ep", "res", "-"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("hoistTrailingFlags=%v want=%v", got, want)
	}
}
