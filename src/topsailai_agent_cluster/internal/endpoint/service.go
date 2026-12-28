package endpoint

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"topsailai_agent_cluster/internal/channel"
	"topsailai_agent_cluster/internal/protocol"
	"topsailai_agent_cluster/internal/security"
	endpointstorage "topsailai_agent_cluster/internal/storage/endpoint"
)

// ChannelClient is the Endpoint-side transport used by Service.
type ChannelClient interface {
	Read(context.Context) (channel.Frame, error)
	SendFrame(context.Context, channel.Frame) error
	Close() error
}

// ReconnectingChannel reconnects an Endpoint channel after transport loss.
type ReconnectingChannel interface {
	ChannelClient
	Reconnect(context.Context) error
}

// FailbackChannel returns the Endpoint to the first configured Server address
// once that Server answers again.
//
// It is a separate optional interface because only the transport knows which
// address it is attached to and which address it prefers. A service whose
// channel cannot report that keeps its previous behaviour instead of failing to
// compile, which keeps the seam honest: the preferred address is a transport
// fact, not a service decision.
type FailbackChannel interface {
	RunFailback(context.Context, time.Duration) error
}

// ReadyChannel reports whether the authenticated transport is ready for delivery.
type ReadyChannel interface {
	Ready() bool
}

// IdentityChannel reports the Server database identity behind the active
// connection. The Endpoint compares it across reconnects to tell a restarted
// Server from a different one, because only a different Server makes recorded
// receipts permanently inapplicable.
type IdentityChannel interface {
	ServerDatabaseIdentity() string
}

// Heartbeater maintains channel liveness for a service lifetime.
type Heartbeater interface {
	RunHeartbeat(context.Context, time.Duration) error
}

// HeartbeatAcknowledger records that the Server answered one heartbeat.
//
// It is a separate optional interface because only the transport can observe an
// acknowledgement, and the channel loop is the only reader of the connection. A
// service whose channel cannot report acknowledgements keeps its previous
// behaviour instead of failing to compile, which keeps the seam honest: an
// unacknowledged heartbeat is a transport fact, not a service decision.
type HeartbeatAcknowledger interface {
	AcknowledgeHeartbeat()
}

// ReportCollector collects the latest complete Endpoint inventory.
type ReportCollector interface {
	Collect(context.Context, int64) (protocol.InventoryReport, error)
}

// DescriptorRefresher refreshes adapter descriptors without running discovery.
type DescriptorRefresher interface {
	RefreshDescriptors(context.Context, string, int64) (protocol.InventoryReport, error)
}

// CommandExecutor executes an immutable command through Endpoint-local policy.
type CommandExecutor interface {
	Execute(context.Context, protocol.ImmutableIntent, string) (protocol.ExecutionReceipt, error)
}

// ModelRevertProcessor executes one bounded Endpoint-owned expiry batch.
type ModelRevertProcessor interface {
	ProcessDueModelReverts(context.Context, int) error
}

// OutputReader reads bounded provider output snapshots.
type OutputReader interface {
	ReadOutput(context.Context, protocol.OutputSnapshotRequest) (protocol.OutputSnapshotResponse, error)
}

// OutputFollower streams provider output records until the consumer stops.
// It is a separate optional interface so an Endpoint whose adapter cannot stream
// reports the capability as unsupported instead of degrading a follow into a
// snapshot that never updates.
type OutputFollower interface {
	FollowOutput(context.Context, protocol.OutputFollowRequest, func(protocol.OutputChunk) error) error
}

// EventsStreamer streams provider events until the consumer stops or the budget
// expires. It is a separate optional interface from OutputFollower because the two
// capabilities are independent: an adapter may be able to tail a log file and be
// unable to subscribe to an event channel, and the Endpoint must report that as an
// honest capability answer rather than degrading one into the other.
type EventsStreamer interface {
	StreamEvents(context.Context, protocol.EventsStreamRequest, func(protocol.EventsChunk) error) error
}

const defaultCollectionDelay = 5 * time.Second

// inventoryRetryDelay bounds how long a committed inventory acknowledgement may
// be absent before the Endpoint retries the same immutable revision.
const inventoryRetryDelay = 5 * time.Second

// maxConcurrentFollows bounds how many output follows one Endpoint streams at
// once. Each follow holds a provider child process and a transport slot, so an
// unbounded count would let a few operators starve command and heartbeat
// delivery. A follow beyond this bound is rejected instead of queued, because a
// queued follow would silently start late and the operator would believe the
// stream began when it did not.
//
// This constant is the single source of truth for the follow pool size. The
// Endpoint's own slot channel and the Generic CLI Adapter's follow class both
// derive from it, because two independent declarations drifted once already: the
// Endpoint declared eight while the Adapter declared two, the effective limit was
// the minimum, and every capacity estimate started from a number four times too
// large. A follow is held for the whole stream lifetime, so the pool size is the
// number of tails one Endpoint can serve at once, not a per-call bound.
const maxConcurrentFollows = 8

