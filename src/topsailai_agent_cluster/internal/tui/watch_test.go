package tui

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// watchStub counts inventory reads and can block or fail one read, so a test
// can prove single-flight, cancellation and failure de-duplication without
// depending on wall-clock timing.
type watchStub struct {
	interactiveStub
	mu        sync.Mutex
	calls     int
	callsByID map[string]int
	fail      error
	gate      chan struct{}
}

// GetInventory shadows the embedded stub so the watch loop is observable.
func (s *watchStub) GetInventory(ctx context.Context, id string) (protocol.InventoryReport, error) {
	s.mu.Lock()
	s.calls++
	if s.callsByID == nil {
		s.callsByID = make(map[string]int)
	}
	s.callsByID[id]++
	fail := s.fail
	gate := s.gate
	perEndpoint := s.inventoryErrors[id]
	s.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return protocol.InventoryReport{}, ctx.Err()
		}
	}
	if fail != nil {
		return protocol.InventoryReport{}, fail
	}
	if perEndpoint != nil {
		return protocol.InventoryReport{}, perEndpoint
	}
	report, ok := s.reports[id]
	if !ok {
		return protocol.InventoryReport{}, errors.New("missing inventory")
	}
	return report, nil
}

// callCount reports how many inventory reads the loop performed.
func (s *watchStub) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// callCountFor reports the inventory reads for one Endpoint, so filtering tests
// prove the request was skipped rather than merely hidden after it completed.
func (s *watchStub) callCountFor(endpointID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.callsByID[endpointID]
}

// setFail changes the injected failure for the next read.
func (s *watchStub) setFail(err error) {
	s.mu.Lock()
	s.fail = err
	s.mu.Unlock()
}

// newWatchStub serves the shared two-endpoint fixture.
func newWatchStub() *watchStub {
	return &watchStub{interactiveStub: *scopeStub()}
}

// watchManualTicks is an injected tick source, so no test waits on a real timer.
type watchManualTicks struct {
	ticks    chan time.Time
	mu       sync.Mutex
	releases int
}

// newWatchManualTicks builds an unbuffered source, so a tick is delivered only
// when the loop is actually waiting for one.
func newWatchManualTicks() *watchManualTicks {
	return &watchManualTicks{ticks: make(chan time.Time)}
}

// ticker satisfies WatchTicker and records release calls.
func (m *watchManualTicks) ticker(time.Duration) (<-chan time.Time, func()) {
	return m.ticks, func() {
		m.mu.Lock()
		m.releases++
		m.mu.Unlock()
	}
}

// tick delivers one tick and fails the test if the loop never receives it.
func (m *watchManualTicks) tick(t *testing.T) {
	t.Helper()
	select {
	case m.ticks <- time.Now():
	case <-time.After(2 * time.Second):
		t.Fatal("controller did not receive the tick")
	}
}

// releaseCount reports how many times the tick source was released.
func (m *watchManualTicks) releaseCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.releases
}

// waitForResult polls the controller for one published result. The controller
// publishes from its own goroutine, so the test observes completion instead of
// assuming it.
func waitForResult(t *testing.T, controller *watchController) watchResult {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if result, ok := controller.take(); ok {
			return result
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("controller published no result")
	return watchResult{}
}

// staticLayout adapts a fixed layout to the live layout source, so a test that
// does not exercise resizing keeps asserting one presentation policy.
func staticLayout(layout TableLayout) func() TableLayout {
	return func() TableLayout { return layout }
}

// TestParseWatchArguments covers the interactive watch grammar.
func TestParseWatchArguments(t *testing.T) {
	cases := []struct {
		name     string
		rest     string
		interval time.Duration
		force    bool
		all      bool
		bell     bool
		wantErr  bool
	}{
		{name: "WAT-U01 default", rest: "", interval: 5 * time.Second},
		{name: "WAT-U02 explicit seconds", rest: "2s", interval: 2 * time.Second},
		{name: "WAT-U03 sub-second rejected", rest: "500ms", wantErr: true},
		{name: "WAT-U04 zero rejected", rest: "0s", wantErr: true},
		{name: "WAT-U05 negative rejected", rest: "-1s", wantErr: true},
		{name: "WAT-U06 unparsable rejected", rest: "abc", wantErr: true},
		{name: "WAT-U07 two intervals rejected", rest: "1s 2s", wantErr: true},
		{name: "WAT-U08 force default", rest: "--force", interval: 10 * time.Second, force: true},
		{name: "WAT-U09 force below floor rejected", rest: "5s --force", wantErr: true},
		{name: "WAT-U10 force at floor", rest: "10s --force", interval: 10 * time.Second, force: true},
		{name: "WAT-U11 json rejected", rest: "--json", wantErr: true},
		{name: "WAT-U12 short all", rest: "-a", interval: 5 * time.Second, all: true},
		{name: "WAT-U13 long all with force", rest: "--all --force", interval: 10 * time.Second, force: true, all: true},
		{name: "WAT-U14 repeated all rejected", rest: "-a --all", wantErr: true},
		{name: "WAT-U15 short bell", rest: "-b", interval: 5 * time.Second, bell: true},
		{name: "WAT-U16 long bell", rest: "--bell", interval: 5 * time.Second, bell: true},
		{name: "WAT-U17 bell with interval", rest: "2s -b", interval: 2 * time.Second, bell: true},
		{name: "WAT-U18 bell with force and all", rest: "10s --force --all -b", interval: 10 * time.Second, force: true, all: true, bell: true},
		{name: "WAT-U19 repeated bell rejected", rest: "-b --bell", wantErr: true},
		{name: "WAT-U20 bell is off by default", rest: "2s", interval: 2 * time.Second},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			request, err := parseWatchArguments(testCase.rest)
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("rest=%q accepted, want an error", testCase.rest)
				}
				return
			}
			if err != nil {
				t.Fatalf("rest=%q error=%v", testCase.rest, err)
			}
			if request.Interval != testCase.interval || request.Force != testCase.force || request.All != testCase.all || request.Bell != testCase.bell {
				t.Fatalf("rest=%q request=%+v, want interval=%s force=%v all=%v bell=%v", testCase.rest, request, testCase.interval, testCase.force, testCase.all, testCase.bell)
			}
		})
	}
}

// TestParseWatchArgumentsForceFloorNamesTheReason keeps the rejection actionable.
func TestParseWatchArgumentsForceFloorNamesTheReason(t *testing.T) {
	_, err := parseWatchArguments("5s --force")
	if err == nil || !strings.Contains(err.Error(), "10s") || !strings.Contains(err.Error(), "discovery") {
		t.Fatalf("error=%v, want the floor and its reason", err)
	}
}

// TestWatchControllerCollectsImmediatelyThenOncePerTick proves the loop
// publishes a table before any tick arrives, and that each tick then adds
// exactly one more collection. The immediate collection is what lets the
// operator see the current inventory at once instead of waiting a whole
// interval for a table that is already available.
func TestWatchControllerCollectsImmediatelyThenOncePerTick(t *testing.T) {
	stub := newWatchStub()
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	// No tick is delivered here: the first result must come from the immediate
	// collection, so a loop that still waits for a tick fails this test.
	result := waitForResult(t, controller)
	if result.err != nil {
		t.Fatalf("immediate collection failed: %v", result.err)
	}
	if stub.callCount() != 2 {
		t.Fatalf("inventory reads=%d, want one per endpoint", stub.callCount())
	}
	if len(result.rows) != 2 {
		t.Fatalf("rows=%d, want one per endpoint", len(result.rows))
	}
	if !strings.Contains(string(result.output), "host-one") {
		t.Fatalf("rendered output missing endpoint data: %q", result.output)
	}
	ticks.tick(t)
	second := waitForResult(t, controller)
	if second.err != nil {
		t.Fatalf("tick collection failed: %v", second.err)
	}
	if stub.callCount() != 4 {
		t.Fatalf("inventory reads=%d after one tick, want two collections", stub.callCount())
	}
}

