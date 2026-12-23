package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// The closed current-model vocabulary the wire contract declares.
//
// The values are repeated here because this executable is an independent module and
// cannot import the Cluster's protocol package. They are named rather than written
// as bare literals so the three answers stay distinguishable at every call site: a
// profile the session uses now, a profile it does not use, and a profile whose
// status was never observed. The last one is not a negative, and collapsing it into
// one would tell the operator the session uses nothing when the truth is that
// nothing was read.
const (
	modelCurrentYes     = "yes"
	modelCurrentNo      = "no"
	modelCurrentUnknown = "unknown"
)

// providerTargetNotFoundCode is the provider's own code for a control call whose
// session it does not know. It is a provider protocol value, not a Cluster error
// code, and it is distinct from providerSessionNotFoundCode because the two arrive
// on different surfaces: this one comes from a control call, the other from a
// session read.
//
// It is also what a control call reports when the requested stdout kind does not
// contain the row, which is why the selector must carry `--is-task` for a member
// agent: the row exists, but the provider was told to look in the wrong file family.
const providerTargetNotFoundCode = "target_not_found"

// providerStaleTargetCode is the provider's own code for a control call whose
// resolved row no longer has a live process. It is a normal outcome of a read
// rather than a fault, so the caller falls back to the offline catalog instead of
// reporting a provider failure.
const providerStaleTargetCode = "stale_target"

// instructionEnvelope is the provider's control-call envelope.
//
// Every registered instruction answers through this one shape, so it is named once
// instead of being redeclared at each call site. Response is a pointer because an
// undelivered call carries no response at all, and that absence is different from a
// response whose status is not ok.
type instructionEnvelope struct {
	OK        bool   `json:"ok"`
	ErrorCode string `json:"error_code"`
	Response  *struct {
		Status string `json:"status"`
		Result string `json:"result"`
	} `json:"response"`
}

// currentModelName reads the model one session is using now.
//
// The provider exposes this as the registered `agent.llm` instruction, which returns
// the live model name as a plain string. The registry read cannot answer this
// question, so the column would otherwise stay empty forever.
//
// The instruction is invoked directly rather than through the operator-configured
// control action catalog, for the same reason model selection is: a first-class
// capability must not depend on someone having also written a catalog entry.
//
// An empty return means the observation was unavailable, and it is never an error.
// The caller reports "unknown" for every profile in that case, which is the honest
// answer: the operator learns that the Endpoint did not observe the current model,
// rather than being told the session uses nothing. Failing the whole catalog read
// would take the menu away because one observation was unavailable.
func (p *provider) currentModelName(ctx context.Context, sessionID string, pid int64, isTask bool) string {
	args, err := modelInstructionArgs(sessionID, pid, isTask, "agent.llm", nil)
	if err != nil {
		return ""
	}
	var envelope instructionEnvelope
	if err := runJSON(ctx, p.runner, args, maxModelBytes, &envelope); err != nil {
		return ""
	}
	if !envelope.OK || envelope.ErrorCode != "" {
		return ""
	}
	if envelope.Response == nil || envelope.Response.Status != "ok" {
		return ""
	}
	return strings.TrimSpace(envelope.Response.Result)
}

// modelCurrentState maps one observed current model name onto the closed
// tri-state vocabulary.
//
// An unobserved name leaves every profile unknown, because "the Endpoint did not
// look" and "the session uses none of these" are different facts. Once a name was
// observed, every profile that does not match it is a definite "no", including the
// case where the observed name is absent from the registry: the provider can report
// a model the registry no longer lists, and the session is then using something
// other than every published profile. That is an observation, not a gap, so it must
// not be reported as unknown.
func (p *provider) sessionModelName(ctx context.Context, sessionID string) string {
	var document struct {
		ModelName string `json:"model_name"`
	}
	if err := runJSON(ctx, p.runner, []string{"session", "info", sessionID, "--json"}, maxModelBytes, &document); err != nil {
		return ""
	}
	return strings.TrimSpace(document.ModelName)
}

// modelInstructionSelector builds the shared selector prefix for one registered
// instruction.
//
// A session may run several agents at once: the manager writes
// `{session}.{pid}.session.stdout` while each member agent writes
// `{session}.{pid}.{task_id}.task.stdout`, and all of them share one session ID.
// The provider resolves the target by scanning the stdout kind it was told to
// expect, and it defaults to the session kind, so a member row is invisible
// unless `--is-task` is passed. The flag is therefore part of the address rather
// than a display hint.
//
// This mirrors runtimeLogArgs and runtimeDeliveryArgs, which already carry the
// same two selectors, so one spelling of "address this exact agent" serves every
// runtime surface. The prefix is built here rather than at each call site so the
// two instruction forms cannot drift in flag order or in the selector.
func modelInstructionSelector(sessionID string, pid int64, isTask bool) []string {
	argv := []string{"runtime", "control", "call_instruction", "-s", sessionID}
	if pid > 0 {
		argv = append(argv, "-p", strconv.FormatInt(pid, 10))
	}
	if isTask {
		argv = append(argv, "--is-task")
	}
	return argv
}

