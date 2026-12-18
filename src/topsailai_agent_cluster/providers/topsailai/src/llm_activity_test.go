package main

import (
	"context"
	"encoding/json"
	"testing"
)

const workspaceListCall = "workspace\x00list\x00--json\x00--local\x00--include-runtime"

// discoverActivity runs one discovery response and returns its mapped attributes and calls.
func discoverActivity(t *testing.T, item string) (*sessionAttributes, *scriptedRunner) {
	t.Helper()
	document := `{"items":[` + item + `],"total":1}`
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{workspaceListCall: answer(document)}}
	response := fixedProvider(runner).dispatch(context.Background(), validRequest(functionDiscover))
	if !response.OK || response.Discovery == nil || len(response.Discovery.Observations) != 1 {
		t.Fatalf("response=%+v", response)
	}
	var attributes sessionAttributes
	if err := json.Unmarshal(response.Discovery.Observations[0].Attributes, &attributes); err != nil {
		t.Fatalf("decode attributes: %v", err)
	}
	return &attributes, runner
}

// TestDiscoverMapsWorkspaceListActivity proves all normalized fields come from one row.
func TestDiscoverMapsWorkspaceListActivity(t *testing.T) {
	item := `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"input",` +
		`"llm_request_stat":{"state":"available","requests_per_minute":3,"request_duration_p95_sec":18.2,"request_failures_5m":2,"content_mistakes":12,"content_mistakes_5m":4},` +
		`"tool_stat":{"state":"available","tool_call_failures_5m":3}}`
	attributes, runner := discoverActivity(t, item)
	activity := attributes.LLMActivity
	if activity == nil {
		t.Fatal("measured row reported no LLM activity")
	}
	assertIntPointer(t, "requests_per_minute", activity.RequestsPerMinute, 3)
	if activity.RequestP95MS == nil || *activity.RequestP95MS != 18200 {
		t.Fatalf("request_p95_ms=%v want 18200", activity.RequestP95MS)
	}
	assertIntPointer(t, "request_failures_5m", activity.RequestFailures5M, 2)
	assertIntPointer(t, "tool_call_failures_5m", activity.ToolCallFailures5M, 3)
	assertIntPointer(t, "content_mistakes_5m", activity.ContentMistakes5M, 4)
	if activity.ObservedAtMS != 1700000000123 {
		t.Fatalf("observed_at_ms=%d", activity.ObservedAtMS)
	}
	if len(runner.calls) != 1 || runner.calls[0].args[0] != "workspace" {
		t.Fatalf("discovery calls=%v want one workspace list call", runner.calls)
	}
}

// TestDiscoverPreservesMeasuredZeroAndAbsentFields proves old Providers do not gain zeroes.
func TestDiscoverPreservesMeasuredZeroAndAbsentFields(t *testing.T) {
	item := `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,` +
		`"llm_request_stat":{"state":"available","requests_per_minute":0,"request_duration_p95_sec":null}}`
	attributes, _ := discoverActivity(t, item)
	activity := attributes.LLMActivity
	if activity == nil {
		t.Fatal("measured zero rate was dropped")
	}
	assertIntPointer(t, "requests_per_minute", activity.RequestsPerMinute, 0)
	if activity.RequestP95MS != nil || activity.RequestFailures5M != nil ||
		activity.ToolCallFailures5M != nil || activity.ContentMistakes5M != nil {
		t.Fatalf("missing fields gained measurements: %+v", activity)
	}
}

// TestDiscoverOmitsActivityWhenOldProviderHasNoStatisticBlocks proves compatibility.
func TestDiscoverOmitsActivityWhenOldProviderHasNoStatisticBlocks(t *testing.T) {
	attributes, runner := discoverActivity(t, `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7}`)
	if attributes.LLMActivity != nil {
		t.Fatalf("old Provider row gained activity: %+v", attributes.LLMActivity)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls=%v want one workspace list call", runner.calls)
	}
}

// TestDiscoverKeepsValidBlocksWhenAnotherStatisticBlockFails proves row isolation.
func TestDiscoverKeepsValidBlocksWhenAnotherStatisticBlockFails(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		item  string
		check func(*testing.T, *llmActivityFact)
	}{
		{
			name: "unavailable request block keeps tool failures",
			item: `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,` +
				`"llm_request_stat":{"state":"unavailable","reason":"snapshot_failed"},` +
				`"tool_stat":{"state":"available","tool_call_failures_5m":3}}`,
			check: func(t *testing.T, activity *llmActivityFact) {
				assertIntPointer(t, "tool_call_failures_5m", activity.ToolCallFailures5M, 3)
			},
		},
		{
			name: "invalid tool count keeps request fields",
			item: `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,` +
				`"llm_request_stat":{"state":"available","requests_per_minute":3,"request_failures_5m":2},` +
				`"tool_stat":{"state":"available","tool_call_failures_5m":-1}}`,
			check: func(t *testing.T, activity *llmActivityFact) {
				assertIntPointer(t, "request_failures_5m", activity.RequestFailures5M, 2)
				if activity.ToolCallFailures5M != nil {
					t.Fatalf("invalid tool count was retained: %+v", activity)
				}
			},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			attributes, runner := discoverActivity(t, testCase.item)
			if attributes.LLMActivity == nil {
				t.Fatal("valid statistic block was discarded")
			}
			testCase.check(t, attributes.LLMActivity)
			if len(runner.calls) != 1 {
				t.Fatalf("calls=%v want one workspace list call", runner.calls)
			}
		})
	}
}

// assertIntPointer compares one optional measured count.
func assertIntPointer(t *testing.T, name string, got *int, want int) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s=%v want %d", name, got, want)
	}
}
