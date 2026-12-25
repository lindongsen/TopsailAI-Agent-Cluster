package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"topsailai_agent_cluster/internal/protocol"
)

// interactiveLogs resolves the session inside the current endpoint scope.
// A bare ASCII row number selects the session from the most recently rendered
// list, so the operator never has to type a provider session identifier.
// The snapshot body is written through trustedOut because RenderSessionSnapshot
// sanitizes it at the data boundary; writing it through the safe writer as well
// would strip the SGR colour the colour policy just allowed.
func interactiveLogs(parent context.Context, api InteractiveAPI, state *interactiveState, rest string, maxBytes, maxLines int, trustedOut io.Writer, color ColorPolicy) error {
	if state.Invalidated {
		return state.requireUsable()
	}
	target, maxLines, follow, err := parseLogsArgs(rest, maxLines)
	if err != nil {
		return err
	}
	ctx, cancel := commandContext(parent)
	defer cancel()
	endpointID, resourceID, err := logsTarget(ctx, api, state, "logs", target)
	if err != nil {
		return err
	}
	loaded, err := loadReports(ctx, api, endpointID)
	if err != nil {
		return err
	}
	// The gate runs before the snapshot or the stream is requested, because both
	// send a frame to the machine. Reading the endpoint record above is allowed:
	// it is a store read, and it is what supplies the state this gate reads.
	if endpoint, ok := endpointByID(loaded, endpointID); ok {
		if gateErr := requireQueryableEndpoint(endpoint); gateErr != nil {
			return gateErr
		}
	}
	_, _, session, err := findSessionInEndpoint(loaded, endpointID, resourceID)
	if err != nil {
		return numericTokenHint(target, err)
	}
	if follow {
		// The stream is armed for the next prompt rather than started here,
		// because the editor owns the terminal and is the only writer. Arming
		// keeps the existing watch seam, so a keypress stops the stream through
		// the same path that stops an auto-refresh loop.
		return armFollowStream(api, state, endpointID, session.ClusterSessionID, session.ProviderGeneration, session.ProviderTarget, maxBytes, maxLines, trustedOut)
	}
	return (CommandRunner{API: api, Policy: InteractivePolicy}).Logs(ctx, trustedOut, endpointID, session.ClusterSessionID, maxBytes, maxLines, false, color)
}

// logsTarget resolves the endpoint and session an output read must address.
//
// Session and endpoint scope keep their existing behaviour: the pinned selection
// is the default, and an explicit token must belong to the current endpoint, so a
// number rendered for another table is refused instead of being silently
// retargeted.
//
// Workspace scope has no pinned endpoint, so the token must name one. A row number
// resolves against the rendered table, whose rows already carry their own endpoint,
// because the workspace table numbers every endpoint's sessions in one sequence.
// A literal cluster resource ID or provider session ID then resolves across every
// endpoint through FindSession, which rejects a token matching sessions on several
// endpoints instead of picking one: the operator asked for one machine's output,
// and a silent choice would read the wrong machine's session.
//
// logs is a read, so both paths use the read resolvers. An unverified session is
// still readable, and refusing it here would make the output of exactly the session
// an operator needs to inspect unreachable. A placeholder row still carries no
// session identity, so it is rejected with the same message the strict resolver
// uses.
func logsTarget(ctx context.Context, api InteractiveAPI, state *interactiveState, command, token string) (string, string, error) {
	if state.Scope.Kind != ScopeWorkspace {
		endpointID := state.Scope.EndpointID
		resourceID := state.Scope.ClusterSessionID
		if token != "" {
			resourceID = token
			row, resolved, err := resolveReadSessionTokenInEndpoint(state, token, endpointID)
			if err != nil {
				return "", "", err
			}
			if resolved {
				if row.ClusterSessionID == "" {
					return "", "", fmt.Errorf("row %d does not identify a session; choose a session row", row.No)
				}
				resourceID = row.ClusterSessionID
			}
		}
		if resourceID == "" {
			return "", "", fmt.Errorf("no session selected; use cd <number> to select a session row, or cd <hostname>/<endpoint-id>/<session>")
		}
		return endpointID, resourceID, nil
	}
	if token == "" {
		// The refusal names the command that was typed, not the command this
		// helper was first written for. A shared resolver that hardcodes one
		// caller's name tells an operator to run a different command than the
		// one they asked for, which reads as a defect in the command they used.
		return "", "", fmt.Errorf("%s requires a session in workspace scope; use %s <number> for a session row or %s <session-id>", command, command, command)
	}
	row, resolved, err := resolveReadSessionToken(state, token)
	if err != nil {
		return "", "", err
	}
	if resolved {
		if row.ClusterSessionID == "" {
			return "", "", fmt.Errorf("row %d does not identify a session; choose a session row", row.No)
		}
		return row.EndpointID, row.ClusterSessionID, nil
	}
	loaded, err := loadReports(ctx, api, "")
	if err != nil {
		return "", "", err
	}
	endpoint, _, session, err := FindSession(token, loaded.endpoints, loaded.reports)
	if err != nil {
		return "", "", numericTokenHint(token, err)
	}
	if session == nil {
		return "", "", fmt.Errorf("%q names an endpoint, not a session; %s needs a session", token, command)
	}
	return endpoint.EndpointID, session.ClusterSessionID, nil
}

// armFollowStream arms one follow intent for the next prompt and names the
// session it will stream. The explicit logs -f command and the automatic
// post-send tail both call it, so the two routes cannot drift into two
// grammars, two announcements or two capability checks. A client without the
// streaming seam is refused here instead of arming a stream that could never
// start.
func armFollowStream(api InteractiveAPI, state *interactiveState, endpointID, sessionID, generation, providerTarget string, maxBytes, maxLines int, trustedOut io.Writer) error {
	if _, ok := api.(OutputFollower); !ok {
		return fmt.Errorf("follow is unavailable: the API client does not support streaming output")
	}
	state.follow = &followRequest{EndpointID: endpointID, ResourceID: sessionID, ProviderGeneration: generation, ProviderTarget: providerTarget, MaxBytes: maxBytes, MaxLines: maxLines}
	// The announcement carries the shared follow prefix, so the operator can tell
	// it apart from agent output. The redundant "follow: " word is dropped because
	// the prefix already names the writer. The policy comes from the writer this
	// line goes to, so --no-color and a redirected stream stay plain.
	message := sanitizeInlineText(sessionID) + " (any key stops)"
	_, err := fmt.Fprintln(trustedOut, renderFollowStatus(message, ansiDim, OutputColorPolicy(trustedOut), false))
	return err
}

// logsUsage is the single usage string for the logs grammar, so every rejection
// names the same accepted forms.
const logsUsage = "usage: logs [-n <lines>] [-f|--follow] [session]"

// parseLogsArgs splits an optional session token from an optional line limit and
// an optional follow request. Accepted forms are -n <lines>, --lines <lines>,
// --lines=<lines>, -f and --follow.
func parseLogsArgs(rest string, fallback int) (string, int, bool, error) {
	maxLines := fallback
	target := ""
	follow := false
	tokens := strings.Fields(rest)
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		switch {
		case token == "-n" || token == "--lines":
			if i+1 >= len(tokens) {
				return "", 0, false, fmt.Errorf("%s", logsUsage)
			}
			i++
			parsed, err := parseLineCount(tokens[i])
			if err != nil {
				return "", 0, false, err
			}
			maxLines = parsed
		case strings.HasPrefix(token, "--lines="):
			parsed, err := parseLineCount(strings.TrimPrefix(token, "--lines="))
			if err != nil {
				return "", 0, false, err
			}
			maxLines = parsed
		case token == "-f" || token == "--follow":
			if follow {
				return "", 0, false, fmt.Errorf("%s", logsUsage)
			}
			follow = true
		case strings.HasPrefix(token, "-"):
			return "", 0, false, fmt.Errorf("%s", logsUsage)
		default:
			if target != "" {
				return "", 0, false, fmt.Errorf("%s", logsUsage)
			}
			target = token
		}
	}
	return target, maxLines, follow, nil
}