// MaxConcurrentFollows exposes the follow pool size to the Endpoint's own
// composition root, so the Adapter's follow class is sized from this constant
// instead of restating it. It is exported for that one purpose: a second literal
// in the adapter factory is exactly the drift this constant exists to prevent.
const MaxConcurrentFollows = maxConcurrentFollows

// maxConcurrentEventsStreams bounds how many events streams one Endpoint serves at
// once. It is a separate pool from maxConcurrentFollows so the two capabilities
// cannot starve each other, and it is smaller because an events stream is the more
// expensive of the two: it holds a provider child process that stays subscribed to
// a live channel rather than reading a file that already exists.
//
// A stream beyond this bound is rejected with too_many_events_streams instead of
// queued, for the same reason a follow is: a queued stream would start late while
// the operator already believes it is live, and an events stream that starts late
// has already missed the events it was started to observe.
const maxConcurrentEventsStreams = 4

// ServiceDeps contains explicit dependencies for the Endpoint lifecycle.
type ServiceDeps struct {
	Collector         ReportCollector
	Executor          CommandExecutor
	Channel           ChannelClient
	Heartbeater       Heartbeater
	Storage           *endpointstorage.Store
	Logger            *slog.Logger
	CollectionDelay   time.Duration
	HeartbeatInterval time.Duration
	ReceiptDelay      time.Duration
	// AccessPolicy decides which caller may exercise which operation on this
	// Endpoint. A nil value permits every caller, which is the state of an
	// Endpoint that was never pointed at a policy directory.
	AccessPolicy *AccessPolicy
	// EndpointID is this Endpoint's own identity, used to evaluate the endpoints
	// declaration in a policy file. The Endpoint knows its own identity, so the
	// comparison needs no claim from the caller.
	EndpointID string
	// AuthMode selects how a caller proves its Endpoint credential. An empty
	// value selects the default, which is HMAC.
	//
	// It is a dependency rather than a package-level read of the environment
	// because the mode decides whether a request is authenticated at all, and a
	// value read deep inside a request path could not be varied per test.
	AuthMode string
	// SignatureWindow bounds how far a signed credential timestamp may differ
	// from this Endpoint's clock. Zero selects the default.
	SignatureWindow time.Duration
	// FailbackInterval is how often the Endpoint probes the first configured
	// Server address while it is attached to another one. Zero disables the
	// loop, which is the state of a deployment that turned failback off or
	// configured a single address: there is nothing to return to.
	FailbackInterval time.Duration
	// PersonalizationFiles are the markdown files this Endpoint serves as its
	// personalization content. Empty means the Endpoint serves none, which is
	// the state of a deployment that configured no personalization.
	PersonalizationFiles []string
}

// Service owns Endpoint collection, channel handling, and graceful shutdown.
type Service struct {
	collector            ReportCollector
	executor             CommandExecutor
	channel              ChannelClient
	heartbeat            Heartbeater
	storage              *endpointstorage.Store
	logger               *slog.Logger
	collectionDelay      time.Duration
	heartbeatInterval    time.Duration
	failbackInterval     time.Duration
	receiptDelay         time.Duration
	accessPolicy         *AccessPolicy
	personalizationFiles []string
	endpointID           string
	authMode             string
	signatureWindow      time.Duration
	credentialVerifier   *security.Verifier
	cancel               context.CancelFunc
	wg                   sync.WaitGroup
	closeOnce            sync.Once
	closeErr             error
	receiptsMu           sync.Mutex
	pendingReceipts      map[string]protocol.ExecutionReceipt
	followMu             sync.Mutex
	activeFollows        map[string]context.CancelFunc
	followSlots          chan struct{}
	// eventsMu, activeEvents and eventsSlots are a second, independent stream
	// family. They are deliberately not shared with the follow fields above: an
	// events stream and an output follow are different capabilities with different
	// permissions, so one family exhausting its slots must not deny the other. A
	// shared pool would let eight abandoned log tails make every event stream
	// refuse with a capacity error that names the wrong capability.
	eventsMu         sync.Mutex
	activeEvents     map[string]context.CancelFunc
	eventsSlots      chan struct{}
	inventoryTrigger chan struct{}
	inventoryMu      sync.Mutex
	pendingInventory *protocol.InventoryReport
}

