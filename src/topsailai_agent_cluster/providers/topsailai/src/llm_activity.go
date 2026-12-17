package main

import (
	"context"
	"math"
	"time"
)

// llmStatsAction is the provider's read-only control action that reports the
// active agent's LLM request statistics.
//
// It is a provider wire value, so it is named here once: the request builder and
// the response decoder both refer to it, and a second literal would let the two
// call the provider with a different action than they parse.
const llmStatsAction = "get_llm_request_stats"

const (
	// llmStatsCallTimeout bounds one statistics control call.
	//
	// Discovery runs one call per live row inside the Endpoint's collection
	// budget, so a stalled agent must not consume that budget for every row
	// behind it. A statistics read is best-effort observation, never a blocking
	// dependency of the inventory: an expired budget leaves the summary absent.
	llmStatsCallTimeout = 2 * time.Second
	// llmStatsMaxBytes bounds one statistics response document.
	llmStatsMaxBytes = 64 << 10
	// llmStatsMaxRequestsPerMinute bounds one accepted per-minute rate, so an
	// absurd provider value is rejected rather than rendered as a real rate.
	llmStatsMaxRequestsPerMinute = 10000000
	// llmStatsMaxDurationMS bounds one accepted p95 duration (one hour), for the
	// same reason.
	llmStatsMaxDurationMS = 3600000
)

// llmActivityFact is the Provider-neutral LLM activity summary one session
// reports, carried inside the standard session attributes.
//
// Both measurements are optional on purpose. The provider recognizes three
// distinct answers and they must not collapse into one number: a rate a real
// tracker measured (including a measured zero), a duration a real sample window
// produced, and an observation the provider could not make at all. A nil
// component is "not measured"; no component is ever invented as zero.
type llmActivityFact struct {
	RequestsPerMinute *int   `json:"requests_per_minute,omitempty"`
	RequestP95MS      *int64 `json:"request_p95_ms,omitempty"`
	ObservedAtMS      int64  `json:"observed_at_ms"`
}

// llmStatsEnvelope is the provider's public control-call envelope.
//
// The shape is deliberately separate from instructionEnvelope: a control action's
// `response.result` is a JSON object, while a registered instruction's result is a
// JSON string. Decoding the object form into the string field would fail on every
// successful call.
type llmStatsEnvelope struct {
	OK              bool              `json:"ok"`
	ExitCode        int               `json:"exit_code"`
	Action          string            `json:"action"`
	DeliveryState   string            `json:"delivery_state"`
	ErrorCode       string            `json:"error_code"`
	DeliveryUnknown bool              `json:"delivery_unknown"`
	Response        *llmStatsResponse `json:"response"`
}

type llmStatsResponse struct {
	RequestID string          `json:"request_id"`
	Status    string          `json:"status"`
	Result    *llmStatsResult `json:"result"`
}

type llmStatsResult struct {
	State                 string   `json:"state"`
	RequestsPerMinute     *int     `json:"requests_per_minute"`
	RequestDurationP95Sec *float64 `json:"request_duration_p95_sec"`
}

// statusAvailable is the only state that carries a measurement.
//
// The unavailable states (`no_active_agent`, `no_request_stat_tracker`,
// `invalid_stat_snapshot`) are normal answers, not failures: an agent without a
// tracker has no statistics, which is reported by an absent summary rather than
// by zeroes.
const llmStatsStateAvailable = "available"

// llmActivity reads one row's LLM request statistics through the control channel.
//
// A nil return means the observation was unavailable for any reason: no live
// row, an unavailable state, a transport or decoding failure, or a value outside
// the accepted bounds. Every one of those is an absence of evidence, so the report
// carries no summary and the column renders a dash.
//
// The read is best-effort by construction: an unresponsive agent must not fail
// the periodic inventory that carries every other row, and one row's failure must
// not hide the rows behind it.
func (p *provider) llmActivity(ctx context.Context, item workspaceItem) *llmActivityFact {
	if item.PID <= 0 || ctx.Err() != nil {
		return nil
	}
	target := providerSessionTarget{SessionID: item.SessionID, ProviderRowKey: item.ProviderRowKey, PID: item.PID, IsTask: item.IsTask}
	args, err := runtimeControlArgs(llmStatsAction, target, "{}")
	if err != nil {
		return nil
	}
	// The call has its own budget, strictly inside the caller's: one stalled
	// agent may cost this row and nothing else.
	callCtx, cancel := context.WithTimeout(ctx, llmStatsCallTimeout)
	defer cancel()
	var envelope llmStatsEnvelope
	if err := runJSON(callCtx, p.runner, args, llmStatsMaxBytes, &envelope); err != nil {
		return nil
	}
	if !envelope.OK || envelope.ErrorCode != "" || envelope.DeliveryUnknown {
		return nil
	}
	if envelope.Response == nil || envelope.Response.Status != "ok" || envelope.Response.Result == nil {
		return nil
	}
	result := envelope.Response.Result
	if result.State != llmStatsStateAvailable {
		return nil
	}
	if result.RequestsPerMinute == nil {
		return nil
	}
	rate := *result.RequestsPerMinute
	if rate < 0 || rate > llmStatsMaxRequestsPerMinute {
		return nil
	}
	fact := &llmActivityFact{RequestsPerMinute: &rate, ObservedAtMS: p.now().UnixMilli()}
	if result.RequestDurationP95Sec == nil {
		// A tracker with a rate but no completed samples has no p95 to report.
		// The rate stays, because it was really measured.
		return fact
	}
	p95 := *result.RequestDurationP95Sec
	if math.IsNaN(p95) || math.IsInf(p95, 0) || p95 < 0 {
		return fact
	}
	milliseconds := int64(math.Round(p95 * 1000))
	if milliseconds > llmStatsMaxDurationMS {
		return fact
	}
	fact.RequestP95MS = &milliseconds
	return fact
}

// llmActivityArgs documents the exact provider argv one statistics read uses.
//
// It exists so a test can assert the selector without rebuilding it by hand: the
// read addresses one exact process, so the session identifier, the PID and the
// task flag are all part of the address.
func llmActivityArgs(target providerSessionTarget) ([]string, error) {
	return runtimeControlArgs(llmStatsAction, target, "{}")
}