// parseLineCount validates a positive line limit.
func parseLineCount(raw string) (int, error) {
	count, err := strconv.Atoi(raw)
	if err != nil || count <= 0 {
		return 0, fmt.Errorf("line count must be a positive integer")
	}
	return count, nil
}

// messagesUsage is the accepted grammar of the interactive messages command.
//
// It names both accepted spellings of the bound and states that no endpoint
// argument is taken, because the interactive surface resolves the endpoint from
// the current scope. The standalone command requires an endpoint, so an operator
// who learned the standalone form would otherwise type one here and receive a
// usage error that never said the endpoint was the problem.
const messagesUsage = "usage: messages [-c <n>|--max-chars <n>] [-t <n>|--max-tokens <n>] [history-row-number-or-session-id] (no endpoint argument; the endpoint comes from the current scope)"

// parseMessagesArgs splits an optional target token from the optional per-message
// display bounds. Accepted forms are -c <n>, --max-chars <n>, --max-chars=<n>,
// -t <n>, --max-tokens <n> and --max-tokens=<n>.
//
// Both bounds are parsed here rather than forwarded to the provider, because the
// provider truncates the raw stored document and would cut a structured body into
// invalid JSON. The adapter applies them after unwrapping, so the operator shortens
// readable text instead of corrupting the record.
//
// An absent token bound selects the cluster default rather than "no bound", because
// an unbounded conversation is noise: one long tool result can bury every other
// message. An explicit zero still means "no bound", which is why the default is
// resolved here, at the surface that can tell an absent flag from a stated zero.
func parseMessagesArgs(rest string) (string, int, int, error) {
	maxChars := 0
	maxTokens := protocol.DefaultMessagesMaxTokens
	tokens := strings.Fields(rest)
	target := ""
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		switch {
		case token == "-c" || token == "--max-chars":
			if i+1 >= len(tokens) {
				return "", 0, 0, fmt.Errorf("%s", messagesUsage)
			}
			i++
			parsed, err := parseMaxChars(tokens[i])
			if err != nil {
				return "", 0, 0, err
			}
			maxChars = parsed
		case strings.HasPrefix(token, "--max-chars="):
			parsed, err := parseMaxChars(strings.TrimPrefix(token, "--max-chars="))
			if err != nil {
				return "", 0, 0, err
			}
			maxChars = parsed
		case token == "-t" || token == "--max-tokens":
			if i+1 >= len(tokens) {
				return "", 0, 0, fmt.Errorf("%s", messagesUsage)
			}
			i++
			parsed, err := parseMaxTokens(tokens[i])
			if err != nil {
				return "", 0, 0, err
			}
			maxTokens = parsed
		case strings.HasPrefix(token, "--max-tokens="):
			parsed, err := parseMaxTokens(strings.TrimPrefix(token, "--max-tokens="))
			if err != nil {
				return "", 0, 0, err
			}
			maxTokens = parsed
		case strings.HasPrefix(token, "-"):
			return "", 0, 0, fmt.Errorf("%s", messagesUsage)
		default:
			if target != "" {
				return "", 0, 0, fmt.Errorf("%s", messagesUsage)
			}
			target = token
		}
	}
	return target, maxChars, maxTokens, nil
}

// parseMaxTokens validates a per-message token bound.
//
// The rules mirror parseMaxChars deliberately, so the two bounds cannot disagree
// about what one value means. Zero means "no bound"; a negative value is rejected
// rather than read as "no bound", because the operator who typed a number asked for
// a bound; a value above the protocol maximum is rejected rather than clamped,
// because a clamp would honour a different bound than the one requested while
// reporting success.
func parseMaxTokens(raw string) (int, error) {
	count, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("--max-tokens must be an integer")
	}
	if count < 0 {
		return 0, fmt.Errorf("--max-tokens %d is negative; a bound must be zero or a positive count", count)
	}
	if count > protocol.MaxMessagesMaxTokens {
		return 0, fmt.Errorf("--max-tokens %d exceeds the maximum of %d", count, protocol.MaxMessagesMaxTokens)
	}
	return count, nil
}

// parseMaxChars validates a per-message character bound.
//
// Zero is accepted and means "no bound", which is the same meaning the standalone
// command, the client and the adapter already give it. Rejecting it here made the
// two surfaces disagree about one value: the same "--max-chars 0" was an error in
// the REPL and a full conversation in a script. The provider reads an explicit
// zero as "erase every body", but that is not carried over, because a request that
// erases every message is not a useful operator intent and silently returning
// nothing would look like a session with no content.
//
// A negative value is rejected rather than read as "no bound", because the
// operator who typed a number asked for a bound and silently ignoring it would
// show a full conversation they believed they had narrowed. A value above the
// protocol maximum is rejected rather than clamped, because a clamp would honour a
// different bound than the one requested while reporting success.
func parseMaxChars(raw string) (int, error) {
	count, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("--max-chars must be an integer")
	}
	if count < 0 {
		return 0, fmt.Errorf("--max-chars %d is negative; a bound must be zero or a positive count", count)
	}
	if count > protocol.MaxMessagesMaxChars {
		return 0, fmt.Errorf("--max-chars %d exceeds the maximum of %d", count, protocol.MaxMessagesMaxChars)
	}
	return count, nil
}

func interactiveValue(values map[string]any, key string) string {
	value, _ := values[key].(string)
	return value
}

// interactiveStatus answers an explicit command ID in any scope.
// Without an argument it reports the last command submitted in this CLI, so the
// operator never has to retype an opaque command identifier.
func interactiveStatus(parent context.Context, api InteractiveAPI, state *interactiveState, rest string, out io.Writer) error {
	if err := rejectInteractiveOption("status", rest); err != nil {
		return err
	}
	commandID := strings.TrimSpace(rest)
	if commandID == "" {
		commandID = state.commandID
	}
	ctx, cancel := commandContext(parent)
	defer cancel()
	if commandID != "" {
		return (CommandRunner{API: api, Policy: InteractivePolicy}).Status(ctx, out, commandID, false)
	}
	if state.Scope.Kind != ScopeSession {
		return fmt.Errorf("no command has been submitted in this CLI yet; run an action such as start, then run status without an argument")
	}
	if state.Invalidated {
		return fmt.Errorf("selected session invalidated; use the session again")
	}
	_, _, session, err := findSelected(ctx, api, state)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, session.State)
	return err
}

// MessagePayload converts operator message text into the standard message payload.
// A JSON object is forwarded unchanged so advanced callers keep full control; any
// other input becomes literal text, so no JSON has to be written by hand.
func MessagePayload(text string) (json.RawMessage, error) {
	if strings.HasPrefix(text, "{") {
		var payload map[string]any
		if err := json.Unmarshal([]byte(text), &payload); err != nil || payload == nil {
			return nil, fmt.Errorf("payload must be a JSON object or plain text")
		}
		return json.RawMessage(text), nil
	}
	wrapped, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return nil, fmt.Errorf("encode payload: %w", err)
	}
	return json.RawMessage(wrapped), nil
}