// NewService constructs an Endpoint lifecycle service from explicit dependencies.
func NewService(deps ServiceDeps) (*Service, error) {
	if deps.Collector == nil || deps.Channel == nil || deps.Storage == nil {
		return nil, errors.New("collector, channel, and storage are required")
	}
	if deps.CollectionDelay <= 0 {
		deps.CollectionDelay = defaultCollectionDelay
	}
	if deps.Heartbeater != nil && deps.HeartbeatInterval <= 0 {
		deps.HeartbeatInterval = 5 * time.Second
	}
	mode := deps.AuthMode
	if mode == "" {
		mode = string(security.DefaultAuthMode)
	}
	window := deps.SignatureWindow
	if window <= 0 {
		window = security.DefaultSignatureWindow
	}
	return &Service{collector: deps.Collector, executor: deps.Executor, channel: deps.Channel, heartbeat: deps.Heartbeater, storage: deps.Storage, logger: deps.Logger, collectionDelay: deps.CollectionDelay, heartbeatInterval: deps.HeartbeatInterval, failbackInterval: deps.FailbackInterval, receiptDelay: deps.ReceiptDelay, accessPolicy: deps.AccessPolicy, personalizationFiles: deps.PersonalizationFiles, endpointID: deps.EndpointID, authMode: mode, signatureWindow: window, credentialVerifier: security.NewVerifier(nil, window), pendingReceipts: make(map[string]protocol.ExecutionReceipt), activeFollows: make(map[string]context.CancelFunc), followSlots: make(chan struct{}, maxConcurrentFollows), activeEvents: make(map[string]context.CancelFunc), eventsSlots: make(chan struct{}, maxConcurrentEventsStreams), inventoryTrigger: make(chan struct{}, 1)}, nil
}

