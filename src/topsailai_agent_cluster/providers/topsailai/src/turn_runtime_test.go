package main

import (
	"strconv"
	"testing"
)

// turnRuntimeItem builds one workspace row whose runtime envelope carries the
// given session timing block. The envelope shape mirrors what the provider's
// control channel publishes under session.runtime.
func turnRuntimeItem(timing string) string {
	return `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
		`"runtime":{"state":"ok","pid":42,"data":{"ok":true,"session":{"runtime":` + timing + `}}}}`
}

// TestDiscoverReportsCurrentTurnRuntime proves an open turn is reported in
// milliseconds, converted from the provider's own seconds value.
func TestDiscoverReportsCurrentTurnRuntime(t *testing.T) {
	attributes, _ := discoverActivity(t, turnRuntimeItem(
		`{"turn_started_at":"2026-12-30T01:00:00+08:00","current_turn_seconds":42.5}`))
	if attributes.CurrentTurnMS == nil {
		t.Fatalf("current_turn_ms absent, want 42500")
	}
	if *attributes.CurrentTurnMS != 42500 {
		t.Fatalf("current_turn_ms=%d want 42500", *attributes.CurrentTurnMS)
	}
}

// TestDiscoverRoundsTurnRuntimeToMilliseconds proves the conversion rounds
// rather than truncates, so a sub-millisecond remainder cannot bias the column.
func TestDiscoverRoundsTurnRuntimeToMilliseconds(t *testing.T) {
	attributes, _ := discoverActivity(t, turnRuntimeItem(
		`{"turn_started_at":"2026-12-30T01:00:00+08:00","current_turn_seconds":42.5678}`))
	if attributes.CurrentTurnMS == nil {
		t.Fatalf("current_turn_ms absent, want 42568")
	}
	if *attributes.CurrentTurnMS != 42568 {
		t.Fatalf("current_turn_ms=%d want 42568", *attributes.CurrentTurnMS)
	}
}

// TestDiscoverReportsZeroTurnRuntimeAsMeasured proves a turn that just started
// is a real measurement of zero, not absence. The provider's own open-turn
// marker is what distinguishes the two.
func TestDiscoverReportsZeroTurnRuntimeAsMeasured(t *testing.T) {
	attributes, _ := discoverActivity(t, turnRuntimeItem(
		`{"turn_started_at":"2026-12-30T01:00:00+08:00","current_turn_seconds":0}`))
	if attributes.CurrentTurnMS == nil {
		t.Fatalf("current_turn_ms absent, want 0")
	}
	if *attributes.CurrentTurnMS != 0 {
		t.Fatalf("current_turn_ms=%d want 0", *attributes.CurrentTurnMS)
	}
}

// TestDiscoverReportsAbsentTurnRuntimeWhenNoTurnIsOpen proves the provider's
// null turn marker keeps the value absent instead of publishing its idle zero.
func TestDiscoverReportsAbsentTurnRuntimeWhenNoTurnIsOpen(t *testing.T) {
	cases := map[string]string{
		"null turn marker":  `{"turn_started_at":null,"current_turn_seconds":0}`,
		"empty turn marker": `{"turn_started_at":"  ","current_turn_seconds":12}`,
		"null seconds":      `{"turn_started_at":"2026-12-30T01:00:00+08:00","current_turn_seconds":null}`,
		"empty timing":      `{}`,
	}
	for name, timing := range cases {
		t.Run(name, func(t *testing.T) {
			attributes, _ := discoverActivity(t, turnRuntimeItem(timing))
			if attributes.CurrentTurnMS != nil {
				t.Fatalf("current_turn_ms=%d want absent", *attributes.CurrentTurnMS)
			}
		})
	}
}

// TestDiscoverReportsAbsentTurnRuntimeWhenRuntimeIsUnusable proves every
// condition that means "the runtime had no value for this row" stays absent
// rather than becoming a measurement nobody made.
func TestDiscoverReportsAbsentTurnRuntimeWhenRuntimeIsUnusable(t *testing.T) {
	cases := map[string]string{
		"runtime null": `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running","runtime":null}`,
		"runtime error state": `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
			`"runtime":{"state":"error","error_code":"unavailable","data":{"ok":true,"session":{"runtime":{"turn_started_at":"2026-12-30T01:00:00+08:00","current_turn_seconds":12}}}}}`,
		"data not ok": `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
			`"runtime":{"state":"ok","pid":42,"data":{"ok":false,"session":{"runtime":{"turn_started_at":"2026-12-30T01:00:00+08:00","current_turn_seconds":12}}}}}`,
		"session member absent": `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
			`"runtime":{"state":"ok","pid":42,"data":{"ok":true}}}`,
		"runtime member absent": `{"session_id":"s-1","filename":"row","pid":42,"process_generation":7,"state":"running",` +
			`"runtime":{"state":"ok","pid":42,"data":{"ok":true,"session":{}}}}`,
	}
	for name, item := range cases {
		t.Run(name, func(t *testing.T) {
			attributes, _ := discoverActivity(t, item)
			if attributes.CurrentTurnMS != nil {
				t.Fatalf("current_turn_ms=%d want absent", *attributes.CurrentTurnMS)
			}
		})
	}
}

// TestDiscoverReportsAbsentTurnRuntimeWhenSecondsAreImpossible proves a
// negative or unbounded duration is treated as absence rather than published as
// a measurement the Cluster contract would refuse.
func TestDiscoverReportsAbsentTurnRuntimeWhenSecondsAreImpossible(t *testing.T) {
	cases := map[string]float64{
		"negative":     -1,
		"beyond bound": 30*24*60*60 + 1,
		"far beyond":   1e15,
	}
	for name, seconds := range cases {
		t.Run(name, func(t *testing.T) {
			item := workspaceItem{Runtime: []byte(`{"state":"ok","pid":42,"data":{"ok":true,"session":{"runtime":{"turn_started_at":"2026-12-30T01:00:00+08:00","current_turn_seconds":` +
				strconv.FormatFloat(seconds, 'f', -1, 64) + `}}}}`)}
			if got := rowCurrentTurnMS(item); got != nil {
				t.Fatalf("current_turn_ms=%d want absent", *got)
			}
		})
	}
}