// rejectJSONFlagPayload rejects a payload that is only the --json option, or a JSON object
// followed by a stray --json option. Ordinary prose that merely contains or ends with the
// text --json is literal message content and stays deliverable, because the interactive
// commands have no --json option to honour.
func rejectJSONFlagPayload(text, name string) error {
	if text == "--json" {
		return fmt.Errorf("interactive %s does not support --json", name)
	}
	if !strings.HasSuffix(text, " --json") {
		return nil
	}
	head := strings.TrimSpace(strings.TrimSuffix(text, " --json"))
	if !strings.HasPrefix(head, "{") || !json.Valid([]byte(head)) {
		return nil
	}
	return fmt.Errorf("interactive %s does not support --json", name)
}

// interruptActions maps the accepted CLI action words to the standard wire action
// name. The CLI accepts exactly the two words the help documents, because a second
// spelling of one word is a second grammar: drive accepts start, stop and status
// with no abbreviations, and a control action name is exact, so an abbreviation
// here would be the only place an operator has to guess which short form exists.
// The wire names stay distinct from the CLI words on purpose: soft_interrupt and
// hard_interrupt are what the provider decodes, and they are never typed.
var interruptActions = map[string]string{
	"soft": "soft_interrupt",
	"hard": "hard_interrupt",
}

// ParseInterruptArguments splits the interrupt tail into its action word and its
// optional message. The grammar gives each its own positional slot, so the action
// word is never guessed from free text and a message never has to be prefixed with
// one. Both surfaces call this, so the interactive and standalone grammars cannot
// drift apart. An unknown first word is refused rather than treated as a message,
// because guessing an action from prose would hide the choice the operator made.
func ParseInterruptArguments(args []string) (action, message string, err error) {
	if len(args) > 2 {
		return "", "", fmt.Errorf("interrupt takes an action word and one optional message; quote the message so it stays one argument")
	}
	if len(args) == 0 {
		return "", "", nil
	}
	action = strings.ToLower(strings.TrimSpace(args[0]))
	if _, known := interruptActions[action]; !known {
		return "", "", fmt.Errorf("interrupt action must be soft or hard, got %q; a message needs an explicit action word", args[0])
	}
	if len(args) == 2 {
		message = args[1]
	}
	return action, message, nil
}

// InterruptActionWord reports whether word is an accepted interrupt action word and
// returns that word normalized. The standalone command uses it to decide whether the
// action word occupies its own positional slot, so the grammar is resolved from the
// same table that validates it rather than from a second list. It returns the CLI
// word and not the wire name, because the caller passes the result straight back into
// InterruptPayload: returning the wire name there made every interrupt fail, since
// InterruptPayload maps a CLI word to a wire name and does not accept a wire name.
func InterruptActionWord(word string) (string, bool) {
	normalized := strings.ToLower(strings.TrimSpace(word))
	_, known := interruptActions[normalized]
	return normalized, known
}

// InterruptPayload converts the plain interrupt grammar into the standard payload.
// The action word and the message are separate arguments, because the command
// grammar gives each its own positional slot. Both actions accept a message: the
// cluster forwards whatever the operator wrote and never decides which action may
// carry one, because that is a provider implementation detail. A JSON object in
// the message slot is the advanced form; its action must agree with the action
// word, so the two spellings can never disagree about the same intent.
func InterruptPayload(name, action, message string) (json.RawMessage, error) {
	action = strings.ToLower(strings.TrimSpace(action))
	if action == "" {
		// The hard action is the default, so a bare interrupt needs no action
		// word. A message without an explicit action word is still rejected,
		// because guessing an action from free text would hide the choice.
		action = "hard"
	}
	standard, known := interruptActions[action]
	if !known {
		return nil, fmt.Errorf("usage: %s [soft|hard] [message]", name)
	}
	message = strings.TrimSpace(message)
	if strings.HasPrefix(message, "{") {
		return advancedInterruptPayload(name, standard, message)
	}
	if message == "" {
		return json.RawMessage(fmt.Sprintf(`{"action":%q}`, standard)), nil
	}
	encoded, err := json.Marshal(map[string]string{"action": standard, "message": message})
	if err != nil {
		return nil, fmt.Errorf("encode payload: %w", err)
	}
	return json.RawMessage(encoded), nil
}

// interruptWireActions is the closed set of action values the provider decodes.
// The JSON advanced form carries the wire value, because that document is what
// reaches the provider, while the command line carries the CLI word. One spelling
// per layer keeps the two from drifting: a CLI word inside the document is refused
// rather than translated, so an operator can never believe the document is the
// command line.
var interruptWireActions = map[string]bool{
	"soft_interrupt": true,
	"hard_interrupt": true,
}

// interruptPayloadFields is the closed field set of the interrupt payload. The
// provider decodes exactly these two fields with a strict decoder, so any other
// key is refused there. Refusing it here instead turns a wasted round trip into a
// local error, and names the offending key so a typo is visible immediately.
var interruptPayloadFields = map[string]bool{
	"action":  true,
	"message": true,
}

// advancedInterruptPayload accepts a JSON object in the message slot and binds it
// to the action word the operator already stated. An object that names a different
// action is refused instead of silently overriding the positional choice, because
// two spellings of one intent must never disagree. A field outside the closed set
// is refused as well, because the provider's strict decoder would reject it after
// a round trip while the local surface had already asked for confirmation.
func advancedInterruptPayload(name, standard, document string) (json.RawMessage, error) {
	var payload map[string]any
	if err := json.Unmarshal([]byte(document), &payload); err != nil || payload == nil {
		return nil, fmt.Errorf("usage: %s [soft|hard] [message]", name)
	}
	for field := range payload {
		if !interruptPayloadFields[field] {
			return nil, fmt.Errorf("%s: JSON field %q is not part of the interrupt payload; only action and message are accepted", name, field)
		}
	}
	if raw, present := payload["action"]; present {
		declared, isText := raw.(string)
		if !isText || !interruptWireActions[declared] || declared != standard {
			return nil, fmt.Errorf("%s: JSON action %v conflicts with the %q action word; the document carries the wire action name, so state the action once", name, raw, standard)
		}
	}
	payload["action"] = standard
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode payload: %w", err)
	}
	return json.RawMessage(encoded), nil
}

// TaskPayload validates one literal initial task and encodes the standard start payload.
//
// It prechecks against the contract ceiling, not a configured bound, because this
// package runs inside the CLI. The Endpoint owns the configured bound: it is the
// process that execs the Provider argv and the one that holds fleet policy. A CLI
// that enforced its own configured bound would be a second authority for one
// contract, and the two would disagree, so raising the Endpoint bound would appear
// to do nothing because the CLI refused first. Prechecking at the ceiling therefore
// only refuses a task that could never succeed anywhere, and the Endpoint still
// enforces the deployment's real bound before any provider invocation.
func TaskPayload(task string) (json.RawMessage, error) {
	return TaskPayloadWithLimit(task, protocol.MaxInitialTaskCeilingBytes)
}

// TaskPayloadWithLimit validates one literal initial task against a configured
// bound and encodes the standard start payload.
//
// The bound is a parameter rather than a constant because the CLI owns it: one
// operator dispatches one-line instructions and another dispatches task
// documents, and only the process that read the configuration knows which. A
// bound above the contract ceiling is clamped, so a misconfiguration cannot
// widen the contract from below.
func TaskPayloadWithLimit(task string, maxBytes int) (json.RawMessage, error) {
	if maxBytes <= 0 || maxBytes > protocol.MaxInitialTaskCeilingBytes {
		maxBytes = protocol.MaxInitialTaskCeilingBytes
	}
	if !utf8.ValidString(task) || strings.ContainsRune(task, 0) || strings.TrimSpace(task) == "" || len(task) > maxBytes {
		return nil, fmt.Errorf("task must be nonblank UTF-8 without NUL and at most %d bytes", maxBytes)
	}
	encoded, err := json.Marshal(map[string]string{"task": task})
	if err != nil {
		return nil, fmt.Errorf("encode payload: %w", err)
	}
	return json.RawMessage(encoded), nil
}

