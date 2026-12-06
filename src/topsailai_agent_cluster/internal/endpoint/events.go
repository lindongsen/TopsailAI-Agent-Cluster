package endpoint

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"topsailai_agent_cluster/internal/adapter"
	"topsailai_agent_cluster/internal/channel"
	"topsailai_agent_cluster/internal/protocol"
)

// startEventsStream admits one events stream and runs it outside the channel read
// loop. The read loop must never block on a stream: an events stream stays open for
// as long as the operator watches or the budget allows, so running it inline would
// stop command, heartbeat, inventory and launch delivery for the whole session.
//
// Admission is bounded and non-blocking. A stream beyond the concurrency bound is
// rejected instead of queued, because a queued stream would start late while the
// operator already believes it is live, and an events stream that starts late has
// already missed the events it was started to observe.
func (s *Service) startEventsStream(ctx context.Context, frame channel.Frame) {
	requestID := frame.RequestID
	if frame.EventsStreamRequest == nil {
		s.sendEventsEnd(ctx, requestID, "invalid_request", false, false)
		return
	}
	request := *frame.EventsStreamRequest
	// The policy check runs before the streamer is consulted, so a refused caller
	// cannot infer whether this Endpoint can stream events. A refusal ends the
	// stream with a terminal frame rather than a snapshot, because the consumer is
	// waiting for a stream and a snapshot would look like a complete one.
	if err := s.permitOperation(frame, protocol.OperationEventsStream); err != nil {
		s.sendEventsEnd(ctx, requestID, s.refuseFrame(ctx, frame, protocol.OperationEventsStream, err), false, request.Quiet)
		return
	}
	streamer, ok := s.executor.(EventsStreamer)
	if !ok {
		// The adapter cannot stream events. Reporting unsupported is honest;
		// degrading the request into a snapshot would show a stream that never
		// updates, and an empty stream would present "not supported" as "nothing
		// happened".
		s.sendEventsEnd(ctx, requestID, protocol.EventsUnsupported, false, request.Quiet)
		return
	}
	select {
	case s.eventsSlots <- struct{}{}:
	default:
		s.sendEventsEnd(ctx, requestID, protocol.EventsTooManyStreams, false, request.Quiet)
		return
	}
	streamCtx, cancel := context.WithCancel(ctx)
	s.eventsMu.Lock()
	if _, exists := s.activeEvents[requestID]; exists {
		s.eventsMu.Unlock()
		cancel()
		<-s.eventsSlots
		s.sendEventsEnd(ctx, requestID, "duplicate_request", false, request.Quiet)
		return
	}
	s.activeEvents[requestID] = cancel
	s.eventsMu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.eventsMu.Lock()
			delete(s.activeEvents, requestID)
			s.eventsMu.Unlock()
			cancel()
			<-s.eventsSlots
		}()
		s.runEventsStream(streamCtx, requestID, streamer, request)
	}()
}

