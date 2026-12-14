package tui

import (
	"bytes"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// TestFollowTerminalPrintsTheEndpointMessage proves the Endpoint's own reason is
// shown under the code.
//
// The reported symptom was a bare `follow ended: adapter_busy`, which named the
// classification but not the bound that refused. The code stays the
// classification; the message only explains it.
func TestFollowTerminalPrintsTheEndpointMessage(t *testing.T) {
	var buffer bytes.Buffer
	renderFollowTerminal(&buffer, protocol.OutputFollowRecord{
		End:       true,
		ErrorCode: protocol.AdapterBusy,
		Message:   "provider adapter capacity exhausted: follow limit 8 after 5s",
	}, ColorPolicy{}, false)

	rendered := buffer.String()
	if !strings.Contains(rendered, "follow ended: adapter_busy") {
		t.Fatalf("rendered = %q, want the code line", rendered)
	}
	if !strings.Contains(rendered, "follow limit 8 after 5s") {
		t.Fatalf("rendered = %q, want the Endpoint's own reason", rendered)
	}
}

// TestFollowTerminalHintsAtABoundedSnapshotOnCapacityRefusal proves a full pool
// tells the operator what to do instead of leaving them to retry blindly.
//
// The stream is deliberately not degraded into a snapshot: a snapshot presented
// as a stream looks complete while missing everything written after it. The hint
// names the bounded read instead, so the operator chooses it knowingly.
func TestFollowTerminalHintsAtABoundedSnapshotOnCapacityRefusal(t *testing.T) {
	var buffer bytes.Buffer
	renderFollowTerminal(&buffer, protocol.OutputFollowRecord{
		End:       true,
		ErrorCode: protocol.AdapterBusy,
	}, ColorPolicy{}, false)

	rendered := buffer.String()
	if !strings.Contains(rendered, "logs -n") {
		t.Fatalf("rendered = %q, want the bounded snapshot hint", rendered)
	}
	if !strings.Contains(rendered, "follow pool is full") {
		t.Fatalf("rendered = %q, want the hint to name the cause", rendered)
	}
}

// TestFollowTerminalOmitsTheHintForOtherFailures proves the hint is specific.
//
// A hint printed for every failure would tell an operator to take a bounded
// snapshot when the real problem is a provider fault, which sends them to the
// wrong remedy.
func TestFollowTerminalOmitsTheHintForOtherFailures(t *testing.T) {
	var buffer bytes.Buffer
	renderFollowTerminal(&buffer, protocol.OutputFollowRecord{
		End:       true,
		ErrorCode: "provider_error",
	}, ColorPolicy{}, false)

	rendered := buffer.String()
	if strings.Contains(rendered, "logs -n") {
		t.Fatalf("rendered = %q, want no snapshot hint for a provider fault", rendered)
	}
}

// TestFollowTerminalOmitsTheMessageLineWhenEmpty proves a clean end and an
// unexplained failure keep their previous single-line shape.
func TestFollowTerminalOmitsTheMessageLineWhenEmpty(t *testing.T) {
	var buffer bytes.Buffer
	renderFollowTerminal(&buffer, protocol.OutputFollowRecord{End: true}, ColorPolicy{}, false)

	if got := buffer.String(); got != "log.follow> follow ended\n" {
		t.Fatalf("rendered = %q, want exactly the clean end line", got)
	}
}