// TestWatchControllerSkipsTickWhileCollecting proves a tick that arrives during
// a collection is dropped instead of queuing an overlapping scan. The immediate
// collection is the one in flight, so no tick is needed to start it.
func TestWatchControllerSkipsTickWhileCollecting(t *testing.T) {
	stub := newWatchStub()
	gate := make(chan struct{})
	stub.gate = gate
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	// Wait until the immediate collection is actually blocked on the gate, so
	// the tick below is offered to a loop that is inside collect().
	deadline := time.Now().Add(2 * time.Second)
	for stub.callCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if stub.callCount() == 0 {
		t.Fatal("immediate collection never started")
	}
	// The tick channel is unbuffered and the loop is inside collect(), so a tick
	// has no receiver and must not be accepted.
	select {
	case ticks.ticks <- time.Now():
		t.Fatal("tick was accepted while a collection was in flight")
	default:
	}
	close(gate)
	result := waitForResult(t, controller)
	if result.err != nil {
		t.Fatalf("collection failed: %v", result.err)
	}
	if stub.callCount() != 2 {
		t.Fatalf("inventory reads=%d, want exactly one collection", stub.callCount())
	}
}

// TestWatchControllerStopCancelsInFlightCollection proves Stop releases a
// blocked collection instead of waiting for it. The immediate collection is the
// blocked one, so Stop must cancel it without any tick having been delivered.
func TestWatchControllerStopCancelsInFlightCollection(t *testing.T) {
	stub := newWatchStub()
	stub.gate = make(chan struct{})
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	deadline := time.Now().Add(2 * time.Second)
	for stub.callCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if stub.callCount() == 0 {
		t.Fatal("immediate collection never started")
	}
	stopped := make(chan struct{})
	go func() {
		controller.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not cancel the in-flight collection")
	}
	if ticks.releaseCount() != 1 {
		t.Fatalf("tick releases=%d, want exactly one", ticks.releaseCount())
	}
}

// TestWatchControllerRendersTableWhenOneEndpointFails proves a partially failed
// collection still renders the endpoints that answered. Rejecting the whole
// collection hid every healthy endpoint behind one diagnostic line, so an
// operator watching a fleet saw no table at all while most of it was reporting
// normally. The failing endpoint is named beside the table instead.
// TestWatchProjectionSkipsOfflineEndpointByDefault proves watch reuses list's
// selection before fetching. A rendered-row assertion alone cannot distinguish
// an avoided request from a request hidden after it failed, so the test asserts
// the per-Endpoint call count too.
func TestWatchProjectionSkipsOfflineEndpointByDefault(t *testing.T) {
	stub := newWatchStub()
	stub.endpoints[1].ConnectionState = "offline"
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	result := waitForResult(t, controller)
	if result.err != nil {
		t.Fatalf("projection watch failed: %v", result.err)
	}
	if got := stub.callCountFor("endpoint-2"); got != 0 {
		t.Fatalf("offline inventory reads=%d, want 0", got)
	}
	if strings.Contains(string(result.output), "endpoint endpoint-2 unavailable") {
		t.Fatalf("offline endpoint produced a diagnostic: %q", result.output)
	}
	if !strings.Contains(string(result.output), "offline endpoints hidden: 1 (use --all to include)") {
		t.Fatalf("hidden endpoint summary missing: %q", result.output)
	}
	tracker := triggerTracker{}
	if events := tracker.observe(result.rows); len(events) != 0 {
		t.Fatalf("initial rendered rows fired trigger events: %+v", events)
	}
	if len(tracker.states) != 1 {
		t.Fatalf("trigger baseline entries=%d, want only the online rendered session", len(tracker.states))
	}
	for key := range tracker.states {
		if key.EndpointID == "endpoint-2" {
			t.Fatalf("hidden offline endpoint entered trigger baseline: %+v", key)
		}
	}
}

// TestWatchProjectionAllIncludesOfflineEndpoint proves --all restores the
// previous complete projection, including the inventory read.
func TestWatchProjectionAllIncludesOfflineEndpoint(t *testing.T) {
	stub := newWatchStub()
	stub.endpoints[1].ConnectionState = "offline"
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second, All: true}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	result := waitForResult(t, controller)
	if result.err != nil {
		t.Fatalf("projection watch --all failed: %v", result.err)
	}
	if got := stub.callCountFor("endpoint-2"); got != 1 {
		t.Fatalf("offline inventory reads=%d, want 1", got)
	}
	if strings.Contains(string(result.output), "offline endpoints hidden") {
		t.Fatalf("--all kept the hidden endpoint summary: %q", result.output)
	}
}

// TestWatchProjectionExplicitOfflineEndpointWins proves a named Endpoint is not
// mistaken for an omitted fleet member.
func TestWatchProjectionExplicitOfflineEndpointWins(t *testing.T) {
	stub := newWatchStub()
	stub.endpoints[1].ConnectionState = "offline"
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "endpoint-2", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	if result := waitForResult(t, controller); result.err != nil {
		t.Fatalf("explicit offline watch failed: %v", result.err)
	}
	if got := stub.callCountFor("endpoint-2"); got != 1 {
		t.Fatalf("explicit offline inventory reads=%d, want 1", got)
	}
}

func TestWatchControllerRendersTableWhenOneEndpointFails(t *testing.T) {
	stub := newWatchStub()
	stub.inventoryErrors = map[string]error{"endpoint-2": errors.New("adapter failed")}
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	result := waitForResult(t, controller)
	if result.err != nil {
		t.Fatalf("partial collection was rejected instead of rendered: %v", result.err)
	}
	if len(result.rows) == 0 {
		t.Fatal("partial collection published no rows")
	}
	rendered := string(result.output)
	if !strings.Contains(rendered, "host-one") {
		t.Fatalf("rendered output lost the healthy endpoint: %q", rendered)
	}
	if !strings.Contains(rendered, "endpoint endpoint-2 unavailable: adapter failed") {
		t.Fatalf("rendered output lost the failing endpoint diagnostic: %q", rendered)
	}
}

// TestWatchControllerReportsTotalEnumerationFailureAsDiagnostic proves the one
// failure that leaves nothing to render is still reported as a diagnostic. A
// failure to enumerate the endpoints is not a per-endpoint fetch failure, so it
// cannot be shown beside a table that was never loaded.
func TestWatchControllerReportsTotalEnumerationFailureAsDiagnostic(t *testing.T) {
	stub := newWatchStub()
	stub.failList = true
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	result := waitForResult(t, controller)
	if result.err == nil {
		t.Fatal("an endpoint enumeration failure was accepted")
	}
	if len(result.rows) != 0 {
		t.Fatalf("enumeration failure published rows: %v", result.rows)
	}
}

// TestWatchControllerReportsRecoveryAfterFailure proves a recovered collection
// publishes the healthy table again instead of staying silent.
func TestWatchControllerReportsRecoveryAfterFailure(t *testing.T) {
	stub := newWatchStub()
	stub.setFail(errors.New("endpoint unreachable"))
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	failed := waitForResult(t, controller)
	if failed.err != nil {
		t.Fatalf("a per-endpoint failure was reported as a load failure: %v", failed.err)
	}
	if !strings.Contains(string(failed.output), "unavailable") {
		t.Fatalf("failed collection carried no diagnostic: %q", failed.output)
	}
	stub.setFail(nil)
	ticks.tick(t)
	result := waitForResult(t, controller)
	if result.err != nil {
		t.Fatalf("recovery reported an error: %v", result.err)
	}
	if len(result.rows) == 0 {
		t.Fatal("recovery published no rows")
	}
	if strings.Contains(string(result.output), "unavailable") {
		t.Fatalf("recovered collection kept a stale diagnostic: %q", result.output)
	}
}

