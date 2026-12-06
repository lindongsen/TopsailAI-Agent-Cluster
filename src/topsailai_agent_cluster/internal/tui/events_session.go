package tui

import (
	"bytes"
	"context"
	"fmt"
	"sync"

	"topsailai_agent_cluster/internal/protocol"
)

// eventsPendingBytes bounds the rendered output that may wait for the editor to
// print it. The pump keeps reading the stream while the editor is between polls,
// so a provider burst is absorbed here instead of overflowing the transport
// queue. It matches the follow bound, because both streams share one transport
// and one editor poll cadence.
const eventsPendingBytes = 4 << 20

// eventsSession streams provider events while the editor waits for a key. It
// implements WatchSession, so the existing editor loop observes it between polls
// and stops it on the first decoded key without a second goroutine writing to the
// terminal.
//
// A pump goroutine is the only reader of the record stream. It renders each
// record as it arrives and holds the bytes until the editor prints them, so the
// transport is drained continuously instead of once per editor poll. Draining
// only on the poll tick let a provider burst fill the bounded transport queues and
// terminate the stream with consumer_overflow, even though the operator's
// terminal was keeping up.
type eventsSession struct {
	cancel context.CancelFunc
	color  ColorPolicy
	done   chan struct{}
	// request is the intent this stream was opened for, so a diagnostic names the
	// session the operator asked to watch rather than whatever the selection
	// happens to be when the stream ends.
	request eventsRequest

	mu      sync.Mutex
	cond    *sync.Cond
	pending []byte
	ended   bool
	err     error

	// quietNoticed records that the reduced-view notice was already emitted, so
	// the notice appears once per stream rather than once per record.
	quietNoticed bool
	// terminalSeen and terminalCode describe the stream's own terminal record. A
	// stream that ends without one was interrupted, never finished.
	terminalSeen bool
	terminalCode string
	interrupted  bool

	stopOnce sync.Once
}

// newEventsSession starts one events stream. The caller owns the parent context,
// so a prompt that ends for any reason also ends the stream.
//
// The open runs in its own goroutine, because the caller is the REPL prompt and it
// opens the stream before it starts reading keys. A synchronous open made the
// terminal deaf for the whole provider startup window, so "any key stops" waited
// for the provider instead of for the operator.
//
// A client without the streaming seam is refused here, because that is a
// capability decision rather than a network wait, and the caller must report it
// before the prompt is drawn.
func newEventsSession(parent context.Context, api InteractiveAPI, request eventsRequest, color ColorPolicy) (*eventsSession, error) {
	streamer, ok := api.(EventsStreamer)
	if !ok {
		return nil, fmt.Errorf("events is unavailable: the API client does not support streaming events")
	}
	ctx, cancel := context.WithCancel(parent)
	session := &eventsSession{cancel: cancel, color: color, done: make(chan struct{}), request: request}
	session.cond = sync.NewCond(&session.mu)
	go session.open(ctx, streamer)
	return session, nil
}

// open performs the blocking request and hands the stream to the pump. It is the
// only place the transport is opened, so every construction path shares one
// ordering: the session exists first, the stream is attached second.
func (s *eventsSession) open(ctx context.Context, streamer EventsStreamer) {
	records, err := streamer.StreamEvents(ctx, s.request.protocolRequest())
	if err != nil {
		s.failStart(err)
		return
	}
	go s.pump(records)
}

// failStart records a stream that never opened. It is reported once, through the
// same Idle seam the editor already polls, so the operator reads one diagnostic
// line instead of a prompt that silently does nothing.
//
// The failure is carried as a rendered line and not as Idle's error, because an
// Idle error ends the editor read. A stream that could not start is a diagnostic
// about one command, not a reason to destroy the operator's prompt.
func (s *eventsSession) failStart(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		// The operator stopped the prompt before the request returned, so there is
		// no prompt left to report to.
		return
	}
	s.pending = append(s.pending, []byte(renderEventsStatus("events failed: "+sanitizeInlineText(err.Error()), ansiRed, s.color, false)+"\n")...)
	s.ended = true
	s.cond.Broadcast()
}

// pump is the only reader of the record stream. It renders every record as it
// arrives, so the transport never waits for the editor's poll tick.
func (s *eventsSession) pump(records <-chan protocol.EventsStreamRecord) {
	for {
		select {
		case <-s.done:
			return
		case record, open := <-records:
			if !open {
				// A channel that closes without a terminal record is an
				// interrupted stream, never a clean finish, so the message is red.
				s.markInterrupted()
				s.finish([]byte(renderEventsStatus("events ended: stream_interrupted", ansiRed, s.color, false) + "\n"))
				return
			}
			var buffer bytes.Buffer
			if record.Quiet && !s.noticeQuiet() {
				buffer.WriteString(renderEventsQuietNotice(s.color, false))
				buffer.WriteByte('\n')
			}
			if err := renderEventsRecord(&buffer, record, s.color, false); err != nil {
				s.finishError(err)
				return
			}
			if record.End {
				s.markTerminal(record.ErrorCode)
			}
			if !s.append(buffer.Bytes(), record.End) {
				return
			}
			if record.End {
				return
			}
		}
	}
}

