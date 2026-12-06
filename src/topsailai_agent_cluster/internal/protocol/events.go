package protocol

// Event is one provider event delivered by an events stream.
//
// The cluster fixes the envelope and never models the payload. EventType is the
// provider's own dot-separated name, carried verbatim: the cluster does not
// interpret it, does not filter on it, and does not decide that one type is
// redundant with another. Payload is the provider's raw bytes, forwarded without
// decoding and without re-encoding, because a typed round trip silently drops
// every field the cluster does not model and the operator then reads a trimmed
// record as the whole one.
//
// ObservedAtMS is the cluster's observation time, not the provider's own
// timestamp string. The provider reports a local timezone-aware timestamp, which
// is not comparable across hosts and not sortable as an integer; the cluster
// stamps when it saw the event so two events from different providers can be
// ordered. The provider's own timestamp stays inside Payload, where it belongs.
//
// Truncated reports that the payload exceeded the byte budget and was shortened.
// It is always labelled, because a shortened record presented as complete is the
// defect this field exists to prevent.
type Event struct {
	EventType    string `json:"event_type"`
	ObservedAtMS int64  `json:"observed_at_ms"`
	Payload      string `json:"payload,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
}

// EventsStreamRequest starts one events stream for an exact resource generation.
//
// It is one capability rather than two, because the provider's bounded and
// follow forms differ only in their termination condition: a bounded stream ends
// after MaxEvents records, and a follow stream ends when the process exits. Both
// are live streams over the same channel, so advertising them separately would
// describe one mechanism twice.
//
// There is deliberately no events read operation. In this project a `.read`
// suffix means persisted data that can be read again, which is what output.read,
// messages.read and detail.read all are. An event channel cannot be read again:
// a subscriber receives only what is published after it subscribes. Naming this
// operation `.read` would promise a history the provider does not keep.
//
// MaxEvents bounds the stream by record count and zero means unbounded, which is
// the follow form. A positive MaxEvents and Follow together are refused rather
// than resolved, because one option says "stop after N" and the other says "never
// stop", and a caller who passed both expected neither.
//
// MaxBytes bounds one chunk, not the whole stream, because a stream has no total
// size: it ends when the process exits or the budget expires.
//
// EventTypes is an inclusion filter and ExcludeEventTypes is an exclusion filter.
// Both are forwarded to the provider unchanged. The cluster does not apply either
// one itself, for two reasons: a renderer that hid a type would be editing the
// seam's content, and MaxEvents counts the records the provider sends, so a
// cluster-side exclusion would make the count disagree with what the operator
// saw. The provider applies inclusion on its own side and exclusion after
// decoding, because a server-side filter cannot express a negation.
//
// Quiet asks the provider for its own reduced view, which omits the high-volume
// payload event types. It is a request parameter rather than a renderer decision
// for the same counting reason, and it is provider-neutral: the cluster does not
// know which types the provider omits, because that set is provider detail. The
// provider composes Quiet with ExcludeEventTypes additively rather than replacing
// it, so a caller can hide the default payloads and one more noisy type in a
// single request.
//
// Quiet is a default the operator must be able to see. A stream that silently
// omits records is a filtered view presented as a complete one, so the surface
// states the view and the terminal frame carries it for machine consumers.
type EventsStreamRequest struct {
	EndpointID         string   `json:"endpoint_id"`
	ResourceID         string   `json:"resource_id"`
	ProviderGeneration string   `json:"provider_generation"`
	ProviderTarget     string   `json:"provider_target,omitempty"`
	MaxEvents          int      `json:"max_events"`
	MaxBytes           int      `json:"max_bytes"`
	EventTypes         []string `json:"event_types,omitempty"`
	ExcludeEventTypes  []string `json:"exclude_event_types,omitempty"`
	Quiet              bool     `json:"quiet,omitempty"`
	Follow             bool     `json:"follow,omitempty"`
}

// EventsChunk carries one bounded batch of events.
//
// A chunk is a batch rather than one event per frame because a burst of events
// would otherwise cost one frame each on the connection that also carries
// heartbeats, inventory reports and command receipts. The batch is bounded by the
// request's MaxBytes, so one chunk cannot monopolise the shared link.
type EventsChunk struct {
	Events       []Event `json:"events"`
	ObservedAtMS int64   `json:"observed_at_ms"`
	// Truncated reports that the byte budget shortened this chunk's payloads.
	// It is labelled for the same reason Event.Truncated is: a shortened batch
	// presented as complete is the defect the field exists to prevent.
	Truncated bool `json:"truncated,omitempty"`
}

// EventsEnd terminates one events stream. It is always the last frame for a
// request, so a consumer that stops receiving chunks without it must treat the
// stream as interrupted rather than complete.
//
// ErrorCode is empty for a normal termination. Quiet repeats the view the stream
// used, so a consumer that reads only the stream learns that records were omitted
// by request rather than by the provider having nothing to report. A machine
// consumer cannot see the terminal's dim notice, so the fact has to travel in the
// document.
type EventsEnd struct {
	ErrorCode    string `json:"error_code,omitempty"`
	ObservedAtMS int64  `json:"observed_at_ms"`
	Truncated    bool   `json:"truncated,omitempty"`
	Quiet        bool   `json:"quiet,omitempty"`
}

// EventsStreamRecord is one streamed events record delivered to a consumer.
//
// Exactly one record carries End, and it is always the last one, so a consumer
// that stops receiving records without End must treat the stream as interrupted
// rather than complete. The type lives in the protocol package because both the
// API client and the terminal surfaces consume it, and the terminal package must
// not depend on the HTTP client.
type EventsStreamRecord struct {
	Events       []Event
	ObservedAtMS int64
	Truncated    bool
	Quiet        bool
	End          bool
	ErrorCode    string
}

// Standard events stream error codes.
const (
	// EventsUnsupported means no configured adapter can stream events for this
	// target. It is a capability answer, not a fault, so it must not be reported
	// as a provider failure.
	EventsUnsupported = "events_unsupported"
	// EventsTooManyStreams means the Endpoint's events stream slots are all in
	// use. The request is rejected rather than queued, because a queued stream
	// would start late while the operator already believes it is live.
	EventsTooManyStreams = "too_many_events_streams"
	// EventsGenerationRequired means the target has no verified generation, so
	// the stream cannot prove which process it would observe.
	//
	// This is stricter than output.read on purpose. A log read addresses a file
	// that outlives its process, so an unverified row is still readable. An event
	// stream addresses a live process's own channel, so an unverified row has no
	// channel to subscribe to. Returning an empty stream instead would present
	// "this process is not running" as "nothing happened", which is the failure
	// direction that hides the real cause.
	EventsGenerationRequired = "generation_required"
)

// DefaultMaxEventsBytes bounds one events chunk unless the caller asks for a
// different bound.
//
// It matches the output follow default, because both bound one frame on the same
// shared connection and a second default would be a second spelling of "how large
// may one streamed frame be".
const DefaultMaxEventsBytes = 64 << 10

// MaxEventsBytesCeiling is the absolute ceiling any requested chunk bound may
// reach. It matches the output follow ceiling for the same reason: the Server and
// the Endpoint clamp to one value so a caller cannot request a bound the Endpoint
// would silently reduce.
const MaxEventsBytesCeiling = 1 << 20

// DefaultMaxEvents bounds a bounded events stream when the caller names no count.
//
// A bounded stream is a live observation, so the default is small: the operator
// asked to watch for a moment, not to collect a history. Zero is not the default
// because zero means unbounded, and an unbounded stream that the caller did not
// ask for would hold a slot until the follow budget expired.
const DefaultMaxEvents = 100

// MaxEventsCeiling is the largest record count one bounded stream may request.
// It matches the provider's own line ceiling so the two bounds cannot disagree
// about how much one request may ask for.
const MaxEventsCeiling = 10000