// TestWatchControllerLeavesNoGoroutine proves Stop joins the loop.
func TestWatchControllerLeavesNoGoroutine(t *testing.T) {
	before := runtime.NumGoroutine()
	stub := newWatchStub()
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	controller.Stop()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= before {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("goroutines=%d, want at most %d after Stop", runtime.NumGoroutine(), before)
}

// TestWatchForcedModeSkipsOfflineEndpointByDefault proves the selection is
// applied before provider discovery, not only before rendering its result.
func TestWatchForcedModeSkipsOfflineEndpointByDefault(t *testing.T) {
	stub := refreshScopeStub()
	stub.endpoints[1].ConnectionState = "offline"
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: 10 * time.Second, Force: true}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	result := waitForResult(t, controller)
	if result.err != nil {
		t.Fatalf("forced watch failed: %v", result.err)
	}
	if calls := stub.forcedCollections(); len(calls) != 1 || calls[0] != "endpoint-1" {
		t.Fatalf("forced collections=%v, want only online endpoint-1", calls)
	}
	if !strings.Contains(string(result.output), "offline endpoints hidden: 1 (use --all to include)") {
		t.Fatalf("hidden endpoint summary missing: %q", result.output)
	}
}

// TestWatchForcedModeAllIncludesOfflineEndpoint proves --all restores forced
// collection for every Endpoint.
func TestWatchForcedModeAllIncludesOfflineEndpoint(t *testing.T) {
	stub := refreshScopeStub()
	stub.endpoints[1].ConnectionState = "offline"
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: 10 * time.Second, Force: true, All: true}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	if result := waitForResult(t, controller); result.err != nil {
		t.Fatalf("forced watch --all failed: %v", result.err)
	}
	if calls := stub.forcedCollections(); len(calls) != 2 || calls[0] != "endpoint-1" || calls[1] != "endpoint-2" {
		t.Fatalf("forced collections=%v, want both endpoints", calls)
	}
}

// TestWatchControllerForcedModeUsesForcedCollection proves --force asks the
// Endpoint for a fresh collection instead of reading the projection. The
// immediate collection is forced, so no tick is needed to observe it.
func TestWatchControllerForcedModeUsesForcedCollection(t *testing.T) {
	stub := refreshScopeStub()
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: 10 * time.Second, Force: true}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	result := waitForResult(t, controller)
	if result.err != nil {
		t.Fatalf("forced collection failed: %v", result.err)
	}
	if len(stub.refreshCalls) != 2 {
		t.Fatalf("forced collections=%v, want one per endpoint", stub.refreshCalls)
	}
}

// TestWatchControllerProjectionModeDoesNotForce proves the default mode never
// triggers a provider discovery. The immediate collection is enough to observe
// it, so no tick is needed.
func TestWatchControllerProjectionModeDoesNotForce(t *testing.T) {
	stub := refreshScopeStub()
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	if result := waitForResult(t, controller); result.err != nil {
		t.Fatalf("projection collection failed: %v", result.err)
	}
	if len(stub.refreshCalls) != 0 {
		t.Fatalf("projection mode forced a collection: %v", stub.refreshCalls)
	}
}

// watchEditorInput returns a deadline timeout for the first idlePolls reads, so
// the editor's idle hook is exercised without waiting on a real timer.
type watchEditorInput struct {
	reader    io.Reader
	idlePolls int
	polls     int
	onIdle    func(int)
}

// Read reports a poll timeout until the idle budget is spent, then serves bytes.
func (f *watchEditorInput) Read(p []byte) (int, error) {
	if f.polls < f.idlePolls {
		f.polls++
		if f.onIdle != nil {
			f.onIdle(f.polls)
		}
		return 0, os.ErrDeadlineExceeded
	}
	return f.reader.Read(p)
}

// SetReadDeadline accepts every deadline, so the poll loop is the only timing.
func (f *watchEditorInput) SetReadDeadline(time.Time) error { return nil }

// fakeWatchSession records Idle and Stop calls and returns injected payloads.
type fakeWatchSession struct {
	mu       sync.Mutex
	payloads [][]byte
	idleErr  error
	idles    int
	stops    int
}

// Idle returns the next injected payload.
func (f *fakeWatchSession) Idle() ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idles++
	if f.idleErr != nil {
		return nil, f.idleErr
	}
	if len(f.payloads) == 0 {
		return nil, nil
	}
	payload := f.payloads[0]
	f.payloads = f.payloads[1:]
	return payload, nil
}

// Stop records the stop request.
func (f *fakeWatchSession) Stop() {
	f.mu.Lock()
	f.stops++
	f.mu.Unlock()
}

// counts reports the observed Idle and Stop calls.
func (f *fakeWatchSession) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.idles, f.stops
}

// TestReplWatchPrefixesEveryRenderedRefresh proves every refresh carries the
// scope marker on its own row, so the table's leading rule never shares a row
// with the marker.
func TestReplWatchPrefixesEveryRenderedRefresh(t *testing.T) {
	controller := &watchController{color: ColorPolicy{}}
	state := &interactiveState{Scope: ScopeState{Kind: ScopeEndpoint, EndpointID: "ep-1", Hostname: "node"}}
	state.setRows(nil)
	watch := &replWatch{controller: controller, state: state}
	for _, table := range []string{"first table\n", "updated table\n"} {
		controller.pending = &watchResult{output: []byte(table)}
		payload, err := watch.Idle()
		if err != nil {
			t.Fatalf("Idle: %v", err)
		}
		if !strings.HasPrefix(string(payload), "endpoint[node/ep-1].watching> \n"+table) {
			t.Fatalf("refresh payload=%q, want the scope marker on its own row before %q", payload, table)
		}
	}
}

// TestReplWatchMarkerRowCarriesNoTableRule proves the marker row is terminated
// before the table bytes, because the table always starts with a full-width rule
// and an unterminated marker would append that rule to the marker row.
func TestReplWatchMarkerRowCarriesNoTableRule(t *testing.T) {
	controller := &watchController{color: ColorPolicy{}}
	state := &interactiveState{Scope: ScopeState{Kind: ScopeWorkspace}}
	state.setRows(nil)
	watch := &replWatch{controller: controller, state: state}
	controller.pending = &watchResult{output: []byte(strings.Repeat("─", 12) + "\n")}
	payload, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	markerRow, _, found := strings.Cut(string(payload), "\n")
	if !found {
		t.Fatalf("payload=%q, want the marker row terminated by a newline", payload)
	}
	if markerRow != "workspace.watching> " {
		t.Fatalf("marker row=%q, want the marker alone", markerRow)
	}
	if strings.ContainsRune(markerRow, '─') {
		t.Fatalf("marker row=%q, want no table rule on the marker row", markerRow)
	}
}

// TestReplWatchPrintsTableAndDiagnosticTogether proves the bytes the operator
// actually sees carry both the table and the failing endpoint diagnostic. The
// controller-level tests assert the rendered buffer, but the operator reads the
// payload Idle returns, and a diagnostic that never reaches that payload is
// invisible no matter how correct the render was.
func TestReplWatchPrintsTableAndDiagnosticTogether(t *testing.T) {
	stub := newWatchStub()
	stub.inventoryErrors = map[string]error{"endpoint-2": errors.New("adapter failed")}
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, staticLayout(TableLayout{}), nil)
	defer controller.Stop()
	state := &interactiveState{Scope: ScopeState{Kind: ScopeWorkspace}}
	state.setRows(nil)
	watch := &replWatch{controller: controller, state: state}
	// The pending slot is polled instead of taken, because Idle is the consumer
	// under test: taking the result here would leave Idle with nothing to print.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		controller.mu.Lock()
		ready := controller.pending != nil
		controller.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(time.Millisecond)
	}
	payload, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	printed := string(payload)
	if !strings.Contains(printed, "host-one") {
		t.Fatalf("printed payload lost the healthy endpoint: %q", printed)
	}
	if !strings.Contains(printed, "endpoint endpoint-2 unavailable: adapter failed") {
		t.Fatalf("printed payload lost the failing endpoint diagnostic: %q", printed)
	}
	// The diagnostic must follow the table, so it reads as a note about the
	// table above it rather than as a replacement for it.
	if strings.Index(printed, "endpoint endpoint-2 unavailable") < strings.Index(printed, "host-one") {
		t.Fatalf("diagnostic printed before the table: %q", printed)
	}
}