func modelInstructionKwargsWithPID(sessionID string, pid int64, isTask bool, instruction string, kwargs map[string]string) ([]string, error) {
	document, err := json.Marshal(map[string]any{
		"instruction": instruction,
		"kwargs":      kwargs,
	})
	if err != nil {
		return nil, fmt.Errorf("encode %s instruction: %w", instruction, err)
	}
	return append(modelInstructionSelector(sessionID, pid, isTask), "-a", string(document), "--json"), nil
}

func modelCurrentState(profileName, currentName string) string {
	if currentName == "" {
		return modelCurrentUnknown
	}
	if profileName == currentName {
		return modelCurrentYes
	}
	return modelCurrentNo
}

// modelCurrentProfile resolves which listed profile the session is using now.
//
// A registry entry carries two names: the display name used as the registry key,
// and the API model id in `model`. The running model name holds the API id, so a
// comparison on the display name alone marks nothing whenever an entry declares a
// separate `model` field. The resolution order follows the convention the provider
// already uses: the provider's own per-row marker wins, then an exact display-name
// match, then a match on the entry's `model` or `model_name` id.
//
// An empty return means the profile could not be resolved, and the caller reports
// unknown for every row rather than a definite negative. A name that matches both
// nothing and several entries is not reported as one chosen entry: picking the
// first would state as fact something that cannot be known.
func modelCurrentProfile(entries []modelEntry, currentName string) string {
	marked, markedCount := "", 0
	for _, entry := range entries {
		if entry.Current {
			marked = entry.Name
			markedCount++
		}
	}
	if markedCount == 1 {
		return marked
	}
	if markedCount > 1 || currentName == "" {
		return ""
	}
	for _, entry := range entries {
		if entry.Name == currentName {
			return entry.Name
		}
	}
	matched, matchedCount := "", 0
	for _, entry := range entries {
		if entry.Model == currentName || entry.ModelName == currentName {
			matched = entry.Name
			matchedCount++
		}
	}
	if matchedCount == 1 {
		return matched
	}
	if matchedCount > 1 {
		return ""
	}
	// The observed name is absent from the registry: the session is using
	// something other than every published profile, which is an observation and
	// therefore a definite negative for each row.
	return currentName
}

// modelInstructionArgs builds the provider argv for one registered instruction.
//
// Every instruction this executable invokes goes through the same provider surface,
// so the argv shape is built in one place. A second copy would let the two call
// sites drift in flag order or in the payload envelope, and the drift would only
// appear as a provider parse failure at runtime.
//
// The process identifier travels with the session identifier whenever the caller
// knows it. One session can own several workspace rows, and the provider refuses an
// ambiguous target rather than choosing a row, so a session identifier alone is not
// an exact target. A non-positive pid omits the flag, which keeps the session-only
// form available for a caller that genuinely has no row.
//
// isTask selects the task stdout kind. It is not optional in practice: a member
// agent writes only `.task.stdout`, so omitting the flag makes the provider report
// `target_not_found` for a row that exists and is alive.
func modelInstructionArgs(sessionID string, pid int64, isTask bool, instruction string, args []string) ([]string, error) {
	document, err := json.Marshal(map[string]any{
		"instruction": instruction,
		"args":        args,
	})
	if err != nil {
		return nil, fmt.Errorf("encode %s instruction: %w", instruction, err)
	}
	return append(modelInstructionSelector(sessionID, pid, isTask), "-a", string(document), "--json"), nil
}

// modelInstructionKwargs builds the provider argv for one instruction whose
// parameters are named rather than positional.
//
// The provider forwards `args` as positional arguments and `kwargs` as keyword
// arguments, so the two forms reach the instruction differently. A named
// parameter must use this form: `agent.tokens` reads its `json` flag from the
// named segments, and a positional spelling would depend on the instruction
// accepting extra positional arguments at all.
//
// The argv shape is built here rather than at the call site for the same reason
// as modelInstructionArgs: one spelling, so two call sites cannot drift in flag
// order or in the payload envelope.
func modelInstructionKwargs(sessionID, instruction string, kwargs map[string]string) ([]string, error) {
	document, err := json.Marshal(map[string]any{
		"instruction": instruction,
		"kwargs":      kwargs,
	})
	if err != nil {
		return nil, fmt.Errorf("encode %s instruction: %w", instruction, err)
	}
	return []string{"runtime", "control", "call_instruction", "-s", sessionID, "-a", string(document), "--json"}, nil
}
