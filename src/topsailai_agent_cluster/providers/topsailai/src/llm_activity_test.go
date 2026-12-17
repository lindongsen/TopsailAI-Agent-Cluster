package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// llmActivityDocument wraps one statistics control answer in the provider's
// public control envelope, so a test states the measurement and nothing else.
func llmActivityDocument(result string) string {
	return `{"ok":true,"exit_code":0,"action":"control","delivery_state":"control_acknowledged","response":{"request_id":"r","status":"ok","result":` + result + `}}`
}

// discoveryWithStats runs discovery over one live row whose statistics answer is
// the supplied document, and returns the row's decoded session attributes.
func discoveryWithStats(t *testing.T, stats string) (*sessionAttributes, *scriptedRunner) {
	t.Helper()
	doc := `{"items":[{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"input"}],"total":1}`
	r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"workspace\x00list\x00--json\x00--local\x00--include-runtime": answer(doc),
		llmStatsKey("s-1", 42, false):                                 answer(stats),
	}}
	response := fixedProvider(r).dispatch(context.Background(), validRequest(functionDiscover))
	if !response.OK || response.Discovery == nil || len(response.Discovery.Observations) != 1 {
		t.Fatalf("response=%+v", response)
	}
	var attributes sessionAttributes
	if err := json.Unmarshal(response.Discovery.Observations[0].Attributes, &attributes); err != nil {
		t.Fatalf("decode attributes: %v", err)
	}
	return &attributes, r
}

// TestDiscoverMapsTheMeasuredLLMActivity proves the two contract fields reach the
// report with one consistent unit: the provider's seconds become milliseconds on
// the way in, so no consumer has to guess a unit.
func TestDiscoverMapsTheMeasuredLLMActivity(t *testing.T) {
	attributes, _ := discoveryWithStats(t, llmActivityDocument(`{"state":"available","requests_per_minute":3,"request_duration_p95_sec":18.2}`))
	if attributes.LLMActivity == nil {
		t.Fatal("measured row reported no LLM activity")
	}
	if attributes.LLMActivity.RequestsPerMinute == nil || *attributes.LLMActivity.RequestsPerMinute != 3 {
		t.Fatalf("requests_per_minute=%v want 3", attributes.LLMActivity.RequestsPerMinute)
	}
	if attributes.LLMActivity.RequestP95MS == nil || *attributes.LLMActivity.RequestP95MS != 18200 {
		t.Fatalf("request_p95_ms=%v want 18200", attributes.LLMActivity.RequestP95MS)
	}
	if attributes.LLMActivity.ObservedAtMS <= 0 {
		t.Fatalf("observed_at_ms=%d", attributes.LLMActivity.ObservedAtMS)
	}
}

// TestDiscoverKeepsAMeasuredZeroRateAndAbsentP95 proves the two components are
// independent measurements. A tracker with a real rate of zero and no completed
// sample reports zero requests per minute and no p95 at all; collapsing either
// into the other would state a duration nobody measured or hide a rate that was.
func TestDiscoverKeepsAMeasuredZeroRateAndAbsentP95(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		stats  string
		rate   int
		p95Set bool
		p95    int64
	}{
		{name: "zero rate and null p95", stats: llmActivityDocument(`{"state":"available","requests_per_minute":0,"request_duration_p95_sec":null}`), rate: 0},
		{name: "zero rate and measured p95", stats: llmActivityDocument(`{"state":"available","requests_per_minute":0,"request_duration_p95_sec":0.5}`), rate: 0, p95Set: true, p95: 500},
		{name: "rate with a zero p95", stats: llmActivityDocument(`{"state":"available","requests_per_minute":4,"request_duration_p95_sec":0}`), rate: 4, p95Set: true, p95: 0},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			attributes, _ := discoveryWithStats(t, testCase.stats)
			if attributes.LLMActivity == nil || attributes.LLMActivity.RequestsPerMinute == nil {
				t.Fatalf("rate missing: %+v", attributes.LLMActivity)
			}
			if *attributes.LLMActivity.RequestsPerMinute != testCase.rate {
				t.Fatalf("rate=%d want %d", *attributes.LLMActivity.RequestsPerMinute, testCase.rate)
			}
			if !testCase.p95Set {
				if attributes.LLMActivity.RequestP95MS != nil {
					t.Fatalf("p95=%d present, want absent", *attributes.LLMActivity.RequestP95MS)
				}
				return
			}
			if attributes.LLMActivity.RequestP95MS == nil || *attributes.LLMActivity.RequestP95MS != testCase.p95 {
				t.Fatalf("p95=%v want %d", attributes.LLMActivity.RequestP95MS, testCase.p95)
			}
		})
	}
}

