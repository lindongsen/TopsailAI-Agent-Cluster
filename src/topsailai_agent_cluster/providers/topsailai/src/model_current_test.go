package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// TestCurrentModelNameReadsTheRegisteredInstruction proves the observation uses
// the registered agent.llm instruction and returns the live model name.
func TestCurrentModelNameReadsTheRegisteredInstruction(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"runtime\x00control\x00call_instruction\x00-s\x00s-1\x00-a\x00{\"args\":null,\"instruction\":\"agent.llm\"}\x00--json": answer(`{"ok":true,"response":{"status":"ok","result":"fast"}}`),
	}}
	got := fixedProvider(runner).currentModelName(context.Background(), "s-1", 0, false)
	if got != "fast" {
		t.Fatalf("currentModelName = %q, want %q", got, "fast")
	}
	if len(runner.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(runner.calls))
	}
}

// TestCurrentModelNameIsUnavailableRatherThanFatal proves every unavailable
// observation collapses to an empty name instead of an error, because a catalog
// that cannot prove the current model is still a usable menu.
func TestCurrentModelNameIsUnavailableRatherThanFatal(t *testing.T) {
	key := "runtime\x00control\x00call_instruction\x00-s\x00s-1\x00-a\x00{\"args\":null,\"instruction\":\"agent.llm\"}\x00--json"
	cases := []struct {
		name   string
		answer runnerAnswer
	}{
		{name: "provider failed", answer: runnerAnswer{err: errors.New("boom")}},
		{name: "not ok", answer: runnerAnswer{stdout: `{"ok":false,"response":{"status":"ok","result":"fast"}}`}},
		{name: "error code", answer: runnerAnswer{stdout: `{"ok":true,"error_code":"E_X","response":{"status":"ok","result":"fast"}}`}},
		{name: "no response", answer: runnerAnswer{stdout: `{"ok":true}`}},
		{name: "status not ok", answer: runnerAnswer{stdout: `{"ok":true,"response":{"status":"error","result":"fast"}}`}},
		{name: "malformed document", answer: runnerAnswer{stdout: `not json`}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{key: {testCase.answer}}}
			if got := fixedProvider(runner).currentModelName(context.Background(), "s-1", 0, false); got != "" {
				t.Fatalf("currentModelName = %q, want an empty name", got)
			}
		})
	}
}

// TestModelCurrentStateKeepsUnobservedDistinctFromNegative pins the tri-state
// contract: an unobserved name is unknown for every profile, while an observed
// name that matches nothing is a definite no.
func TestModelCurrentStateKeepsUnobservedDistinctFromNegative(t *testing.T) {
	cases := []struct {
		name        string
		profileName string
		currentName string
		want        string
	}{
		{name: "unobserved", profileName: "fast", currentName: "", want: modelCurrentUnknown},
		{name: "matching", profileName: "fast", currentName: "fast", want: modelCurrentYes},
		{name: "different", profileName: "fast", currentName: "slow", want: modelCurrentNo},
		{name: "observed but unlisted", profileName: "fast", currentName: "retired", want: modelCurrentNo},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := modelCurrentState(testCase.profileName, testCase.currentName); got != testCase.want {
				t.Fatalf("modelCurrentState(%q, %q) = %q, want %q", testCase.profileName, testCase.currentName, got, testCase.want)
			}
		})
	}
}

