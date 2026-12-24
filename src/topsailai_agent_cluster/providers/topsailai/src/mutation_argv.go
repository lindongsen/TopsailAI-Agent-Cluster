package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// mutationInvocation carries everything one argv mapping needs.
//
// It is a value, not a request: the authority decision has already happened, so the
// mapping cannot re-read a target and cannot disagree with the row that was
// validated.
type mutationInvocation struct {
	// Operation is the standard operation name being mapped.
	Operation string
	// Generation is the provider generation the target was validated against.
	Generation string
	// Resolved is the exact workspace row the authority check accepted.
	Resolved providerSessionTarget
	// Payload is the typed operation payload from the request.
	Payload json.RawMessage
	// Personalization is the markdown this Endpoint injects into a launched
	// agent. Only agent.start consumes it, because a launch is the one operation
	// that starts a process whose system prompt is built from scratch.
	Personalization []string
}

// agentStartPayload is the frozen agent.start payload.
//
// The launch-profile identity and revision stay in the common request target, so
// this document carries only provider-neutral launch input.
type agentStartPayload struct {
	Folder string `json:"folder"`
	Task   string `json:"task"`
}

// modelSelectPayload is the frozen agent.model.select payload.
//
// It carries the provider-private model key after the Endpoint resolved the Cluster
// opaque model profile ID, so no Cluster identity reaches this executable.
type modelSelectPayload struct {
	ProviderResourceKey string `json:"provider_resource_key"`
}

// runtimeMessagePayload is the provider-neutral message payload.
//
// Both spellings are accepted because the Cluster contract has carried both, and a
// message that arrives under either name must reach the provider unchanged.
type runtimeMessagePayload struct {
	Text    string `json:"text"`
	Message string `json:"message"`
}

// mutationArgs maps one validated operation onto its fixed provider argv.
//
// Every branch returns an argv array, never a command string, so no shell parses
// the result and no operator-supplied text can become a command. The argv shapes
// match the Cluster adapter exactly, because two spellings of one provider
// invocation would be two behaviours to keep in step.
func mutationArgs(invocation mutationInvocation) ([]string, error) {
	// A row may report no session identifier, but no provider operation can act
	// on one: every argv below passes the identifier as the provider's session
	// selector, and an empty selector would either be rejected by the provider or,
	// worse, be read as "no filter" and address a different session. Refusing here
	// keeps the unattributed row listable without making it operable.
	if invocation.Operation != operationAgentStart && strings.TrimSpace(invocation.Resolved.SessionID) == "" {
		return nil, fmt.Errorf("%w: operation %q requires a session identifier, and this row reports none", errInvalidRequest, invocation.Operation)
	}
	switch invocation.Operation {
	case operationMessageSend:
		message, err := runtimeMessage(invocation.Payload)
		if err != nil {
			return nil, err
		}
		// The provider parser classifies a separate argv element, so a message that
		// is one dash-leading token would be consumed as an option. The assignment
		// form keeps the value attached to its flag without adding a shell.
		args, err := runtimeDeliveryArgs("send", invocation.Resolved)
		if err != nil {
			return nil, err
		}
		return append(args, "-m="+message, "--json"), nil
	case operationContextInject:
		message, err := runtimeMessage(invocation.Payload)
		if err != nil {
			return nil, err
		}
		args, err := runtimeDeliveryArgs("btw", invocation.Resolved)
		if err != nil {
			return nil, err
		}
		return append(args, "-m="+message, "--json"), nil
	case operationAgentStop:
		if invocation.Generation == "" {
			return nil, fmt.Errorf("%w: generation is required for stop", errInvalidRequest)
		}
		if invocation.Resolved.PID <= 0 {
			return nil, fmt.Errorf("%w: stop requires an exact PID", errInvalidRequest)
		}
		// `runtime stop` is the runtime-scope spelling of the same termination
		// `workspace kill` performs, and it selects the target with the two
		// selectors every other runtime surface already uses. It reuses the
		// workspace kill evidence chain, so the two commands cannot disagree
		// about which process is authorized or how the signal is delivered.
		//
		// `--is-task` is deliberately absent, and that is not an omission. The
		// provider rejects it for stop with a usage error, because the stdout
		// kind is decided by the row that authorized the target: a global
		// override would address a different file than the evidence came from.
		// The PID alone therefore names the process, which is why this operation
		// stays classified as PID-only rather than exact.
		return []string{"runtime", "stop", "-s", invocation.Resolved.SessionID, "-p", fmt.Sprint(invocation.Resolved.PID), "--json"}, nil
	case operationAgentDriveStart:
		// The provider selects the unique live row for the session and rejects an
		// ambiguous target itself. No PID is passed: a cluster generation is not a
		// provider PID, and inventing one would address a different process.
		return []string{"workspace", "driver", "start", "-s", invocation.Resolved.SessionID, "--json"}, nil
	case operationAgentDriveStop:
		return []string{"workspace", "driver", "stop", "-s", invocation.Resolved.SessionID, "--json"}, nil
	case operationAgentResume:
		return []string{"workspace", "resume", "-s", invocation.Resolved.SessionID, "--background", "--json"}, nil
	case operationWorkspaceClean:
		if invocation.Resolved.SessionID == "" || invocation.Resolved.PID <= 0 {
			return nil, fmt.Errorf("%w: workspace clean requires an exact session ID and PID", errInvalidRequest)
		}
		return []string{"workspace", "clean", "-s", invocation.Resolved.SessionID, "-p", fmt.Sprint(invocation.Resolved.PID), "--yes", "--json"}, nil
	case operationAgentStart:
		return agentStartArgs(invocation.Personalization, invocation.Payload)
	case operationAgentModelSelect:
		return modelSelectArgs(invocation.Resolved.SessionID, invocation.Resolved.PID, invocation.Resolved.IsTask, invocation.Payload)
	case operationExecutionInterrupt:
		return interruptArgs(invocation.Resolved, invocation.Payload)
	default:
		return nil, fmt.Errorf("%w: provider operation %q is not implemented", errUnsupported, invocation.Operation)
	}
}