// TestDiscoverOmitsUnavailableOrUnmeasuredLLMActivity proves absence is reported
// as absence. An unavailable state, a refused call, an uncertain delivery and a
// value outside the accepted bounds are all "not measured", never a rate of zero.
func TestDiscoverOmitsUnavailableOrUnmeasuredLLMActivity(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		stats string
		err   error
	}{
		{name: "no active agent", stats: llmActivityDocument(`{"state":"unavailable","reason":"no_active_agent"}`)},
		{name: "no request stat tracker", stats: llmActivityDocument(`{"state":"unavailable","reason":"no_request_stat_tracker"}`)},
		{name: "invalid stat snapshot", stats: llmActivityDocument(`{"state":"unavailable","reason":"invalid_stat_snapshot"}`)},
		{name: "provider call failed", stats: "", err: errors.New("exit 1")},
		{name: "delivery uncertain", stats: `{"ok":true,"delivery_state":"control_acknowledged","delivery_unknown":true,"response":{"status":"ok","result":{"state":"available","requests_per_minute":3,"request_duration_p95_sec":18.2}}}`},
		{name: "refused control call", stats: `{"ok":false,"error_code":"control_channel_closed"}`},
		{name: "rate above the accepted bound", stats: llmActivityDocument(`{"state":"available","requests_per_minute":10000001,"request_duration_p95_sec":1}`)},
		{name: "negative rate", stats: llmActivityDocument(`{"state":"available","requests_per_minute":-1,"request_duration_p95_sec":1}`)},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			doc := `{"items":[{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"input"}],"total":1}`
			r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
				"workspace\x00list\x00--json\x00--local\x00--include-runtime": answer(doc),
				llmStatsKey("s-1", 42, false):                                 {{stdout: testCase.stats, err: testCase.err}},
			}}
			response := fixedProvider(r).dispatch(context.Background(), validRequest(functionDiscover))
			if !response.OK || response.Discovery == nil || len(response.Discovery.Observations) != 1 {
				t.Fatalf("response=%+v", response)
			}
			var attributes sessionAttributes
			if err := json.Unmarshal(response.Discovery.Observations[0].Attributes, &attributes); err != nil {
				t.Fatalf("decode attributes: %v", err)
			}
			if attributes.LLMActivity != nil {
				t.Fatalf("unmeasured row gained activity: %+v", *attributes.LLMActivity)
			}
			if response.Discovery.Observations[0].ProviderResourceKey == "" {
				t.Fatal("unmeasured row lost its observation")
			}
		})
	}
}

// TestDiscoverDropsAnOutOfRangeP95KeepsTheRate proves one bad component does not
// discard the other: a p95 outside the accepted bound is dropped while the rate,
// which was measured, is kept.
func TestDiscoverDropsAnOutOfRangeP95KeepsTheRate(t *testing.T) {
	for _, stats := range []string{
		llmActivityDocument(`{"state":"available","requests_per_minute":3,"request_duration_p95_sec":3600.001}`),
		llmActivityDocument(`{"state":"available","requests_per_minute":3,"request_duration_p95_sec":-1}`),
	} {
		attributes, _ := discoveryWithStats(t, stats)
		if attributes.LLMActivity == nil || attributes.LLMActivity.RequestsPerMinute == nil || *attributes.LLMActivity.RequestsPerMinute != 3 {
			t.Fatalf("rate lost: %+v", attributes.LLMActivity)
		}
		if attributes.LLMActivity.RequestP95MS != nil {
			t.Fatalf("out-of-range p95 kept: %d", *attributes.LLMActivity.RequestP95MS)
		}
	}
}