// TestReadLineWithWatchIdlePollsWriteNothing proves an empty watch/follow poll
// does not erase and redraw the prompt. The run with several idle polls must be
// byte-identical to the run with none, so SSH carries no idle display traffic.
func TestReadLineWithWatchIdlePollsWriteNothing(t *testing.T) {
	run := func(idlePolls int) string {
		input := &watchEditorInput{reader: strings.NewReader("\r"), idlePolls: idlePolls}
		var out strings.Builder
		editor := NewTerminalEditor(input, &out, func() int { return 40 }, func() (func() error, error) { return func() error { return nil }, nil })
		watch := &fakeWatchSession{}
		line, overflow, err := editor.ReadLineWithWatch(context.Background(), "workspace> ", true, 64, watch)
		if err != nil || overflow || line != "" {
			t.Fatalf("idlePolls=%d line=%q overflow=%v err=%v", idlePolls, line, overflow, err)
		}
		return out.String()
	}
	want := run(0)
	if got := run(4); got != want {
		t.Fatalf("idle polls wrote terminal bytes\ngot =%q\nwant=%q", got, want)
	}
}

// TestReadLineWithWatchRedrawsOnceAfterResize proves suppressing empty idle
// polls does not leave a resized terminal using the old input layout. The width
// change is observed on the idle poll, while the next unchanged poll stays silent.
func TestReadLineWithWatchRedrawsOnceAfterResize(t *testing.T) {
	run := func(resize bool) string {
		width := 40
		input := &watchEditorInput{reader: strings.NewReader("\r"), idlePolls: 2}
		if resize {
			input.onIdle = func(poll int) {
				if poll == 1 {
					width = 12
				}
			}
		}
		var out strings.Builder
		editor := NewTerminalEditor(input, &out, func() int { return width }, func() (func() error, error) { return func() error { return nil }, nil })
		watch := &fakeWatchSession{}
		if _, _, err := editor.ReadLineWithWatch(context.Background(), "workspace> ", true, 64, watch); err != nil {
			t.Fatalf("resize=%v ReadLineWithWatch: %v", resize, err)
		}
		return out.String()
	}
	steady := run(false)
	resized := run(true)
	if got, want := strings.Count(resized, "\x1b[2K"), strings.Count(steady, "\x1b[2K")+2; got != want {
		t.Fatalf("resize clear sequences=%d, want %d for exactly one extra redraw; output=%q", got, want, resized)
	}
	if resized == steady {
		t.Fatal("resize produced no changed layout output")
	}
}

func TestReadLineWithWatchAppliesRefreshWhileIdle(t *testing.T) {
	input := &watchEditorInput{reader: strings.NewReader("help\r"), idlePolls: 1}
	var out strings.Builder
	editor := NewTerminalEditor(input, &out, func() int { return 40 }, func() (func() error, error) { return func() error { return nil }, nil })
	watch := &fakeWatchSession{payloads: [][]byte{[]byte("row one\nrow two\n")}}
	line, overflow, err := editor.ReadLineWithWatch(context.Background(), "workspace> ", true, 64, watch)
	if err != nil || overflow || line != "help" {
		t.Fatalf("line=%q overflow=%v err=%v", line, overflow, err)
	}
	idles, stops := watch.counts()
	if idles == 0 {
		t.Fatal("idle hook never ran")
	}
	if stops != 1 {
		t.Fatalf("stops=%d, want the loop stopped on the first key", stops)
	}
	if !strings.Contains(out.String(), "row one\r\nrow two\r\n") {
		t.Fatalf("refresh payload was not printed with CRLF: %q", out.String())
	}
	if !strings.Contains(out.String(), "auto-refresh stopped") {
		t.Fatalf("stop was not announced: %q", out.String())
	}
}

// TestReadLineWithWatchStopsBeforeApplyingKey proves the first key stops the
// loop before it is applied, so the key is never lost.
func TestReadLineWithWatchStopsBeforeApplyingKey(t *testing.T) {
	input := &watchEditorInput{reader: strings.NewReader("ab\r"), idlePolls: 1}
	var out strings.Builder
	editor := NewTerminalEditor(input, &out, func() int { return 40 }, func() (func() error, error) { return func() error { return nil }, nil })
	watch := &fakeWatchSession{}
	line, _, err := editor.ReadLineWithWatch(context.Background(), "workspace> ", true, 64, watch)
	if err != nil || line != "ab" {
		t.Fatalf("line=%q err=%v", line, err)
	}
	if _, stops := watch.counts(); stops != 1 {
		t.Fatalf("stops=%d, want exactly one", stops)
	}
}

// TestReadLineWithWatchPreservesBuffer proves a refresh does not disturb the
// partially typed buffer or the cursor.
func TestReadLineWithWatchPreservesBuffer(t *testing.T) {
	input := &watchEditorInput{reader: strings.NewReader("abc\x02X\r"), idlePolls: 1}
	var out strings.Builder
	editor := NewTerminalEditor(input, &out, func() int { return 40 }, func() (func() error, error) { return func() error { return nil }, nil })
	watch := &fakeWatchSession{payloads: [][]byte{[]byte("table\n")}}
	line, _, err := editor.ReadLineWithWatch(context.Background(), "workspace> ", true, 64, watch)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	// Ctrl-B moves left, so X lands before the final character.
	if line != "abXc" {
		t.Fatalf("line=%q, want the buffer preserved across the refresh", line)
	}
}

// TestReadLineWithWatchReturnsRefreshFailure proves a refresh write failure is
// returned instead of swallowed.
func TestReadLineWithWatchReturnsRefreshFailure(t *testing.T) {
	sentinel := errors.New("refresh write failed")
	input := &watchEditorInput{reader: strings.NewReader("x\r"), idlePolls: 1}
	editor := NewTerminalEditor(input, exampleFailureWriter{err: sentinel}, func() int { return 40 }, func() (func() error, error) { return func() error { return nil }, nil })
	watch := &fakeWatchSession{payloads: [][]byte{[]byte("example: table\n")}}
	if _, _, err := editor.ReadLineWithWatch(context.Background(), "workspace> ", true, 64, watch); !errors.Is(err, sentinel) {
		t.Fatalf("err=%v, want the injected failure", err)
	}
}

// TestReadLineWithoutWatchIsUnchanged proves the plain read path never touches
// the watch seam.
func TestReadLineWithoutWatchIsUnchanged(t *testing.T) {
	input := &watchEditorInput{reader: strings.NewReader("help\r"), idlePolls: 1}
	var out strings.Builder
	editor := NewTerminalEditor(input, &out, func() int { return 40 }, func() (func() error, error) { return func() error { return nil }, nil })
	line, _, err := editor.ReadLine(context.Background(), "workspace> ", true, 64)
	if err != nil || line != "help" {
		t.Fatalf("line=%q err=%v", line, err)
	}
	if strings.Contains(out.String(), "auto-refresh") {
		t.Fatalf("plain read announced auto-refresh: %q", out.String())
	}
}

// TestToCRLFConvertsBareNewlines proves raw-mode output returns to column zero.
func TestToCRLFConvertsBareNewlines(t *testing.T) {
	cases := []struct{ in, want string }{
		{"a\nb", "a\r\nb"},
		{"a\r\nb", "a\r\nb"},
		{"\n", "\r\n"},
		{"plain", "plain"},
	}
	for _, testCase := range cases {
		if got := string(toCRLF([]byte(testCase.in))); got != testCase.want {
			t.Fatalf("toCRLF(%q)=%q, want %q", testCase.in, got, testCase.want)
		}
	}
}

// watchRecordingReader is a WatchLineReader that records the watch session it
// received, so a REPL test can prove the loop was armed and then stopped.
type watchRecordingReader struct {
	lines    []string
	mu       sync.Mutex
	sessions []WatchSession
	prompts  []string
}

// ReadLineWithWatch records the session and returns the next queued line.
func (r *watchRecordingReader) ReadLineWithWatch(_ context.Context, prompt string, _ bool, _ int, watch WatchSession) (string, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions = append(r.sessions, watch)
	r.prompts = append(r.prompts, prompt)
	if len(r.lines) == 0 {
		return "", false, io.EOF
	}
	line := r.lines[0]
	r.lines = r.lines[1:]
	return line, false, nil
}

// recorded returns the sessions and prompts observed so far.
func (r *watchRecordingReader) recorded() ([]WatchSession, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]WatchSession(nil), r.sessions...), append([]string(nil), r.prompts...)
}