// TestModelCurrentProfileResolvesTheApiModelId proves a running model name that
// holds the registry entry's API model id marks the profile whose display name
// differs from it. The provider's per-row marker wins, an exact display-name match
// comes next, and an ambiguous match is reported as unresolved instead of picking
// one entry.
func TestModelCurrentProfileResolvesTheApiModelId(t *testing.T) {
	entries := []modelEntry{
		{Name: "qrew-dsv41", Model: "dsv41"},
		{Name: "gpt-6-luna", Model: "gpt-6-luna"},
	}
	cases := []struct {
		name        string
		entries     []modelEntry
		currentName string
		want        string
	}{
		{name: "api model id matches entry", entries: entries, currentName: "dsv41", want: "qrew-dsv41"},
		{name: "exact display name wins", entries: entries, currentName: "gpt-6-luna", want: "gpt-6-luna"},
		{name: "provider marker wins", entries: []modelEntry{{Name: "fast", Current: true}, {Name: "slow"}}, currentName: "slow", want: "fast"},
		{name: "model_name field matches", entries: []modelEntry{{Name: "fast", ModelName: "api-fast"}}, currentName: "api-fast", want: "fast"},
		{name: "unobserved stays empty", entries: entries, currentName: "", want: ""},
		{name: "unlisted name is a definite negative", entries: entries, currentName: "retired", want: "retired"},
		{name: "ambiguous ids stay unresolved", entries: []modelEntry{{Name: "a", Model: "same"}, {Name: "b", Model: "same"}}, currentName: "same", want: ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := modelCurrentProfile(testCase.entries, testCase.currentName); got != testCase.want {
				t.Fatalf("modelCurrentProfile = %q, want %q", got, testCase.want)
			}
		})
	}
}

// TestModelCatalogMarksTheProfileWhoseApiModelIdIsRunning proves the online
// catalog marks the profile the session is using when the provider reports the
// API model id rather than the registry display name. The provider's own per-row
// marker is also honored, because that is the same answer read from the same
// document.
func TestModelCatalogMarksTheProfileWhoseApiModelIdIsRunning(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"runtime\x00control\x00call_instruction\x00-s\x00s-1\x00-p\x0077\x00-a\x00{\"instruction\":\"agent.models\",\"kwargs\":{\"json\":\"1\"}}\x00--json": answer(`{"ok":true,"response":{"status":"ok","result":"{\"ok\":true,\"current_model\":\"dsv41\",\"models\":[{\"name\":\"qrew-dsv41\",\"current\":true},{\"name\":\"gpt-6-luna\",\"current\":false}]}"}}`),
	}}
	slot, err := encodeProviderTarget(providerSessionTarget{SessionID: "s-1", PID: 77, ProviderRowKey: "row"})
	if err != nil {
		t.Fatal(err)
	}
	target := sessionTarget(t)
	target.ProviderTarget = slot
	result, err := fixedProvider(runner).models(context.Background(), target, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("models: %v", err)
	}
	if result.CurrentProviderResourceKey != "model:qrew-dsv41" {
		t.Fatalf("current provider resource key = %q, want %q", result.CurrentProviderResourceKey, "model:qrew-dsv41")
	}
	for _, profile := range result.Profiles {
		want := modelCurrentNo
		if profile.ProviderDisplayName == "qrew-dsv41" {
			want = modelCurrentYes
		}
		if profile.CurrentState != want {
			t.Fatalf("profile %q state = %q, want %q", profile.ProviderDisplayName, profile.CurrentState, want)
		}
	}
}

// TestModelCatalogMarksTheProfileWhoseApiModelIdIsRunningOffline proves the
// offline catalog resolves the same mismatch from the registry entry's model id
// when the session reports no display-name match through session info.
func TestModelCatalogMarksTheProfileWhoseApiModelIdIsRunningOffline(t *testing.T) {
	runner := &scriptedRunner{t: t, answers: map[string][]runnerAnswer{
		"workspace\x00list\x00--json\x00--local": answer(`{"items":[{"session_id":"s-1","filename":"row","pid":77}]}`),
		"models\x00list\x00--json":               answer(`[{"name":"qrew-dsv41","protocol":"openai-compatible","model":"dsv41"},{"name":"gpt-6-luna","protocol":"openai-compatible"}]`),
		"session\x00info\x00s-1\x00--json":       answer(`{"model_name":"dsv41"}`),
	}}
	result, err := fixedProvider(runner).models(context.Background(), sessionTarget(t), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("models: %v", err)
	}
	if result.CurrentProviderResourceKey != "model:qrew-dsv41" {
		t.Fatalf("current provider resource key = %q, want %q", result.CurrentProviderResourceKey, "model:qrew-dsv41")
	}
	for _, profile := range result.Profiles {
		want := modelCurrentNo
		if profile.ProviderDisplayName == "qrew-dsv41" {
			want = modelCurrentYes
		}
		if profile.CurrentState != want {
			t.Fatalf("profile %q state = %q, want %q", profile.ProviderDisplayName, profile.CurrentState, want)
		}
	}
}
