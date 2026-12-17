package protocol

// LLMActivity carries one session's reported LLM request activity: how many
// requests were issued in the last minute, and how long a request took at the
// p95 percentile (in milliseconds).
//
// Both measurements are optional, and the difference is deliberate rather than a
// convenience. The provider distinguishes three answers and they must not collapse
// into one number: a rate a live tracker measured (including a measured zero), a
// duration a real sample window produced, and an observation the provider could not
// make at all. A nil component means "not measured"; no component is ever invented
// as zero, because zero is a measurement somebody made.
//
// The summary is reported inventory data. `list` renders it from the Server's
// stored document and never asks an Endpoint or a provider for it on demand, for
// the same reason the message counts are reported: a render must not depend on an
// Endpoint being reachable or on the provider being cheap to ask.
type LLMActivity struct {
	// RequestsPerMinute is the provider-reported request rate for the last minute.
	// Nil means the provider did not measure it.
	RequestsPerMinute *int `json:"requests_per_minute,omitempty"`
	// RequestP95MS is the provider-reported p95 request duration in milliseconds.
	// The provider reports seconds, so an adapter converts once, on the way in,
	// and this contract carries milliseconds only: one unit in the contract keeps
	// a consumer from having to guess which one a value is in.
	//
	// Nil means the provider had no completed samples to measure, which is a
	// different fact from a p95 of zero milliseconds.
	RequestP95MS *int64 `json:"request_p95_ms,omitempty"`
	// ObservedAtMS is when the provider read this summary, in UTC epoch
	// milliseconds. It is a separate observation time from the session's own
	// ObservedAtMS because the two reads are separate provider calls.
	ObservedAtMS int64 `json:"observed_at_ms"`
}

// MaxRequestsPerMinute bounds one accepted request rate, and MaxRequestP95MS
// bounds one accepted p95 duration (one hour).
//
// The bounds exist so an absurd provider value is refused instead of rendered as
// a real measurement. They match the Provider's own limits, because a value the
// Provider accepted must not be refused here and a value it refused must not
// arrive.
const (
	MaxRequestsPerMinute = 10000000
	MaxRequestP95MS      = 3600000
)

// Valid reports whether the summary can be trusted as a measurement.
//
// An empty summary (neither component measured) is not valid, because it carries
// no observation; a caller renders that case as absent instead. A component that
// is present must also be inside the accepted bounds.
func (a LLMActivity) Valid() bool {
	if a.RequestsPerMinute == nil && a.RequestP95MS == nil {
		return false
	}
	if a.ObservedAtMS < 1 {
		return false
	}
	if a.RequestsPerMinute != nil && (*a.RequestsPerMinute < 0 || *a.RequestsPerMinute > MaxRequestsPerMinute) {
		return false
	}
	if a.RequestP95MS != nil && (*a.RequestP95MS < 0 || *a.RequestP95MS > MaxRequestP95MS) {
		return false
	}
	return true
}