// RefreshDescriptors updates cached capabilities for one provider and schedules
// immediate publication of the resulting inventory without provider discovery.
func (s *Service) RefreshDescriptors(ctx context.Context, providerType string) error {
	refresher, ok := s.collector.(DescriptorRefresher)
	if !ok {
		return errors.New("collector does not support descriptor refresh")
	}
	report, err := refresher.RefreshDescriptors(ctx, providerType, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	s.rememberInventory(report)
	select {
	case s.inventoryTrigger <- struct{}{}:
	default:
	}
	return nil
}

func (s *Service) rememberInventory(report protocol.InventoryReport) {
	s.inventoryMu.Lock()
	defer s.inventoryMu.Unlock()
	if s.pendingInventory == nil || report.SnapshotRevision > s.pendingInventory.SnapshotRevision {
		copy := report
		s.pendingInventory = &copy
	}
}

func (s *Service) acknowledgeInventory(revision int64) {
	s.inventoryMu.Lock()
	defer s.inventoryMu.Unlock()
	if s.pendingInventory != nil && revision >= s.pendingInventory.SnapshotRevision {
		s.pendingInventory = nil
	}
}

func (s *Service) sendPendingInventory(ctx context.Context) {
	s.inventoryMu.Lock()
	if s.pendingInventory == nil {
		s.inventoryMu.Unlock()
		return
	}
	report := *s.pendingInventory
	s.inventoryMu.Unlock()
	payload, err := json.Marshal(report)
	if err != nil {
		s.logError("marshal inventory", err)
		return
	}
	if err := s.channel.SendFrame(ctx, channel.Frame{Type: channel.FrameInventory, ProtocolVersion: channel.ProtocolVersion, Payload: json.RawMessage(payload), SnapshotRevision: report.SnapshotRevision}); err != nil {
		s.logTransportError("publish inventory", err)
	}
}

// Run starts all Endpoint loops and waits until the context is cancelled.
func (s *Service) Run(ctx context.Context) error {
	if ctx == nil {
		return errors.New("context is required")
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	loopCount := 5
	_, modelRevertOK := s.executor.(ModelRevertProcessor)
	if modelRevertOK {
		loopCount++
	}
	if s.heartbeat != nil {
		loopCount++
	}
	// Failback runs only when the transport supports it and an interval is
	// configured. A deployment that turned failback off, or configured a single
	// address, therefore starts no loop at all instead of a loop that finds
	// nothing to do on every tick.
	failback, failbackOK := s.channel.(FailbackChannel)
	if failbackOK && s.failbackInterval > 0 {
		loopCount++
	}
	s.wg.Add(loopCount)
	go s.collectionLoop(runCtx)
	go s.inventoryRetryLoop(runCtx)
	go s.channelLoop(runCtx)
	go s.resendRecordedReceipts(runCtx)
	go s.recoverAcceptedCommands(runCtx)
	if modelRevertOK {
		go s.modelRevertLoop(runCtx)
	}
	if s.heartbeat != nil {
		go s.heartbeatLoop(runCtx)
	}
	if failbackOK && s.failbackInterval > 0 {
		go s.failbackLoop(runCtx, failback)
	}
	<-runCtx.Done()
	cancel()
	// Cancel active follows and events streams before waiting: each holds a
	// provider child process, so waiting first would block shutdown until the
	// operator stops watching.
	s.stopFollows()
	s.stopEventsStreams()
	_ = s.channel.Close()
	s.wg.Wait()
	return nil
}

const (
	modelRevertSweepInterval     = 5 * time.Second
	modelRevertBatchSize         = 32
	modelRevertTerminalRetention = 7 * 24 * time.Hour
)

func (s *Service) modelRevertLoop(ctx context.Context) {
	defer s.wg.Done()
	processor := s.executor.(ModelRevertProcessor)
	run := func() {
		if err := processor.ProcessDueModelReverts(ctx, modelRevertBatchSize); err != nil && !errors.Is(err, context.Canceled) {
			s.logError("process due model reverts", err)
		}
		cutoffMS := time.Now().Add(-modelRevertTerminalRetention).UnixMilli()
		expired, err := s.storage.ExpireTerminalModelReverts(ctx, cutoffMS, modelRevertBatchSize)
		if err != nil && !errors.Is(err, context.Canceled) {
			s.logError("expire terminal model reverts", err)
			return
		}
		for _, row := range expired {
			s.loggerInfo("deleted terminal model revert", "session_resource_id", row.SessionResourceID, "status", row.Status, "retention", modelRevertTerminalRetention.String())
		}
	}
	run()
	ticker := time.NewTicker(modelRevertSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

func (s *Service) recoverAcceptedCommands(ctx context.Context) {
	defer s.wg.Done()
	s.loggerInfo("begin accepted command recovery")
	if !s.waitForChannelReady(ctx) {
		s.loggerInfo("accepted command recovery stopped before channel ready")
		return
	}
	s.loggerInfo("accepted command recovery channel ready")
	entries, err := s.storage.ListAcceptedCommands(ctx)
	if err != nil {
		s.logError("load accepted commands for recovery", err)
		return
	}
	s.loggerInfo("accepted command recovery loaded", "count", len(entries))
	for _, entry := range entries {
		var intent protocol.ImmutableIntent
		if err := json.Unmarshal([]byte(entry.IntentJSON), &intent); err != nil {
			s.logError("decode accepted command for recovery "+entry.CommandID, err)
			continue
		}
		s.loggerInfo("recover accepted command", "command_id", entry.CommandID, "phase", string(entry.Phase))
		s.executeFrame(ctx, channel.Frame{Type: channel.FrameCommand, FrameID: entry.CommandID, Intent: &intent})
		s.loggerInfo("recover accepted command complete", "command_id", entry.CommandID, "phase", string(entry.Phase))
	}
}

func (s *Service) waitForChannelReady(ctx context.Context) bool {
	readyChannel, ok := s.channel.(ReadyChannel)
	if !ok {
		return true
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		if readyChannel.Ready() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

func (s *Service) resendRecordedReceipts(ctx context.Context) {
	defer s.wg.Done()
	// Recorded receipts must not be resent before the connection exists: the
	// send would fail with ErrOffline and every restart would log a spurious
	// transport error. The sibling recoverAcceptedCommands loop gates on the
	// same helper.
	if !s.waitForChannelReady(ctx) {
		s.loggerInfo("recorded receipt resend stopped before channel ready")
		return
	}
	s.reconcileServerIdentity(ctx)
	s.resendPendingReceipts(ctx)
}

// waitForAttachedChannel blocks until the channel reports an attached
// connection, or the context is cancelled. It is used in the server-initiated
// direction, where the Endpoint cannot dial and must wait for the Server.
func (s *Service) waitForAttachedChannel(ctx context.Context) bool {
	readyChannel, ok := s.channel.(ReadyChannel)
	if !ok {
		return false
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		if readyChannel.Ready() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

// settleRejectedReceipt records that the Server will never apply one receipt.
//
// Only a reason that proves the receipt can never be applied settles it. An
// integrity conflict is kept pending on purpose: it is the only evidence that
// the two sides disagree about one command, and discarding it would hide a real
// defect behind a clean-looking resend set. An unrecognised reason is also kept,
// so a newer Server cannot make this Endpoint silently drop evidence it does not
// understand.
func (s *Service) settleRejectedReceipt(ctx context.Context, frame channel.Frame) {
	key := frame.FrameID
	if key == "" {
		key = frame.RequestID
	}
	if key == "" {
		s.loggerWarn("receipt rejection without a command id", "reason", frame.ReceiptRejection)
		return
	}
	if !frame.ReceiptRejection.Settles() {
		s.loggerWarn("receipt rejection kept pending", "command_id", key, "reason", frame.ReceiptRejection)
		return
	}
	if err := s.storage.SettleReceipt(ctx, key, protocol.SettlementOriginRejection, frame.ReceiptRejection, time.Now().UnixMilli()); err != nil {
		s.logError("settle rejected receipt", err)
		return
	}
	s.receiptsMu.Lock()
	delete(s.pendingReceipts, key)
	s.receiptsMu.Unlock()
}

// settleAcknowledgedReceipt records that the Server durably stored a receipt and
// acknowledged it, so the Endpoint must stop re-sending it.
//
// Clearing only the in-memory pending map is not enough. The pending set is
// rebuilt from the journal on every reconnect, so a receipt that was never
// settled is re-sent for the lifetime of the Endpoint. The acknowledgement is
// proof that the Server holds the receipt: PersistReceiptAndAck writes it before
// it acknowledges, so an acknowledgement cannot arrive for a receipt the Server
// failed to store.
//
// The settlement is written before the in-memory entry is dropped, mirroring the
// rejection path. If the write fails the receipt stays pending, which is the safe
// direction: a duplicate resend is idempotent on the Server, while a dropped
// receipt would lose the only evidence that the command ran.
func (s *Service) settleAcknowledgedReceipt(ctx context.Context, frame channel.Frame) {
	key := frame.FrameID
	if key == "" {
		key = frame.RequestID
	}
	if key == "" {
		s.loggerWarn("receipt acknowledgement without a command id")
		return
	}
	if err := s.storage.SettleReceipt(ctx, key, protocol.SettlementOriginAcknowledgement, "", time.Now().UnixMilli()); err != nil {
		s.logError("settle acknowledged receipt", err)
		return
	}
	s.receiptsMu.Lock()
	delete(s.pendingReceipts, key)
	s.receiptsMu.Unlock()
}

// reconcileServerIdentity settles recorded receipts when the Server behind the
// connection is not the one that admitted them.
//
// It runs before every resend so the decision is made once per connection, not
// once per receipt. A Server that never admitted a command can never apply its
// receipt, so re-sending it would only produce a rejection that the Endpoint
// already knows how to interpret.
//
// The settlement is skipped when either side has no identity, because an absent
// identity cannot prove a change. Treating absence as a change would discard
// receipts that the same Server still holds.
func (s *Service) reconcileServerIdentity(ctx context.Context) {
	identityChannel, ok := s.channel.(IdentityChannel)
	if !ok {
		return
	}
	identity := identityChannel.ServerDatabaseIdentity()
	if identity == "" {
		return
	}
	changed, err := s.storage.ObserveServerIdentity(ctx, identity, time.Now().UnixMilli())
	if err != nil {
		s.logError("observe server identity", err)
		return
	}
	if !changed {
		return
	}
	settled, err := s.storage.SettleAllRecordedReceipts(ctx, protocol.ReceiptRejectedUnknownCommand, time.Now().UnixMilli())
	if err != nil {
		s.logError("settle receipts after server change", err)
		return
	}
	s.loggerInfo("server changed, settled recorded receipts", "settled", settled)
}

func (s *Service) resendPendingReceipts(ctx context.Context) {
	receipts, err := s.storage.ListRecordedReceipts(ctx)
	if err != nil {
		s.logError("load recorded receipts", err)
		return
	}
	for _, receipt := range receipts {
		data, err := json.Marshal(receipt)
		if err != nil {
			s.logError("marshal recorded receipt", err)
			continue
		}
		s.receiptsMu.Lock()
		s.pendingReceipts[receipt.CommandID] = receipt
		s.receiptsMu.Unlock()
		if err := s.channel.SendFrame(ctx, channel.Frame{Type: channel.FrameReceipt, ProtocolVersion: channel.ProtocolVersion, FrameID: receipt.CommandID, Receipt: &receipt, Payload: json.RawMessage(data)}); err != nil {
			s.logTransportError("resend recorded receipt", err)
		}
	}
}

// heartbeatLoop keeps liveness reporting alive for the whole service lifetime.
//
// The loop restarts after a heartbeat stops instead of returning, because a
// stopped heartbeat is not a reason to stop watching the Server. A tick that
// lands while the connection is detached makes SendHeartbeat report offline,
// and the reconnect backoff is longer than one heartbeat interval, so a single
// such tick is expected during every re-home. Ending the goroutine there would
// silence liveness reporting for the rest of the process lifetime, which is
// exactly the state in which a hung Server must still be detected.
func (s *Service) heartbeatLoop(ctx context.Context) {
	defer s.wg.Done()
	for {
		err := s.heartbeat.RunHeartbeat(ctx, s.heartbeatInterval)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.logError("run heartbeat", err)
		}
		// The delay is the heartbeat interval rather than a fixed constant, so a
		// detached connection is retried at the same cadence as a healthy one and
		// the loop cannot spin while no connection exists.
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.heartbeatInterval):
		}
	}
}

// failbackLoop returns the Endpoint to the preferred Server while it is attached
// to another one.
//
// The loop is a thin wrapper around the transport's own probe: the transport
// knows which address it is attached to and which address it prefers, and the
// service only decides whether the loop runs at all. A transport error is logged
// and the loop continues, because a probe that failed once is not a reason to
// stop watching for the preferred Server to come back.
func (s *Service) failbackLoop(ctx context.Context, failback FailbackChannel) {
	defer s.wg.Done()
	for {
		err := failback.RunFailback(ctx, s.failbackInterval)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.logError("run channel failback", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.failbackInterval):
		}
	}
}

func (s *Service) collectionLoop(ctx context.Context) {
	defer s.wg.Done()
	collect := func() {
		report, err := s.collector.Collect(ctx, time.Now().UnixMilli())
		if err != nil {
			if ctx.Err() != nil {
				s.loggerInfo("inventory collection aborted")
				return
			}
			s.logError("collect inventory", err)
			return
		}
		s.rememberInventory(report)
		s.sendPendingInventory(ctx)
	}
	if !s.waitForChannelReady(ctx) {
		s.loggerInfo("inventory collection stopped before channel ready")
		return
	}
	collect()
	for {
		timer := time.NewTimer(s.collectionDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.inventoryTrigger:
			timer.Stop()
			s.sendPendingInventory(ctx)
		case <-timer.C:
			collect()
		}
	}
}

func (s *Service) inventoryRetryLoop(ctx context.Context) {
	defer s.wg.Done()
	ticker := time.NewTicker(inventoryRetryDelay)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.sendPendingInventory(ctx)
		}
	}
}

// dispatchBusiness runs one business handler outside the channel read loop.
//
// The read loop is the only reader of the connection, so anything it runs inline
// delays every other frame on that connection, including the heartbeat
// acknowledgement. A Provider CLI invocation is bounded only by its own deadline,
// which the shipped configuration sets to 120s, and that is far longer than the
// 3s acknowledgement wait and the 30s unhealthy window. Running a command inline
// therefore made a healthy Endpoint declare the Server unhealthy and tear the
// link down while the Server was answering every heartbeat on time.
//
// Liveness and business work are independent concerns and must not share a
// goroutine: the heartbeat measures whether the Server is alive, so it must never
// measure how long a provider command takes.
//
// The goroutine is tracked by the service wait group so shutdown still waits for
// in-flight work. Adding to the group here is safe because this loop holds its own
// count until it returns, so the counter can never reach zero while an Add is in
// progress.
func (s *Service) dispatchBusiness(ctx context.Context, frame channel.Frame, handler func(context.Context, channel.Frame)) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		handler(ctx, frame)
	}()
}