func interactiveSend(parent context.Context, api InteractiveAPI, state *interactiveState, rest string, lineSource <-chan lineReadResult, out, trustedOut io.Writer, options InteractiveOptions) error {
	if err := state.requireUsable(); err != nil {
		return err
	}
	payloadText := strings.TrimSpace(rest)
	// A bare --json option or a JSON object followed by a stray --json option is rejected,
	// while ordinary prose that merely mentions --json stays literal message text.
	if err := rejectJSONFlagPayload(payloadText, "send"); err != nil {
		return err
	}
	// An explicit text states both the action and the payload, so a confirmation
	// could only repeat what the operator just typed. Submitting directly keeps the
	// gate meaningful for the operations that cannot be undone.
	if payloadText != "" {
		return sendSessionMessage(parent, api, state, payloadText, out, trustedOut, options)
	}
	// A bare send enters multi-line input mode, so the operator can compose a
	// message without quoting newlines into one command line. The assembled block
	// is never echoed as a whole, so this is the one form that still asks.
	block, err := readInteractiveMultiLine(parent, lineSource, out, options)
	if err != nil {
		return err
	}
	payloadText = block.Text
	sendPayload, err := MessagePayload(payloadText)
	if err != nil {
		return err
	}
	preflightCtx, cancelPreflight := commandContext(parent)
	beforeCapability, err := PreflightCapability(preflightCtx, api, state.EndpointID, protocol.OperationMessageSend)
	cancelPreflight()
	if err != nil {
		return err
	}
	// The assembled block is echoed verbatim before the question, because the
	// confirmation exists for exactly this form: a bare send is the one payload
	// the operator never saw as a whole. A flattened preview would hide the line
	// breaks being approved, so the body keeps its own rows and carries the
	// payload colour, and the prompt below names the decision and the answers.
	if err := writeSendConfirmationBody(trustedOut, payloadText, options.Color); err != nil {
		return err
	}
	// The prompt is a named prompt, so the terminal editor draws it on the row the
	// body echo just opened. The stream fallback has no editor, so the prompt is
	// written here and its row is closed before the receipt.
	prompt := RenderNamedPrompt(sendConfirmPrompt, options.Color)
	if promptReader(parent) == nil {
		if _, err := io.WriteString(trustedOut, prompt+"\n"); err != nil {
			return err
		}
	}
	markRecoverablePromptFailure(parent)
	confirmation, ok := nextPromptLine(parent, lineSource, prompt)
	if !ok {
		return fmt.Errorf("confirmation requires a complete line")
	}
	answer, overflow, err := confirmation.line, confirmation.overflow, confirmation.err
	if err == io.EOF {
		return fmt.Errorf("confirmation requires a complete line")
	}
	if err != nil {
		return fmt.Errorf("confirmation failed: %w", err)
	}
	if overflow {
		return fmt.Errorf("confirmation requires a complete line")
	}
	answer = strings.ToLower(strings.TrimSpace(answer))
	if answer != "y" && answer != "yes" {
		_, writeErr := fmt.Fprintln(out, "send cancelled")
		return writeErr
	}
	ctx, cancel := commandContext(parent)
	defer cancel()
	_, _, session, err := findSelected(ctx, api, state)
	if err != nil {
		return err
	}
	afterCapability, err := PreflightCapability(ctx, api, state.EndpointID, protocol.OperationMessageSend)
	if err != nil {
		return err
	}
	if afterCapability.Revision != beforeCapability.Revision {
		return fmt.Errorf("capability changed after confirmation; send cancelled")
	}
	return submitSessionMessage(parent, api, state, session, sendPayload, out, trustedOut, options)
}

// sendSessionMessage submits one message whose text the caller already stated.
// An explicit send command word and the unknown-input offer both reach this
// path, so it performs one capability preflight and never asks a question the
// caller has already answered.
func sendSessionMessage(parent context.Context, api InteractiveAPI, state *interactiveState, text string, out, trustedOut io.Writer, options InteractiveOptions) error {
	if err := state.requireUsable(); err != nil {
		return err
	}
	if len(text) > options.LineLimit {
		return fmt.Errorf("payload exceeds the maximum length")
	}
	payload, err := MessagePayload(text)
	if err != nil {
		return err
	}
	ctx, cancel := commandContext(parent)
	defer cancel()
	if _, err := PreflightCapability(ctx, api, state.EndpointID, protocol.OperationMessageSend); err != nil {
		return err
	}
	_, _, session, err := findSelected(ctx, api, state)
	if err != nil {
		return err
	}
	return submitSessionMessage(parent, api, state, session, payload, out, trustedOut, options)
}

// submitSessionMessage prepares, admits and renders one message intent for an
// already validated session, so both the send command and the unknown-input
// offer share one submission path. The receipt stays on out because it carries
// the provider's own return document verbatim, while the automatic snapshot is
// trusted application styling and is written through trustedOut so its colour
// survives the REPL boundary.
func submitSessionMessage(parent context.Context, api InteractiveAPI, state *interactiveState, session *protocol.Session, payload json.RawMessage, out, trustedOut io.Writer, options InteractiveOptions) error {
	ctx, cancel := commandContext(parent)
	defer cancel()
	runner := CommandRunner{API: api, Policy: InteractivePolicy, NewID: func() string { return fmt.Sprintf("cli-%d", time.Now().UnixNano()) }}
	request := ActionRequest{Operation: protocol.OperationMessageSend, EndpointID: state.EndpointID, ResourceID: state.ClusterSessionID, ProviderGeneration: session.ProviderGeneration, Payload: payload, Confirmed: true, WaitTimeoutMS: options.WaitTimeoutMS, ProviderDisplayName: session.ProviderDisplayName, ProviderSessionID: session.ProviderSessionID, ProviderTarget: session.ProviderTarget}
	progress := NewActionProgress(options.ProgressWriter, request)
	intent, err := runner.PrepareAction(ctx, request)
	if err != nil {
		return err
	}
	actionResult, err := runner.SubmitAction(ctx, intent)
	if err != nil {
		state.commandID = intent.CommandID
		return fmt.Errorf("command %s result unknown; use status %s to query; %w", intent.CommandID, intent.CommandID, err)
	}
	state.commandID = actionResult.CommandID
	if _, err = fmt.Fprintln(out, "command submitted:", state.commandID); err != nil {
		return err
	}
	actionResultData, err := runner.WaitActionWithProgress(ctx, actionResult, intent.Budget, progress)
	if err != nil && !errors.Is(err, ErrWaitTimeout) {
		return err
	}
	if err := runner.RenderAction(out, actionResultData); err != nil {
		return err
	}
	// A timed-out wait leaves the receipt at an intermediate stage, so the
	// follow-up steps are skipped: they run only after the primary action
	// returned a terminal result, and the notice tells the operator to query.
	if err := WriteWaitTimeoutNotice(out, state.commandID, intent.Budget, err); err != nil {
		return err
	}
	if errors.Is(err, ErrWaitTimeout) {
		return nil
	}
	// The message is delivered and the durable receipt is the authority for what
	// happened, so the operator should not have to type logs to see the effect.
	// The automatic step is the same live tail as logs -f, because a one-shot
	// snapshot stops at the moment it was read while the agent keeps writing.
	if err := autoFollowAfterAction(parent, api, state, state.EndpointID, session.ClusterSessionID, session.ProviderGeneration, session.ProviderTarget, trustedOut, options, "send completed", actionResultData, autoFollowMaxLines); err != nil {
		return err
	}
	// The send changed the provider's state, so the persisted inventory is now
	// older than the session the operator is looking at. Force one collection for
	// this Endpoint and revalidate only the pinned session, so a later list reads
	// a newer document.
	if err := refreshSelectedSession(parent, api, state, out, "send completed"); err != nil {
		return err
	}
	// A refresh that replaced the session invalidates the selection, and a stream
	// bound to the replaced generation must never start. The intent is dropped
	// here rather than left armed, because the operator has to select the session
	// again before any command can address it.
	if state.Invalidated && state.follow != nil {
		state.follow = nil
		return writeAutomaticDiagnostic(trustedOut, "send completed", "automatic follow cancelled: the selected session was replaced")
	}
	return nil
}

