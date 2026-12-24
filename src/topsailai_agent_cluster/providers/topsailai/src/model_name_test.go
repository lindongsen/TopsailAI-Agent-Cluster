package main

import (
	"strings"
	"testing"
)

// TestDiscoverPrefersRuntimeModelOverMetafile proves the runtime observation is
// the current truth and the metafile is only a fallback. This is the same
// precedence the core CLI applies to the same document.
func TestDiscoverPrefersRuntimeModelOverMetafile(t *testing.T) {
	item := `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
		`"metafile":{"model_name":"stale-model"},` +
		`"runtime":{"state":"ok","pid":42,"data":{"ok":true,"model":{"name":"live-model"}}}}`
	attributes, _ := discoverActivity(t, item)
	if attributes.ModelName != "live-model" {
		t.Fatalf("model_name=%q want live-model", attributes.ModelName)
	}
}

// TestDiscoverFallsBackToMetafileModel proves the metafile answers for a row
// whose runtime could not report a model, including the provider's own
// `unavailable` sentinel for a missing attribute.
func TestDiscoverFallsBackToMetafileModel(t *testing.T) {
	cases := map[string]string{
		"runtime unavailable sentinel": `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
			`"metafile":{"model_name":"deepseek-v4"},` +
			`"runtime":{"state":"ok","pid":42,"data":{"ok":true,"model":{"name":"unavailable"}}}}`,
		"runtime null": `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
			`"metafile":{"model_name":"deepseek-v4"},"runtime":null}`,
		"runtime error state": `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
			`"metafile":{"model_name":"deepseek-v4"},` +
			`"runtime":{"state":"error","error_code":"unavailable","data":{"ok":true,"model":{"name":"live-model"}}}}`,
		"runtime model member absent": `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
			`"metafile":{"model_name":"deepseek-v4"},` +
			`"runtime":{"state":"ok","pid":42,"data":{"ok":true}}}`,
	}
	for name, item := range cases {
		t.Run(name, func(t *testing.T) {
			attributes, _ := discoverActivity(t, item)
			if attributes.ModelName != "deepseek-v4" {
				t.Fatalf("model_name=%q want deepseek-v4", attributes.ModelName)
			}
		})
	}
}

// TestDiscoverReportsAbsentModelWhenNeitherSourceHasOne proves absence stays
// absent instead of becoming an empty or invented value.
func TestDiscoverReportsAbsentModelWhenNeitherSourceHasOne(t *testing.T) {
	item := `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
		`"metafile":null,"runtime":null}`
	attributes, _ := discoverActivity(t, item)
	if attributes.ModelName != "" {
		t.Fatalf("model_name=%q want empty", attributes.ModelName)
	}
	if strings.Contains(string(attributes.ModelName), "unavailable") {
		t.Fatalf("sentinel leaked as a model name: %q", attributes.ModelName)
	}
}

// TestDiscoverIgnoresTopLevelItemModelName proves the session-database column
// merged into the item is not accepted as a source: it is absent on task rows
// and disagrees with the live observation on running rows.
func TestDiscoverIgnoresTopLevelItemModelName(t *testing.T) {
	item := `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
		`"model_name":"stale-top-level",` +
		`"metafile":{"model_name":"deepseek-v4"},` +
		`"runtime":{"state":"ok","pid":42,"data":{"ok":true,"model":{"name":"live-model"}}}}`
	attributes, _ := discoverActivity(t, item)
	if attributes.ModelName != "live-model" {
		t.Fatalf("model_name=%q want live-model", attributes.ModelName)
	}
}

// TestRowModelNameBoundsTheValue proves an oversized name cannot travel
// unbounded, and the cut stays on a UTF-8 boundary.
func TestRowModelNameBoundsTheValue(t *testing.T) {
	long := strings.Repeat("模", maxSessionModelNameBytes)
	item := workspaceItem{
		Metafile: []byte(`{"model_name":"` + long + `"}`),
	}
	got := rowModelName(item)
	if len(got) > maxSessionModelNameBytes {
		t.Fatalf("len=%d want <= %d", len(got), maxSessionModelNameBytes)
	}
	if !strings.HasPrefix(long, got) {
		t.Fatalf("truncated value is not a prefix of the original")
	}
}