func (s *Service) channelLoop(ctx context.Context) {
	defer s.wg.Done()
	for {
		frame, err := s.channel.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.logTransportError("read channel frame", err)
			reconnecting, ok := s.channel.(ReconnectingChannel)
			if !ok {
				return
			}
			for delay := time.Second; ; {
				if ctx.Err() != nil {
					return
				}
				s.loggerInfo("reconnect endpoint channel", "delay", delay.String())
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				if reconnectErr := reconnecting.Reconnect(ctx); reconnectErr == nil {
					s.loggerInfo("endpoint channel reconnected")
					s.reconcileServerIdentity(ctx)
					s.resendPendingReceipts(ctx)
					s.sendPendingInventory(ctx)
					break
				} else if errors.Is(reconnectErr, channel.ErrAwaitingServerDial) {
					// The Server dials in this direction, so the Endpoint cannot
					// reconnect by itself. It waits for the acceptor to attach a
					// new connection instead of logging a failure it cannot fix.
					s.loggerInfo("endpoint waits for a server-initiated connection")
					if !s.waitForAttachedChannel(ctx) {
						return
					}
					s.reconcileServerIdentity(ctx)
					s.resendPendingReceipts(ctx)
					s.sendPendingInventory(ctx)
					break
				} else {
					s.logError("reconnect endpoint channel", reconnectErr)
				}
				if delay < 10*time.Second {
					delay *= 2
					if delay > 10*time.Second {
						delay = 10 * time.Second
					}
				}
			}
			continue
		}
		switch frame.Type {
		case channel.FrameHeartbeatAck:
			// The acknowledgement is the only evidence that the Server is alive
			// rather than merely reachable. It is recorded here because this loop
			// is the single reader of the connection, so the heartbeat sender
			// cannot read it without consuming other frames.
			if acknowledger, ok := s.channel.(HeartbeatAcknowledger); ok {
				acknowledger.AcknowledgeHeartbeat()
			}
		case channel.FrameInventoryAck:
			s.acknowledgeInventory(frame.SnapshotRevision)
		case channel.FrameReceiptAck:
			s.dispatchBusiness(ctx, frame, s.settleAcknowledgedReceipt)
		case channel.FrameReceiptRejected:
			s.dispatchBusiness(ctx, frame, s.settleRejectedReceipt)
		case channel.FrameInventoryRefresh:
			s.dispatchBusiness(ctx, frame, func(ctx context.Context, frame channel.Frame) {
				s.publishRefresh(ctx, frame.RequestID)
			})
		case channel.FrameCommand:
			s.dispatchBusiness(ctx, frame, s.executeFrame)
		case channel.FrameLaunchRequest:
			s.dispatchBusiness(ctx, frame, s.launchFrame)
		case channel.FrameHistoryRequest:
			s.dispatchBusiness(ctx, frame, s.historyFrame)
		case channel.FrameMessagesRequest:
			s.dispatchBusiness(ctx, frame, s.messagesFrame)
		case channel.FrameMetricsRequest:
			s.dispatchBusiness(ctx, frame, s.metricsFrame)
		case channel.FrameMetricsBatchRequest:
			s.dispatchBusiness(ctx, frame, s.metricsBatchFrame)
		case channel.FrameDetailRequest:
			s.dispatchBusiness(ctx, frame, s.detailFrame)
		case channel.FrameModelCatalogRequest:
			s.dispatchBusiness(ctx, frame, s.modelCatalogFrame)
		case channel.FrameModelPendingRequest:
			s.dispatchBusiness(ctx, frame, s.modelPendingFrame)
		case channel.FrameModelRegistryRequest:
			s.dispatchBusiness(ctx, frame, s.modelRegistryFrame)
		case channel.FramePersonalizationRequest:
			s.dispatchBusiness(ctx, frame, s.personalizationFrame)
		case channel.FrameProjectCatalogRequest:
			s.dispatchBusiness(ctx, frame, s.projectCatalogFrame)
		case channel.FrameOutputRequest:
			s.dispatchBusiness(ctx, frame, s.outputFrame)
		case channel.FrameOutputFollowRequest:
			s.startFollow(ctx, frame)
		case channel.FrameOutputFollowCancel:
			// The consumer stopped watching, so this follow must stop too. The
			// handler only cancels; the goroutine's deferred cleanup deletes the
			// entry and releases the slot.
			s.cancelFollow(frame.RequestID)
		case channel.FrameEventsStreamRequest:
			// Dispatched outside the business queue for the same reason a follow is:
			// a stream stays open for as long as the operator watches, so queueing it
			// would occupy the peer's single worker and delay every later frame.
			s.startEventsStream(ctx, frame)
		case channel.FrameEventsStreamCancel:
			// The consumer stopped watching, so this stream must stop too. The
			// handler only cancels; the goroutine's deferred cleanup deletes the
			// entry and releases the slot.
			s.cancelEventsStream(frame.RequestID)
		}
	}
}

