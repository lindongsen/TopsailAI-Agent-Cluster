package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"topsailai_agent_cluster/internal/protocol"
)

// eventsRequest is the parsed intent of one events command. It carries the
// generation resolved from the committed inventory, because an events stream
// addresses a live provider process rather than persisted data.
type eventsRequest struct {
	EndpointID         string
	ResourceID         string
	ProviderGeneration string
	ProviderTarget     string
	MaxEvents          int
	MaxBytes           int
	EventTypes         []string
	ExcludeEventTypes  []string
	Quiet              bool
	Follow             bool
}

// EventsStreamer is the optional streaming seam for provider events. A client
// without it refuses events explicitly instead of degrading into something that
// looks like a stream, because an event channel has no persisted form to fall
// back to.
type EventsStreamer interface {
	StreamEvents(ctx context.Context, request protocol.EventsStreamRequest) (<-chan protocol.EventsStreamRecord, error)
}

// eventsStatusPrefix names the writer of every events status line, so a status
// line is never mistaken for provider event content that happens to contain the
// same words. It is a separate prefix from log.follow> because the two streams
// carry different data: an operator reading a transcript must be able to tell
// which surface produced a line.
const eventsStatusPrefix = "events>"

// renderEventsStatus returns one events status line. The prefix is always
// present, because the operator asked for a way to tell these lines apart from
// event content. With colour disabled the plain "events> <message>" form is
// returned, so a redirected stream and a --no-color run stay readable and
// byte-stable.
//
// jsonMode returns the bare message, because a JSON consumer parses records and a
// prefix or an escape sequence would corrupt the stream it is reading.
func renderEventsStatus(message, style string, policy ColorPolicy, jsonMode bool) string {
	if jsonMode {
		return message
	}
	prefix := RenderNamedPrompt(eventsStatusPrefix, policy)
	if !policy.Enabled || style == "" {
		return prefix + message
	}
	return prefix + style + message + ansiReset
}

// renderEventsQuietNotice returns the one line that states the reduced view is in
// force. It exists because a stream that silently omits records is a filtered
// view presented as a complete one, which is the same defect as an unlabelled
// truncation. The line is dim, because the reduced view is the default and needs
// no attention; it is printed once per stream, before the first record.
func renderEventsQuietNotice(policy ColorPolicy, jsonMode bool) string {
	return renderEventsStatus("quiet view: tool-call payload events are hidden; use --all to show every event", ansiDim, policy, jsonMode)
}

// renderEventsRecord appends one streamed record to the buffer.
//
// The event type and the observation time are this service's envelope, so they
// are rendered here. The payload is provider data, so it is sanitized through the
// same boundary the snapshot renderer uses and then rendered as readable text by
// renderStructuredBody, which is the existing renderer for a provider document.
// A stream must never be able to move the cursor or retitle the window just
// because it arrives in pieces.
func renderEventsRecord(buffer *bytes.Buffer, record protocol.EventsStreamRecord, color ColorPolicy, jsonMode bool) error {
	if jsonMode {
		encoded, err := json.Marshal(record)
		if err != nil {
			return fmt.Errorf("encode events record: %w", err)
		}
		buffer.Write(encoded)
		buffer.WriteByte('\n')
		return nil
	}
	for _, event := range record.Events {
		renderEvent(buffer, event, color)
	}
	if record.Truncated {
		// A shortened batch is always labelled, because a partial batch
		// presented as complete would hide which events were dropped.
		buffer.WriteString(renderEventsStatus("truncated: true", ansiDim, color, false))
		buffer.WriteByte('\n')
	}
	renderEventsTerminal(buffer, record, color, jsonMode)
	return nil
}

