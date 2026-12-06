package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	// eventsDefaultBytes bounds one event's payload when the caller names no
	// budget. It matches the Cluster default so a caller that omits the field
	// receives the bound the contract documents rather than a Provider opinion.
	eventsDefaultBytes = 64 << 10
	// eventsMaxBytes is the ceiling the Cluster contract permits. A larger
	// request is refused rather than silently narrowed, because a narrowed bound
	// would present a shortened payload as a complete one.
	eventsMaxBytes = 1 << 20
	// eventsMaxMax is the largest visible-event count the Provider CLI accepts.
	eventsMaxMax = 10000
	// eventsRecordOverhead approximates the JSON framing one event costs inside a
	// record frame, so the batch budget counts the bytes the operator actually
	// receives rather than only the payload bytes.
	eventsRecordOverhead = 32
)

// eventsPayload is the Provider request body for one events stream.
//
// The filters and the quiet flag arrive verbatim from the Cluster, which does not
// translate Quiet into a list of event types: which types are high-volume payload
// events is Provider detail, and a Cluster that spelled them would have to change
// whenever this Provider added one.
type eventsPayload struct {
	MaxEvents         int      `json:"max_events"`
	MaxBytes          int      `json:"max_bytes"`
	EventTypes        []string `json:"event_types"`
	ExcludeEventTypes []string `json:"exclude_event_types"`
	Quiet             bool     `json:"quiet"`
	Follow            bool     `json:"follow"`
}

// providerEvent is one decoded Provider event line.
//
// Only the members this Provider forwards are modelled. Payload is kept as raw
// bytes rather than a decoded map, because re-encoding it would drop every member
// the Cluster does not model and the operator would read a trimmed event as the
// whole one.
type providerEvent struct {
	EventType string          `json:"event_type"`
	Timestamp string          `json:"timestamp"`
	SessionID string          `json:"session_id"`
	Payload   json.RawMessage `json:"payload"`
	TraceID   string          `json:"trace_id"`
	Source    string          `json:"source"`
	EventID   string          `json:"event_id"`
}

// eventsRecordEvent is one event inside a record frame.
//
// Payload is a string carrying the Provider's own JSON bytes, because the Cluster
// seam forwards the document verbatim and never models its shape.
type eventsRecordEvent struct {
	EventType string `json:"event_type"`
	Payload   string `json:"payload"`
}

// eventsRecord is the record-frame body: one bounded batch of events.
type eventsRecord struct {
	Events []eventsRecordEvent `json:"events"`
}

// followEvents emits one strict Provider CLI JSONL events stream.
//
// The frame sequence mirrors followOutput because both are bounded streams over
// the same transport: one started frame, zero or more record frames and exactly
// one terminal frame. A consumer that stops reading therefore always learns how
// the stream ended, and a stream that stops without a terminal frame is
// interrupted rather than complete.
func (p *provider) followEvents(ctx context.Context, request request, writer io.Writer) error {
	streamCtx, cancel := followRequestContext(ctx, request.DeadlineAtMS, p.now())
	defer cancel()
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	sequence := int64(1)
	if err := encoder.Encode(streamFrame{version: currentVersion(), RequestID: request.RequestID, Type: frameStarted, Sequence: sequence}); err != nil {
		return fmt.Errorf("encode events start: %w", err)
	}
	sequence++

	batcher := newEventsBatcher(encoder, request.RequestID, p.now, &sequence)
	endError := p.runEvents(streamCtx, request, batcher)
	flushErr := batcher.flush()
	if endError == nil {
		endError = flushErr
	}

	terminal := streamFrame{version: currentVersion(), RequestID: request.RequestID, Type: frameEnd, Sequence: sequence}
	if endError != nil {
		terminal.Error = streamError(endError)
	}
	if err := encoder.Encode(terminal); err != nil {
		return fmt.Errorf("encode events end: %w", err)
	}
	return nil
}