// runEventsStream streams chunks until the adapter stops, then always terminates the
// stream with exactly one end frame. A consumer that stops receiving chunks without
// an end frame must treat the stream as interrupted, so the end frame is sent on
// every exit path, including cancellation and adapter failure.
func (s *Service) runEventsStream(ctx context.Context, requestID string, streamer EventsStreamer, request protocol.EventsStreamRequest) {
	truncated := false
	err := streamer.StreamEvents(ctx, request, func(chunk protocol.EventsChunk) error {
		if chunk.Truncated {
			truncated = true
		}
		if chunk.ObservedAtMS == 0 {
			chunk.ObservedAtMS = time.Now().UnixMilli()
		}
		return s.sendEventsFrame(ctx, channel.Frame{
			Type:            channel.FrameEventsChunk,
			ProtocolVersion: channel.ProtocolVersion,
			RequestID:       requestID,
			EventsChunk:     &chunk,
		})
	})
	code := ""
	// A Provider-reported code is the classification when this Endpoint recognises
	// it. It is extracted once so the switch does not have to call the extractor
	// twice, and so an unrecognised code falls through to the sentinel checks below
	// instead of being forwarded as if it were a Cluster code.
	providerCode, providerCoded := providerStreamCode(err)
	switch {
	case err == nil:
	case errors.Is(err, context.DeadlineExceeded):
		// The stream reached its own budget. This is a timeout, not a stop: nobody
		// cancelled anything, and reporting `cancelled` would send the operator
		// looking for whoever stopped the stream while it had simply expired.
		code = "follow_timeout"
		s.logEventsFailure(requestID, request, code, err)
	case errors.Is(err, context.Canceled):
		// A real cancellation: the consumer stopped the stream, or the Endpoint is
		// shutting down. This keeps `cancelled`, because that is what happened, and
		// it is deliberately not logged as a failure.
		code = "cancelled"
	case providerCoded && providerCode == "follow_timeout":
		// The Provider reported that its own budget expired. It reaches this branch
		// when it classified the failure in its response document rather than by
		// returning a wrapped context error, so the sentinel checks above cannot see
		// it.
		code = "follow_timeout"
		s.logEventsFailure(requestID, request, code, err)
	case providerCoded && providerCode == "cancelled":
		// The Provider reported its own cancellation, so the stream ended for a
		// reason the Provider already classified. Reporting it as provider_error
		// would tell the operator the Provider had failed when it had behaved
		// correctly, and it would hide the one fact that explains the empty tail:
		// the stream was stopped rather than broken.
		code = "cancelled"
		s.logEventsFailure(requestID, request, code, err)
	case providerCoded && providerCode == protocol.EventsGenerationRequired:
		// The target has no verified generation, so there is no live channel to
		// subscribe to. This is a refusal with a real cause, not a provider fault,
		// and it must keep its own code so the operator learns to use logs instead.
		code = protocol.EventsGenerationRequired
		s.logEventsFailure(requestID, request, code, err)
	case providerCoded && providerCode == "unsupported":
		// The Provider cannot stream events for this target. That is a capability
		// answer, not a fault, so it keeps the same code the adapter-level sentinel
		// produces.
		code = protocol.EventsUnsupported
		s.logEventsFailure(requestID, request, code, err)
	case providerCoded && providerCode == "invalid_request":
		// The Provider rejected the request it was given, so the fault is in the
		// request rather than in the Provider. Naming it provider_error would send
		// the operator to investigate a Provider that refused correctly.
		code = "invalid_request"
		s.logEventsFailure(requestID, request, code, err)
	case errors.Is(err, adapter.ErrUnsupported):
		// The adapter cannot stream events. Reporting unsupported is honest;
		// degrading the request into a snapshot would show a stream that never
		// updates.
		code = protocol.EventsUnsupported
	case errors.Is(err, adapter.ErrBusy):
		// A capacity refusal means the adapter was never invoked, so it proves
		// nothing about the provider. Reporting it as provider_error would send the
		// operator to investigate a provider that was never called.
		code = protocol.AdapterBusy
		s.logEventsFailure(requestID, request, code, err)
	case errors.Is(err, adapter.ErrOutputLimit):
		// A local byte budget stopped the stream, so the provider was not at fault.
		// Reporting it as provider_error would send the operator to investigate a
		// provider that behaved correctly.
		code = protocol.OutputLimit
		s.logEventsFailure(requestID, request, code, err)
	default:
		code = "provider_error"
		s.logEventsFailure(requestID, request, code, err)
	}
	s.sendEventsEnd(ctx, requestID, code, truncated, request.Quiet)
}

// sendEventsFrame writes one events frame onto the shared channel connection.
//
// The write deliberately does not use the stream's own context, for the same reason
// sendFollowFrame does not: the channel is one websocket shared by every stream,
// heartbeat, inventory report, command receipt and response, and the websocket
// library closes the whole connection on any error from any method, including a
// context expiration. Writing with the stream's context therefore made one stream's
// cancellation destroy the entire link.
//
// The detached context is given a bounded budget rather than no deadline, because an
// unbounded write would hold the connection's write lock and delay every other frame
// on the same link.
func (s *Service) sendEventsFrame(ctx context.Context, frame channel.Frame) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), followWriteTimeout)
	defer cancel()
	return s.channel.SendFrame(writeCtx, frame)
}