// TestDiscoveryAddressesTheStatsReadByTheExactRow proves the read carries the full
// row selector: a session-only or PID-less argv would address a different agent
// and the statistics would describe that agent instead of the one reported.
func TestDiscoveryAddressesTheStatsReadByTheExactRow(t *testing.T) {
	t.Run("manager row", func(t *testing.T) {
		_, r := discoveryWithStats(t, llmActivityDocument(`{"state":"available","requests_per_minute":3,"request_duration_p95_sec":18.2}`))
		want := []string{"runtime", "control", llmStatsAction, "-s", "s-1", "-p", "42", "-a", "{}", "--json"}
		if len(r.calls) != 2 {
			t.Fatalf("calls=%v", r.calls)
		}
		assertArgs(t, r.calls[1].args, want)
	})
	t.Run("task row", func(t *testing.T) {
		doc := `{"items":[{"session_id":"s-1","filename":"row","pid":77,"is_task":true,"process_generation":9,"state":"input"}],"total":1}`
		r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
			"workspace\x00list\x00--json\x00--local\x00--include-runtime": answer(doc),
			llmStatsKey("s-1", 77, true):                                  answer(llmStatsAvailableDocument),
		}}
		if response := fixedProvider(r).dispatch(context.Background(), validRequest(functionDiscover)); !response.OK {
			t.Fatalf("response=%+v", response)
		}
		want := []string{"runtime", "control", llmStatsAction, "-s", "s-1", "-p", "77", "--is-task", "-a", "{}", "--json"}
		if len(r.calls) != 2 {
			t.Fatalf("calls=%v", r.calls)
		}
		assertArgs(t, r.calls[1].args, want)
	})
}

// TestDiscoverySkipsTheStatsReadWhenNoLiveProcessIsProven proves the read is
// addressed to a live process only. A row with no PID or an empty generation is
// an unverified record, so a probe would spend this row's budget on an agent that
// is not known to exist; it keeps an absent summary and makes no call.
func TestDiscoverySkipsTheStatsReadWhenNoLiveProcessIsProven(t *testing.T) {
	for _, testCase := range []struct {
		name string
		row  string
	}{
		{name: "no pid", row: `{"session_id":"s-1","filename":"row","process_generation":7}`},
		{name: "empty generation", row: `{"session_id":"s-1","filename":"row","pid":42}`},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			doc := `{"items":[` + testCase.row + `]}`
			r := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
				"workspace\x00list\x00--json\x00--local\x00--include-runtime": answer(doc),
			}}
			response := fixedProvider(r).dispatch(context.Background(), validRequest(functionDiscover))
			if !response.OK {
				t.Fatalf("response=%+v", response)
			}
			if len(r.calls) != 1 {
				t.Fatalf("calls=%v, want only the discovery read", r.calls)
			}
			var attributes sessionAttributes
			if err := json.Unmarshal(response.Discovery.Observations[0].Attributes, &attributes); err != nil {
				t.Fatalf("decode attributes: %v", err)
			}
			if attributes.LLMActivity != nil {
				t.Fatalf("unverified row gained activity: %+v", *attributes.LLMActivity)
			}
		})
	}
}

// TestInspectDoesNotReadLLMActivity proves inspect, which is a preflight for one
// mutation, does not pay for a statistics read: a validation that spawns an
// unnecessary provider call would double the cost of every command and could
// consume the command's deadline.
func TestInspectDoesNotReadLLMActivity(t *testing.T) {
	document := `{"items":[{"session_id":"s-1","filename":"row","pid":42,"process_generation":7}]}`
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{inspectCall: answer(document)}}
	value := validRequest(functionInspect)
	value.Target = sessionScopedTarget(t, "s-1")
	response := fixedProvider(runner).dispatch(context.Background(), value)
	if !response.OK || response.Inspection == nil || !response.Inspection.Live {
		t.Fatalf("response=%+v", response)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls=%v, want only the inspect read", runner.calls)
	}
	if strings.Contains(string(response.Inspection.Observation.Attributes), "llm_activity") {
		t.Fatalf("inspect reported an activity it never measured: %s", response.Inspection.Observation.Attributes)
	}
}

// assertArgs compares one provider argv exactly, because an extra or missing
// token is what changes which row the provider addresses.
func assertArgs(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("argv=%v want=%v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("argv=%v want=%v", got, want)
		}
	}
}