// eventsBatcher accumulates events into byte-bounded record frames.
//
// Batching exists because a burst of events would otherwise cost one frame each on
// the connection that also carries heartbeats, inventory reports and command
// receipts. The bound is the caller's own byte budget, so one batch cannot
// monopolise the shared link.
type eventsBatcher struct {
	encoder   *json.Encoder
	requestID string
	now       func() time.Time
	sequence  *int64
	events    []eventsRecordEvent
	bytes     int
	limit     int
	truncated bool
}

func newEventsBatcher(encoder *json.Encoder, requestID string, now func() time.Time, sequence *int64) *eventsBatcher {
	return &eventsBatcher{encoder: encoder, requestID: requestID, now: now, sequence: sequence, limit: eventsDefaultBytes}
}

// setLimit applies the caller's byte budget to the batch.
func (b *eventsBatcher) setLimit(limit int) {
	if limit <= 0 {
		limit = eventsDefaultBytes
	}
	if limit > eventsMaxBytes {
		limit = eventsMaxBytes
	}
	b.limit = limit
}

// add appends one event, flushing first when the batch would exceed its budget.
func (b *eventsBatcher) add(event eventsRecordEvent) error {
	size := len(event.EventType) + len(event.Payload) + eventsRecordOverhead
	if len(b.events) > 0 && b.bytes+size > b.limit {
		if err := b.flush(); err != nil {
			return err
		}
	}
	b.events = append(b.events, event)
	b.bytes += size
	return nil
}

// markTruncated records that an event was dropped because it exceeded the byte
// budget, so the next emitted batch carries the label.
func (b *eventsBatcher) markTruncated() {
	b.truncated = true
}

// flush emits the accumulated batch as one record frame.
func (b *eventsBatcher) flush() error {
	// A truncated-only flush emits an empty labelled batch on purpose. The label is
	// the only evidence that an event was dropped, and the adapter forwards
	// Truncated on record frames only, so an unlabelled drop would reach the
	// operator as a complete stream that silently lost an event.
	if len(b.events) == 0 && !b.truncated {
		return nil
	}
	payload, err := json.Marshal(eventsRecord{Events: b.events})
	if err != nil {
		return fmt.Errorf("encode events record: %w", err)
	}
	frame := streamFrame{
		version:      currentVersion(),
		RequestID:    b.requestID,
		Type:         frameRecord,
		Sequence:     *b.sequence,
		ObservedAtMS: b.now().UnixMilli(),
		Record:       payload,
		Truncated:    b.truncated,
	}
	if err := b.encoder.Encode(frame); err != nil {
		return fmt.Errorf("write events record: %w", err)
	}
	*b.sequence = *b.sequence + 1
	b.events = nil
	b.bytes = 0
	b.truncated = false
	return nil
}

// runEvents validates the request, resolves the exact row and streams the
// Provider CLI's event lines.
func (p *provider) runEvents(ctx context.Context, request request, batcher *eventsBatcher) error {
	var payload eventsPayload
	if err := decodeStrict(request.Payload, &payload); err != nil {
		return fmt.Errorf("%w: invalid events payload", errInvalidRequest)
	}
	if payload.MaxEvents < 0 || payload.MaxEvents > eventsMaxMax || payload.MaxBytes < 0 || payload.MaxBytes > eventsMaxBytes {
		return fmt.Errorf("%w: invalid events payload", errInvalidRequest)
	}
	// One option says "stop after N" and the other says "never stop", so a caller
	// who passed both expected neither. Refusing is the only answer that does not
	// silently pick one.
	if payload.Follow && payload.MaxEvents > 0 {
		return fmt.Errorf("%w: max_events and follow are mutually exclusive", errInvalidRequest)
	}
	resolved, err := p.resolveReadTarget(ctx, request.Target)
	if err != nil {
		return err
	}
	args, err := runtimeEventsArgs(resolved, payload)
	if err != nil {
		return err
	}
	runner, ok := p.runner.(streamCommandRunner)
	if !ok {
		return fmt.Errorf("%w: events runner is unavailable", errUnsupported)
	}
	limit := payload.MaxBytes
	if limit == 0 {
		limit = eventsDefaultBytes
	}
	batcher.setLimit(limit)
	return runner.Follow(ctx, args, limit, func(record followRecord) error {
		event, ok := decodeProviderEvent(record)
		if !ok {
			// A line that cannot be decoded is either truncated by the byte budget
			// or not an event at all. Ending the stream would report a Provider
			// failure for what is only one oversized event, and the operator would
			// lose every event written after it. Dropping it silently is worse: the
			// stream would look complete while an event was missing. So the drop is
			// labelled and the stream continues.
			if record.Truncated {
				batcher.markTruncated()
				return batcher.flush()
			}
			return nil
		}
		return batcher.add(event)
	})
}