// runtimeDeliveryArgs builds the shared selector prefix for one runtime delivery.
//
// A session may run several agents at once: the manager writes
// `{session}.{pid}.session.stdout` while each task agent writes
// `{session}.{pid}.task.stdout`, and all of them share one session ID. The
// provider derives both the input pipe and the injection file from the resolved
// PID, so a session-only selector always reaches the manager and a task agent
// never receives the message. The PID therefore travels with the session
// identifier, and `--is-task` selects the task stdout kind so the provider
// resolves the same row the Cluster authority check accepted.
//
// This mirrors runtimeLogArgs, which already carries the same two selectors, so
// one spelling of "address this exact agent" serves every runtime surface.
func runtimeDeliveryArgs(action string, target providerSessionTarget) ([]string, error) {
	if target.PID <= 0 {
		return nil, fmt.Errorf("%w: %s requires an exact PID", errInvalidRequest, action)
	}
	args := []string{"runtime", action, "-s", target.SessionID, "-p", fmt.Sprint(target.PID)}
	if target.IsTask {
		args = append(args, "--is-task")
	}
	return args, nil
}

// agentStartArgs builds the provider argv for one launch.
//
// personalization is the markdown this Endpoint injects into the launched agent.
// It is appended as one launch option rather than exported into the Provider's own
// environment, because the Provider does not launch the agent: the business CLI
// does, and it applies --env last so the value wins over anything inherited.
func agentStartArgs(personalization []string, payload json.RawMessage) ([]string, error) {
	var value agentStartPayload
	if err := decodeStrict(payload, &value); err != nil {
		return nil, fmt.Errorf("%w: decode agent.start payload: %v", errInvalidRequest, err)
	}
	if strings.TrimSpace(value.Folder) == "" {
		return nil, fmt.Errorf("%w: agent.start folder is required", errInvalidRequest)
	}
	args := []string{"workspace", "agent", value.Folder, "--background", "--json", "--non-interactive"}
	if value.Task != "" {
		args = append(args, "--task="+value.Task)
	}
	return append(args, personalizationEnvArg(personalization)...), nil
}

// modelSelectArgs builds the provider argv for one model selection.
//
// The provider exposes model selection as a registered instruction, so the argv
// invokes that instruction directly instead of going through the operator-configured
// control action catalog. A first-class capability must not depend on someone having
// also written a catalog entry.
//
// sessionID is the provider session identifier, not the opaque mapping key: the
// provider CLI addresses a session by its own identifier, and the mapping key is a
// Cluster-side spelling that never leaves the Endpoint. pid is the provider process
// identifier of the exact row, because one session can own several rows and the
// provider refuses an ambiguous target instead of choosing one. isTask selects the
// task stdout kind, because a member agent writes only `.task.stdout` and the
// provider would otherwise report `target_not_found` for a row that exists.
func modelSelectArgs(sessionID string, pid int64, isTask bool, payload json.RawMessage) ([]string, error) {
	var value modelSelectPayload
	if err := decodeStrict(payload, &value); err != nil {
		return nil, fmt.Errorf("%w: decode agent.model.select payload: %v", errInvalidRequest, err)
	}
	if !strings.HasPrefix(value.ProviderResourceKey, modelProviderKeyPrefix) {
		return nil, fmt.Errorf("%w: model profile key is not a provider model key", errInvalidRequest)
	}
	name := strings.TrimPrefix(value.ProviderResourceKey, modelProviderKeyPrefix)
	if name == "" {
		return nil, fmt.Errorf("%w: model profile key is empty", errInvalidRequest)
	}
	return modelInstructionArgs(sessionID, pid, isTask, "agent.models", []string{name})
}

// runtimeMessage extracts the message text from one provider-neutral payload.
func runtimeMessage(payload json.RawMessage) (string, error) {
	var value runtimeMessagePayload
	if err := decodeJSONDocument(payload, &value, false); err != nil {
		return "", fmt.Errorf("%w: decode runtime payload: %v", errInvalidRequest, err)
	}
	if value.Text != "" {
		return value.Text, nil
	}
	if value.Message != "" {
		return value.Message, nil
	}
	return "", fmt.Errorf("%w: runtime payload requires text or message", errInvalidRequest)
}