// renderEvent appends one event: its type, its observation time and its payload.
//
// The type is printed verbatim because it is the provider's own name and the
// cluster does not interpret it. The time is the cluster's observation time, not
// the provider's timestamp string, because the provider reports a local
// timezone-aware value that is neither comparable across hosts nor sortable.
func renderEvent(buffer *bytes.Buffer, event protocol.Event, color ColorPolicy) {
	header := sanitizeInlineText(event.EventType)
	if event.ObservedAtMS > 0 {
		header += " " + formatDateTimeMillis(event.ObservedAtMS, nil)
	}
	buffer.WriteString(filterProviderOutput(header, color))
	buffer.WriteByte('\n')
	if event.Payload == "" {
		return
	}
	// The payload is rendered first and sanitized second, which is the order
	// messages.go documents for the same reason: the renderer decodes JSON, so a
	// payload carrying the six characters \u001b becomes a real escape byte only
	// after decoding. Sanitizing before the decode therefore removes nothing and
	// lets the decoded byte reach the terminal. Sanitizing last is safe because it
	// only removes bytes, so the displayed text can never grow.
	body := filterProviderOutput(renderStructuredBody(event.Payload), color)
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		if line == "" {
			continue
		}
		buffer.WriteString("  ")
		buffer.WriteString(line)
		buffer.WriteByte('\n')
	}
	if event.Truncated {
		buffer.WriteString(renderEventsStatus("payload truncated", ansiDim, color, false))
		buffer.WriteByte('\n')
	}
}

// renderEventsTerminal appends the status line of a terminal record. A record
// that is not terminal contributes nothing.
//
// The quiet view is repeated on the terminal line for machine consumers, because
// a JSON reader cannot see the dim notice that a human sees. A stream that does
// not state what it filtered is a silent truncation.
func renderEventsTerminal(buffer *bytes.Buffer, record protocol.EventsStreamRecord, color ColorPolicy, jsonMode bool) {
	if !record.End {
		return
	}
	if record.ErrorCode == "" {
		buffer.WriteString(renderEventsStatus("events ended", ansiDim, color, jsonMode))
		buffer.WriteByte('\n')
		return
	}
	buffer.WriteString(renderEventsStatus("events ended: "+sanitizeInlineText(record.ErrorCode), ansiRed, color, jsonMode))
	buffer.WriteByte('\n')
}

// StreamEvents streams one provider process's events until the stream ends or ctx
// is cancelled. It is the standalone path: there is no terminal to observe a
// keypress, so the caller owns cancellation.
//
// A cancelled stream is a normal stop, not a failure, because the operator asked
// to stop watching rather than reporting an error.
func (r CommandRunner) StreamEvents(ctx context.Context, out io.Writer, request eventsRequest, jsonMode bool, color ColorPolicy) error {
	streamer, ok := r.API.(EventsStreamer)
	if !ok {
		return fmt.Errorf("events is unavailable: the API client does not support streaming events")
	}
	records, err := streamer.StreamEvents(ctx, request.protocolRequest())
	if err != nil {
		return err
	}
	quietNoticed := false
	for {
		select {
		case <-ctx.Done():
			_, writeErr := fmt.Fprintln(out, renderEventsStatus("events stopped", ansiDim, color, jsonMode))
			return writeErr
		case record, open := <-records:
			if !open {
				// A channel that closes without an end record is an interrupted
				// stream, never a clean finish, so the message is red.
				_, writeErr := fmt.Fprintln(out, renderEventsStatus("events ended: stream_interrupted", ansiRed, color, jsonMode))
				return writeErr
			}
			var buffer bytes.Buffer
			if record.Quiet && !quietNoticed {
				quietNoticed = true
				buffer.WriteString(renderEventsQuietNotice(color, jsonMode))
				buffer.WriteByte('\n')
			}
			if err := renderEventsRecord(&buffer, record, color, jsonMode); err != nil {
				return err
			}
			if _, err := out.Write(buffer.Bytes()); err != nil {
				return err
			}
			if record.End {
				return nil
			}
		}
	}
}