// sendEventsEnd emits the single terminal frame for an events stream request.
//
// Delivery is best-effort, exactly as it is for a follow. The Endpoint keeps no
// stream journal, so a terminal frame that cannot be sent is never queued and never
// replayed on reconnect. The contract that makes best-effort safe is on the Server:
// a disconnected Endpoint terminates its pending streams with the Server-inferred
// endpoint_offline code, so the consumer still learns the stream was interrupted
// rather than finished.
//
// Quiet is repeated in the terminal frame so a machine consumer learns that records
// were omitted by request rather than by the provider having nothing to report. A
// script cannot see the terminal's dim notice, so the fact has to travel in the
// document.
func (s *Service) sendEventsEnd(ctx context.Context, requestID, code string, truncated, quiet bool) {
	end := protocol.EventsEnd{ErrorCode: code, ObservedAtMS: time.Now().UnixMilli(), Truncated: truncated, Quiet: quiet}
	if err := s.sendEventsFrame(ctx, channel.Frame{
		Type:            channel.FrameEventsEnd,
		ProtocolVersion: channel.ProtocolVersion,
		RequestID:       requestID,
		EventsEnd:       &end,
	}); err != nil {
		s.logEventsEndLost(requestID, code, err)
	}
}

// logEventsEndLost records that an events terminal frame never reached the Server.
//
// An offline channel stays at WARN because it is a connectivity state rather than an
// operation failure, but the message states the loss explicitly instead of claiming
// the frame was deferred. Any other transport failure is a genuine error and stays
// at ERROR.
func (s *Service) logEventsEndLost(requestID, code string, err error) {
	if s.logger == nil {
		return
	}
	level := slog.LevelWarn
	if !errors.Is(err, channel.ErrOffline) {
		level = slog.LevelError
	}
	s.logger.Log(context.Background(), level, "events stream terminal frame lost",
		"request_id", requestID, "error_code", code, "error", err)
}

// logEventsFailure records why one events stream ended abnormally, with the fields
// needed to identify the affected session without re-running the code.
//
// The reported code is logged alongside the error because the code is the
// classification the operator sees, and the error is the evidence behind it. Logging
// only one of the two hides either the symptom or its cause.
func (s *Service) logEventsFailure(requestID string, request protocol.EventsStreamRequest, code string, err error) {
	if s.logger == nil {
		return
	}
	s.logger.Error("events stream failed",
		"request_id", requestID,
		"endpoint_id", request.EndpointID,
		"resource_id", request.ResourceID,
		"provider_generation", request.ProviderGeneration,
		"max_events", request.MaxEvents,
		"max_bytes", request.MaxBytes,
		"quiet", request.Quiet,
		"follow", request.Follow,
		"error_code", code,
		"error", err)
}

// stopEventsStreams cancels every active events stream. It runs during shutdown so a
// provider child process is not left subscribed after the Endpoint stops serving.
func (s *Service) stopEventsStreams() {
	s.eventsMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(s.activeEvents))
	for _, cancel := range s.activeEvents {
		cancels = append(cancels, cancel)
	}
	s.eventsMu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// cancelEventsStream stops one events stream because its consumer stopped watching.
//
// The Server drops its pending entry the moment the operator stops reading, so the
// chunks this Endpoint keeps producing are discarded on arrival. Without this
// cancellation the Endpoint would keep the stream goroutine, one of its
// maxConcurrentEventsStreams slots and the adapter's slot until the stream budget
// expired, which is thirty minutes by default.
//
// Only the cancel function is invoked here. Deleting the entry and releasing the slot
// stay in the goroutine's deferred cleanup, so a cancel that races the adapter's own
// exit cannot release the slot twice.
//
// An unknown request ID is not an error: the stream may have already sent its
// terminal frame, and the Server sends this frame only when it believes the Endpoint
// is still streaming. Treating that race as a failure would log an error for a
// correct sequence.
func (s *Service) cancelEventsStream(requestID string) {
	s.eventsMu.Lock()
	cancel, ok := s.activeEvents[requestID]
	s.eventsMu.Unlock()
	if !ok {
		return
	}
	cancel()
}
