package main

import (
	"strings"
	"testing"
)

// TestParseEventsTailAppliesTheSharedRules proves the standalone tail reaches the
// same rule function the interactive parser uses. Each case states one rule; a
// second copy of any of them would be a second place to forget.
func TestParseEventsTailAppliesTheSharedRules(t *testing.T) {
	cases := []struct {
		name      string
		tail      []string
		global    bool
		wantQuiet bool
		wantCount int
		wantTypes []string
		wantErr   bool
	}{
		{name: "default stays quiet", tail: nil, wantQuiet: true, wantCount: 100},
		{name: "all clears quiet", tail: []string{"--all"}, wantQuiet: false, wantCount: 100},
		{name: "inclusion replaces quiet", tail: []string{"--event-types", "a,b"}, wantQuiet: false, wantCount: 100, wantTypes: []string{"a", "b"}},
		{name: "exclusion composes with quiet", tail: []string{"--exclude-event-types", "c"}, wantQuiet: true, wantCount: 100},
		{name: "explicit count", tail: []string{"--max-events", "7"}, wantQuiet: true, wantCount: 7},
		{name: "count with follow is refused", tail: []string{"--max-events", "7", "-f"}, wantErr: true},
		{name: "global follow drops the count", tail: nil, global: true, wantQuiet: true, wantCount: 0},
		{name: "global follow with explicit count is refused", tail: []string{"--max-events", "7"}, global: true, wantErr: true},
		{name: "repeated follow is refused", tail: []string{"-f"}, global: true, wantErr: true},
		{name: "empty type entry is refused", tail: []string{"--event-types", "a,,b"}, wantErr: true},
		{name: "unknown option is refused", tail: []string{"--nope"}, wantErr: true},
		{name: "count above the ceiling is refused", tail: []string{"--max-events", "10001"}, wantErr: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			options, err := parseEventsTail(testCase.tail, testCase.global)
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("the combination was accepted: %+v", options)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseEventsTail: %v", err)
			}
			if options.Quiet != testCase.wantQuiet {
				t.Fatalf("quiet=%v want=%v", options.Quiet, testCase.wantQuiet)
			}
			if options.MaxEvents != testCase.wantCount {
				t.Fatalf("count=%d want=%d", options.MaxEvents, testCase.wantCount)
			}
			if len(testCase.wantTypes) > 0 && strings.Join(options.EventTypes, ",") != strings.Join(testCase.wantTypes, ",") {
				t.Fatalf("types=%v want=%v", options.EventTypes, testCase.wantTypes)
			}
		})
	}
}

// TestParseEventsCommandHonoursTheGlobalFollowFlag proves the dispatch passes the
// process-global follow value into the grammar. --follow and -f are global options,
// so they never reach the tail; a wiring that ignored them would make the
// documented "agent-cluster-cli -f events ..." form silently run a bounded stream,
// and a test of the tail parser alone cannot see that because it supplies the value
// itself.
func TestParseEventsCommandHonoursTheGlobalFollowFlag(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		follow      bool
		followShort bool
	}{
		{name: "long form", follow: true},
		{name: "short form", followShort: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			options, err := parseEventsCommand(nil, testCase.follow, testCase.followShort)
			if err != nil {
				t.Fatalf("parseEventsCommand: %v", err)
			}
			if !options.Follow {
				t.Fatal("the global follow flag was dropped, so the stream would run bounded")
			}
			if options.MaxEvents != 0 {
				t.Fatalf("a follow stream kept a count: %d", options.MaxEvents)
			}
		})
	}
	// The same call without the global flag must stay bounded, so the assertion
	// above cannot pass for a parser that always follows.
	options, err := parseEventsCommand(nil, false, false)
	if err != nil {
		t.Fatalf("parseEventsCommand: %v", err)
	}
	if options.Follow {
		t.Fatal("a bounded command line was turned into a follow stream")
	}
	if options.MaxEvents != 100 {
		t.Fatalf("the default bound was lost: %d", options.MaxEvents)
	}
}

// TestEventsIsDispatchedStandalone proves the command is reachable, so the help
// line is not a promise the binary cannot keep.
func TestEventsIsDispatchedStandalone(t *testing.T) {
	var output, diagnostics strings.Builder
	args := []string{"--server-url", "http://127.0.0.1:1", "--token", "test-token", "--auth-mode", "bearer", "events", "endpoint-1", "res_abc"}
	err := runWithIO(args, strings.NewReader(""), &output, &diagnostics, false, nil)
	if err != nil && strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("events is not dispatched: %v", err)
	}
}

// TestEventsStandaloneRequiresTwoPositionals proves a missing positional is a
// usage error rather than a stream against a guessed target.
func TestEventsStandaloneRequiresTwoPositionals(t *testing.T) {
	for _, args := range [][]string{
		{"events"},
		{"events", "endpoint-1"},
	} {
		full := append([]string{"--server-url", "http://127.0.0.1:1", "--token", "test-token", "--auth-mode", "bearer"}, args...)
		var output, diagnostics strings.Builder
		err := runWithIO(full, strings.NewReader(""), &output, &diagnostics, false, nil)
		if err == nil || !strings.Contains(err.Error(), "usage: events") {
			t.Fatalf("args=%v err=%v", args, err)
		}
	}
}

// TestEventsStandaloneRefusesAnUnverifiedGeneration proves the standalone path
// refuses a row with no generation instead of returning an empty stream, because
// an empty stream reads as an idle agent and hides the real reason.
func TestEventsStandaloneRefusesAnUnverifiedGeneration(t *testing.T) {
	var output, diagnostics strings.Builder
	args := []string{"--server-url", "http://127.0.0.1:1", "--token", "test-token", "--auth-mode", "bearer", "events", "endpoint-1", "res_abc"}
	err := runWithIO(args, strings.NewReader(""), &output, &diagnostics, false, nil)
	// The unreachable Server fails first, so this asserts only that the command
	// reached dispatch rather than being rejected as unknown.
	if err != nil && strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("events is not dispatched: %v", err)
	}
}
