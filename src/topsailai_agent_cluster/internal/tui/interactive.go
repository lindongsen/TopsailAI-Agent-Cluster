package tui

import (
	"bufio"
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"topsailai_agent_cluster/internal/protocol"
)

// InteractiveAPI is defined as the shared CommandAPI alias in commands.go.

// Interactive output line budget. The REPL renders one bounded snapshot when a
// navigation command enters session scope, and that snapshot is the first thing
// an operator reads, so its default is larger than the standalone default: a
// session tail is usually read to see what just happened, not to sample it.
//
// The bounds exist because the budget is a terminal budget, not a provider
// limit. A startup value outside the range is rejected by the CLI instead of
// being clamped, so an operator who asked for more lines than the REPL will
// render never believes the terminal showed everything.
const (
	// DefaultInteractiveMaxLines is the trailing line count used when the
	// operator supplies no startup budget.
	DefaultInteractiveMaxLines = 300
	// MinInteractiveMaxLines and MaxInteractiveMaxLines bound the startup budget.
	MinInteractiveMaxLines = 100
	MaxInteractiveMaxLines = 1000
)

// NormalizeInteractiveMaxLines resolves the REPL line budget from an optional
// startup value. An unset or non-positive value selects the default, and an
// out-of-range value is clamped into the supported window. The CLI rejects an
// out-of-range startup value before this runs, so the clamp is the safety net
// for a caller that bypasses the CLI rather than the operator-facing rule.
func NormalizeInteractiveMaxLines(value int) int {
	if value <= 0 {
		return DefaultInteractiveMaxLines
	}
	if value < MinInteractiveMaxLines {
		return MinInteractiveMaxLines
	}
	if value > MaxInteractiveMaxLines {
		return MaxInteractiveMaxLines
	}
	return value
}

// InteractiveOptions controls bounded REPL behavior.
type InteractiveOptions struct {
	ReadLine      InteractiveLineReader
	MaxBytes      int
	MaxLines      int
	WaitTimeoutMS int64
	LineLimit     int
	Color         ColorPolicy
	Interrupt     <-chan os.Signal
	CloseInput    bool
	// WatchReader is the tick-capable reader used by the auto-refresh loop. It is
	// a separate seam because ReadLine is a function value and cannot be type
	// asserted, and because a reader without it must refuse watch explicitly.
	WatchReader WatchLineReader
	// EchoReader is the reader seam that appends a guided answer's echo to the
	// answer row. It is a separate seam for the same reason as WatchReader, and
	// because a reader without it must still report the echo on its own line
	// instead of dropping it.
	EchoReader EchoReader
	// ProgressWriter receives progress lines for long-running commands. It is a
	// separate seam because the REPL diagnostics writer sanitizes untrusted text
	// and therefore cannot report a progress boundary itself. A nil writer keeps
	// the REPL silent, so a caller that supplies none loses nothing.
	ProgressWriter io.Writer
	// Ticks injects the auto-refresh tick source; nil selects the real ticker.
	Ticks WatchTicker
	// TriggerRunner executes the watch --trigger script. It is a separate seam
	// because the REPL must never spawn a process directly: a test needs to
	// observe the invocation and its environment without running a real script,
	// and the production runner is the only place that owns process lifetime.
	TriggerRunner TriggerRunner
	// ShellHistory returns the recorded REPL commands, oldest first. It is a
	// function rather than the store so the REPL never depends on a file and a
	// test can supply a fixed list. A nil seam disables the bare-prefix menu and
	// keeps the usage error, so a caller that supplies none loses nothing.
	ShellHistory      func() []string
	watcherExit       func(bool)
	watcherBeforeDone func()
}

type reportLoad struct {
	endpoints []protocol.Endpoint
	reports   map[string]protocol.InventoryReport
	errors    map[string]error
	// skippedOffline holds the endpoints the loader deliberately did not query
	// because they are not online. The identifiers are needed, not only a count,
	// because the renderer must drop their rows: ListRows builds a placeholder for
	// every endpoint it is given, so a skipped endpoint would otherwise reappear as
	// a row that was never observed. The count is what the summary line prints, so
	// the identifiers never become per-endpoint noise.
	skippedOffline map[string]bool
	// degraded holds the endpoints the loader refused to query because they are
	// degraded. They are recorded apart from skippedOffline because the two
	// decisions differ in what the operator sees: a skipped endpoint is dropped
	// from the table and counted once, while a degraded endpoint keeps its row
	// with no observation and is never counted. The set exists so an explicit
	// filter can answer "degraded" instead of the misleading "not found".
	degraded map[string]bool
}

type interactiveState struct {
	interactiveSelection
	Scope     ScopeState
	commandID string
	// watch is the armed auto-refresh intent; it is consumed by the next prompt.
	watch *watchRequest
	// follow is the armed output-follow intent; it is consumed by the next
	// prompt, so a keypress that stops the stream cannot re-arm it.
	follow *followRequest
	// events is the armed provider-event intent; it is consumed by the next
	// prompt, so a keypress that stops the stream cannot re-arm it. It is
	// separate from follow because the two streams carry different data: follow
	// reads a persisted output file, while events reads a live push channel that
	// cannot be replayed.
	events *eventsRequest
	// history is the row-number namespace produced by the most recent history
	// render. It is nil until history renders, and rendering a list clears it, so
	// a number always means the row of the table the operator last saw.
	history *historyNamespace
	// modelCatalog is the profile-number namespace produced by the most recent
	// model catalog render. It is separate from history because a profile number
	// selects a model configuration while a history row number selects a session.
	modelCatalog *modelCatalogNamespace
	// projectCatalog is the project-number namespace produced by the most recent
	// project catalog render. It is separate from the other two because a project
	// number selects a registry entry, and a registry entry is not a session.
	projectCatalog *projectCatalogNamespace
	// modelRegistry is the environment-model-number namespace produced by the most
	// recent endpoint registry render. It is separate from modelCatalog because the
	// two tables describe different subjects: a catalog row is a profile one session
	// can select, while a registry row is a model this machine offers to launches.
	// Sharing one namespace would let a number silently change meaning depending on
	// which table was rendered last.
	modelRegistry *modelRegistryNamespace
}

type interruptController struct {
	mu                 sync.Mutex
	cancel             context.CancelFunc
	promptInterrupted  bool
	commandInterrupted bool
	input              io.Closer
	promptDone         chan struct{}
	promptOnce         sync.Once
}

func (c *interruptController) setCancel(cancel context.CancelFunc) {
	c.mu.Lock()
	c.cancel = cancel
	c.mu.Unlock()
}

func (c *interruptController) clearCancel() {
	c.mu.Lock()
	c.cancel = nil
	c.mu.Unlock()
}

func (c *interruptController) interrupt() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.commandInterrupted = true
		c.cancel()
		return
	}
	c.promptInterrupted = true
	c.promptOnce.Do(func() { close(c.promptDone) })
	if c.input != nil {
		_ = c.input.Close()
	}
}

func (c *interruptController) takeCommandInterrupted() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	interrupted := c.commandInterrupted
	c.commandInterrupted = false
	return interrupted
}

