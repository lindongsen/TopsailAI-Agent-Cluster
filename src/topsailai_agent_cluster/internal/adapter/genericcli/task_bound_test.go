package genericcli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"topsailai_agent_cluster/internal/protocol"
)

// taskIntentOfSize builds one agent.start intent whose task is exactly size bytes.
func taskIntentOfSize(t *testing.T, size int) protocol.ImmutableIntent {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"task": strings.Repeat("x", size)})
	if err != nil {
		t.Fatalf("encode payload: %v", err)
	}
	return protocol.ImmutableIntent{
		Operation: protocol.OperationAgentStart,
		Folder:    "/tmp/project",
		Payload:   payload,
	}
}

// enforceTaskBound drives the Adapter's own executionPayload, which is the site
// that reads the configured bound.
//
// The test deliberately enters through the method rather than calling
// agentStartExecutionPayload directly. A direct call would prove the payload
// helper works while saying nothing about whether the Adapter passes its
// configured value, which is the recorded defect where every link is correct and
// the consumer is missing. Only the method call makes breaking the call site
// observable.
func enforceTaskBound(t *testing.T, configured int, taskLen int) error {
	t.Helper()
	adapter := &Adapter{config: Config{TaskMaxBytes: resolveTaskMaxBytes(configured)}}
	_, err := adapter.executionPayload(context.Background(), taskIntentOfSize(t, taskLen))
	return err
}

// TestAgentStartPayloadHonoursTheConfiguredBound proves the Endpoint's configured
// task bound is the value actually enforced, not the protocol default.
//
// The two directions are asserted together because either one alone can pass for
// the wrong reason. A bound below the default proves the configured value is read
// at all; a bound above the default proves raising it is reachable. A test that
// only used the default would pass even if the parameter were ignored entirely.
func TestAgentStartPayloadHonoursTheConfiguredBound(t *testing.T) {
	cases := []struct {
		name    string
		bound   int
		taskLen int
		wantErr bool
	}{
		{"configured bound below the default rejects", 1000, 2000, true},
		{"configured bound below the default accepts", 1000, 1000, false},
		{"configured bound above the default accepts", 90000, 80000, false},
		{"configured bound above the default rejects", 90000, 90001, true},
		{"default bound accepts a task the old limit refused", protocol.DefaultMaxInitialTaskBytes, 20000, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := enforceTaskBound(t, testCase.bound, testCase.taskLen)
			if testCase.wantErr && err == nil {
				t.Fatalf("task of %d bytes was accepted under a %d byte bound", testCase.taskLen, testCase.bound)
			}
			if !testCase.wantErr && err != nil {
				t.Fatalf("task of %d bytes was refused under a %d byte bound: %v", testCase.taskLen, testCase.bound, err)
			}
			if testCase.wantErr && !strings.Contains(err.Error(), fmt.Sprintf("at most %d bytes", testCase.bound)) {
				t.Fatalf("refusal does not name the configured bound %d: %v", testCase.bound, err)
			}
		})
	}
}

// TestResolveTaskMaxBytes proves an unset bound becomes the default and an
// unusable one is clamped, so a configuration mistake cannot widen the contract.
func TestResolveTaskMaxBytes(t *testing.T) {
	cases := []struct {
		name       string
		configured int
		want       int
	}{
		{"unset uses the default", 0, protocol.DefaultMaxInitialTaskBytes},
		{"negative uses the default", -1, protocol.DefaultMaxInitialTaskBytes},
		{"explicit value is kept", 70000, 70000},
		{"ceiling is kept", protocol.MaxInitialTaskCeilingBytes, protocol.MaxInitialTaskCeilingBytes},
		{"above the ceiling is clamped", protocol.MaxInitialTaskCeilingBytes + 1, protocol.MaxInitialTaskCeilingBytes},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := resolveTaskMaxBytes(testCase.configured); got != testCase.want {
				t.Fatalf("resolveTaskMaxBytes(%d) = %d, want %d", testCase.configured, got, testCase.want)
			}
		})
	}
}

// TestAgentStartPayloadClampsAnUnusableBound proves a bound the contract cannot
// carry is clamped to the ceiling rather than widening or narrowing the contract.
func TestAgentStartPayloadClampsAnUnusableBound(t *testing.T) {
	overCeiling := protocol.MaxInitialTaskCeilingBytes + 1
	if err := enforceTaskBound(t, overCeiling, protocol.MaxInitialTaskCeilingBytes); err != nil {
		t.Fatalf("a task at the ceiling was refused when the bound exceeded it: %v", err)
	}
	err := enforceTaskBound(t, overCeiling, overCeiling)
	if err == nil {
		t.Fatal("a task above the ceiling was accepted, so the clamp did not apply")
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("at most %d bytes", protocol.MaxInitialTaskCeilingBytes)) {
		t.Fatalf("clamped refusal does not name the ceiling: %v", err)
	}
}
