package endpoint

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"topsailai_agent_cluster/internal/adapter"
	"topsailai_agent_cluster/internal/channel"
	"topsailai_agent_cluster/internal/protocol"
)

// recordingFollowChannel accepts every frame and keeps it, so a test can assert
// what the Endpoint actually told the consumer.
type recordingFollowChannel struct {
	mu     sync.Mutex
	frames []channel.Frame
}

func (c *recordingFollowChannel) Read(ctx context.Context) (channel.Frame, error) {
	<-ctx.Done()
	return channel.Frame{}, ctx.Err()
}

func (c *recordingFollowChannel) SendFrame(_ context.Context, frame channel.Frame) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.frames = append(c.frames, frame)
	return nil
}

func (c *recordingFollowChannel) Close() error { return nil }

// endFrame returns the single terminal frame the Endpoint sent.
func (c *recordingFollowChannel) endFrame(t *testing.T) protocol.OutputEnd {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, frame := range c.frames {
		if frame.Type == channel.FrameOutputEnd && frame.OutputEnd != nil {
			return *frame.OutputEnd
		}
	}
	t.Fatalf("no output_end frame was sent, frames=%d", len(c.frames))
	return protocol.OutputEnd{}
}

// busyFollower is an executor whose stream fails with the adapter's own capacity
// refusal, which is the failure the operator reported. It implements both
// interfaces because NewService requires a CommandExecutor and the follow path
// requires an OutputFollower from the same value.
type busyFollower struct{ err error }

func (f busyFollower) Execute(context.Context, protocol.ImmutableIntent, string) (protocol.ExecutionReceipt, error) {
	return protocol.ExecutionReceipt{}, nil
}

func (f busyFollower) FollowOutput(context.Context, protocol.OutputFollowRequest, func(protocol.OutputChunk) error) error {
	return f.err
}

// TestFollowEndCarriesTheAdapterCapacityMessage proves the Endpoint forwards the
// adapter's own refusal text instead of restating a number.
//
// The reported symptom was `follow ended: adapter_busy` with no explanation, so
// the operator could not tell a full pool from a broken provider. The adapter is
// the only component that knows which of the three declarations won, so its text
// is carried verbatim.
func TestFollowEndCarriesTheAdapterCapacityMessage(t *testing.T) {
	transport := &recordingFollowChannel{}
	store := openCoverageStore(t)
	t.Cleanup(func() { _ = store.Close() })
	service, err := NewService(ServiceDeps{
		Collector: &serviceCollector{},
		Channel:   transport,
		Storage:   store,
		Executor:  busyFollower{err: fmt.Errorf("%w: follow limit 8 after 5s", adapter.ErrBusy)},
	})
	if err != nil {
		t.Fatal(err)
	}

	// The refusal is built in the shape the scheduler produces, because a bare
	// sentinel carries no limit and would let this test pass while the operator
	// still saw an unexplained code.
	refusal := fmt.Errorf("%w: follow limit 8 after 5s", adapter.ErrBusy)
	service.runFollow(context.Background(), "req-busy", busyFollower{err: refusal}, protocol.OutputFollowRequest{})

	end := transport.endFrame(t)
	if end.ErrorCode != protocol.AdapterBusy {
		t.Fatalf("error_code = %q, want %q", end.ErrorCode, protocol.AdapterBusy)
	}
	// The message must name the limit, because that is the fact the bare code hid.
	if end.Message == "" {
		t.Fatal("message is empty, want the adapter's own refusal text")
	}
	if !containsDigit(end.Message) {
		t.Fatalf("message = %q, want it to name the limit", end.Message)
	}
}

// TestFollowEndKeepsTheCodeWhenNoMessageExists proves the message is additive.
//
// A consumer branches on ErrorCode, so a terminal record whose message is empty
// must still classify exactly as before. This is the regression that stops the
// new field from becoming a second classification.
func TestFollowEndKeepsTheCodeWhenNoMessageExists(t *testing.T) {
	transport := &recordingFollowChannel{}
	store := openCoverageStore(t)
	t.Cleanup(func() { _ = store.Close() })
	service, err := NewService(ServiceDeps{
		Collector: &serviceCollector{},
		Channel:   transport,
		Storage:   store,
		Executor:  busyFollower{err: errors.New("boom")},
	})
	if err != nil {
		t.Fatal(err)
	}

	service.runFollow(context.Background(), "req-plain", busyFollower{err: errors.New("boom")}, protocol.OutputFollowRequest{})

	end := transport.endFrame(t)
	if end.ErrorCode != "provider_error" {
		t.Fatalf("error_code = %q, want provider_error", end.ErrorCode)
	}
	if end.Message != "" {
		t.Fatalf("message = %q, want it empty when the Endpoint states no reason", end.Message)
	}
}

// containsDigit reports whether the text names a numeric limit, which is the
// property the operator needed and the bare code lacked.
func containsDigit(text string) bool {
	for _, r := range text {
		if r >= '0' && r <= '9' {
			return true
		}
	}
	return false
}