// interruptPayload is the frozen execution.interrupt payload.
//
// The action names the provider instruction to invoke and the message is the
// optional text a soft interrupt carries. Both fields are provider-neutral: the
// Cluster contract defines the action vocabulary, so this executable maps a
// standard action onto a provider instruction rather than inventing one.
type interruptPayload struct {
	Action  string `json:"action"`
	Message string `json:"message"`
}

// interruptArgs builds the provider argv for one turn interruption.
//
// The provider exposes interruption as a registered control instruction, so the
// argv invokes that instruction directly instead of going through the
// operator-configured control action catalog. A first-class capability must not
// depend on someone having also written a catalog entry, which is the same reason
// model selection does not consult the catalog.
//
// The action is validated against the closed Cluster vocabulary before any argv
// exists, so an unknown action fails closed instead of reaching the provider as an
// arbitrary instruction name. Both actions accept a message, because the Cluster
// contract permits one on either; a hard interrupt has no text to carry, so its
// message is dropped and reported as a warning rather than refused. Refusing it
// would make a contract-legal request unreachable, and the operator would read a
// rejected command instead of a delivered one.
//
// target is the exact workspace row the Cluster authority check accepted, not the
// opaque mapping key: the provider CLI addresses a row by its own session
// identifier and PID, and the mapping key is a Cluster-side spelling that never
// leaves the Endpoint. The PID and the stdout kind travel with the session
// identifier for the same reason every other runtime surface carries them: one
// session can run a manager and several member agents at once, and the provider
// resolves the target by scanning the stdout kind it was told to expect. A
// session-only selector therefore always reaches the manager, so an interrupt
// aimed at a member agent would signal the manager instead of failing visibly.
func interruptArgs(target providerSessionTarget, payload json.RawMessage) ([]string, error) {
	var value interruptPayload
	if err := decodeStrict(payload, &value); err != nil {
		return nil, fmt.Errorf("%w: decode execution.interrupt payload: %v", errInvalidRequest, err)
	}
	switch value.Action {
	case interruptActionSoft:
		// A soft interrupt carries an optional message. An empty message has
		// nothing to deliver, so it produces the empty document rather than a
		// message field with no text.
		document := []byte("{}")
		if value.Message != "" {
			encoded, err := json.Marshal(map[string]string{"message": value.Message})
			if err != nil {
				return nil, fmt.Errorf("encode soft interrupt payload: %w", err)
			}
			document = encoded
		}
		return runtimeControlArgs(interruptActionSoft, target, string(document))
	case interruptActionHard:
		// A hard interrupt carries no text, so a message is dropped instead of
		// refused. The Cluster contract permits a message on either action, and
		// refusing one here would make a contract-legal request unreachable while
		// reporting it as an invalid payload. The drop is reported as a warning so
		// the operator learns the text was not delivered.
		return runtimeControlArgs(interruptActionHard, target, "{}")
	default:
		return nil, fmt.Errorf("%w: interrupt action %q is not supported", errInvalidRequest, value.Action)
	}
}

// runtimeControlArgs builds the shared selector prefix for one runtime control
// action.
//
// It mirrors runtimeDeliveryArgs, which already carries the same two selectors for
// `runtime send` and `runtime btw`, so one spelling of "address this exact agent"
// serves every runtime surface. The prefix is built here rather than at each call
// site so the two interrupt actions cannot drift in flag order or in the selector.
//
// A non-positive PID is refused rather than omitted. An interrupt addresses a live
// process, so a target with no PID cannot prove which process it reaches, and the
// session-only form would silently address the manager row.
func runtimeControlArgs(action string, target providerSessionTarget, document string) ([]string, error) {
	if target.PID <= 0 {
		return nil, fmt.Errorf("%w: %s requires an exact PID", errInvalidRequest, action)
	}
	args := []string{"runtime", "control", action, "-s", target.SessionID, "-p", fmt.Sprint(target.PID)}
	if target.IsTask {
		args = append(args, "--is-task")
	}
	return append(args, "-a", document, "--json"), nil
}

// hardInterruptDropsMessage reports whether this payload carries text a hard
// interrupt cannot deliver.
//
// It is one predicate rather than two checks because the argv builder and the
// warning reporter must agree: a builder that dropped a message while the reporter
// stayed silent would deliver a command whose text vanished with no evidence, and a
// reporter that warned about a message the builder forwarded would describe a loss
// that never happened.
func hardInterruptDropsMessage(value interruptPayload) bool {
	return value.Action == interruptActionHard && value.Message != ""
}

// interruptWarnings reports the non-fatal findings for one interrupt payload.
//
// A warning is not a rejection: the operation still runs, and the warning explains
// what the provider could not honour. It is returned separately from the argv so the
// Cluster can carry it to the operator without editing the provider's own response
// document.
func interruptWarnings(payload json.RawMessage) []string {
	var value interruptPayload
	if err := decodeStrict(payload, &value); err != nil {
		return nil
	}
	if !hardInterruptDropsMessage(value) {
		return nil
	}
	return []string{"hard_interrupt carries no message, so the supplied message was not delivered"}
}