// runWatchREPL drives the REPL with an armed watch reader. ReadLine delegates to
// the same reader with no watch, mirroring production where both seams are the
// same terminal editor.
func runWatchREPL(t *testing.T, stub InteractiveAPI, lines []string, ticks WatchTicker) (string, string, *watchRecordingReader) {
	t.Helper()
	reader := &watchRecordingReader{lines: lines}
	var out, diagnostics strings.Builder
	options := InteractiveOptions{
		ReadLine: func(ctx context.Context, prompt string, history bool, limit int) (string, bool, error) {
			return reader.ReadLineWithWatch(ctx, prompt, history, limit, nil)
		},
		WatchReader: reader,
		Ticks:       ticks,
	}
	if err := RunInteractive(context.Background(), stub, noPromptStream{t}, &out, &diagnostics, options); err != nil {
		t.Fatalf("RunInteractive: %v", err)
	}
	return out.String(), diagnostics.String(), reader
}

// TestInteractiveWatchArmsTheLoop proves watch prints its status line and arms
// exactly one loop for the following prompt, and that the intent is consumed so
// a later prompt does not silently re-arm it.
func TestInteractiveWatchArmsTheLoop(t *testing.T) {
	stub := newWatchStub()
	out, diagnostics, reader := runWatchREPL(t, stub, []string{"watch", "list", "quit"}, nil)
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if !strings.Contains(out, "auto-refresh: 5s projection (any key stops)") {
		t.Fatalf("status line missing: %q", out)
	}
	sessions, _ := reader.recorded()
	if len(sessions) != 3 {
		t.Fatalf("prompts=%d, want three", len(sessions))
	}
	if sessions[0] != nil {
		t.Fatal("a loop was armed before watch was requested")
	}
	if sessions[1] == nil {
		t.Fatal("watch did not arm a loop for the following prompt")
	}
	if sessions[2] != nil {
		t.Fatal("watch re-armed itself on a later prompt")
	}
}

// TestInteractiveWatchForceRequiresRefresher proves --force fails closed when
// the client cannot force a collection.
func TestInteractiveWatchForceRequiresRefresher(t *testing.T) {
	stub := newWatchStub()
	out, diagnostics, reader := runWatchREPL(t, stub, []string{"watch --force", "quit"}, nil)
	if !strings.Contains(diagnostics, "forced collection") {
		t.Fatalf("diagnostics=%q, want a forced-collection rejection", diagnostics)
	}
	if strings.Contains(out, "auto-refresh:") {
		t.Fatalf("rejected watch still armed a loop: %q", out)
	}
	sessions, _ := reader.recorded()
	for _, session := range sessions {
		if session != nil {
			t.Fatal("rejected watch armed a loop")
		}
	}
}

// TestInteractiveWatchForceArmsWithRefresher proves --force arms when the client
// supports forced collection.
func TestInteractiveWatchForceArmsWithRefresher(t *testing.T) {
	stub := refreshScopeStub()
	out, diagnostics, reader := runWatchREPL(t, stub, []string{"watch --force", "quit"}, nil)
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	if !strings.Contains(out, "auto-refresh: 10s forced collection (any key stops)") {
		t.Fatalf("status line missing: %q", out)
	}
	sessions, _ := reader.recorded()
	if len(sessions) < 2 || sessions[1] == nil {
		t.Fatal("--force did not arm a loop")
	}
}

// TestInteractiveWatchRejectsSessionScope proves the scope matrix refuses watch
// in session scope, because a forced refresh can invalidate the pinned session.
func TestInteractiveWatchRejectsSessionScope(t *testing.T) {
	stub := newWatchStub()
	out, diagnostics, _ := runWatchREPL(t, stub, []string{"cd endpoint-1/res-1", "watch", "quit"}, nil)
	if !strings.Contains(diagnostics, `command "watch" is unavailable in session scope`) {
		t.Fatalf("diagnostics=%q, want a scope rejection", diagnostics)
	}
	if strings.Contains(out, "auto-refresh:") {
		t.Fatalf("session-scope watch armed a loop: %q", out)
	}
}

// TestInteractiveWatchShortTriggerArmsTheScript proves the -t spelling reaches
// the rendered banner, not only the parser. A parser-only test would pass while
// the REPL still armed a loop with no script, so this drives the real entry
// point and asserts the line the operator reads.
func TestInteractiveWatchShortTriggerArmsTheScript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	directory := filepath.Join(home, triggerHomeRelativeDir)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatalf("create config directory: %v", err)
	}
	script := filepath.Join(directory, defaultTriggerFileName)
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write default script: %v", err)
	}
	stub := newWatchStub()
	out, diagnostics, reader := runWatchREPL(t, stub, []string{"watch -t", "quit"}, nil)
	if diagnostics != "" {
		t.Fatalf("unexpected diagnostics: %q", diagnostics)
	}
	want := "trigger: " + script + " on " + protocol.SessionStateRunning + " -> " + protocol.SessionStateWaitingInput
	if !strings.Contains(out, want) {
		t.Fatalf("watch -t did not arm the default script; output=%q want=%q", out, want)
	}
	sessions, _ := reader.recorded()
	if len(sessions) < 2 || sessions[1] == nil {
		t.Fatal("watch -t did not arm a loop")
	}
}

// TestInteractiveWatchRequiresTickCapableReader proves a reader without the
// watch seam refuses the command instead of pretending to support it.
func TestInteractiveWatchRequiresTickCapableReader(t *testing.T) {
	stub := newWatchStub()
	var out, diagnostics strings.Builder
	lines := []string{"watch", "quit"}
	read := func(context.Context, string, bool, int) (string, bool, error) {
		if len(lines) == 0 {
			return "", false, io.EOF
		}
		line := lines[0]
		lines = lines[1:]
		return line, false, nil
	}
	if err := RunInteractive(context.Background(), stub, noPromptStream{t}, &out, &diagnostics, InteractiveOptions{ReadLine: read}); err != nil {
		t.Fatalf("RunInteractive: %v", err)
	}
	if !strings.Contains(diagnostics.String(), "requires a terminal") {
		t.Fatalf("diagnostics=%q, want an explicit refusal", diagnostics.String())
	}
}

// TestReplWatchPrintsRebindingDiagnostic proves a changed row set is announced,
// so a row number never changes silently.
func TestReplWatchPrintsRebindingDiagnostic(t *testing.T) {
	state := &interactiveState{}
	state.setRows([]SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1"}})
	controller := &watchController{pending: &watchResult{rows: []SessionRow{
		{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-2", ProviderGeneration: "generation-2"},
	}}}
	watch := &replWatch{controller: controller, state: state}
	payload, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	if !strings.Contains(string(payload), "row numbers rebound") {
		t.Fatalf("payload=%q, want a rebinding diagnostic", payload)
	}
	if state.Rows[1].ClusterSessionID != "res-2" {
		t.Fatalf("rows were not rebound: %+v", state.Rows)
	}
}

// TestReplWatchStaysSilentForIdenticalRows proves an unchanged table prints
// nothing, so a static inventory does not reprint on every tick. The fixture
// carries rendered output, because the real success path always populates it;
// a fixture without output would pass this assertion without exercising it.
func TestReplWatchStaysSilentForIdenticalRows(t *testing.T) {
	rows := []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1"}}
	state := &interactiveState{}
	state.setRows(rows)
	watch := &replWatch{controller: &watchController{}, state: state}
	watch.controller.pending = &watchResult{rows: rows, output: []byte("NO | SESSION_ID\n1  | res-1\n")}
	first, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	if len(first) == 0 {
		t.Fatal("the first collection printed nothing, so the operator never sees a table")
	}
	watch.controller.pending = &watchResult{rows: rows, output: []byte("NO | SESSION_ID\n1  | res-1\n")}
	second, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	if len(second) != 0 {
		t.Fatalf("payload=%q, want silence for an identical table", second)
	}
}

// TestReplWatchPrintsChangedPayload proves a changed table is printed even when
// the row identity is unchanged, because a status change must reach the operator.
func TestReplWatchPrintsChangedPayload(t *testing.T) {
	rows := []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"}}
	state := &interactiveState{}
	state.setRows(rows)
	watch := &replWatch{controller: &watchController{}, state: state}
	watch.controller.pending = &watchResult{rows: rows, output: []byte("1 | res-1 | running\n")}
	if _, err := watch.Idle(); err != nil {
		t.Fatalf("Idle: %v", err)
	}
	changed := []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "stopped"}}
	watch.controller.pending = &watchResult{rows: changed, output: []byte("1 | res-1 | stopped\n")}
	payload, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	if !strings.Contains(string(payload), "stopped") {
		t.Fatalf("payload=%q, want the changed table", payload)
	}
}