// autoFollowMaxLines is the trailing line count the post-send and post-btw tails
// read, so those two steps behave as logs -n 10 -f instead of as a bare logf.
// The value is deliberately below MinInteractiveMaxLines: it is a fixed budget
// for one automatic step, not the operator's startup budget, so it must not pass
// through NormalizeInteractiveMaxLines, which would clamp it up to 100 and
// silently turn the requested 10 into the REPL default.
const autoFollowMaxLines = 10

// autoFollowAfterAction arms the live tail that follows a completed session
// action. It arms the same intent logs -f arms, so every automatic step and the
// explicit command share one streaming path, one announcement and one capability
// check. failurePrefix names the action that triggered the tail, so the operator
// can tell which step degraded.
//
// A client that cannot stream, or a reader that cannot observe a keypress, can
// never stop a live tail. That case degrades to the previous bounded snapshot
// and says so, because a snapshot presented as a stream would look complete
// while silently missing everything written after it.
//
// maxLines is the trailing line count this step reads. A positive value is used
// as given, so a step can ask for a smaller budget than the REPL default; a
// non-positive value keeps the REPL budget. The stream and the degraded snapshot
// resolve the same value through outputBoundsForLines, so the substitute can
// never read a different amount than the stream it replaces.
//
// result is the durable receipt of the action that triggered the tail. When the
// receipt proves the effect was not applied, no tail is armed and no snapshot is
// rendered: a stream after a rejected command would show output that has nothing
// to do with the operator's message, and an operator reading a live stream
// naturally concludes the agent received it. The predicate is the same one
// RefreshAfterStartWithResult uses, so "provably did not take effect" has one
// definition. A nil result decodes to a zero receipt, which is not
// EffectNotApplied, so a caller with no action receipt keeps its previous
// behaviour.
func autoFollowAfterAction(parent context.Context, api InteractiveAPI, state *interactiveState, endpointID, sessionID, generation, providerTarget string, trustedOut io.Writer, options InteractiveOptions, failurePrefix string, result map[string]any, maxLines int) error {
	if ReceiptForStatus(result).EffectCertainty == protocol.EffectNotApplied {
		return nil
	}
	if _, ok := api.(OutputFollower); !ok || options.WatchReader == nil {
		if err := renderAutomaticSnapshot(parent, api, state, trustedOut, options.Color, options, failurePrefix, maxLines); err != nil {
			return err
		}
		return writeAutomaticDiagnostic(trustedOut, failurePrefix, "automatic follow unavailable: this input mode cannot stop a live tail; rendered one bounded snapshot instead")
	}
	maxBytes, lines := outputBoundsForLines(options, maxLines)
	if err := armFollowStream(api, state, endpointID, sessionID, generation, providerTarget, maxBytes, lines, trustedOut); err != nil {
		return writeAutomaticDiagnostic(trustedOut, failurePrefix, "automatic follow failed: "+sanitizeTerminal([]byte(err.Error())))
	}
	return nil
}

func nextLine(source <-chan lineReadResult) (lineReadResult, bool) {
	result, ok := <-source
	return result, ok
}

// interactiveStartRequest contains the parsed arguments for the interactive start command.
type interactiveStartRequest struct {
	EndpointID      string
	ResourceID      string
	Profile         string
	ProfileRevision string
	Folder          string
	Payload         json.RawMessage
}

// parseInteractiveStart parses the explicit interactive start grammar.
func parseInteractiveStart(rest string) (interactiveStartRequest, error) {
	args, err := splitInteractiveArguments(rest)
	if err != nil {
		return interactiveStartRequest{}, err
	}
	if len(args) < 2 {
		return interactiveStartRequest{}, fmt.Errorf("usage: start <endpoint> <resource> [--profile <id>] [--profile-revision <revision>] [--folder <path>]")
	}
	if args[0] == "" || args[1] == "" || strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[1], "-") {
		return interactiveStartRequest{}, fmt.Errorf("start requires endpoint and resource")
	}
	request, missing, err := parseInteractiveStartTokens(args, false)
	if err != nil {
		return interactiveStartRequest{}, err
	}
	if missing != 0 {
		return interactiveStartRequest{}, fmt.Errorf("start requires --profile and --profile-revision")
	}
	return request, nil
}

// parseInteractiveStartTokens decodes shared start positions and options for strict and draft paths.
func parseInteractiveStartTokens(args []string, allowMissing bool) (interactiveStartRequest, uint8, error) {
	request := interactiveStartRequest{Payload: json.RawMessage(`{}`)}
	position := 0
	for position < len(args) && position < 2 && !strings.HasPrefix(args[position], "--") {
		if position == 0 {
			request.EndpointID = args[position]
		} else {
			request.ResourceID = args[position]
		}
		position++
	}
	if position < 2 && position < len(args) && !strings.HasPrefix(args[position], "--") {
		return interactiveStartRequest{}, 0, fmt.Errorf("start requires endpoint and resource")
	}
	var missing uint8
	for position < len(args) {
		name := args[position]
		switch name {
		case "--json":
			return interactiveStartRequest{}, 0, fmt.Errorf("interactive start does not support --json")
		case "--profile", "--profile-revision":
			bit := uint8(1 << 2)
			label := "--profile"
			if name == "--profile-revision" {
				bit = 1 << 3
				label = "--profile-revision"
			}
			if position+1 >= len(args) || strings.HasPrefix(args[position+1], "--") {
				if !allowMissing {
					return interactiveStartRequest{}, 0, fmt.Errorf("%s requires a value", label)
				}
				missing |= bit
				position++
				continue
			}
			position++
			if name == "--profile" {
				request.Profile = args[position]
			} else {
				request.ProfileRevision = args[position]
			}
			missing &^= bit
		case "--folder":
			if position+1 >= len(args) || (strings.HasPrefix(args[position+1], "--") && args[position+1] != "--") {
				return interactiveStartRequest{}, 0, fmt.Errorf("--folder requires a value")
			}
			position++
			request.Folder = args[position]
		case "--task":
			if position+1 >= len(args) || strings.HasPrefix(args[position+1], "--") {
				return interactiveStartRequest{}, 0, fmt.Errorf("--task requires a value")
			}
			position++
			payload, err := TaskPayload(args[position])
			if err != nil {
				return interactiveStartRequest{}, 0, err
			}
			request.Payload = payload
		case "--payload":
			return interactiveStartRequest{}, 0, fmt.Errorf("interactive start does not accept --payload; use --task <text>")
		default:
			return interactiveStartRequest{}, 0, fmt.Errorf("unknown start option %q", name)
		}
		position++
	}
	if request.EndpointID == "" {
		missing |= 1
	}
	if request.ResourceID == "" {
		missing |= 1 << 1
	}
	if request.Profile == "" {
		missing |= 1 << 2
	}
	if request.ProfileRevision == "" {
		missing |= 1 << 3
	}
	return request, missing, nil
}