func (s *Service) publishRefresh(ctx context.Context, requestID string) {
	report, err := s.collector.Collect(ctx, time.Now().UnixMilli())
	if err != nil {
		// Same rule as the periodic loop: a cancelled cycle is an aborted
		// collection, not a failure. The Server correlates the reply by request
		// ID and will fail the request on its own deadline, so logging an ERROR
		// here would only make a healthy shutdown look broken.
		if ctx.Err() != nil {
			s.loggerInfo("refresh inventory aborted")
			return
		}
		s.logError("refresh inventory", err)
		return
	}
	s.rememberInventory(report)
	payload, err := json.Marshal(report)
	if err != nil {
		s.logError("marshal refreshed inventory", err)
		return
	}
	if err := s.channel.SendFrame(ctx, channel.Frame{Type: channel.FrameInventory, ProtocolVersion: channel.ProtocolVersion, RequestID: requestID, Payload: json.RawMessage(payload), SnapshotRevision: report.SnapshotRevision}); err != nil {
		s.logTransportError("publish refreshed inventory", err)
	}
}

func (s *Service) outputFrame(ctx context.Context, frame channel.Frame) {
	// The policy check runs before the adapter is consulted, so a refused caller
	// cannot infer from the response whether this Endpoint has an output-capable
	// adapter or a reachable session.
	if err := s.permitOperation(frame, protocol.OperationOutputRead); err != nil {
		response := protocol.OutputSnapshotResponse{ErrorCode: s.refuseFrame(ctx, frame, protocol.OperationOutputRead, err), ObservedAtMS: time.Now().UnixMilli()}
		_ = s.channel.SendFrame(ctx, channel.Frame{Type: channel.FrameOutputResponse, ProtocolVersion: channel.ProtocolVersion, RequestID: frame.RequestID, OutputResponse: &response})
		return
	}
	reader, ok := s.executor.(OutputReader)
	if !ok || frame.OutputRequest == nil {
		response := protocol.OutputSnapshotResponse{ErrorCode: "unsupported", ObservedAtMS: time.Now().UnixMilli()}
		_ = s.channel.SendFrame(ctx, channel.Frame{Type: channel.FrameOutputResponse, ProtocolVersion: channel.ProtocolVersion, RequestID: frame.RequestID, OutputResponse: &response})
		return
	}
	response, err := reader.ReadOutput(ctx, *frame.OutputRequest)
	if err != nil && response.ErrorCode == "" {
		response.ErrorCode = "provider_error"
	}
	_ = s.channel.SendFrame(ctx, channel.Frame{Type: channel.FrameOutputResponse, ProtocolVersion: channel.ProtocolVersion, RequestID: frame.RequestID, OutputResponse: &response})
}