// TestReplWatchPrintsRebindingForIdenticalBytes proves a generation change is
// announced even when the rendered table is byte-identical, because the table
// does not display the generation and a silent rebinding would retarget a row
// number the operator is about to use.
func TestReplWatchPrintsRebindingForIdenticalBytes(t *testing.T) {
	state := &interactiveState{}
	state.setRows([]SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1"}})
	watch := &replWatch{controller: &watchController{}, state: state}
	payload := []byte("1 | res-1\n")
	watch.controller.pending = &watchResult{rows: []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1"}}, output: payload}
	if _, err := watch.Idle(); err != nil {
		t.Fatalf("Idle: %v", err)
	}
	watch.controller.pending = &watchResult{rows: []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-2"}}, output: payload}
	printed, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	if !strings.Contains(string(printed), "row numbers rebound") {
		t.Fatalf("payload=%q, want a rebinding diagnostic for identical bytes", printed)
	}
}

// TestShouldBellRingsOnAnyStateChange pins the bell rule, which is wider than
// the trigger rule on purpose: the operator asked to hear any change, not one
// specific transition. An unseen identity rings because the table gained a row,
// and a replaced generation arrives as an unseen identity for the same reason.
func TestShouldBellRingsOnAnyStateChange(t *testing.T) {
	for _, testCase := range []struct {
		name     string
		previous string
		next     string
		known    bool
		want     bool
	}{
		{name: "BEL-U01 running to waiting_input", previous: "running", next: "waiting_input", known: true, want: true},
		{name: "BEL-U02 waiting_input to running", previous: "waiting_input", next: "running", known: true, want: true},
		{name: "BEL-U03 running to stopped", previous: "running", next: "stopped", known: true, want: true},
		{name: "BEL-U04 running to failed", previous: "running", next: "failed", known: true, want: true},
		{name: "BEL-U05 unchanged state is silent", previous: "running", next: "running", known: true, want: false},
		{name: "BEL-U06 unchanged waiting_input is silent", previous: "waiting_input", next: "waiting_input", known: true, want: false},
		{name: "BEL-U07 unseen identity rings", previous: "", next: "running", known: false, want: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := shouldBell(testCase.previous, testCase.next, testCase.known); got != testCase.want {
				t.Fatalf("shouldBell(%q, %q, known=%v)=%v, want %v", testCase.previous, testCase.next, testCase.known, got, testCase.want)
			}
		})
	}
}

// TestTriggerRuleIgnoresAnUnseenIdentity keeps the two rules distinguishable.
// The trigger treats an unseen identity as a baseline, so a shared predicate
// would either fire a script for every session already waiting or silence the
// bell for a session that just appeared.
func TestTriggerRuleIgnoresAnUnseenIdentity(t *testing.T) {
	if triggerRule("", "waiting_input", false) {
		t.Fatal("the trigger fired for an unseen identity, so arming the loop would fire for sessions that were already waiting")
	}
	if !triggerRule("running", "waiting_input", true) {
		t.Fatal("the trigger did not fire for a real transition")
	}
	if triggerRule("waiting_input", "running", true) {
		t.Fatal("the trigger fired for a transition it does not watch")
	}
}

// TestWatchBellTrackerStaysSilentOnTheFirstCollection proves arming the loop
// never rings for sessions that were already there. Without this the operator
// would hear one bell per existing session the moment watch started.
func TestWatchBellTrackerStaysSilentOnTheFirstCollection(t *testing.T) {
	controller := &watchController{request: watchRequest{Bell: true}}
	rows := []SessionRow{
		{EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"},
		{EndpointID: "endpoint-1", ClusterSessionID: "res-2", ProviderGeneration: "generation-1", State: "waiting_input"},
	}
	if controller.observeBell(rows) {
		t.Fatal("the first collection rang, so arming the loop would ring once per existing session")
	}
	if controller.observeBell(rows) {
		t.Fatal("an unchanged second collection rang")
	}
}

// TestWatchBellTrackerRingsOnAStateChange proves a real change rings once.
func TestWatchBellTrackerRingsOnAStateChange(t *testing.T) {
	controller := &watchController{request: watchRequest{Bell: true}}
	controller.observeBell([]SessionRow{{EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"}})
	changed := []SessionRow{{EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "waiting_input"}}
	if !controller.observeBell(changed) {
		t.Fatal("a state change did not ring")
	}
	if controller.observeBell(changed) {
		t.Fatal("the same state rang twice, so a session that stays waiting would ring on every tick")
	}
}

// TestWatchBellTrackerRingsOnANewSession proves a session that appears after the
// baseline rings, because the table gained a row the operator has not seen.
func TestWatchBellTrackerRingsOnANewSession(t *testing.T) {
	controller := &watchController{request: watchRequest{Bell: true}}
	controller.observeBell([]SessionRow{{EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"}})
	appeared := []SessionRow{
		{EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"},
		{EndpointID: "endpoint-1", ClusterSessionID: "res-2", ProviderGeneration: "generation-1", State: "running"},
	}
	if !controller.observeBell(appeared) {
		t.Fatal("a new session did not ring")
	}
}

// TestWatchBellTrackerRingsOnAReplacedGeneration proves a replaced process rings
// even when the state is unchanged, because the row now addresses a different
// process and the operator should know the table moved under them.
func TestWatchBellTrackerRingsOnAReplacedGeneration(t *testing.T) {
	controller := &watchController{request: watchRequest{Bell: true}}
	controller.observeBell([]SessionRow{{EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"}})
	replaced := []SessionRow{{EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-2", State: "running"}}
	if !controller.observeBell(replaced) {
		t.Fatal("a replaced generation did not ring")
	}
}

// TestWatchBellTrackerRingsOnceForSeveralChanges proves one tick rings once even
// when several sessions changed, because three bells in a row cannot be told
// apart from one event ringing three times.
func TestWatchBellTrackerRingsOnceForSeveralChanges(t *testing.T) {
	controller := &watchController{request: watchRequest{Bell: true}}
	controller.observeBell([]SessionRow{
		{EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"},
		{EndpointID: "endpoint-1", ClusterSessionID: "res-2", ProviderGeneration: "generation-1", State: "running"},
	})
	changed := []SessionRow{
		{EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "waiting_input"},
		{EndpointID: "endpoint-1", ClusterSessionID: "res-2", ProviderGeneration: "generation-1", State: "stopped"},
	}
	if !controller.observeBell(changed) {
		t.Fatal("two changes did not ring")
	}
}

// TestWatchBellTrackerIsSilentWithoutTheFlag proves a watch without --bell keeps
// its previous behaviour exactly, so the flag is a real opt-in.
func TestWatchBellTrackerIsSilentWithoutTheFlag(t *testing.T) {
	controller := &watchController{}
	controller.observeBell([]SessionRow{{EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"}})
	changed := []SessionRow{{EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "waiting_input"}}
	if controller.observeBell(changed) {
		t.Fatal("a watch without --bell rang")
	}
}

// TestReplWatchRingsOnAChangeItDoesNotReprint proves the bell is independent of
// the suppression. A tick whose table is byte-identical still rings when the
// loop observed a change, and it prints the bell alone so the table is not
// reprinted for a change the operator cannot see in it.
func TestReplWatchRingsOnAChangeItDoesNotReprint(t *testing.T) {
	rows := []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"}}
	state := &interactiveState{}
	state.setRows(rows)
	watch := &replWatch{controller: &watchController{}, state: state}
	watch.controller.pending = &watchResult{rows: rows, output: []byte("1 | res-1 | running\n")}
	if _, err := watch.Idle(); err != nil {
		t.Fatalf("Idle: %v", err)
	}
	watch.controller.pending = &watchResult{rows: rows, output: []byte("1 | res-1 | running\n"), bell: true}
	payload, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	if string(payload) != "\a" {
		t.Fatalf("payload=%q, want the bell alone for an unchanged table", payload)
	}
}

// TestReplWatchBellDoesNotEnterTheSuppressionBaseline is the regression guard for
// the one way this feature can break the loop: if the BEL were stored in
// lastPayload, every following tick would differ from it and the table would
// reprint forever.
//
// The bell tick must print a changed table, because a tick whose table is
// unchanged returns from the suppression branch and never reaches the code that
// stores lastPayload. A fixture that rang on an unchanged table would pass even
// with the defect present, which is exactly what the first version of this test
// did.
func TestReplWatchBellDoesNotEnterTheSuppressionBaseline(t *testing.T) {
	running := []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"}}
	stopped := []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "stopped"}}
	state := &interactiveState{}
	state.setRows(running)
	watch := &replWatch{controller: &watchController{}, state: state}
	watch.controller.pending = &watchResult{rows: running, output: []byte("1 | res-1 | running\n")}
	if _, err := watch.Idle(); err != nil {
		t.Fatalf("Idle: %v", err)
	}
	// This tick prints a changed table and rings, so it reaches the store.
	watch.controller.pending = &watchResult{rows: stopped, output: []byte("1 | res-1 | stopped\n"), bell: true}
	if _, err := watch.Idle(); err != nil {
		t.Fatalf("Idle: %v", err)
	}
	// The same table again must be silent. If the BEL was stored in lastPayload,
	// this payload differs from it by exactly one byte and reprints.
	watch.controller.pending = &watchResult{rows: stopped, output: []byte("1 | res-1 | stopped\n")}
	payload, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	if len(payload) != 0 {
		t.Fatalf("payload=%q, want silence after a bell tick, so the table does not reprint forever", payload)
	}
}

// TestReplWatchAppendsTheBellAfterTheTable proves a changed table is printed and
// then rings, so the operator both sees the change and hears it.
func TestReplWatchAppendsTheBellAfterTheTable(t *testing.T) {
	rows := []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"}}
	state := &interactiveState{}
	state.setRows(rows)
	watch := &replWatch{controller: &watchController{}, state: state}
	watch.controller.pending = &watchResult{rows: rows, output: []byte("1 | res-1 | running\n")}
	if _, err := watch.Idle(); err != nil {
		t.Fatalf("Idle: %v", err)
	}
	changed := []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "stopped"}}
	watch.controller.pending = &watchResult{rows: changed, output: []byte("1 | res-1 | stopped\n"), bell: true}
	payload, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	if !strings.Contains(string(payload), "stopped") {
		t.Fatalf("payload=%q, want the changed table", payload)
	}
	if !strings.HasSuffix(string(payload), "\a") {
		t.Fatalf("payload=%q, want the bell after the table", payload)
	}
}

// TestReplWatchDoesNotRingOnAFailedCollection proves a failure is reported as a
// diagnostic without a bell, because nothing about the inventory changed.
func TestReplWatchDoesNotRingOnAFailedCollection(t *testing.T) {
	state := &interactiveState{}
	watch := &replWatch{controller: &watchController{}, state: state}
	watch.controller.pending = &watchResult{err: errors.New("boom"), bell: true}
	payload, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	if strings.Contains(string(payload), "\a") {
		t.Fatalf("payload=%q, want no bell for a failed collection", payload)
	}
}

// TestReplWatchReportsFailureAsDiagnostic proves a failed refresh never ends the
// session and never mutates row bindings.
func TestReplWatchReportsFailureAsDiagnostic(t *testing.T) {
	state := &interactiveState{}
	state.setRows([]SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1"}})
	controller := &watchController{pending: &watchResult{err: errors.New("endpoint unreachable")}}
	watch := &replWatch{controller: controller, state: state}
	payload, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle returned an error instead of a diagnostic: %v", err)
	}
	if !strings.Contains(string(payload), "auto-refresh: endpoint unreachable") {
		t.Fatalf("payload=%q, want a diagnostic line", payload)
	}
	if state.Rows[1].ClusterSessionID != "res-1" {
		t.Fatalf("a failed refresh mutated row bindings: %+v", state.Rows)
	}
}

// TestReplWatchSanitizesFailureText proves provider text cannot inject terminal
// control sequences through a diagnostic.
func TestReplWatchSanitizesFailureText(t *testing.T) {
	state := &interactiveState{}
	controller := &watchController{pending: &watchResult{err: errors.New("bad\x1b[31mred")}}
	watch := &replWatch{controller: controller, state: state}
	payload, err := watch.Idle()
	if err != nil {
		t.Fatalf("Idle: %v", err)
	}
	if strings.Contains(string(payload), "\x1b") {
		t.Fatalf("payload=%q, want control sequences stripped", payload)
	}
}

// TestSameRowIdentityComparesIdentityNotText proves a status change alone is not
// a rebinding, while a generation change is.
func TestSameRowIdentityComparesIdentityNotText(t *testing.T) {
	current := map[int]SessionRow{1: {No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "running"}}
	cases := []struct {
		name string
		rows []SessionRow
		want bool
	}{
		{name: "status change only", rows: []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-1", State: "stopped"}}, want: true},
		{name: "generation change", rows: []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-1", ProviderGeneration: "generation-2"}}, want: false},
		{name: "session change", rows: []SessionRow{{No: 1, EndpointID: "endpoint-1", ClusterSessionID: "res-2", ProviderGeneration: "generation-1"}}, want: false},
		{name: "row count change", rows: nil, want: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := sameRowIdentity(current, testCase.rows); got != testCase.want {
				t.Fatalf("sameRowIdentity=%v, want %v", got, testCase.want)
			}
		})
	}
}

// TestWatchCommandSurface proves the command is registered in exactly the two
// supported scopes and resolves through its alias.
func TestWatchCommandSurface(t *testing.T) {
	if !commandAllowed("watch", ScopeWorkspace) || !commandAllowed("watch", ScopeEndpoint) {
		t.Fatal("watch must be available in workspace and endpoint scope")
	}
	if commandAllowed("watch", ScopeSession) {
		t.Fatal("watch must not be available in session scope")
	}
	if canonicalCommandName("w") != "watch" {
		t.Fatalf("alias w resolved to %q", canonicalCommandName("w"))
	}
	workspace := strings.Join(availableCommands(ScopeWorkspace), ", ")
	if !strings.Contains(workspace, "refresh, watch, history, project, messages, model, profile, personalization, help") {
		t.Fatalf("workspace availability=%q, want watch after refresh", workspace)
	}
	endpoint := strings.Join(availableCommands(ScopeEndpoint), ", ")
	if !strings.Contains(endpoint, "refresh, watch, history, project, messages, model, profile, personalization, help") {
		t.Fatalf("endpoint availability=%q, want watch after refresh", endpoint)
	}
}

// TestWatchHelpDocumentsTheStopRule proves help states the syntax and the rule
// that any keypress stops the loop, and that the trigger flag is documented.
func TestWatchHelpDocumentsTheStopRule(t *testing.T) {
	var out strings.Builder
	if err := PrintScopedCommandHelp(&out, "watch", ScopeWorkspace); err != nil {
		t.Fatalf("PrintScopedCommandHelp: %v", err)
	}
	text := out.String()
	for _, want := range []string{"watch [interval] [--force] [-a|--all] [-t|--trigger[=<path>]] [-b|--bell]", "workspace, endpoint", "-a, --all: include Endpoints that are not online", "any keypress stops the loop", "-t, --trigger: run a script when a session changes from running to waiting_input", "-b, --bell: ring the terminal bell once on any state change", "topsailai-agent-cluster.on-state-change.trigger", "an online endpoint that fails to report is named beside the table instead of replacing it"} {
		if !strings.Contains(text, want) {
			t.Fatalf("help missing %q: %q", want, text)
		}
	}
}

// layoutBuffer is a test output boundary that reports a fixed layout, so a
// render can be compared against the watch path without a real terminal.
type layoutBuffer struct {
	bytes.Buffer
	layout TableLayout
}

// TableLayout reports the fixed layout this test boundary was built with.
func (b *layoutBuffer) TableLayout() TableLayout { return b.layout }

// renderListBoundary renders the list exactly as the REPL does: straight into
// the output boundary, so trusted styling is never filtered.
func renderListBoundary(t *testing.T, stub *watchStub, filter string, color ColorPolicy, layout TableLayout) []byte {
	t.Helper()
	loaded, err := loadReports(context.Background(), stub, filter)
	if err != nil {
		t.Fatalf("loadReports: %v", err)
	}
	boundary := &layoutBuffer{layout: layout}
	if err := renderListRows(boundary, io.Discard, loaded, filter, false, tableOptionsFor(boundary, color, listArguments{}, nil)); err != nil {
		t.Fatalf("renderListRows: %v", err)
	}
	return boundary.Bytes()
}

// watchRender drives one collection through the controller and returns the
// rendered bytes, so a test observes the real auto-refresh path. The immediate
// collection is the one observed, so no tick is needed.
func watchRender(t *testing.T, color ColorPolicy, layout TableLayout) []byte {
	t.Helper()
	stub := newWatchStub()
	ticks := newWatchManualTicks()
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, color, staticLayout(layout), nil)
	defer controller.Stop()
	result := waitForResult(t, controller)
	if result.err != nil {
		t.Fatalf("collection failed: %v", result.err)
	}
	return result.output
}

// TestWatchRenderKeepsColorWhenEnabled proves the auto-refresh table keeps the
// styling a manual list shows. The watch table is rendered into a buffer, so a
// sanitizing writer that drops SGR silently strips every colour and leaves the
// operator with an uncoloured table.
func TestWatchRenderKeepsColorWhenEnabled(t *testing.T) {
	color := ColorPolicy{Enabled: true}
	output := watchRender(t, color, TableLayout{})
	if !bytes.Contains(output, []byte(ansiReset)) {
		t.Fatalf("watch output carries no SGR reset: %q", output)
	}
	want := renderListBoundary(t, newWatchStub(), "", color, TableLayout{})
	if !bytes.Equal(output, want) {
		t.Fatalf("watch output differs from the list render\nwatch=%q\nlist =%q", output, want)
	}
}

// TestWatchRenderStripsColorWhenDisabled proves a colourless policy still
// produces plain text, so redirected output carries no escape sequence.
func TestWatchRenderStripsColorWhenDisabled(t *testing.T) {
	output := watchRender(t, ColorPolicy{}, TableLayout{})
	if bytes.Contains(output, []byte("\x1b")) {
		t.Fatalf("watch output carries an escape sequence: %q", output)
	}
}

// TestWatchRenderKeepsStateVisible proves the state signal survives the watch
// path. Colour replaces the SESSION_STATUS column, so a watch table that loses
// colour while also omitting the column would hide the state completely.
func TestWatchRenderKeepsStateVisible(t *testing.T) {
	colored := watchRender(t, ColorPolicy{Enabled: true}, TableLayout{})
	if bytes.Contains(colored, []byte("SESSION_STATUS")) {
		t.Fatalf("coloured watch output keeps the redundant state column: %q", colored)
	}
	if !bytes.Contains(colored, []byte(ansiReset)) {
		t.Fatalf("coloured watch output lost both the state column and its colour: %q", colored)
	}
	plain := watchRender(t, ColorPolicy{}, TableLayout{})
	if !bytes.Contains(plain, []byte("SESSION_STATUS")) {
		t.Fatalf("colourless watch output dropped the only state signal: %q", plain)
	}
}

// TestWatchRenderHonoursTerminalWidth proves the auto-refresh table is fitted to
// the terminal the operator watches. The table is rendered into a buffer, so a
// renderer that reads the buffer's layout would never bound the width.
func TestWatchRenderHonoursTerminalWidth(t *testing.T) {
	const width = 40
	bounded := watchRender(t, ColorPolicy{}, TableLayout{Width: width})
	for _, line := range strings.Split(strings.TrimSuffix(string(bounded), "\n"), "\n") {
		if got := displayWidth(line); got > width {
			t.Fatalf("line width=%d exceeds %d: %q", got, width, line)
		}
	}
	unbounded := watchRender(t, ColorPolicy{}, TableLayout{})
	widest := 0
	for _, line := range strings.Split(strings.TrimSuffix(string(unbounded), "\n"), "\n") {
		if got := displayWidth(line); got > widest {
			widest = got
		}
	}
	if widest <= width {
		t.Fatalf("fixture widest line=%d never needed fitting, so the bound is unproven", widest)
	}
}

// TestWatchControllerResamplesLayoutOnEveryRender proves a terminal resize
// during a watch run is honoured on the next render. The layout used to be
// sampled once when the loop started, so a resize was ignored until the
// operator left and re-entered the command.
func TestWatchControllerResamplesLayoutOnEveryRender(t *testing.T) {
	const narrow = 40
	stub := newWatchStub()
	ticks := newWatchManualTicks()
	// The controller reads the layout from its own goroutine, so the test
	// guards the value it mutates between ticks.
	var mu sync.Mutex
	layout := TableLayout{Width: narrow}
	controller := newWatchController(context.Background(), stub, "", watchRequest{Interval: time.Second}, ticks.ticker, ColorPolicy{}, func() TableLayout {
		mu.Lock()
		defer mu.Unlock()
		return layout
	}, nil)
	defer controller.Stop()
	first := waitForResult(t, controller)
	if first.err != nil {
		t.Fatalf("immediate collection failed: %v", first.err)
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(first.output), "\n"), "\n") {
		if got := displayWidth(line); got > narrow {
			t.Fatalf("first render line width=%d exceeds %d: %q", got, narrow, line)
		}
	}
	// Widen the boundary between ticks, exactly as a terminal resize does.
	mu.Lock()
	layout = TableLayout{}
	mu.Unlock()
	ticks.tick(t)
	second := waitForResult(t, controller)
	if second.err != nil {
		t.Fatalf("tick collection failed: %v", second.err)
	}
	widest := 0
	for _, line := range strings.Split(strings.TrimSuffix(string(second.output), "\n"), "\n") {
		if got := displayWidth(line); got > widest {
			widest = got
		}
	}
	if widest <= narrow {
		t.Fatalf("second render widest line=%d never exceeded %d, so the resize was ignored", widest, narrow)
	}
}

// TestWatchWriterReportsTheBoundaryLayout proves the render seam reports the
// real output layout instead of the internal buffer's, which is what lets the
// table fit the terminal.
func TestWatchWriterReportsTheBoundaryLayout(t *testing.T) {
	var buffer bytes.Buffer
	writer := &watchWriter{safeWriter: &safeWriter{target: &buffer, keepSGR: true}, layout: TableLayout{Width: 72, Full: true}}
	if got := writer.TableLayout(); got != (TableLayout{Width: 72, Full: true}) {
		t.Fatalf("layout=%+v, want the configured boundary layout", got)
	}
	if _, err := writer.Write([]byte(ansiBoldCyan + "x" + ansiReset)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if got := buffer.String(); got != ansiBoldCyan+"x"+ansiReset {
		t.Fatalf("kept=%q, want the trusted SGR sequence preserved", got)
	}
}

// TestWatchWriterStillStripsNonStylingEscapes proves keeping SGR does not widen
// the allow list, so a cursor or title sequence can never reach the terminal.
func TestWatchWriterStillStripsNonStylingEscapes(t *testing.T) {
	var buffer bytes.Buffer
	writer := &watchWriter{safeWriter: &safeWriter{target: &buffer, keepSGR: true}, layout: TableLayout{}}
	if _, err := writer.Write([]byte("\x1b[2J\x1b]0;title\x07" + ansiGreen + "ok" + ansiReset)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if got := buffer.String(); got != ansiGreen+"ok"+ansiReset {
		t.Fatalf("kept=%q, want only the styling sequence", got)
	}
}