// interactiveStart submits and renders an agent.start action using shared action logic.
// The receipt is written through out because it carries the provider's own return
// document verbatim, while the post-start table is trusted application styling and
// is written through trustedOut so its colour survives the REPL boundary.
func interactiveStart(parent context.Context, api InteractiveAPI, state *interactiveState, request interactiveStartRequest, out, trustedOut io.Writer, options InteractiveOptions) error {
	ctx, cancel := commandContext(parent)
	defer cancel()
	// The gate lives here rather than in each caller because this function is the
	// single point every start path passes through. The launch wizard already
	// checks the endpoint before it queries launch options, but the prompt path
	// reaches this function directly, so a caller-side check alone would leave it
	// able to submit a command to a degraded endpoint.
	if gateErr := requireQueryableEndpointByID(ctx, api, request.EndpointID); gateErr != nil {
		return gateErr
	}
	runner := CommandRunner{API: api, Policy: InteractivePolicy, NewID: func() string { return fmt.Sprintf("cli-%d", time.Now().UnixNano()) }}
	actionRequest := ActionRequest{
		Operation:       protocol.OperationAgentStart,
		OperationLabel:  "start",
		EndpointID:      request.EndpointID,
		ResourceID:      request.ResourceID,
		Payload:         request.Payload,
		Confirmed:       true,
		Profile:         request.Profile,
		ProfileRevision: request.ProfileRevision,
		Folder:          request.Folder,
		WaitTimeoutMS:   options.WaitTimeoutMS,
	}
	progress := NewActionProgress(options.ProgressWriter, actionRequest)
	intent, err := runner.PrepareAction(ctx, actionRequest)
	if err != nil {
		return err
	}
	state.commandID = intent.CommandID
	action, err := runner.SubmitAction(ctx, intent)
	if err != nil {
		return fmt.Errorf("command %s result unknown; use status %s to query; %w", intent.CommandID, intent.CommandID, err)
	}
	state.commandID = action.CommandID
	if _, err := fmt.Fprintf(out, "command submitted: %s; use status %s to query\n", state.commandID, state.commandID); err != nil {
		return err
	}
	result, err := runner.WaitActionWithProgress(ctx, action, intent.Budget, progress)
	if err != nil && !errors.Is(err, ErrWaitTimeout) {
		return fmt.Errorf("command %s status unavailable; use status %s to query; %w", state.commandID, state.commandID, err)
	}
	if err := renderInteractiveStartResult(out, action.CommandID, result); err != nil {
		return err
	}
	if err := WriteWaitTimeoutNotice(out, state.commandID, intent.Budget, err); err != nil {
		return err
	}
	// The follow-up steps run only after a terminal result, so a timed-out wait
	// stops here: the receipt is intermediate and the notice names the query.
	if errors.Is(err, ErrWaitTimeout) {
		return nil
	}
	refreshed, err := refreshAfterStart(parent, api, request.EndpointID, result, out, trustedOut, options)
	if err != nil {
		return err
	}
	return autoFollowAfterStart(parent, api, state, request.EndpointID, refreshed, trustedOut, options)
}

// refreshAfterStart forces one fresh collection for the Endpoint that accepted the
// start, so the operator's next list already contains the launched session instead
// of waiting for the periodic collection. The shared runner implementation owns the
// scoping, the pending-visibility decision and the failure handling; this wrapper
// only supplies the interactive writers and budget.
//
// The table is written through trustedOut and derives its layout from that same
// boundary, because the sanitizing writer neither keeps colour nor reports a table
// layout. Diagnostics stay on out so provider-derived error text is still stripped.
// The render is informational: it leaves the row-number index untouched so
// navigation to other Endpoints keeps working.
//
// The committed document is returned to the caller, because the automatic tail has
// to bind the generation that collection minted. A launched session does not exist
// before the action, so no earlier generation is available to bind.
func refreshAfterStart(parent context.Context, api InteractiveAPI, endpointID string, result map[string]any, out, trustedOut io.Writer, options InteractiveOptions) (StartRefreshResult, error) {
	ctx, cancel := context.WithTimeout(parent, refreshCommandTimeout)
	defer cancel()
	runner := CommandRunner{API: api, Policy: InteractivePolicy}
	return runner.RefreshAfterStartWithResult(ctx, trustedOut, out, endpointID, result, false, tableOptionsFor(trustedOut, options.Color, listArguments{}, nil))
}

// autoFollowAfterStart arms the live tail that follows a freshly launched session,
// so the operator watches the new session without typing logf. It arms the same
// intent logs -f arms, so the automatic step and the explicit command share one
// streaming path, one announcement and one capability check.
//
// The tail is armed after the collection, not before it, and that order is the
// opposite of the post-send tail on purpose. A send addresses a session that
// already exists, so it binds the generation validated before the action and a
// refresh can only invalidate it. A start creates the session, so its cluster
// identity and generation are minted by the collection itself; arming earlier
// would bind an empty generation, which the Endpoint rejects with
// generation_required.
//
// The launched session is identified by diffing the committed document against the
// pre-collection baseline. The receipt's provider document is never parsed here,
// because the Server treats it as opaque and the TUI must not invent a second
// interpretation of it.
func autoFollowAfterStart(parent context.Context, api InteractiveAPI, state *interactiveState, endpointID string, refreshed StartRefreshResult, trustedOut io.Writer, options InteractiveOptions) error {
	if !refreshed.Collected || !refreshed.BaselineKnown {
		// Without a collection there is no committed generation to bind, and without
		// a baseline there is no evidence of which session appeared. The refresh has
		// already reported its own failure or its pending-visibility notice.
		return nil
	}
	appeared := appearedSessions(refreshed.Baseline, refreshed.Report)
	switch len(appeared) {
	case 0:
		// The refresh already reported "session submitted but not yet visible", and
		// polling here would turn one launch into a discovery loop.
		return nil
	case 1:
	default:
		// More than one session appeared, so the evidence does not identify the
		// launched one. Following a guess would stream the wrong session, which is
		// worse than following nothing.
		return writeAutomaticDiagnostic(trustedOut, "start completed", fmt.Sprintf("automatic follow skipped: %d sessions appeared; run logf <session> to follow one", len(appeared)))
	}
	session := appeared[0]
	if session.ProviderGeneration == "" {
		// An empty generation means liveness was never verified, so a stream bound to
		// it would be refused by the Endpoint. Saying so is better than arming a tail
		// that fails on the next prompt.
		return writeAutomaticDiagnostic(trustedOut, "start completed", "automatic follow skipped: the launched session has no verified generation; run logf after the next collection")
	}
	if _, ok := api.(OutputFollower); !ok || options.WatchReader == nil {
		// A client that cannot stream, or a reader that cannot observe a keypress, can
		// never stop a live tail. That case degrades to one bounded snapshot and says
		// so, because a snapshot presented as a stream would look complete while
		// silently missing everything written after it.
		if err := renderLaunchedSnapshot(parent, api, endpointID, session, trustedOut, options); err != nil {
			return writeAutomaticDiagnostic(trustedOut, "start completed", "automatic logs failed: "+sanitizeTerminal([]byte(err.Error())))
		}
		return writeAutomaticDiagnostic(trustedOut, "start completed", "automatic follow unavailable: this input mode cannot stop a live tail; rendered one bounded snapshot instead")
	}
	maxBytes, maxLines := interactiveOutputBounds(options)
	if err := armFollowStream(api, state, endpointID, session.ClusterSessionID, session.ProviderGeneration, session.ProviderTarget, maxBytes, maxLines, trustedOut); err != nil {
		return writeAutomaticDiagnostic(trustedOut, "start completed", "automatic follow failed: "+sanitizeTerminal([]byte(err.Error())))
	}
	return nil
}

