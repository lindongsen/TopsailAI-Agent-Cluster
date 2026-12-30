package main

import (
	"encoding/json"
	"math"
	"strings"
)

// maxSessionTurnRuntimeMS bounds the current-turn runtime one session may
// report. It matches the Cluster contract's bound, so a Provider value the
// Cluster would refuse is never emitted: an out-of-range duration is treated as
// absent rather than published as a measurement nobody can accept.
const maxSessionTurnRuntimeMS = 30 * 24 * 60 * 60 * 1000

// runtimeSession is the session block inside one row's runtime envelope. Only
// the turn timing is modelled here; the rest of the block is provider detail the
// Cluster never reads.
type runtimeSession struct {
	Runtime *runtimeSessionRuntime `json:"runtime"`
}

// runtimeSessionRuntime is the process-owned session timing snapshot the
// provider publishes. TurnStartedAt is null when no turn is open, which is the
// provider's own signal that CurrentTurnSeconds is not a running turn.
type runtimeSessionRuntime struct {
	TurnStartedAt      *string  `json:"turn_started_at"`
	CurrentTurnSeconds *float64 `json:"current_turn_seconds"`
}

// rowCurrentTurnMS resolves the current turn runtime one workspace row is
// running, in milliseconds.
//
// A nil return means the row has no open turn or no usable runtime observation:
// the runtime envelope was absent, refused, or reported no session timing. That
// is absence, not zero, and a consumer must render it as unknown rather than as
// a turn that just started.
//
// The provider's own `turn_started_at` decides whether a turn is open. A null
// marker means no turn is running, so `current_turn_seconds` is the provider's
// idle zero rather than a measurement, and the value stays absent.
func rowCurrentTurnMS(item workspaceItem) *int64 {
	envelope, err := decodeRuntimeEnvelope(item.Runtime)
	if err != nil || envelope.State != "ok" || envelope.Data == nil || !envelope.Data.OK {
		return nil
	}
	if envelope.Data.Session == nil || envelope.Data.Session.Runtime == nil {
		return nil
	}
	timing := envelope.Data.Session.Runtime
	if timing.TurnStartedAt == nil || strings.TrimSpace(*timing.TurnStartedAt) == "" {
		return nil
	}
	if timing.CurrentTurnSeconds == nil {
		return nil
	}
	seconds := *timing.CurrentTurnSeconds
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		return nil
	}
	milliseconds := int64(math.Round(seconds * 1000))
	if milliseconds < 0 || milliseconds > maxSessionTurnRuntimeMS {
		return nil
	}
	return &milliseconds
}

// runtimeTurnMS is the raw-bytes entry point used by tests that build a runtime
// envelope directly.
func runtimeTurnMS(raw json.RawMessage) *int64 {
	return rowCurrentTurnMS(workspaceItem{Runtime: raw})
}