func (s *Service) executeFrame(ctx context.Context, frame channel.Frame) {
	if s.executor == nil || frame.Intent == nil {
		return
	}
	// The caller token travels in the context so the executor policy hook can
	// decide whether this token may exercise this operation. It is attached here
	// rather than passed as a parameter because the executor already threads a
	// context through every hop, and the token is a credential no layer between
	// the frame and the policy hook interprets.
	//
	// The credential is attached in its parsed form so the policy hook can tell a
	// bearer token from a signature, and the request digest travels with it so the
	// hook can verify the signature over the request the Server actually received.
	ctx = security.WithEndpointCredential(ctx, credentialOf(frame))
	ctx = security.WithEndpointRequestDigest(ctx, frame.EndpointRequestDigest)
	hash, err := protocol.CanonicalHash(*frame.Intent)
	if err != nil {
		s.logError("hash command intent", err)
		return
	}
	receipt, err := s.executor.Execute(ctx, *frame.Intent, hash)
	if err != nil {
		s.logError("execute command", err)
	}
	// A receipt without a command ID cannot be persisted by the Server, so
	// publishing it would leave the command non-terminal forever. Treat it as
	// an internal error instead of emitting an unusable frame.
	if receipt.CommandID == "" {
		s.logError("execute command", errors.New("executor returned a receipt without a command ID"))
		return
	}
	if s.receiptDelay > 0 {
		timer := time.NewTimer(s.receiptDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	data, marshalErr := json.Marshal(receipt)
	if marshalErr != nil {
		s.logError("marshal command receipt", marshalErr)
		return
	}
	s.receiptsMu.Lock()
	s.pendingReceipts[receipt.CommandID] = receipt
	s.receiptsMu.Unlock()
	for attempt := 0; attempt < 3; attempt++ {
		if sendErr := s.channel.SendFrame(ctx, channel.Frame{Type: channel.FrameReceipt, ProtocolVersion: channel.ProtocolVersion, FrameID: receipt.CommandID, RequestID: frame.RequestID, Receipt: &receipt, Payload: json.RawMessage(data)}); sendErr != nil {
			s.logTransportError("publish command receipt", sendErr)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
		s.receiptsMu.Lock()
		_, pending := s.pendingReceipts[receipt.CommandID]
		s.receiptsMu.Unlock()
		if !pending {
			return
		}
	}
}

func (s *Service) loggerInfo(message string, args ...any) {
	if s.logger != nil {
		s.logger.Info(message, args...)
	}
}

func (s *Service) loggerWarn(message string, args ...any) {
	if s.logger != nil {
		s.logger.Warn(message, args...)
	}
}

func (s *Service) logError(message string, err error) {
	if s.logger != nil {
		s.logger.Error(message, "error", err)
	}
}

// logTransportError reports a transport failure at WARN when the channel is
// merely offline. An offline channel is a connectivity state, not a failure of
// the operation: the Server keeps the last committed state and the next cycle
// retries, so logging it at ERROR made a healthy restart look broken.
func (s *Service) logTransportError(message string, err error) {
	if errors.Is(err, channel.ErrOffline) {
		s.loggerWarn(message+" deferred until the channel is ready", "error", err)
		return
	}
	s.logError(message, err)
}

// Close cancels active loops, waits for them, and closes transport and storage.
func (s *Service) Close() error {
	s.closeOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		_ = s.channel.Close()
		s.wg.Wait()
		if err := s.storage.Close(); err != nil {
			s.closeErr = err
		}
	})
	return s.closeErr
}