// noticeQuiet reports whether the reduced-view notice still has to be emitted,
// and records that it was. It is separate from append so the notice is decided
// once per stream rather than once per record.
func (s *eventsSession) noticeQuiet() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.quietNoticed {
		return true
	}
	s.quietNoticed = true
	return false
}

// append holds one rendered record until the editor prints it. It reports false
// when the stream was stopped, so the pump exits instead of accumulating output
// nobody will read.
//
// The pending bound applies backpressure rather than dropping data: a consumer
// that genuinely cannot keep up must be reported as an overflow by the transport,
// never silently presented with a partial stream. A single record larger than the
// bound is still accepted once the buffer is empty, because waiting for room that
// can never be freed would deadlock the pump.
func (s *eventsSession) append(payload []byte, end bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.ended && len(s.pending) > 0 && len(s.pending)+len(payload) > eventsPendingBytes {
		s.cond.Wait()
	}
	if s.ended {
		return false
	}
	s.pending = append(s.pending, payload...)
	if end {
		s.ended = true
	}
	return true
}

// markTerminal records the stream's own terminal record, so a later reader can
// tell a reported end from an interruption.
func (s *eventsSession) markTerminal(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.terminalSeen = true
	s.terminalCode = code
}

// markInterrupted records that the stream ended without a terminal record.
func (s *eventsSession) markInterrupted() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interrupted = true
}

// finish records the terminal state of the stream and wakes any waiter.
func (s *eventsSession) finish(payload []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.pending = append(s.pending, payload...)
	s.ended = true
	s.cond.Broadcast()
}

// finishError records a rendering failure, which is this service's own fault
// rather than a provider event, so it is surfaced through Idle's error.
func (s *eventsSession) finishError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return
	}
	s.err = err
	s.ended = true
	s.cond.Broadcast()
}

// Idle returns every byte the pump has accumulated and clears them. It never
// blocks, so a keypress is never delayed behind a slow stream.
func (s *eventsSession) Idle() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	payload := s.pending
	s.pending = nil
	err := s.err
	s.err = nil
	if len(payload) > 0 {
		// The pump may be waiting for room, so releasing the buffer must wake it.
		s.cond.Signal()
	}
	return emptyToNil(payload), err
}

// Stop ends the stream. It is idempotent, because the editor stops the session on
// a keypress and the REPL stops it again when the prompt returns.
//
// The session is marked ended and the pump is released before the context is
// cancelled, so a pump waiting for room in the pending buffer, or waiting on a
// record that will never arrive, exits instead of holding the goroutine after the
// operator stopped watching.
func (s *eventsSession) Stop() {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		s.ended = true
		s.cond.Broadcast()
		s.mu.Unlock()
		close(s.done)
		s.cancel()
	})
}

// StopLabel names this session in the editor's stop message, so the operator
// reads the events wording rather than the auto-refresh wording.
func (s *eventsSession) StopLabel() string { return "events stopped" }

// Ended reports that the stream ended on its own rather than being stopped by the
// operator. The editor uses it to avoid printing a stop message for a stream that
// had already reported its own end.
func (s *eventsSession) Ended() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.terminalSeen || s.interrupted
}

// startEvents activates an armed events intent for the next prompt. It consumes
// the intent, so a keypress that stops the stream cannot silently re-arm it on the
// following prompt.
func startEvents(parent context.Context, api InteractiveAPI, state *interactiveState, options InteractiveOptions) WatchSession {
	if state.events == nil {
		return nil
	}
	request := *state.events
	state.events = nil
	if options.WatchReader == nil {
		return nil
	}
	session, err := newEventsSession(parent, api, request, options.Color)
	if err != nil {
		// The stream could not start, so the operator gets one diagnostic line
		// instead of a prompt that silently does nothing.
		return &failedEventsSession{message: err.Error(), color: options.Color}
	}
	return session
}

// failedEventsSession reports a stream that never started. It exists so the
// failure surfaces on the next prompt through the same seam, instead of being
// swallowed by the command that armed the intent.
type failedEventsSession struct {
	message string
	color   ColorPolicy
	once    sync.Once
}

// Idle reports the start failure exactly once.
func (s *failedEventsSession) Idle() ([]byte, error) {
	var payload []byte
	s.once.Do(func() {
		payload = []byte(renderEventsStatus("events failed: "+sanitizeInlineText(s.message), ansiRed, s.color, false) + "\n")
	})
	return payload, nil
}

// Stop is a no-op, because no stream was started.
func (s *failedEventsSession) Stop() {}

// StopLabel names this session in the editor's stop message.
func (s *failedEventsSession) StopLabel() string { return "events stopped" }