// decodeProviderEvent turns one Provider stdout line into a record event.
//
// The Provider prints one JSON object per line. A truncated line is not valid JSON,
// so it is reported as undecodable rather than parsed partially, because a
// half-parsed event would carry a payload nobody can trust.
func decodeProviderEvent(record followRecord) (eventsRecordEvent, bool) {
	if record.Truncated {
		return eventsRecordEvent{}, false
	}
	line := strings.TrimSpace(record.Line)
	if line == "" {
		return eventsRecordEvent{}, false
	}
	var event providerEvent
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		return eventsRecordEvent{}, false
	}
	if event.EventType == "" {
		return eventsRecordEvent{}, false
	}
	payload := "{}"
	if len(event.Payload) > 0 {
		payload = string(event.Payload)
	}
	return eventsRecordEvent{EventType: event.EventType, Payload: payload}, true
}

// runtimeEventsArgs builds the Provider argv for one events stream.
//
// The row selector comes from runtimeRowSelector rather than being spelled here,
// because a builder that spells its own argv is the one that omits part of the
// address: without the PID the Provider resolves the manager row, and without the
// kind it cannot see a member agent at all.
//
// `--json` is never passed. The Provider rejects it together with the event
// stream, because the stream is already one JSON object per line; adding it would
// turn a working invocation into a usage error.
func runtimeEventsArgs(target providerSessionTarget, payload eventsPayload) ([]string, error) {
	if target.PID <= 0 {
		return nil, fmt.Errorf("%w: events requires an exact PID", errInvalidRequest)
	}
	args := append([]string{"runtime", "events"}, runtimeRowSelector(target)...)
	if len(payload.EventTypes) > 0 {
		args = append(args, "--event-types", strings.Join(payload.EventTypes, ","))
	}
	if len(payload.ExcludeEventTypes) > 0 {
		args = append(args, "--exclude-event-types", strings.Join(payload.ExcludeEventTypes, ","))
	}
	if payload.Quiet {
		// The Provider's own shorthand. It deliberately keeps tool_call.warning,
		// because an operator who hides tool payloads did not ask to hide warnings
		// about tools. Inheriting that judgement is the point: only the Provider
		// knows which of its types are payload and which are diagnostic.
		args = append(args, "--no-tool-calls")
	}
	if payload.Follow {
		return append(args, "-f"), nil
	}
	if payload.MaxEvents > 0 {
		args = append(args, "--max-events", fmt.Sprint(payload.MaxEvents))
	}
	return args, nil
}

// runtimeRowSelector is the shared exact-row address prefix.
//
// One spelling of "address this exact agent" serves every runtime surface, so a
// new surface cannot invent a narrower selector by accident.
func runtimeRowSelector(target providerSessionTarget) []string {
	args := []string{"-s", target.SessionID, "-p", fmt.Sprint(target.PID)}
	if target.IsTask {
		args = append(args, "--is-task")
	}
	return args
}