// protocolRequest converts the parsed intent into the wire request. It is the
// single conversion site, so the interactive and standalone paths cannot send
// different requests for the same command line.
func (r eventsRequest) protocolRequest() protocol.EventsStreamRequest {
	return protocol.EventsStreamRequest{
		EndpointID:         r.EndpointID,
		ResourceID:         r.ResourceID,
		ProviderGeneration: r.ProviderGeneration,
		ProviderTarget:     r.ProviderTarget,
		MaxEvents:          r.MaxEvents,
		MaxBytes:           r.MaxBytes,
		EventTypes:         r.EventTypes,
		ExcludeEventTypes:  r.ExcludeEventTypes,
		Quiet:              r.Quiet,
		Follow:             r.Follow,
	}
}

// EventsOptions is the option half of an events command line. It is exported so
// the standalone surface applies the same rules through the same function,
// because two copies of one grammar drift: the quiet default, the --all override,
// the inclusion-replaces rule and the count/follow exclusion would each have to be
// reproduced, and a missed one is silent.
type EventsOptions struct {
	MaxEvents         int
	EventTypes        []string
	ExcludeEventTypes []string
	Quiet             bool
	Follow            bool
}

// EventsRequest is the exported spelling of the parsed events intent, so the
// standalone surface can build the request the interactive parser produces. It is
// an alias rather than a second struct, because two structs for one request would
// let the two surfaces send different requests for the same command line.
type EventsRequest = eventsRequest

// EventsOptionsFromFlags applies the rules that decide what a stream shows,
// independently of how the tokens were spelled. Both surfaces call it, so each
// rule exists once.
//
// The quiet view is the default, so quiet arrives true and only --all clears it.
// An explicit inclusion filter replaces the default view rather than intersecting
// with it: an operator who named the types they want has stated what to show, and
// intersecting the two could legitimately produce zero events, which the operator
// would read as an idle agent rather than as an empty filter.
//
// --max-events and --follow are refused together, because one says "stop after N"
// and the other says "never stop"; a caller who passed both expected neither.
// countExplicit separates a count the operator named from the default bound, so
// the default cannot make the follow form unreachable.
func EventsOptionsFromFlags(maxEvents int, countExplicit bool, eventTypes, excludeEventTypes []string, quiet, follow bool) (EventsOptions, error) {
	if follow && countExplicit {
		return EventsOptions{}, fmt.Errorf("--max-events and --follow are mutually exclusive: one stops after a count and the other never stops")
	}
	if follow {
		// A follow stream has no count, so the count must not be forwarded as a
		// bound the provider would apply.
		maxEvents = 0
	}
	if len(eventTypes) > 0 {
		quiet = false
	}
	return EventsOptions{
		MaxEvents:         maxEvents,
		EventTypes:        eventTypes,
		ExcludeEventTypes: excludeEventTypes,
		Quiet:             quiet,
		Follow:            follow,
	}, nil
}

// ParseEventTypeList splits a comma-separated event type list. It is exported so
// the standalone surface rejects an empty entry through the same rule, because a
// trailing comma would otherwise silently drop a filter the operator believed they
// had set.
func ParseEventTypeList(raw string) ([]string, error) {
	return parseEventTypeList(raw)
}

// eventsUsage is the single usage string for the events grammar, so every
// rejection names the same accepted forms.
const eventsUsage = "usage: events [--max-events <n>] [--event-types <list>] [--exclude-event-types <list>] [--all] [-f|--follow] [session]"