// renderLaunchedSnapshot renders one bounded snapshot for the launched session.
// It addresses the session explicitly instead of reading the current selection,
// because start runs in workspace or endpoint scope and the launched session is
// not the selected one.
func renderLaunchedSnapshot(parent context.Context, api InteractiveAPI, endpointID string, session protocol.Session, trustedOut io.Writer, options InteractiveOptions) error {
	maxBytes, maxLines := interactiveOutputBounds(options)
	ctx, cancel := commandContext(parent)
	defer cancel()
	runner := CommandRunner{API: api, Policy: InteractivePolicy}
	return runner.RenderSessionSnapshot(ctx, trustedOut, endpointID, session.ClusterSessionID, session.ProviderGeneration, maxBytes, maxLines, options.Color)
}

// sessionIDs reads the committed projection and returns its standard session IDs.
// The second result reports whether the baseline could be read at all, so an
// unreadable projection never fabricates a not-yet-visible conclusion.
func sessionIDs(ctx context.Context, api InteractiveAPI, endpointID string) (map[string]struct{}, bool) {
	report, err := api.GetInventory(ctx, endpointID)
	if err != nil {
		return nil, false
	}
	ids := make(map[string]struct{}, len(report.Sessions))
	for _, session := range report.Sessions {
		ids[session.ClusterSessionID] = struct{}{}
	}
	return ids, true
}

// appearedSessions returns the sessions the refreshed document reports that the
// baseline did not, which is the only evidence that a launch became visible. It
// returns the sessions rather than a boolean because the automatic tail has to
// bind the generation of the session that appeared, and a second scan would be a
// second interpretation of the same evidence.
func appearedSessions(before map[string]struct{}, report protocol.InventoryReport) []protocol.Session {
	var appeared []protocol.Session
	for _, session := range report.Sessions {
		if _, known := before[session.ClusterSessionID]; !known {
			appeared = append(appeared, session)
		}
	}
	return appeared
}

// startRefreshDiagnostic reports a post-start collection failure without turning a
// successful admission into a command error.
func startRefreshDiagnostic(out io.Writer, err error) error {
	_, _ = fmt.Fprintf(out, "refresh after start failed: %v\n", err)
	return nil
}

// renderInteractiveStartResult writes the durable start result without JSON formatting.
// The provider's own return document is printed as a separate section so the
// operator sees both this service's receipt and the provider's answer, rendered
// through the same shared section renderer the other surfaces use.
func renderInteractiveStartResult(out io.Writer, commandID string, result map[string]any) error {
	if _, err := fmt.Fprintf(out, "CommandID: %s\nStatus: %s\nDeliveryBoundary: %s\nEffectCertainty: %s\nErrorCode: %s\n", commandID, valueString(result, "status", "Status"), valueString(result, "delivery_boundary", "DeliveryBoundary"), valueString(result, "effect_certainty", "EffectCertainty"), valueString(result, "error_code", "ErrorCode")); err != nil {
		return err
	}
	receipt := ReceiptForStatus(result)
	return renderProviderResponse(out, receipt.ProviderResponse, receipt.ProviderResponseTruncated, receipt.Warnings)
}

// reconcileStoppedSelection leaves the session scope once a fresh inventory proves the
// stopped session is no longer reported. The durable receipt stays the only authority for
// what happened; this reconciliation only decides where the operator continues working, so
// an inventory failure keeps the scope and never turns an acknowledged stop into an error.
func reconcileStoppedSelection(ctx context.Context, api InteractiveAPI, state *interactiveState, sessionID string, out io.Writer) error {
	if state.Scope.Kind != ScopeSession || state.ClusterSessionID != sessionID {
		return nil
	}
	loaded, err := loadReports(ctx, api, state.EndpointID)
	if err != nil {
		_, writeErr := fmt.Fprintf(out, "session %s scope unchanged: endpoint inventory unavailable; use cd .. to leave the session scope\n", sessionIdentityLabel(state.Scope.SessionName, state.Scope.ProviderSessionID, sessionID))
		return writeErr
	}
	report, ok := loaded.reports[state.EndpointID]
	if !ok || !report.ReportComplete {
		_, writeErr := fmt.Fprintf(out, "session %s scope unchanged: endpoint inventory unavailable; use cd .. to leave the session scope\n", sessionIdentityLabel(state.Scope.SessionName, state.Scope.ProviderSessionID, sessionID))
		return writeErr
	}
	for _, session := range report.Sessions {
		if session.ClusterSessionID == sessionID {
			return nil
		}
	}
	endpoint, found := endpointByID(loaded, state.EndpointID)
	if !found {
		endpoint = protocol.Endpoint{EndpointID: state.EndpointID, Hostname: state.Scope.Hostname}
	}
	// The label is captured before the scope changes, because entering endpoint
	// scope replaces ScopeState and would drop the session identity the message
	// has to name.
	label := sessionIdentityLabel(state.Scope.SessionName, state.Scope.ProviderSessionID, sessionID)
	state.enterEndpoint(endpoint)
	_, err = fmt.Fprintf(out, "session %s is no longer reported by endpoint %s; returned to endpoint scope\n", label, endpoint.EndpointID)
	return err
}

// interactiveSessionPayload executes context injection or interruption.
// Selection authority is resolved under the command deadline. Context injection
// submits directly, because the operator typed both the command and its text, so a
// confirmation could only repeat what is already on screen; interruption keeps its
// confirmation because it cannot be undone. Context injection takes literal text,
// and a bare inject or btw reads a multi-line context block instead of demanding
// JSON. A bare interrupt guides the operator through the action choice.
func interactiveSessionPayload(parent context.Context, api InteractiveAPI, state *interactiveState, op, name, rest string, lines <-chan lineReadResult, out, trustedOut io.Writer, options InteractiveOptions) error {
	payloadText := strings.TrimSpace(rest)
	// A bare --json option or a JSON object followed by a stray --json option is rejected,
	// while prose that mentions --json stays literal text for context injection.
	if err := rejectJSONFlagPayload(payloadText, name); err != nil {
		return err
	}
	var payload json.RawMessage
	var err error
	if op == protocol.OperationContextInject {
		if payloadText == "" {
			// A bare inject or btw enters multi-line input mode, so context text
			// never has to be quoted into one command line. The selection is
			// validated first, because reading a whole block only to reject the
			// invocation would waste the operator's input.
			if err := state.requireUsable(); err != nil {
				return err
			}
			block, readErr := readInteractiveContextMultiLine(parent, lines, out, options)
			if readErr != nil {
				return readErr
			}
			payloadText = block.Text
		}
		payload, err = MessagePayload(payloadText)
	} else if payloadText == "" {
		payload, err = promptInterruptPayload(parent, name, lines, out, trustedOut, options)
	} else {
		// The action word and the message are separate positional slots, so the
		// REPL splits the tail exactly as the standalone command does. A message
		// therefore never has to be prefixed with an action word, and an unknown
		// first word is refused instead of being read as prose.
		args, splitErr := splitInteractiveArguments(payloadText)
		if splitErr != nil {
			return splitErr
		}
		action, message, parseErr := ParseInterruptArguments(args)
		if parseErr != nil {
			return parseErr
		}
		payload, err = InterruptPayload(name, action, message)
	}
	if err != nil {
		return err
	}
	ctx, cancel := commandContext(parent)
	if err := state.requireUsable(); err != nil {
		cancel()
		return err
	}
	_, _, session, err := findSelected(ctx, api, state)
	cancel()
	if err != nil {
		return err
	}
	// Context injection is followed by a live tail, because the injected context
	// usually makes the agent keep working and the operator should not have to
	// type logs to see the effect. Interrupt is not: stopping a turn is not a
	// reason to expect new output, so it keeps its previous behaviour.
	var postSubmit func(context.Context, map[string]any) error
	if op == protocol.OperationContextInject {
		postSubmit = func(postCtx context.Context, result map[string]any) error {
			return autoFollowAfterAction(postCtx, api, state, state.EndpointID, session.ClusterSessionID, session.ProviderGeneration, session.ProviderTarget, trustedOut, options, name+" completed", result, autoFollowMaxLines)
		}
		// Context injection is additive and the operator already stated the
		// command and its text, so it submits directly. A confirmation here could
		// only repeat what the operator just typed, and the human directed that
		// btw sends as soon as it is entered. The submission gets its own command
		// budget, exactly as the explicit send form does, because the selection
		// read above already spent the previous one.
		submitCtx, cancelSubmit := commandContext(parent)
		defer cancelSubmit()
		return submitInteractiveAction(submitCtx, parent, api, state, op, name, confirmationTargetFor(*session), session.ProviderGeneration, payload, out, options, postSubmit)
	}
	return interactiveConfirmedAction(parent, api, state, op, name, confirmationTargetFor(*session), session.ProviderGeneration, payload, lines, out, trustedOut, options, nil, postSubmit)
}