func (c *interruptController) promptWasInterrupted() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.promptInterrupted
}

type lineReadResult struct {
	line     string
	overflow bool
	err      error
}

func startInputReader(input io.Reader, limit int) (<-chan lineReadResult, *sync.WaitGroup, func()) {
	reader := bufio.NewReaderSize(input, 4096)
	results := make(chan lineReadResult, 1)
	stop := make(chan struct{})
	var stopOnce sync.Once
	var done sync.WaitGroup
	done.Add(1)
	go func() {
		defer done.Done()
		defer close(results)
		for {
			line, overflow, err := readLine(reader, limit)
			result := lineReadResult{line: line, overflow: overflow, err: err}
			select {
			case results <- result:
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return results, &done, func() { stopOnce.Do(func() { close(stop) }) }
}

// RunInteractive executes the stream-driven operator REPL.
func RunInteractive(parent context.Context, api InteractiveAPI, input io.Reader, output, errors io.Writer, options InteractiveOptions) error {
	if api == nil {
		return fmt.Errorf("interactive API is unavailable")
	}
	if input == nil || output == nil || errors == nil {
		return fmt.Errorf("interactive streams are unavailable")
	}
	// The REPL budget is resolved once here, so every automatic snapshot and
	// every bare logs read inherits the same value instead of each path keeping
	// its own literal.
	options.MaxLines = NormalizeInteractiveMaxLines(options.MaxLines)
	if options.MaxBytes <= 0 {
		options.MaxBytes = 64 << 10
	}
	if options.LineLimit <= 0 {
		options.LineLimit = 8192
	}
	controller := &interruptController{promptDone: make(chan struct{})}
	if options.CloseInput {
		if closer, ok := input.(io.Closer); ok {
			controller.input = closer
		}
	}
	if err := parent.Err(); err != nil {
		return err
	}
	stopWatcher := make(chan struct{})
	var watcher sync.WaitGroup
	watcherDone := make(chan struct{})
	if options.Interrupt != nil {
		watcher.Add(1)
		go func() {
			defer close(watcherDone)
			defer watcher.Done()
			select {
			case <-options.Interrupt:
				controller.interrupt()
			case <-stopWatcher:
			}
			if options.watcherBeforeDone != nil {
				options.watcherBeforeDone()
			}
		}()
	}
	defer func() {
		close(stopWatcher)
		watcher.Wait()
		if options.watcherExit != nil {
			joined := false
			select {
			case <-watcherDone:
				joined = true
			default:
			}
			options.watcherExit(joined)
		}
	}()
	out := newSafeWriter(output)
	errOut := newSafeWriter(errors)
	var lineResults <-chan lineReadResult
	var inputReaderDone *sync.WaitGroup
	stopInputReader := func() {}
	if options.ReadLine == nil {
		lineResults, inputReaderDone, stopInputReader = startInputReader(input, options.LineLimit)
	}
	waitForInputReader := input != os.Stdin
	defer func() {
		stopInputReader()
		if options.CloseInput && controller.input != nil {
			_ = controller.input.Close()
		}
		if waitForInputReader && inputReaderDone != nil {
			inputReaderDone.Wait()
		}
	}()
	state := interactiveState{}
	// The workspace inventory is rendered once before the first prompt.
	if err := runStartupList(parent, api, &state, controller, output, errOut, options.Color); err != nil {
		return err
	}
	if err := parent.Err(); err != nil {
		return err
	}
	// Dotted completion is opt-in. A REPL that supplies no completion source
	// performs no capability query for completion, so the existing contract that
	// a capability query happens only when a command needs one is preserved. The
	// editor receives the cache's read method, so completion stays a pure lookup
	// and never performs network I/O inside the keystroke handler.
	var actions *CtlActionCache
	if setter, ok := options.WatchReader.(interface{ SetActionSource(func() []string) }); ok {
		actions = NewCtlActionCache()
		setter.SetActionSource(actions.Cached)
	}
	consecutivePromptFailures := 0
	for {
		if err := parent.Err(); err != nil {
			return err
		}
		if controller.promptWasInterrupted() {
			return ErrInteractiveInterrupt
		}
		if actions != nil {
			actions.Actions(parent, api, state.Scope.EndpointID)
		}
		if err := writePrompt(output, state, options.Color); err != nil {
			return err
		}
		var line string
		var overflow bool
		var err error
		// watch is declared outside the reader branch because the recovery read
		// below needs the stream that just ended, and that stream only exists when
		// a watch-capable reader is configured.
		var watch WatchSession
		if options.ReadLine != nil {
			var prompt strings.Builder
			if promptErr := writePrompt(&prompt, state, options.Color); promptErr != nil {
				return promptErr
			}
			readCtx, cancelRead := context.WithCancel(parent)
			stopPrompt := context.AfterFunc(promptContext(controller.promptDone), cancelRead)
			// An armed auto-refresh loop starts before the read, because a blocking
			// read cannot be interrupted from outside. The reader stops it on the
			// first keypress, so the loop never outlives the prompt it serves.
			watch = startWatch(readCtx, api, &state, output, options)
			// An armed follow stream takes precedence over an armed auto-refresh
			// loop, because the operator asked for one specific session's output
			// and a moving table would compete for the same terminal rows. The
			// superseded loop is stopped here, so its goroutine never outlives the
			// prompt that armed it.
			if follow := startFollow(readCtx, api, &state, options); follow != nil {
				if watch != nil {
					watch.Stop()
				}
				watch = follow
			}
			// An armed events stream takes precedence over an armed follow stream,
			// because both write to the same terminal rows and only one can own
			// them. One command arms one intent, so this ordering only decides the
			// case where a stale intent survived; the superseded stream is stopped
			// here so its goroutine never outlives the prompt that armed it.
			if events := startEvents(readCtx, api, &state, options); events != nil {
				if watch != nil {
					watch.Stop()
				}
				watch = events
			}
			if watch != nil && options.WatchReader != nil {
				line, overflow, err = options.WatchReader.ReadLineWithWatch(readCtx, prompt.String(), true, options.LineLimit, watch)
			} else {
				line, overflow, err = options.ReadLine(readCtx, prompt.String(), true, options.LineLimit)
			}
			if watch != nil {
				watch.Stop()
			}
			stopPrompt()
			cancelRead()
			if controller.promptWasInterrupted() {
				return ErrInteractiveInterrupt
			}
		} else {
			select {
			case <-parent.Done():
				return parent.Err()
			case result, ok := <-lineResults:
				if !ok {
					return nil
				}
				line, overflow, err = result.line, result.overflow, result.err
			case <-controller.promptDone:
				return ErrInteractiveInterrupt
			}
		}
		if overflow {
			if writeErr := writeInteractiveError(errOut, options.Color, "", fmt.Errorf("input line exceeds the maximum length")); writeErr != nil {
				return writeErr
			}
			if err == io.EOF {
				return nil
			}
			continue
		}
		if err != nil && err != io.EOF {
			return err
		}
		if parentErr := parent.Err(); parentErr != nil {
			return parentErr
		}
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		// A follow stream that showed the operator nothing, or broke after
		// showing only part of the tail, is recovered with one bounded snapshot.
		// It runs after the read context is released, so it uses the parent
		// context: the snapshot is a new bounded read, not part of the prompt that
		// just ended. An interrupted prompt returned above, so a deliberate Ctrl+C
		// never triggers a recovery read. The line is passed because an empty line
		// is an accidental extra keypress, while a real command means the operator
		// deliberately moved on and does not want the tail back.
		if recoverErr := recoverFollowOutput(parent, api, watch, output, options, line != ""); recoverErr != nil {
			return recoverErr
		}
		if line == "" {
			if err == io.EOF {
				return nil
			}
			continue
		}
		var promptFailure error
		var promptRecoverable bool
		commandCtx, cancel := context.WithCancel(parent)
		if options.ReadLine != nil {
			commandCtx = context.WithValue(commandCtx, promptReaderKey{}, promptReaderConfig{read: options.ReadLine, echo: options.EchoReader, limit: options.LineLimit, color: options.Color, echoOut: output, failure: &promptFailure, recoverable: &promptRecoverable})
		}
		controller.setCancel(cancel)
		exit, execErr := executeInteractiveLine(commandCtx, api, &state, line, lineResults, out, output, errOut, options)
		controller.clearCancel()
		cancel()
		if parentErr := parent.Err(); options.ReadLine != nil && parentErr != nil {
			return parentErr
		}
		if options.ReadLine != nil && controller.takeCommandInterrupted() {
			if _, writeErr := fmt.Fprintln(errOut, "interrupted"); writeErr != nil {
				return writeErr
			}
			continue
		}
		if promptFailure != nil {
			if stderrors.Is(promptFailure, ErrInteractiveInterrupt) {
				execErr = promptFailure
			} else if promptFailure == io.EOF {
				return nil
			} else if promptRecoverable {
				// A failed human answer cancels only the current operation; the REPL
				// stays alive so the operator can retry. Repeated failures mean the
				// input source is unusable, so the third one terminates the session.
				consecutivePromptFailures++
				if consecutivePromptFailures >= maxConsecutivePromptFailures {
					return promptFailure
				}
				if writeErr := writeInteractiveError(errOut, options.Color, diagnosticCommandName(line, state.Scope.Kind), promptFailure); writeErr != nil {
					return writeErr
				}
				continue
			} else {
				// Wizard prompts are not recoverable: an unusable answer stream must
				// abort the command instead of silently continuing.
				return promptFailure
			}
		}
		consecutivePromptFailures = 0
		if stderrors.Is(execErr, ErrInteractiveInterrupt) {
			if _, writeErr := fmt.Fprintln(errOut, "interrupted"); writeErr != nil {
				return writeErr
			}
			continue
		}
		if fatal := unwrapStartTermination(execErr); fatal != nil {
			return fatal
		}
		if parentErr := parent.Err(); parentErr != nil {
			return parentErr
		}
		if controller.takeCommandInterrupted() {
			if _, writeErr := fmt.Fprintln(errOut, "interrupted"); writeErr != nil {
				return writeErr
			}
			continue
		}
		if isStartPromptEOF(execErr) {
			return nil
		}
		if execErr != nil {
			commandName := diagnosticCommandName(line, state.Scope.Kind)
			if writeErr := writeInteractiveError(errOut, options.Color, commandName, execErr); writeErr != nil {
				return writeErr
			}
		}
		if exit || err == io.EOF {
			return nil
		}
	}
}

// ErrInteractiveInterrupt marks an interrupt received while reading the prompt.
var ErrInteractiveInterrupt = fmt.Errorf("interactive interrupted")

// maxConsecutivePromptFailures bounds tolerated prompt read failures before the REPL exits.
const maxConsecutivePromptFailures = 3

func executeInteractiveLine(ctx context.Context, api InteractiveAPI, state *interactiveState, line string, lineResults <-chan lineReadResult, out, trustedOut, errOut io.Writer, options InteractiveOptions) (bool, error) {
	// The allowlisted-command prefix is recognised before the command word is
	// split. commandAllowed returns true for an unknown name, so a later position
	// would let "!git status" reach the dispatcher as a command named "!git" and
	// report an unknown command instead of running the command.
	if isShellLine(line) {
		return false, runShellCommand(ctx, api, state, line, lineResults, trustedOut, options)
	}
	rawName, rest := commandToken(line)
	// The dotted control spelling is resolved before alias and scope resolution,
	// because it carries its action inside the command word. It is a form of the
	// ctl command, so it inherits ctl's session-only scope rule and confirmation
	// gate instead of becoming a second command with its own semantics.
	ctlCall := ctlInvocation{rest: rest, spelling: rawName}
	if action, dotted := ctlDottedAction(rawName); dotted {
		ctlCall = ctlInvocation{dotted: true, action: action, rest: rest, spelling: "ctl"}
		rawName = "ctl"
	}
	// The logf shorthand is resolved before alias and scope resolution for the
	// same reason: it carries the follow flag inside the command word. Rewriting
	// the tail into "-f <tail>" keeps logs' single parser authoritative, so the
	// shorthand cannot drift into a second grammar or silently degrade into a
	// snapshot.
	if rawName == logsFollowAlias {
		rawName, rest = "logs", logsFollowRest(rest)
	}
	// The lf shorthand is resolved here for the same reason: it carries the full
	// flag inside the command word. Rewriting the tail into "--full <tail>" keeps
	// list's single parser authoritative, so the shorthand cannot drift into a
	// second grammar or silently degrade into the ordinary truncated table.
	if rawName == listFullAlias {
		rawName, rest = "list", listFullRest(rest)
	}
	// The lb shorthand is resolved here for the same reason: it carries the brief
	// flag inside the command word. Rewriting the tail into "--brief <tail>" keeps
	// list's single parser authoritative, so the shorthand cannot drift into a
	// second grammar or silently degrade into the ordinary wide table.
	if rawName == listBriefAlias {
		rawName, rest = "list", listBriefRest(rest)
	}
	// The send prefix is resolved before tokenisation: splitCommand splits on the
	// first literal space, so ">hello world" would otherwise yield the token
	// ">hello". The prefix is disjoint from every command word, so this branch can
	// never reinterpret a command or a typo as a message.
	if strings.HasPrefix(line, sendPrefix) {
		rawName, rest = sendPrefix, strings.TrimPrefix(line, sendPrefix)
	} else if candidate, token, surplus := numericInput(line); candidate && state.Scope.Kind != ScopeSession {
		// The numeric shorthand is a navigation form, so it exists only where a
		// row table can be navigated. Session scope has no such table, and a
		// number typed there is message text like any other unrecognized line:
		// rewriting it into "cd <number>" would answer the operator's message
		// with a navigation error instead of offering to send it.
		if surplus {
			return false, fmt.Errorf("usage: cd [target]")
		}
		rawName, rest = "cd", token
	}
	name := canonicalCommandName(rawName)
	// Scope availability is enforced once, before any command-specific parsing.
	if err := requireCommandScope(rawName, state.Scope.Kind); err != nil {
		return false, err
	}
	// "quit" outside workspace scope navigates back to workspace scope instead of
	// leaving the REPL, and "q" is only an alias of "quit", so both spellings share
	// this one rule rather than carrying separate behaviour. It reuses the bare-cd
	// path, so the pinned session selection is cleared and the workspace table is
	// re-rendered exactly like "cd". A surplus argument stays a usage error, so
	// "quit foo" can never be read as a navigation target. "exit" is a separate
	// canonical command and is not affected, so it always leaves the process.
	if quitReturnsToWorkspace(name, state.Scope.Kind) {
		if strings.TrimSpace(rest) != "" {
			return false, fmt.Errorf("usage: %s", name)
		}
		return false, interactiveCD(ctx, api, state, "", lineResults, out, trustedOut, options.Color, options)
	}
	switch name {
	case "help":
		return false, printHelp(out, strings.TrimSpace(rest), state.Scope.Kind)
	case "quit":
		if strings.TrimSpace(rest) != "" {
			return false, fmt.Errorf("usage: %s", name)
		}
		return true, nil
	case "exit":
		// "exit" always leaves the process from every scope, so it never navigates
		// and never inherits the scope-aware "quit" behaviour.
		if strings.TrimSpace(rest) != "" {
			return false, fmt.Errorf("usage: %s", name)
		}
		return true, nil
	case "list":
		arguments, err := parseListArguments(rest)
		if err != nil {
			return false, err
		}
		return false, interactiveList(ctx, api, state, arguments, trustedOut, errOut, options.Color)
	case "endpoints":
		// The endpoint table is trusted application styling over sanitized cells,
		// so it renders through the trusted writer like list and refresh.
		return false, interactiveEndpoints(ctx, api, rest, trustedOut, options.Color)
	case "project":
		return false, interactiveProject(ctx, api, state, rest, lineResults, trustedOut, trustedOut, errOut, options)
	case "history":
		// The history table is trusted application styling over sanitized cells,
		// so it renders through the trusted writer like list and endpoints.
		return false, interactiveHistory(ctx, api, state, rest, lineResults, trustedOut, trustedOut, errOut, options.Color)
	case "model":
		// The model catalog table is trusted application styling over sanitized
		// cells, so it renders through the trusted writer like list and history.
		return false, interactiveModel(ctx, api, state, rest, lineResults, out, trustedOut, errOut, options)
	case "profile":
		// The launch-profile table is trusted application styling over sanitized
		// cells, so it renders through the trusted writer like list and model.
		return false, interactiveLaunchProfile(ctx, api, state, rest, lineResults, trustedOut, trustedOut, errOut, options)
	case "personalization":
		// The personalization table is trusted application styling over sanitized
		// cells, and the file bodies are sanitized by the renderer, so it renders
		// through the trusted writer like profile and model.
		return false, interactivePersonalization(ctx, api, state, rest, lineResults, trustedOut, errOut, options)
	case "messages":
		// The conversation renderer applies trusted styling to its own headers
		// and sanitizes every provider body itself, so it renders through the
		// trusted writer. The untrusted writer would strip the styling it emits,
		// which is exactly the failure that made the prompt lose its colour.
		return false, interactiveMessages(ctx, api, state, rest, trustedOut, errOut, options.Color)
	case "cd":
		return false, interactiveCD(ctx, api, state, rest, lineResults, out, trustedOut, options.Color, options)
	case "show":
		if err := rejectInteractiveOption("show", rest); err != nil {
			return false, err
		}
		return false, interactiveShow(ctx, api, state, strings.TrimSpace(rest), lineResults, out, trustedOut, errOut, options)
	case "info":
		if err := rejectInteractiveOption("info", rest); err != nil {
			return false, err
		}
		return false, interactiveInfo(ctx, api, state, rest, out)
	case "logs":
		return false, interactiveLogs(ctx, api, state, strings.TrimSpace(rest), options.MaxBytes, options.MaxLines, trustedOut, options.Color)
	case "events":
		return false, interactiveEvents(ctx, api, state, strings.TrimSpace(rest), options.MaxBytes, trustedOut, options.Color)
	case "status":
		return false, interactiveStatus(ctx, api, state, strings.TrimSpace(rest), out)
	case "refresh":
		return false, interactiveRefreshCommand(ctx, api, state, rest, trustedOut, errOut, options.Color)
	case "watch":
		return false, interactiveWatch(api, state, rest, trustedOut, options)
	case "start":
		if query, ok := api.(LaunchQuerier); ok && !strings.Contains(rest, "--") {
			recorder := &startOutputRecorder{}
			startOut := newRecordingWriter(out, recorder)
			startTrustedOut := newRecordingWriter(trustedOut, recorder)
			err := projectLaunch(ctx, api, query, state, rest, lineResults, startOut, startTrustedOut, options)
			if stderrors.Is(err, errLaunchQuit) {
				return true, startOutputError(nil, recorder, startOut)
			}
			if stderrors.Is(err, errLaunchRefresh) {
				if _, writeErr := fmt.Fprintln(startOut, "start cancelled"); writeErr != nil {
					return false, startOutputError(writeErr, recorder, startOut)
				}
				return false, startOutputError(interactiveRefresh(ctx, api, state, trustedOut, errOut, options.Color), recorder, startOut)
			}
			return false, startOutputError(err, recorder, startOut)
		}
		draft, err := parseInteractiveStartDraft(rest)
		if err != nil {
			return false, err
		}
		recorder := &startOutputRecorder{}
		startOut := newRecordingWriter(out, recorder)
		startTrustedOut := newRecordingWriter(trustedOut, recorder)
		startErrOut := newRecordingWriter(errOut, recorder)
		outcome, request, promptErr := runStartPrompt(ctx, *state, draft, lineResults, startOut, startTrustedOut, startErrOut, options.Color)
		if promptErr != nil {
			return false, startOutputError(promptErr, recorder, startOut, startTrustedOut, startErrOut)
		}
		var commandErr error
		switch outcome {
		case startPromptQuit:
			return true, startOutputError(nil, recorder, startOut, startTrustedOut, startErrOut)
		case startPromptRefresh:
			if _, writeErr := fmt.Fprintln(startOut, "start cancelled"); writeErr != nil {
				commandErr = writeErr
				break
			}
			commandErr = interactiveRefresh(ctx, api, state, startTrustedOut, startErrOut, options.Color)
		case startPromptCancel:
			commandErr = nil
		default:
			if err := ctx.Err(); err != nil {
				return false, err
			}
			commandErr = interactiveStart(ctx, api, state, request, startOut, startTrustedOut, options)
		}
		return false, startOutputError(commandErr, recorder, startOut, startTrustedOut, startErrOut)
	case "resume":
		// Resume authorizes on the provider session being absent, so it is
		// dispatched from the history namespace rather than the live one.
		return false, interactiveResume(ctx, api, state, rest, lineResults, out, trustedOut, options)
	case "stop":
		return false, interactiveStop(ctx, api, state, rest, lineResults, out, trustedOut, options)
	case "clean":
		return false, interactiveClean(ctx, api, state, rest, lineResults, out, trustedOut, options)
	case "btw":
		return false, interactiveSessionPayload(ctx, api, state, protocol.OperationContextInject, name, rest, lineResults, out, trustedOut, options)
	case "interrupt":
		return false, interactiveSessionPayload(ctx, api, state, protocol.OperationExecutionInterrupt, name, rest, lineResults, out, trustedOut, options)
	case "drive":
		return false, interactiveDrive(ctx, api, state, rest, lineResults, out, trustedOut, options)
	case "send":
		return false, interactiveSend(ctx, api, state, rest, lineResults, out, trustedOut, options)
	case "ctl":
		return false, interactiveCtl(ctx, api, state, ctlCall, lineResults, out, trustedOut, options)
	default:
		return false, offerSendForUnknownInput(ctx, api, state, line, name, lineResults, out, trustedOut, options)
	}
}

// numericInput classifies only a whole-line ASCII decimal first token.
func numericInput(line string) (candidate bool, token string, surplus bool) {
	fields := strings.Fields(line)
	if len(fields) == 0 || !isASCIIDecimal(fields[0]) {
		return false, "", false
	}
	return true, fields[0], len(fields) > 1
}

// diagnosticCommandName keeps numeric shorthand errors on the cd help path and
// reports the dotted control spelling under the ctl help, so a rejected dotted
// line points at the command that actually owns the syntax. The numeric shorthand
// exists only outside session scope, so a bare number typed there is reported
// under its own literal word instead of pointing at a navigation command the
// scope does not offer.
func diagnosticCommandName(line string, kind ScopeKind) string {
	if candidate, _, _ := numericInput(line); candidate && kind != ScopeSession {
		return "cd"
	}
	name, _ := commandToken(line)
	if _, dotted := ctlDottedAction(name); dotted {
		return "ctl"
	}
	return name
}

// commandToken splits a REPL line and strips the optional leading command
// prefix from the command word only. The prefix is a form, not an alias: it is
// removed before alias and scope resolution, and never from the argument text,
// so a payload such as "send /help" keeps its literal slash.
func commandToken(line string) (string, string) {
	name, rest := splitCommand(line)
	return trimCommandPrefix(name), rest
}

// trimCommandPrefix removes one leading slash from a non-empty command word.
// A bare "/" is left intact so it stays an unknown command instead of silently
// becoming an empty line.
func trimCommandPrefix(name string) string {
	if len(name) > 1 && strings.HasPrefix(name, "/") {
		return name[1:]
	}
	return name
}

func splitCommand(line string) (string, string) {
	parts := strings.SplitN(strings.TrimSpace(line), " ", 2)
	name := parts[0]
	if len(parts) == 1 {
		return name, ""
	}
	return name, parts[1]
}

func readLine(reader *bufio.Reader, limit int) (string, bool, error) {
	var line strings.Builder
	for {
		fragment, err := reader.ReadSlice('\n')
		if line.Len()+len(fragment) > limit {
			for err == bufio.ErrBufferFull {
				fragment, err = reader.ReadSlice('\n')
				if strings.HasSuffix(string(fragment), "\n") {
					break
				}
			}
			return "", true, err
		}
		line.Write(fragment)
		if err == nil || err == io.EOF {
			return strings.TrimSuffix(line.String(), "\n"), false, err
		}
		if err != bufio.ErrBufferFull {
			return "", false, err
		}
	}
}

func writePrompt(out io.Writer, state interactiveState, policy ColorPolicy) error {
	return RenderPrompt(out, state.Scope, state.Invalidated, policy)
}

func printHelp(out io.Writer, target string, kind ScopeKind) error {
	return PrintScopedCommandHelp(out, target, kind)
}

// nonSyntaxError marks a failure that is not an argument-syntax problem, so the
// diagnostic omits the usage line instead of telling the operator to fix syntax.
// The optional next hint replaces the generic syntax advice.
type nonSyntaxError struct {
	message string
	next    string
}

// Error implements error.
func (e nonSyntaxError) Error() string { return e.message }

// writeInteractiveError renders one actionable three-line diagnostic. The
// colour policy is a parameter rather than ambient state, because the writer it
// receives is a sanitizing boundary that strips styling: the error line is
// written through trustedTarget so the red survives, and that bypass makes this
// function responsible for sanitizing the cause itself.
func writeInteractiveError(out io.Writer, color ColorPolicy, command string, err error) error {
	canonical := canonicalCommandName(command)
	cause := err.Error()
	usage := ""
	if strings.HasPrefix(cause, "usage: ") {
		usage = strings.TrimPrefix(cause, "usage: ")
		cause = "invalid arguments"
	}
	if usage == "" {
		if entry, ok := commandHelpCatalog[canonical]; ok {
			usage = entry.syntax
		} else {
			usage = "help"
		}
	}
	next := "Run help " + canonical + " for valid syntax."
	if _, known := commandHelpCatalog[canonical]; !known {
		next = "Run help or help all to see valid commands."
	}
	if marker := "use status "; strings.Contains(cause, marker) {
		statusPart := strings.SplitN(strings.SplitN(cause, marker, 2)[1], ";", 2)[0]
		commandID := strings.Fields(statusPart)[0]
		next = "Run status " + commandID + " to query the existing command."
	}
	if strings.HasPrefix(cause, "input line exceeds") {
		usage = "interactive command"
		next = "Shorten the input line and retry."
	}
	// A non-syntax failure keeps the cause and the remedy but drops the usage
	// line, because the operator's command shape was already valid.
	var notSyntax nonSyntaxError
	if stderrors.As(err, &notSyntax) {
		usage = ""
		if notSyntax.next != "" {
			next = notSyntax.next
		} else {
			next = "Run endpoints to list valid endpoint identifiers."
		}
	}
	// The error line is the only styled line: usage and next are guidance, not
	// failures, so colouring them would make a remedy look like a second error.
	// The cause is sanitized here because trustedTarget bypasses the sanitizing
	// writer that would otherwise remove an escape sequence from provider text.
	// sanitizeTerminal is used rather than sanitizeInlineText so a multi-line
	// cause keeps the line breaks it already had; only escapes are removed.
	errorLine := "error: " + sanitizeTerminal([]byte(cause))
	if _, writeErr := fmt.Fprintln(trustedTarget(out), styledString(ansiRed, errorLine, color)); writeErr != nil {
		return writeErr
	}
	if usage != "" {
		if _, writeErr := fmt.Fprintln(out, "usage:", usage); writeErr != nil {
			return writeErr
		}
	}
	_, writeErr := fmt.Fprintln(out, "next:", next)
	return writeErr
}

func commandContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, 10*time.Second)
}

func loadReports(ctx context.Context, api InteractiveAPI, endpointFilter string) (reportLoad, error) {
	endpoints, err := api.ListEndpoints(ctx)
	if err != nil {
		return reportLoad{}, err
	}
	loaded := reportLoad{endpoints: endpoints, reports: make(map[string]protocol.InventoryReport), errors: make(map[string]error)}
	for _, endpoint := range endpoints {
		if endpointFilter != "" && endpoint.EndpointID != endpointFilter {
			continue
		}
		report, fetchErr := api.GetInventory(ctx, endpoint.EndpointID)
		if fetchErr != nil {
			loaded.errors[endpoint.EndpointID] = fetchErr
			continue
		}
		loaded.reports[endpoint.EndpointID] = report
	}
	return loaded, nil
}

// endpointOnline reports whether an endpoint is currently reporting. An empty
// connection state is treated as online, because that is what an endpoint record
// carries before its first heartbeat is classified, and treating it as offline
// would hide a healthy endpoint that simply has not been classified yet.
func endpointOnline(endpoint protocol.Endpoint) bool {
	return endpoint.ConnectionState == "" || endpoint.ConnectionState == "online"
}

// degradedRefusal returns the refusal for a named endpoint the loader skipped
// because it is degraded, or nil when the endpoint was not skipped for that
// reason. It exists because a refused request leaves no report and no error, so
// without it a caller would describe a degraded endpoint as absent.
func degradedRefusal(loaded reportLoad, endpointID string) error {
	if !loaded.degraded[endpointID] {
		return nil
	}
	endpoint, ok := endpointByID(loaded, endpointID)
	if !ok {
		return nil
	}
	return requireQueryableEndpoint(endpoint)
}

// endpointDegraded reports whether an endpoint was offline past the expiry
// window and is now waiting for its record to be deleted. A degraded endpoint is
// never queried: its inventory is already gone, so every request can only fail,
// and the failure would describe the endpoint's own state rather than a defect.
func endpointDegraded(endpoint protocol.Endpoint) bool {
	return endpoint.ConnectionState == "degraded"
}

// selectableEndpoints returns the endpoints an interactive selection may offer.
//
// A selection list is a client-side rendering of the endpoint records, so reading
// every record is allowed; offering a row the operator cannot use is not. Only an
// online endpoint is offered, because every command that follows a selection sends
// a frame to the machine, and a disconnected machine can only fail.
//
// The order is preserved, because the numbered list and the answer that selects a
// row are computed from this same slice: reordering here would silently change
// which endpoint a number means.
//
// An explicitly named endpoint is not filtered by this function. The operator may
// name a machine that is not offered, and the caller must then report its real
// state instead of describing it as absent.
func selectableEndpoints(endpoints []protocol.Endpoint) []protocol.Endpoint {
	selectable := make([]protocol.Endpoint, 0, len(endpoints))
	for _, endpoint := range endpoints {
		if endpointOnline(endpoint) {
			selectable = append(selectable, endpoint)
		}
	}
	return selectable
}

// refuseDegradedEndpoint rejects only a degraded endpoint, leaving an offline one
// enterable.
//
// Navigation sends no frame to the machine, so entering an offline endpoint is
// allowed: its retained inventory is still readable and is often exactly what the
// operator wants to inspect. A degraded endpoint is different, because its
// inventory has already been deleted, so every command inside the scope would be
// refused and the scope itself would be a dead end.
//
// The message is the shared degraded refusal, so the deletion date is reported
// here exactly as it is by refresh, show and start.
func refuseDegradedEndpoint(endpoint protocol.Endpoint) error {
	if !endpointDegraded(endpoint) {
		return nil
	}
	return requireQueryableEndpoint(endpoint)
}

// loadListReports loads the inventory a list render needs. It differs from
// loadReports in one decision: an endpoint that is not online is not queried at
// all, because the request can only fail and the failure describes the endpoint's
// own state rather than a defect. Skipping the request is what removes both the
// placeholder row and the "endpoint unavailable" diagnostic, and neither can be
// removed by filtering after the fetch.
//
// The skip is not silent. The count is carried on the load so the renderer can
// state it once, because hiding an endpoint that may still hold sessions must
// never look like proof that it holds none.
//
// An explicit filter wins over the skip: the operator named that endpoint, so
// answering with an empty table would describe the endpoint as absent instead of
// offline. all includes every endpoint, which is what --all requests.
//
// loadReports keeps its own behaviour because a target resolver must still read a
// disconnected endpoint's retained document: resume exists precisely for a
// session whose process is gone.
func loadListReports(ctx context.Context, api InteractiveAPI, endpointFilter string, all bool) (reportLoad, error) {
	endpoints, err := api.ListEndpoints(ctx)
	if err != nil {
		return reportLoad{}, err
	}
	loaded := reportLoad{
		endpoints:      endpoints,
		reports:        make(map[string]protocol.InventoryReport),
		errors:         make(map[string]error),
		skippedOffline: make(map[string]bool),
		degraded:       make(map[string]bool),
	}
	for _, endpoint := range endpoints {
		if endpointFilter != "" && endpoint.EndpointID != endpointFilter {
			continue
		}
		explicit := endpointFilter != "" && endpoint.EndpointID == endpointFilter
		// A degraded Endpoint is never queried, not even when the operator names
		// it or passes --all. Its record still exists, so the row stays visible
		// with no observation; only the request is refused.
		if endpointDegraded(endpoint) {
			loaded.degraded[endpoint.EndpointID] = true
			continue
		}
		if !all && !explicit && !endpointOnline(endpoint) {
			loaded.skippedOffline[endpoint.EndpointID] = true
			continue
		}
		report, fetchErr := api.GetInventory(ctx, endpoint.EndpointID)
		if fetchErr != nil {
			loaded.errors[endpoint.EndpointID] = fetchErr
			continue
		}
		loaded.reports[endpoint.EndpointID] = report
	}
	return loaded, nil
}

// interactiveList renders the session table for one parsed list tail. The parsed
// arguments are passed as one value rather than as three positional booleans, so
// a caller cannot swap clean, full and brief while still compiling.
func interactiveList(parent context.Context, api InteractiveAPI, state *interactiveState, arguments listArguments, out, errors io.Writer, color ColorPolicy) error {
	scoped, err := scopedListFilter(state, arguments.Filter)
	if err != nil {
		return err
	}
	state.Rows = nil
	// A list render restores the live namespace, so a history row number can
	// never survive into a table that no longer shows history rows.
	state.history = nil
	staged := make([]SessionRow, 0)
	ctx, cancel := commandContext(parent)
	defer cancel()
	options := tableOptionsFor(out, color, arguments, func(rows []SessionRow) { staged = append(staged, rows...) })
	// No live enrichment: the message counts are part of the inventory the Server
	// already stored, so this render reads only persisted data. Reading them here
	// would make the cost of looking at a table proportional to how often the
	// operator looks, and would couple the render to every Endpoint's health.
	err = (CommandRunner{API: api, Policy: InteractivePolicy}).ListWithOptions(ctx, out, errors, scoped, false, options)
	if err != nil {
		state.Rows = nil
		return err
	}
	state.setRows(staged)
	return nil
}

// listArguments is the parsed interactive list tail. It is a struct rather than a
// tuple of positional values because clean, all, full, brief, model and endpoint
// are all booleans: a positional signature would let a caller swap two of them
// and still compile, which is a silent layout bug rather than a type error.
type listArguments struct {
	Filter       string
	Clean        bool
	All          bool
	Full         bool
	Brief        bool
	ShowModel    bool
	ShowEndpoint bool
}

// listUsage is the interactive usage line. One constant keeps every rejection
// message identical, so an operator never has to compare two spellings of the
// same grammar.
const listUsage = "usage: list [endpoint] [--clean] [-a|--all] [--full] [--brief] [--model] [--show-endpoint]"

// parseListArguments parses the interactive list tail. --full is the per-command
// request to render without truncation and --brief is the per-command request to
// render only the identifying columns; both are flags rather than separate
// commands so they inherit list's filter argument and scope availability
// unchanged. The two are independent axes, so they combine: a brief table that is
// also untruncated is a coherent request.
//
// -a and --all are one flag in two spellings, so they set the same field and a
// second spelling of either is a usage error. The default omits endpoints that are
// not online, because querying one can only produce a failure that describes the
// endpoint rather than a defect; --all is the request to see them anyway.
//
// A repeated flag is a usage error instead of a harmless duplicate, because the
// operator who typed it twice cannot tell which one took effect.
func parseListArguments(rest string) (listArguments, error) {
	parsed := listArguments{}
	for _, part := range strings.Fields(rest) {
		switch part {
		case "--clean":
			if parsed.Clean {
				return listArguments{}, fmt.Errorf("%s", listUsage)
			}
			parsed.Clean = true
		case "-a", "--all":
			if parsed.All {
				return listArguments{}, fmt.Errorf("%s", listUsage)
			}
			parsed.All = true
		case "--full":
			if parsed.Full {
				return listArguments{}, fmt.Errorf("%s", listUsage)
			}
			parsed.Full = true
		case "--brief":
			if parsed.Brief {
				return listArguments{}, fmt.Errorf("%s", listUsage)
			}
			parsed.Brief = true
		case "--model":
			if parsed.ShowModel {
				return listArguments{}, fmt.Errorf("%s", listUsage)
			}
			parsed.ShowModel = true
		case "--show-endpoint":
			if parsed.ShowEndpoint {
				return listArguments{}, fmt.Errorf("%s", listUsage)
			}
			parsed.ShowEndpoint = true
		default:
			if strings.HasPrefix(part, "-") {
				return listArguments{}, fmt.Errorf("option %q is available only in non-interactive mode; JSON output is available only with the standalone command", part)
			}
			if parsed.Filter != "" {
				return listArguments{}, fmt.Errorf("%s", listUsage)
			}
			parsed.Filter = part
		}
	}
	return parsed, nil
}

func rejectInteractiveOption(command, rest string) error {
	for _, part := range strings.Fields(rest) {
		if strings.HasPrefix(part, "-") {
			return fmt.Errorf("option %q is available only in non-interactive mode; JSON output is available only with the standalone command", part)
		}
	}
	return nil
}

func findSelected(ctx context.Context, api InteractiveAPI, state *interactiveState) (protocol.Endpoint, protocol.InventoryReport, *protocol.Session, error) {
	if err := state.requireUsable(); err != nil {
		return protocol.Endpoint{}, protocol.InventoryReport{}, nil, err
	}
	loaded, err := loadReports(ctx, api, state.EndpointID)
	if err != nil {
		return protocol.Endpoint{}, protocol.InventoryReport{}, nil, err
	}
	return findSelectedIn(loaded, state)
}

// findSelectedIn revalidates the pinned selection against an already loaded
// inventory, so a caller that also renders that load performs one API round trip.
func findSelectedIn(loaded reportLoad, state *interactiveState) (protocol.Endpoint, protocol.InventoryReport, *protocol.Session, error) {
	if err := state.requireUsable(); err != nil {
		return protocol.Endpoint{}, protocol.InventoryReport{}, nil, err
	}
	for _, endpoint := range loaded.endpoints {
		if endpoint.EndpointID != state.EndpointID {
			continue
		}
		if err := validateEndpointOnline(endpoint); err != nil {
			return protocol.Endpoint{}, protocol.InventoryReport{}, nil, err
		}
		report, ok := loaded.reports[endpoint.EndpointID]
		if !ok || !report.ReportComplete {
			return protocol.Endpoint{}, protocol.InventoryReport{}, nil, fmt.Errorf("endpoint %q inventory is unavailable", state.EndpointID)
		}
		for index := range report.Sessions {
			if report.Sessions[index].ClusterSessionID != state.ClusterSessionID {
				continue
			}
			session := &report.Sessions[index]
			if err := validateSessionFreshness(report, *session); err != nil {
				return protocol.Endpoint{}, protocol.InventoryReport{}, nil, err
			}
			if err := validateAdapterFreshness(report, session.AdapterID); err != nil {
				return protocol.Endpoint{}, protocol.InventoryReport{}, nil, err
			}
			if session.ProviderGeneration == "" {
				// A session that is still reported but whose liveness was not
				// verified has no generation, so it cannot be addressed. This is
				// not a generation change: the operator must leave the scope and
				// resume the session, because resume is the only operation that
				// does not need a generation.
				state.invalidate("selected session liveness is unverified")
				return protocol.Endpoint{}, protocol.InventoryReport{}, nil, fmt.Errorf("selected session %s is no longer verified as running, so it cannot be addressed; use cd .. then resume it", sessionIdentityLabel(state.Scope.SessionName, state.Scope.ProviderSessionID, state.ClusterSessionID))
			}
			if session.ProviderGeneration != state.ProviderGeneration {
				state.invalidate("selected session generation changed")
				return protocol.Endpoint{}, protocol.InventoryReport{}, nil, fmt.Errorf("selected session generation changed; use the session again")
			}
			return endpoint, report, session, nil
		}
	}
	// The endpoint no longer reports the pinned session, so the selection can never be
	// resolved again; name the recovery step instead of leaving the operator to guess.
	return protocol.Endpoint{}, protocol.InventoryReport{}, nil, fmt.Errorf("selected session %s was not found; use cd .. to leave the session scope", sessionIdentityLabel(state.Scope.SessionName, state.Scope.ProviderSessionID, state.ClusterSessionID))
}

func validateSessionFreshness(report protocol.InventoryReport, session protocol.Session) error {
	collectionStatus := session.CollectionStatus
	if collectionStatus == "" {
		collectionStatus = report.CollectionStatus
	}
	if session.Stale || session.Unknown || collectionStatus != protocol.CollectionSucceeded {
		return fmt.Errorf("session %s is not fresh: stale=%t unknown=%t collection_status=%s", sessionIdentityLabel(session.ProviderDisplayName, session.ProviderSessionID, session.ClusterSessionID), session.Stale, session.Unknown, collectionStatus)
	}
	return nil
}

func validateAdapterFreshness(report protocol.InventoryReport, adapterID string) error {
	for _, adapter := range report.Adapters {
		if adapter.AdapterID != adapterID {
			continue
		}
		if adapter.Stale || !adapter.DataKnown || adapter.CollectionStatus != protocol.CollectionSucceeded {
			return fmt.Errorf("adapter %q is not fresh: stale=%t unknown=%t collection_status=%s", adapterID, adapter.Stale, !adapter.DataKnown, adapter.CollectionStatus)
		}
		return nil
	}
	// Adapter freshness is optional when no matching summary is present.
	return nil
}

// refreshArguments is the parsed interactive refresh tail. The filter is kept
// beside All so the caller cannot accidentally apply --all to one Endpoint while
// rendering another.
type refreshArguments struct {
	Filter string
	All    bool
}

const refreshUsage = "usage: refresh [endpoint] [-a|--all]"

// parseRefreshArguments accepts one optional Endpoint and one spelling of --all.
// A repeated spelling is rejected because resolving it by precedence would
// silently ignore an argument the operator stated.
func parseRefreshArguments(rest string) (refreshArguments, error) {
	parsed := refreshArguments{}
	for _, token := range strings.Fields(rest) {
		switch token {
		case "-a", "--all":
			if parsed.All {
				return refreshArguments{}, fmt.Errorf("%s", refreshUsage)
			}
			parsed.All = true
		case "--clean":
			return refreshArguments{}, fmt.Errorf("%s", refreshUsage)
		default:
			if strings.HasPrefix(token, "-") || parsed.Filter != "" {
				return refreshArguments{}, fmt.Errorf("%s", refreshUsage)
			}
			parsed.Filter = token
		}
	}
	return parsed, nil
}

// interactiveRefreshCommand parses the operator's refresh tail before invoking
// the shared refresh implementation. Internal refresh actions keep calling
// interactiveRefresh directly, so a launch prompt can refresh its current scope
// without pretending it parsed a command line.
func interactiveRefreshCommand(parent context.Context, api InteractiveAPI, state *interactiveState, rest string, out, errors io.Writer, color ColorPolicy) error {
	arguments, err := parseRefreshArguments(rest)
	if err != nil {
		return err
	}
	return interactiveRefreshWithArguments(parent, api, state, arguments, out, errors, color)
}

// interactiveRefresh forces one fresh Endpoint collection in the current scope
// with the default online-only selection. It is also used by launch prompts whose
// refresh action has no command tail to parse.
func interactiveRefresh(parent context.Context, api InteractiveAPI, state *interactiveState, out, errors io.Writer, color ColorPolicy) error {
	return interactiveRefreshWithArguments(parent, api, state, refreshArguments{}, out, errors, color)
}

// interactiveRefreshWithArguments forces one fresh Endpoint collection and
// renders the committed inventory, so the operator sees fresh data rather than a
// cached Server projection. In session scope it revalidates the pinned selection
// against that same committed document, so a changed generation still invalidates
// the selection instead of silently retargeting it.
func interactiveRefreshWithArguments(parent context.Context, api InteractiveAPI, state *interactiveState, arguments refreshArguments, out, errors io.Writer, color ColorPolicy) error {
	ctx, cancel := context.WithTimeout(parent, refreshCommandTimeout)
	defer cancel()
	scoped, err := scopedListFilter(state, arguments.Filter)
	if err != nil {
		return err
	}
	state.Rows = nil
	// A refresh renders the live table, so it reclaims the row numbers exactly as
	// a list render does. Without this the history namespace survives the refresh
	// and a number typed at the fresh table still resolves against the history
	// rows the operator can no longer see.
	state.history = nil
	staged := make([]SessionRow, 0)
	loaded, err := forceCollectionSelected(ctx, api, scoped, arguments.All, nil)
	if err != nil {
		state.Rows = nil
		return err
	}
	// Endpoint and session scope name one exact Endpoint, so its failure is the
	// operator's answer; workspace scope reports per-Endpoint failures as
	// diagnostics while still rendering the healthy Endpoints.
	if state.Scope.Kind != ScopeWorkspace {
		if refusal := degradedRefusal(loaded, state.Scope.EndpointID); refusal != nil {
			state.Rows = nil
			return refusal
		}
		if refreshErr, failed := loaded.errors[state.Scope.EndpointID]; failed {
			state.Rows = nil
			return refreshErr
		}
	}
	if state.Scope.Kind == ScopeSession {
		if _, _, _, err := findSelectedIn(loaded, state); err != nil {
			state.Rows = nil
			return err
		}
	}
	options := tableOptionsFor(out, color, listArguments{All: arguments.All}, func(rows []SessionRow) { staged = append(staged, rows...) })
	// No live enrichment. A refresh forces a fresh collection, so the counts it
	// renders are the ones that collection just reported; reading them again
	// would be a second source for the same cell.
	err = renderListRows(out, errors, loaded, scoped, false, options)
	if err != nil {
		state.Rows = nil
		return err
	}
	state.setRows(staged)
	return nil
}

// interactiveShow renders the current scope target or an explicit target.
// A bare ASCII row number selects the row from the most recently rendered list,
// so the operator never has to type a provider session identifier.
//
// A row number is resolved through the read-only resolver, because show only reads
// persisted report data. An unverified session row therefore renders its real
// detail instead of being refused, and an endpoint placeholder row renders endpoint
// detail, which is what show already does for a literal endpoint identifier. Every
// live-process command keeps the stricter resolver, so this widening cannot make an
// unaddressable session look addressable.
func interactiveShow(parent context.Context, api InteractiveAPI, state *interactiveState, id string, lines <-chan lineReadResult, out, trustedOut, diagnostics io.Writer, options InteractiveOptions) error {
	if state.Invalidated {
		return state.requireUsable()
	}
	if id == "" && state.Scope.Kind == ScopeWorkspace {
		// The guided branch owns its own budget, created after the answer arrives, so
		// operator thinking time is never charged against the command deadline.
		return interactiveShowGuided(parent, api, state, lines, out, trustedOut, diagnostics, options)
	}
	ctx, cancel := commandContext(parent)
	defer cancel()
	if id == "" {
		switch state.Scope.Kind {
		case ScopeWorkspace:
			// Unreachable: the guided branch above returns for workspace scope before
			// the budget is created. Kept as an explicit refusal so a future change
			// that reorders the branches cannot silently fall through to the endpoint
			// default and show the wrong machine.
			return fmt.Errorf("show requires an endpoint or session in workspace scope; use show <number> for a session row or show <endpoint-id>")
		case ScopeEndpoint:
			id = state.Scope.EndpointID
		default:
			_, _, session, err := findSelected(ctx, api, state)
			if err != nil {
				return err
			}
			id = session.ClusterSessionID
		}
	} else {
		row, resolved, err := resolveReadSessionToken(state, id)
		if err != nil {
			return err
		}
		if resolved {
			// A row with no session identity is an endpoint placeholder row, so the
			// endpoint identifier is the only identity it carries. Falling back to it
			// keeps the row readable instead of reporting that it identifies nothing.
			id = row.ClusterSessionID
			if id == "" {
				id = row.EndpointID
			}
		}
	}
	if err := (CommandRunner{API: api, Policy: InteractivePolicy}).Show(ctx, out, id, false); err != nil {
		return numericTokenHint(id, err)
	}
	return nil
}
