package tui

import (
	"context"
	"fmt"
	"io"

	"topsailai_agent_cluster/internal/protocol"
)

// interactiveEvents arms one provider-event stream for the next prompt.
//
// Both the bounded form and the follow form arm the stream instead of running it
// inline, because the editor owns the terminal and is the only writer. Arming
// keeps the existing watch seam, so a keypress stops either form through the same
// path that stops an auto-refresh loop, and a bounded read that is still waiting
// for its first event does not make the prompt deaf.
//
// The bounded form is not a history query. The provider channel has no replay, so
// a bounded read reports what happens next, up to the event count or the budget.
// An empty result therefore means nothing happened while watching, never that
// nothing ever happened, and the announcement says so.
func interactiveEvents(parent context.Context, api InteractiveAPI, state *interactiveState, rest string, maxBytes int, trustedOut io.Writer, color ColorPolicy) error {
	if state.Invalidated {
		return state.requireUsable()
	}
	request, err := parseEventsArgs(rest, protocol.DefaultMaxEvents, maxBytes)
	if err != nil {
		return err
	}
	// The parser stores the optional positional token in ResourceID, because that
	// is the field the request carries once the target is resolved. It is read
	// here before resolution overwrites it with the resolved cluster identity.
	target := request.ResourceID
	ctx, cancel := commandContext(parent)
	defer cancel()
	endpointID, resourceID, err := logsTarget(ctx, api, state, "events", target)
	if err != nil {
		return err
	}
	loaded, err := loadReports(ctx, api, endpointID)
	if err != nil {
		return err
	}
	// The gate runs before the stream is armed, because arming sends a frame to
	// the machine. Reading the endpoint record above is allowed: it is a store
	// read, and it is what supplies the state this gate reads.
	if endpoint, ok := endpointByID(loaded, endpointID); ok {
		if gateErr := requireQueryableEndpoint(endpoint); gateErr != nil {
			return gateErr
		}
	}
	_, _, session, err := findSessionInEndpoint(loaded, endpointID, resourceID)
	if err != nil {
		return numericTokenHint(target, err)
	}
	// events is stricter than logs on purpose. An output read addresses a
	// persisted file, so an unverified row is still readable; an event stream
	// addresses a live process, so a row with no generation cannot be followed at
	// all. The refusal names the real reason and the one command that can help,
	// because "not found" and "generation changed" are both false here and both
	// hide the only recovery step.
	if session.ProviderGeneration == "" {
		return fmt.Errorf("session %s has no verified generation, so its events cannot be streamed; the provider channel addresses a live process, so use logs to read its persisted output instead", sessionIdentityLabel(session.ProviderDisplayName, session.ProviderSessionID, session.ClusterSessionID))
	}
	request.EndpointID = endpointID
	request.ResourceID = session.ClusterSessionID
	request.ProviderGeneration = session.ProviderGeneration
	request.ProviderTarget = session.ProviderTarget
	request.MaxBytes = maxBytes
	return armEventsStream(api, state, request, trustedOut)
}

// armEventsStream stores the intent for the next prompt and announces it.
//
// The announcement is written before the prompt is drawn, so the operator learns
// which session is being watched and that a key stops it. It carries the events
// prefix rather than the follow prefix, because the two streams carry different
// data and one prefix for both would make the terminal unable to say which.
func armEventsStream(api InteractiveAPI, state *interactiveState, request eventsRequest, trustedOut io.Writer) error {
	if _, ok := api.(EventsStreamer); !ok {
		return fmt.Errorf("events is unavailable: the API client does not support streaming events")
	}
	state.events = &request
	message := sanitizeInlineText(request.ResourceID) + " (any key stops)"
	if request.Follow {
		message += "; a dropped link loses the events it missed"
	} else {
		message += fmt.Sprintf("; next %d events, not history", request.MaxEvents)
	}
	_, err := fmt.Fprintln(trustedOut, renderEventsStatus(message, ansiDim, OutputColorPolicy(trustedOut), false))
	return err
}