// promptInterruptPayload guides a bare interrupt through the action choice and one
// optional message. The prompt is kept so the operator always sees both actions, and
// an empty answer selects the documented default, which is hard. The message prompt
// is asked for either action, because the cluster forwards a message for both and
// never decides which action may carry one. The operator therefore never has to
// compose a JSON object, and never selects an action unknowingly.
func promptInterruptPayload(parent context.Context, name string, lines <-chan lineReadResult, out, trustedOut io.Writer, options InteractiveOptions) (json.RawMessage, error) {
	question := name + " action? soft or hard, empty selects hard " + confirmationHint + " "
	if err := writeConfirmationQuestion(trustedOut, question, options.Color); err != nil {
		return nil, err
	}
	markRecoverablePromptFailure(parent)
	answer, err := readStartAnswer(parent, lines, name+".action> ")
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(answer))
	if action == "" {
		action = "hard"
	}
	if _, known := interruptActions[action]; !known {
		return nil, fmt.Errorf("usage: %s [soft|hard] [message]", name)
	}
	if _, err := fmt.Fprintln(out, "Optional message for the interrupt; empty sends none."); err != nil {
		return nil, err
	}
	markRecoverablePromptFailure(parent)
	message, err := readStartAnswer(parent, lines, name+".message> ")
	if err != nil {
		return nil, err
	}
	return InterruptPayload(name, action, message)
}

// interactiveConfirmedAction keeps mutating confirmation and shared intent submission in one path.
// The human confirmation is read with the cancel-only parent context so that a slow
// operator answer is never truncated by the command deadline; the command deadline
// starts only after the answer has been accepted. postSubmit runs after the durable
// receipt has been rendered and may reconcile the interactive scope with that receipt.
// The question is written through trustedOut because it carries application styling;
// the interpolated target label is provider data and is sanitized first. The label
// names the provider session identifier before the opaque cluster resource ID, so the
// operator can match the question against the session they selected even though the
// interactive table hides the SESSION_ID column.
func interactiveConfirmedAction(parent context.Context, api InteractiveAPI, state *interactiveState, op, name string, target confirmationTarget, generation string, payload json.RawMessage, lines <-chan lineReadResult, out, trustedOut io.Writer, options InteractiveOptions, revalidate func(context.Context) error, postSubmit func(context.Context, map[string]any) error) error {
	question := name + " " + sanitizeInlineText(target.label()) + "? Confirm " + name + "? " + confirmationHint + " "
	if err := writeConfirmationQuestion(trustedOut, question, options.Color); err != nil {
		return err
	}
	markRecoverablePromptFailure(parent)
	answer, ok := nextPromptLine(parent, lines)
	if !ok {
		return fmt.Errorf("confirmation requires a complete line")
	}
	if answer.err == io.EOF {
		return fmt.Errorf("confirmation requires a complete line")
	}
	if answer.err != nil {
		return fmt.Errorf("confirmation failed: %w", answer.err)
	}
	if answer.overflow {
		return fmt.Errorf("confirmation requires a complete line")
	}
	if value := strings.ToLower(strings.TrimSpace(answer.line)); value != "y" && value != "yes" {
		_, err := fmt.Fprintln(out, name+" cancelled")
		return err
	}
	ctx, cancel := commandContext(parent)
	defer cancel()
	// Revalidate the operation-specific authority after the user confirmation.
	if revalidate != nil {
		if err := revalidate(ctx); err != nil {
			return err
		}
	} else if _, _, _, err := findSelected(ctx, api, state); err != nil {
		return err
	}
	return submitInteractiveAction(ctx, parent, api, state, op, name, target, generation, payload, out, options, postSubmit)
}

// submitInteractiveAction prepares, admits, waits for and renders one action, then
// runs the optional post-submit step. It is the single submission path shared by the
// confirmed and direct forms, so both produce the same intent, the same durable
// receipt and the same follow-up behaviour. ctx is the caller's command budget: the
// confirmed form passes the context that already revalidated the target, so a
// confirmation never buys a second deadline, while the direct form passes a fresh one
// exactly as the explicit send form does. parent is only used to give the post-submit
// step its own bounded budget.
func submitInteractiveAction(ctx, parent context.Context, api InteractiveAPI, state *interactiveState, op, name string, target confirmationTarget, generation string, payload json.RawMessage, out io.Writer, options InteractiveOptions, postSubmit func(context.Context, map[string]any) error) error {
	runner := CommandRunner{API: api, Policy: InteractivePolicy, NewID: func() string { return fmt.Sprintf("cli-%d", time.Now().UnixNano()) }}
	actionRequest := ActionRequest{Operation: op, OperationLabel: name, EndpointID: state.EndpointID, ResourceID: target.ClusterSessionID, ProviderGeneration: generation, Payload: payload, Confirmed: true, WaitTimeoutMS: options.WaitTimeoutMS, ProviderDisplayName: target.ProviderDisplayName, ProviderSessionID: target.ProviderSessionID, ProviderTarget: target.ProviderTarget, ProviderSessionHandle: target.ProviderSessionHandle}
	progress := NewActionProgress(options.ProgressWriter, actionRequest)
	intent, err := runner.PrepareAction(ctx, actionRequest)
	if err != nil {
		return err
	}
	state.commandID = intent.CommandID
	action, err := runner.SubmitAction(ctx, intent)
	if err != nil {
		return fmt.Errorf("command %s result unknown; use status %s to query; %w", intent.CommandID, intent.CommandID, err)
	}
	state.commandID = action.CommandID
	result, err := runner.WaitActionWithProgress(ctx, action, intent.Budget, progress)
	if err != nil && !errors.Is(err, ErrWaitTimeout) {
		return err
	}
	if err := renderInteractiveStartResult(out, action.CommandID, result); err != nil {
		return err
	}
	if err := WriteWaitTimeoutNotice(out, state.commandID, intent.Budget, err); err != nil {
		return err
	}
	// The post-submit step runs only after a terminal result, so a timed-out
	// wait stops here: the receipt is intermediate and the notice names the query.
	if postSubmit == nil || errors.Is(err, ErrWaitTimeout) {
		return nil
	}
	// The command deadline may already be exhausted by the local wait, so the scope
	// reconciliation gets its own bounded budget instead of inheriting a dead context.
	postCtx, cancelPost := commandContext(parent)
	defer cancelPost()
	return postSubmit(postCtx, result)
}