// parseEventsArgs splits an optional session token from the stream options.
//
// The quiet view is the default, so Quiet starts true and only --all clears it.
// An explicit --event-types replaces the default view rather than intersecting
// with it: an operator who named the types they want has stated what to show, and
// intersecting the two could legitimately produce zero events, which the operator
// would read as an idle agent rather than as an empty filter.
//
// --max-events and --follow are refused together, because one says "stop after N"
// and the other says "never stop"; a caller who passed both expected neither.
func parseEventsArgs(rest string, fallbackMaxEvents, fallbackMaxBytes int) (eventsRequest, error) {
	request := eventsRequest{MaxEvents: fallbackMaxEvents, MaxBytes: fallbackMaxBytes, Quiet: true}
	// countExplicit records whether the operator named a count. The default is a
	// bound for the bounded form, not a request, so it must not collide with
	// --follow: "events -f" is a valid command line and refusing it would make the
	// follow form unreachable without also passing a count it must not have.
	countExplicit := false
	target := ""
	tokens := strings.Fields(rest)
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		switch {
		case token == "--max-events":
			if i+1 >= len(tokens) {
				return eventsRequest{}, fmt.Errorf("%s", eventsUsage)
			}
			i++
			parsed, err := parseEventCount(tokens[i])
			if err != nil {
				return eventsRequest{}, err
			}
			request.MaxEvents = parsed
			countExplicit = true
		case strings.HasPrefix(token, "--max-events="):
			parsed, err := parseEventCount(strings.TrimPrefix(token, "--max-events="))
			if err != nil {
				return eventsRequest{}, err
			}
			request.MaxEvents = parsed
			countExplicit = true
		case token == "--event-types":
			if i+1 >= len(tokens) {
				return eventsRequest{}, fmt.Errorf("%s", eventsUsage)
			}
			i++
			parsed, err := parseEventTypeList(tokens[i])
			if err != nil {
				return eventsRequest{}, err
			}
			request.EventTypes = parsed
		case strings.HasPrefix(token, "--event-types="):
			parsed, err := parseEventTypeList(strings.TrimPrefix(token, "--event-types="))
			if err != nil {
				return eventsRequest{}, err
			}
			request.EventTypes = parsed
		case token == "--exclude-event-types":
			if i+1 >= len(tokens) {
				return eventsRequest{}, fmt.Errorf("%s", eventsUsage)
			}
			i++
			parsed, err := parseEventTypeList(tokens[i])
			if err != nil {
				return eventsRequest{}, err
			}
			request.ExcludeEventTypes = parsed
		case strings.HasPrefix(token, "--exclude-event-types="):
			parsed, err := parseEventTypeList(strings.TrimPrefix(token, "--exclude-event-types="))
			if err != nil {
				return eventsRequest{}, err
			}
			request.ExcludeEventTypes = parsed
		case token == "--all":
			request.Quiet = false
		case token == "-f" || token == "--follow":
			if request.Follow {
				return eventsRequest{}, fmt.Errorf("%s", eventsUsage)
			}
			request.Follow = true
		case strings.HasPrefix(token, "-"):
			return eventsRequest{}, fmt.Errorf("%s", eventsUsage)
		default:
			if target != "" {
				return eventsRequest{}, fmt.Errorf("%s", eventsUsage)
			}
			target = token
		}
	}
	options, err := EventsOptionsFromFlags(request.MaxEvents, countExplicit, request.EventTypes, request.ExcludeEventTypes, request.Quiet, request.Follow)
	if err != nil {
		return eventsRequest{}, err
	}
	request.MaxEvents = options.MaxEvents
	request.EventTypes = options.EventTypes
	request.ExcludeEventTypes = options.ExcludeEventTypes
	request.Quiet = options.Quiet
	request.Follow = options.Follow
	request.ResourceID = target
	return request, nil
}

// parseEventCount validates a positive event count.
func parseEventCount(raw string) (int, error) {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("--max-events must be a positive integer, got %q", raw)
	}
	if value > protocol.MaxEventsCeiling {
		return 0, fmt.Errorf("--max-events must be at most %d, got %d", protocol.MaxEventsCeiling, value)
	}
	return value, nil
}

// parseEventTypeList splits a comma-separated event type list. An empty entry is
// rejected rather than skipped, because a trailing comma would otherwise silently
// drop a filter the operator believed they had set.
func parseEventTypeList(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	types := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			return nil, fmt.Errorf("event type list %q contains an empty entry", raw)
		}
		types = append(types, trimmed)
	}
	return types, nil
}
