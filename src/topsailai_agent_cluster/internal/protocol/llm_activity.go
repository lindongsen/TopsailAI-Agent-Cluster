package protocol

// LLMActivity carries one session's reported LLM activity. Every component is
// optional: nil means the Provider could not measure it, while a pointer to zero
// is a real zero measurement. The summary is persisted inventory data; list
// rendering never queries an Endpoint or Provider on demand.
type LLMActivity struct {
	// RequestsPerMinute is the request rate measured over the last minute.
	RequestsPerMinute *int `json:"requests_per_minute,omitempty"`
	// RequestP95MS is the p95 request duration in milliseconds.
	RequestP95MS *int64 `json:"request_p95_ms,omitempty"`
	// RequestFailures5M is the number of failed requests in the trailing five minutes.
	RequestFailures5M *int `json:"request_failures_5m,omitempty"`
	// ToolCallFailures5M is the number of failed tool calls in the trailing five minutes.
	ToolCallFailures5M *int `json:"tool_call_failures_5m,omitempty"`
	// ContentMistakes5M is the number of response content mistakes in the trailing five minutes.
	ContentMistakes5M *int `json:"content_mistakes_5m,omitempty"`
	// ObservedAtMS is when the Provider read this summary, in UTC epoch milliseconds.
	ObservedAtMS int64 `json:"observed_at_ms"`
}

// The bounds refuse absurd Provider values instead of rendering them as real
// measurements. A p95 is bounded at one hour and every count at ten million.
const (
	MaxRequestsPerMinute = 10000000
	MaxRequestP95MS      = 3600000
	MaxLLMFailureCount   = 10000000
)

// Valid reports whether the summary contains at least one bounded measurement.
func (a LLMActivity) Valid() bool {
	if a.RequestsPerMinute == nil && a.RequestP95MS == nil &&
		a.RequestFailures5M == nil && a.ToolCallFailures5M == nil && a.ContentMistakes5M == nil {
		return false
	}
	if a.ObservedAtMS < 1 {
		return false
	}
	if !validOptionalInt(a.RequestsPerMinute, MaxRequestsPerMinute) ||
		!validOptionalInt(a.RequestFailures5M, MaxLLMFailureCount) ||
		!validOptionalInt(a.ToolCallFailures5M, MaxLLMFailureCount) ||
		!validOptionalInt(a.ContentMistakes5M, MaxLLMFailureCount) {
		return false
	}
	return a.RequestP95MS == nil || (*a.RequestP95MS >= 0 && *a.RequestP95MS <= MaxRequestP95MS)
}

// validOptionalInt validates a non-negative optional count against its bound.
func validOptionalInt(value *int, maximum int) bool {
	return value == nil || (*value >= 0 && *value <= maximum)
}
