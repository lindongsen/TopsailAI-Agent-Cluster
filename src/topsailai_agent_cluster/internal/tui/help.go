package tui

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

const (
	ListHelpDescription = "list sessions from endpoints that are online; an offline endpoint is not queried and is reported once as a hidden count, so use --all to include it; use --clean to omit an online endpoint that failed to report; diagnostics still go to stderr"
	// commandPrefixHelp documents the optional command-word prefix once, so the
	// operator learns that "/send" and "send" are the same command.
	commandPrefixHelp = "Command prefix: a leading / on the command word is optional, so /send and send are the same command; it never changes argument text, and cd / still means the workspace root."
	// qualifierHelpParameter documents --qualifier once, because every standalone
	// action command accepts it for the same reason: one provider session ID can
	// own several inventory rows, and the qualifier is what selects one of them
	// without a cluster resource ID lookup.
	qualifierHelpParameter = "--qualifier <value>: select one row when the target token matches several inventory rows, by the provider session qualifier the candidate list prints, such as task; a qualifier that leaves several rows is still refused with the remaining candidates, and one that no row carries is refused with the rows that exist"
)

type commandHelp struct {
	syntax      string
	description string
	parameters  []string
	examples    []string
}

var fieldHelp = []string{
	"NO: display row number from the most recently rendered list; use cd <no> to enter that session.",
	"SESSION_STATUS: provider-reported lifecycle state, such as running, stopped, or failed; the column is shown only when colour is disabled, because an enabled table colours the whole data row by that state.",
	"SESSION_NAME: session display name; empty when the provider did not report one. A [drive] prefix means the Provider verified a running drive controller for that session; it refers to the controller rather than the session lifecycle state, so a waiting-input session can keep the marker. Unverified, stale, exited, failed, none, unknown, and absent drive observations add no marker; use drive status or info for their detail.",
	"SESSION_ID: provider-native session ID; empty when the provider did not report one. The interactive table hides this column because the value is long and opaque, so select a session by its row number or name; the standalone list command still prints it, and logs, stop, drive and the standalone show command still accept it as a selector.",
	"MSG: inbound/outbound message counts for the session, read live from the provider rather than carried in the persisted inventory; a dash means the counts were never measured, which is not the same as zero. Inbound is printed first because it is the count the operator contributed, and outbound second because it is what the agent spent on the model; the two are printed together because either one alone is misleading, since many inbound with no outbound means the session is waiting for a reply while the reverse cannot happen. watch caches a count for 30s so a tick reuses a recent measurement instead of reading the provider once per row per tick, so a count shown there can be up to 30s old; list and refresh read it uncached.",
	"LLM: LLM request activity reported by the provider in the persisted inventory: the request rate per minute, then the p95 request duration in seconds, such as 3/m 18s. Only the display rounds the duration to whole seconds; the protocol and the persisted inventory keep milliseconds. A dash means the provider did not measure this session, which is not the same as zero requests: a session with no live process, an agent with no statistics tracker, a timed-out read and an unsupported provider all render as a dash, while a measured rate of zero renders as 0/m. The two parts are printed separately because either can be absent on its own: a tracker can have issued requests but completed no sample, so the rate is real while the p95 has no value. When any trailing-five-minute failure count is non-zero, the cell appends ERR/5m:<request>,<tool>,<content>, the request-failure, tool-call-failure and content-mistake counts in that order, such as ERR/5m:2,3,4; a count that was not measured occupies its position as 0 once the suffix is shown, and the suffix is omitted when all three measured counts are zero. On color-capable output the complete suffix is red while the rate and duration keep the row color. The column is a read projection of the persisted inventory and never reads the provider on demand, so it costs no provider call per render. Below the table one dim summary line aggregates the same column over the running sessions only, because a session that is not running issues no model requests: it sums the measured rates, and reports the arithmetic mean of the running sessions' p95 values together with their maximum and minimum, so the spread stays visible while the avg label keeps clear that a mean of quantiles is not a merged quantile; it reads LLM(rpm=<sum>,p95avg=<seconds>s,p95max=<seconds>s,p95min=<seconds>s) and omits a component no running row measured.",
	"MODEL: model name the provider reports this session is using now, read from the persisted inventory. The provider resolves which source wins: it prefers the runtime model observation and falls back to the recorded metafile model name when the runtime value has none, so the column names the model in use rather than a stale record. A dash means the provider reported no model name for this row, which is not a model called \"-\"; a task row reports its own model rather than the manager's. The column is a read projection of the persisted inventory and never reads the provider on demand, so it costs no provider call per render.",
	"CTS: current turn runtime the provider reported for this session, in whole seconds, such as 42s. It is the time the session's current turn has been running, read from the persisted inventory; the protocol and the persisted inventory keep milliseconds and only the display rounds to whole seconds. A dash means no turn is open or the provider could not measure it, which is not a turn that just started: a session with no live process, an idle session and an unsupported provider all render as a dash, while a measured turn of zero seconds renders as 0s. The column is a read projection of the persisted inventory and never reads the provider on demand, so it costs no provider call per render.",
	"PROJECT_WORKSPACE: workspace the session is working on, as reported by the provider; empty when the provider did not report one. It is descriptive report data only and never selects a route, capability, or permission.",
	"ENDPOINT: endpoint hostname, falling back to its display name or ID.",
	"DATA_STATUS: collection result plus freshness qualifiers; base values are ok, failed, partial, unknown, or unrecognized, optionally followed by /stale, /unknown, or /unknown+stale; a trailing parenthesised local-time stamp such as ok (11:58:36) reports the latest successful collection, not the failure start time, and is omitted when no success has been recorded.",
}

// historyFieldHelp documents the history table, which is a different layout from
// the session table: a history row has no generation and no data-status stamp, so
// it must not inherit the session field list. It is kept separate rather than
// merged into fieldHelp because a merged list would describe columns the command
// does not print, which is the same defect as documenting none of them.
var historyFieldHelp = []string{
	"NO: display row number for this history render; use cd <no> to enter that session. History row numbers are a separate namespace from list row numbers, and a history render replaces the list row numbers, so a number typed after history addresses the history table.",
	"STATUS: the provider's own status string for the session, printed as reported and never translated into a cluster state; empty when the provider did not report one. It is provider vocabulary, so it is evidence rather than a cluster lifecycle value.",
	"SESSION_NAME: session display name as reported by the provider; empty when the provider did not report one.",
	"SESSION_ID: provider-native session ID; empty when the provider did not report one. The interactive table hides this column because the value is long and opaque, so select a row by its number or name; the standalone history command still prints it.",
	"PROJECT_WORKSPACE: workspace the session was working on, as reported by the provider; empty when the provider did not report one. It is descriptive report data only and never selects a route, capability, or permission.",
	"CREATED_AT: when the provider recorded the session, as a local date and clock time; a dash means the provider reported no creation time, which is not the same as the epoch. It is the provider's own record timestamp, so it answers when the session started rather than when this cluster observed it.",
	"MODIFIED_AT: when the provider last changed the session record, as a local date and clock time; a dash means the provider reported no update time. It is the provider's own record timestamp, so it is evidence of provider activity, not of cluster collection: a row can be old here while the inventory is fresh.",
	"LIVE: whether the inventory join resolved this history row to a live resource. yes means the row is joined and a process still holds it; no means it is joined and no process holds it, which is the normal state of a finished session; unverified means the inventory reported the session but the Endpoint could not confirm a process holds it, so the row exists and can be resumed but cannot be entered; unjoined means the inventory could not be read at all; ambiguous means the inventory was read and contradicted itself. unjoined and ambiguous are reported separately because they tell the operator different things, and neither is proof that the session is stopped.",
	"RESUMABLE: the adapter verdict on whether this row can be resumed, with the standard reason when it cannot. yes means resume is offered; no means it is refused without a stated reason; no (<reason>) names the blocking reason, such as a live target or an unsupported resource kind. A row that is not resumable is coloured red as a whole row, because the verdict is the row's own state; a resumable row keeps the normal row colour.",
}

// endpointFieldHelp documents the endpoint table. It is a third layout: an
// endpoint row describes a machine rather than a session, so it shares no column
// with either session table.
var endpointFieldHelp = []string{
	"ENDPOINT_ID: the endpoint's stable cluster identity; this is the value other commands accept as an endpoint selector, and it never changes when the machine is renamed.",
	"HOSTNAME: the hostname the endpoint reported; a dash means it reported none, so the endpoint is still addressable by ENDPOINT_ID.",
	"DISPLAY_NAME: the operator-facing name the endpoint reported; a dash means it reported none. It is descriptive only and never a selector.",
	"CONNECTION_STATE: the endpoint's channel state as the Server last observed it, such as online, degraded, offline, or unknown; a dash means no state was recorded. It describes the link, not the agents on that machine, so an offline endpoint says nothing about whether its sessions are still running.",
	"OBSERVED_AT: local clock time of the last observation, as HH:MM:SS; a dash means nothing has been observed yet. It is a time of day without a date, so it answers how fresh the row is rather than when in history it happened.",
	"CAPABILITY_REVISION: the revision the endpoint's Provider declares for its own implementation, copied through unchanged; a dash means it declared none. It is not derived from the capability set, so a changed capability set does not change it, and no admission path compares it against a command's revision: an operation is served when its name and version are still advertised. Read the capabilities API for the actual served surface.",
	"EXPIRES_AT: when a degraded endpoint's retained inventory will be deleted, as a local date and time; a dash means the row is not degraded, so no expiry applies. Only a degraded endpoint has an expiry, because only a degraded endpoint has inventory that is already considered stale.",
}

// modelFieldHelp documents the model catalog table, which is a fourth layout: a
// model profile row describes a selectable preset rather than a session or a
// machine.
var modelFieldHelp = []string{
	"NO: display row number for this catalog render; use it as the profile selector, as in model <no>. Model profile numbers are a separate namespace from list and history row numbers, and a catalog render replaces both, so a number typed after model addresses the catalog.",
	"MODEL: the model profile's display name as the provider reported it; empty when the provider did not report one. A leading \"* \" marks the profile the session is using now, and that marker is display only: the name itself is unchanged, so select a profile by its row number, its bare name, or MODEL_PROFILE_ID, never by the marker. A table with no marked row means the provider did not report which profile is in use, which is stated below the table and is not the same as the session using none of them. It is a selector as well as a label, so a name that matches more than one profile is ambiguous and must be replaced by a row number or MODEL_PROFILE_ID.",
	"AVAILABLE: whether the profile can be selected: yes means it is offered; no means it is refused without a stated reason; no (<reason>) names the blocking reason. An unavailable profile stays in the table because the operator asked which profiles exist, and selecting it is refused with that reason rather than silently omitted.",
	"MODEL_PROFILE_ID: the profile's stable cluster identity; empty when the provider did not report one. The interactive table hides this column because the value is long and opaque, so select a profile by its row number or name; the standalone model command still prints it, and it is the selector that stays valid across catalog renders.",
}

var commandHelpCatalog = map[string]commandHelp{
	"list":            {"list [endpoint] [--clean] [-a|--all] [--full] [--brief] [--model] [--show-endpoint]", ListHelpDescription + "; JSON output (--json/-json) is available only in the standalone non-interactive command", []string{"endpoint: optional endpoint ID filter; naming an offline endpoint explicitly still renders it, because the operator asked for that exact machine", "--clean: omit an online endpoint that failed to report; diagnostics still go to stderr", "-a, --all: include endpoints that are not online; the default omits them because an offline endpoint cannot report, so querying it can only produce a failure that describes the endpoint rather than a defect", "--full: disable truncation; a narrow terminal wraps long cells instead of clipping them", "--brief: print the narrow column set NO, SESSION_NAME, MSG, LLM and CTS; MODEL and ENDPOINT are omitted by default and return only when asked for", "--model: add the MODEL column back to a brief table; it is opt-in because the brief table exists to fit a narrow terminal", "--show-endpoint: add the ENDPOINT column back to a brief table; the spelling avoids the global --endpoint <id> filter, which selects one endpoint rather than a column", "lf: shorthand for list --full", "lb: shorthand for list --brief"}, []string{"list", "list endpoint-1", "list --clean", "list --all", "list -a", "list --full", "list --brief", "list --brief --model", "lf", "lb", "lb --model", "lb --show-endpoint"}},
	"cd":              {"cd [target]", "navigate between workspace, endpoint, and session scopes; bare cd returns to workspace", []string{"target: latest displayed row number, hostname, hostname/endpoint-id, session, hostname/endpoint-id/session, .., or /", "a bare ASCII number is shorthand for cd <number> in workspace and endpoint scope; leading zeros are accepted and the number is temporary; a valid replacement list that fails during loading, rendering, or diagnostics invalidates the previous row numbers; invalid syntax or an invalid scoped filter preserves them", "failed-endpoint placeholders are displayed but cannot be selected; session scope rejects the explicit cd <number> form, and a bare number typed there is message text offered as a send", "after a valid replacement begins, a load, render, or diagnostic failure leaves no selectable row bindings; invalid syntax or an invalid scoped filter is rejected before replacement begins and preserves the previous bindings", "a hostname shared by several endpoints prompts for a numbered choice, a hostname/endpoint-id answer, or cancel; a degraded endpoint is dropped from that choice and refused by name, because its inventory is already deleted, while an offline endpoint stays enterable because navigation sends no frame and its retained inventory is still readable", "entering session scope immediately starts the same live tail as logs -f for the selected session, using the generation the transition validated, so the operator reads output as it is written instead of a snapshot that stops at the moment it was read; any key stops the tail", "when the client cannot stream or the input mode cannot observe a keypress, entering a session renders one bounded output snapshot instead and says so, because a live tail that cannot be stopped is worse than a snapshot; a failed read is reported as a diagnostic and does not change the selected session"}, []string{"cd", "cd 1", "cd /", "cd ..", "cd ai-dev", "cd ai-dev/endpoint-1", "cd res_abc", "cd ai-dev/endpoint-1/res_abc"}},
	"show":            {"show [endpoint-or-session]", "show detailed information for an endpoint or session; defaults to the current scope target, and in workspace scope it renders the table and asks which row to show", []string{"endpoint-or-session: optional endpoint ID, session/resource ID, provider session ID, or a bare list row number", "workspace scope without a selector: the table is rendered and the question names the printed range, so the answer can only be a row that was shown; an empty answer cancels and reports show cancelled, and a table with no row states the remedy instead of asking", "endpoint scope without a selector shows the current endpoint, and session scope without a selector shows the selected session, because the operator already named that target by navigating there", "a bare ASCII number selects the session shown at that row of the most recently rendered list; a numeric token that is not a row number is retried as a provider session ID", "a row with no session identity is an endpoint placeholder row, so show renders that endpoint's detail; a row with no generation is an unverified session and is still readable, because show addresses persisted report data rather than a live process"}, []string{"show", "show 1", "show endpoint-1"}},
	"info":            {"info [session]", "show session detail for one session, including its provider session PID, drive state and drive PID, plus the provider_metadata and provider_runtime sections; defaults to the current session", []string{"session: optional session/resource ID, provider session ID, or a bare list row number; required in workspace scope and rejected when it names an endpoint", "a bare ASCII number selects the session shown at that row of the most recently rendered list; a numeric token that is not a row number is retried as a provider session ID", "read-only: it never changes the selected session, the list row numbers, or any provider state", "provider_pid is the process identity the provider reported for the session; it is display evidence only, so it is never a routing identity, never a generation and never a signal authority, and a provider that reported no PID leaves provider_pid empty instead of printing 0", "the drive fields are the same fields drive status prints, so the two surfaces cannot disagree; an absent observation is reported as drive_state: not_reported, which is not proof that no controller exists", "provider_metadata is the provider's own session record, printed whole and uncurated, so a field the cluster does not model is still visible; a document larger than the configured bound is refused outright rather than shortened, because a partial record presented as complete would hide which fields were dropped", "provider_runtime is the provider's own runtime observation, printed whole and uncurated, so a nested field the cluster does not model is still visible; a provider that observed nothing leaves it empty and the section prints not reported, which is not the same as a provider that reported nothing", "a failed provider read is printed as a section stating the failure, so silence is never mistaken for a provider with no detail to give", "--json: rejected in interactive mode"}, []string{"info", "info 1", "info res_abc"}},
	"start":           {"start <endpoint> <resource> [--profile <id>] [--profile-revision <revision>] [--folder <path>] [--task <text>]", "start an agent through the selected endpoint; interactive mode executes directly and does not support --json", []string{"endpoint: endpoint ID; the interactive wizard lists only online endpoints, because starting an agent sends a frame to the machine, and a bare number resolves against that same list so it can never address a row that was not printed", "resource: compatibility resource identifier", "--profile: launch profile ID (required)", "--profile-revision: launch profile revision (required)", "--folder: working folder; it is required, because the provider refuses an empty folder with agent.start folder is required, and that refusal arrives as effect unknown on a zero exit status rather than as a usage error", "--task: optional literal initial task text; no JSON is required", "without --task and without a positional task: read a multi-line task and finish it with a standalone EOF line or Ctrl+D; the terminator is never part of the task, and the accepted task is echoed verbatim with colour so it can be verified before submission", "an empty multi-line task is rejected instead of submitting nothing", "after a completed start: force one collection for the selected endpoint, then start the same live tail as logs -f for the session that appeared, so the new session is watched without typing logf; the tail is armed after the collection because the launched session generation is minted by it, and any key stops it", "no tail is armed when no session appeared yet, when more than one appeared, when the generation is unverified, or when the client cannot stream; the reason is reported as a diagnostic, and a client that cannot stop a tail renders one bounded snapshot instead", "--json: rejected in interactive mode"}, []string{"start", "start endpoint-1 ignored-resource --profile profile-1 --profile-revision revision-1", `start endpoint-1 ignored-resource --profile profile-1 --profile-revision revision-1 --task "summarize the open issues"`}},
	"resume":          {"resume [-s <session_id>] [row|session]", "resume a stopped session selected from the most recently rendered table, or named by session ID in endpoint scope; the endpoint must prove from a complete fresh inventory that the session has no live generation", []string{"-s <session_id> (or --session <session_id>): name the provider session identifier directly, accepted only in endpoint scope; the client does not check whether the session exists, because the operator named the exact target and the endpoint mints the mapping when the command arrives", "row: bare row number from the most recently rendered table, either the list or the history table; omitted only when exactly one listed session is unknown, because that is the only case where the choice is unambiguous", "session: session/resource ID, provider session ID, or display name, accepted only in endpoint scope; the operator already named one machine, so the exact target is unambiguous and the row-number, unknown-state and generation rules do not apply", "a named session skips the client-side absence recheck, because the operator stated the target explicitly; the endpoint still inspects the provider before invoking it, so a live target is rejected there with target_still_active, and the provider refuses it again on its own liveness check", "a list row is accepted only when the provider reported the session as unknown and reported no generation, because that is the only case where a session is visible but cannot be entered", "a history row is accepted only when the adapter reports it as resumable; a read-only row, or a row the adapter reports as non-resumable, is rejected with the adapter's reason", "a live row is rejected instead of resumed; run list or history again to refresh the row numbers", "a bare resume with no unknown session, or with several unknown sessions, is rejected and names the candidate row numbers", "a numeric token that names no rendered row is retried as a provider session ID in endpoint scope, because provider identifiers are numeric strings", "a flag and a positional argument are mutually exclusive, because they are two ways to name one target; an unknown flag is rejected with the usage line so a typo cannot resume a different session", "after a completed resume: force one collection for the resumed endpoint, then enter the resumed session scope and start the same live tail as logs -f, so the operator does not type cd afterwards; the entry happens after the collection because resume submits no generation, so the generation is minted by the collection, and any key stops the tail", "no entry happens when the receipt proves the effect was not applied, when the collection fails, when the session is not visible yet, when its generation is unverified, or when the client cannot force a collection; the reason is reported as a diagnostic, the scope is left unchanged, and the accepted resume still stands", "--json: rejected in interactive mode"}, []string{"resume", "resume 3", "resume 20261013131753", "resume -s 20261013131753"}},
	"stop":            {"stop [session]", "stop a session after confirmation; session scope stops the selected session", []string{"session: optional session/resource ID, provider session ID, or a bare list row number; required outside session scope and rejected inside it", "a bare ASCII number selects the session shown at that row of the most recently rendered list; a numeric token that is not a row number is retried as a provider session ID", "workspace scope resolves the row's own endpoint; a token matching sessions on several endpoints is rejected", "--json: rejected in interactive mode"}, []string{"stop", "stop 1", "stop res_abc"}},
	"clean":           {"clean <row|session>", "delete provider-owned expired artifacts for one exact session after confirmation", []string{"session: session/resource ID, provider session ID, or a bare list row number", "a bare ASCII number selects the session shown at that row of the most recently rendered list; a numeric token that is not a row number is retried as a provider session ID", "workspace scope resolves the row's own endpoint; a token matching sessions on several endpoints is rejected", "the adapter requires the provider's exact session ID and PID and never retries with a weaker selector", "available only in workspace and endpoint scope", "--json: rejected in interactive mode"}, []string{"clean 1", "clean res_abc"}},
	"btw":             {"btw [text]", "inject context into the selected session; a bare btw reads a multi-line context block", []string{"text: literal context text; no JSON is required", "without text: read a multi-line context block and finish it with a standalone EOF line or Ctrl+D; the terminator is never part of the context", "an empty multi-line context block is rejected instead of submitting nothing", "submitted directly without a confirmation question, because the command word and the text are already stated", "after a completed btw: start the same live tail as logs -n 10 -f, so the tail reads the 10 most recent lines instead of the REPL budget; the tail opens on the next prompt and any key stops it, and a failure is reported as a diagnostic and never turns the accepted injection into a failure", "when the client cannot stream or the input mode cannot observe a keypress, the tail degrades to one bounded output snapshot that reads the same 10 lines and says so, because a live tail that cannot be stopped is worse than a snapshot", "--json: rejected in interactive mode"}, []string{"btw the deployment notes are in docs/", `btw {"text":"context"}`}},
	"interrupt":       {"interrupt [soft|hard] [message]", "request a soft or hard execution interrupt for the selected session", []string{"soft|hard: action word; hard is the default when it is omitted", "message: optional literal message; both actions accept one", "--json: rejected in interactive mode"}, []string{"interrupt", `interrupt soft "stop and summarize now"`, "interrupt hard"}},
	"ctl":             {"ctl [action] [key=value ...] | ctl.<action> [key=value ...]", "send one provider control action to the selected session; the action list is rendered from the capabilities the endpoint advertises, so an unsupported action is never offered", []string{"action: advertised control action name, or its number in the rendered list; empty prompts for the action", "ctl.<action>: dotted spelling that names the action in the command word, so the action prompt is skipped", "key=value: optional parameters separated by spaces; empty sends no parameters, and a bare word without = is rejected", "a value is read as a JSON scalar when it is one, so 300 is a number and true is a boolean; wrap it in double quotes to send the literal text", "when no parameter is supplied the prompt asks for them, so no JSON document is ever typed in interactive mode", "the action is a mutating request and needs explicit confirmation", "--json: rejected in interactive mode"}, []string{"ctl", "ctl heartbeat", "ctl.heartbeat", "ctl pause reason=maintenance", `ctl.pause reason=maintenance timeout_seconds=300`}},
	"drive":           {"drive [start|stop|status] [session]", "manage the resident driver of one session; a driver injects input on the operator's behalf and is not the agent, so drive stop leaves the agent running", []string{"start: start a driver for the target session; the driver runs autonomously and needs explicit confirmation", "stop: stop only the driver controller; the agent keeps running", "status: report the standard drive state from the persisted inventory; it never probes the provider", "an omitted action reports status, so a bare drive never mutates anything", "session: optional session/resource ID, provider session ID, or a bare list row number; required outside session scope and rejected inside it", "a bare ASCII number selects the session shown at that row of the most recently rendered list; a numeric token that is not a row number is retried as a provider session ID", "workspace scope resolves the row's own endpoint; a token matching sessions on several endpoints is rejected", "--json: rejected in interactive mode"}, []string{"drive", "drive 1", "drive res_abc", "drive status 1", "drive start 1", "drive stop res_abc"}},
	"logs":            {"logs [-n <lines>] [-f|--follow] [session]", "show bounded output for one session, or stream it until a key is pressed", []string{"-n, --lines: maximum number of trailing output lines to show; defaults to the REPL budget, which is 0300 unless the startup --lines option set 0100-1000", "-f, --follow: stream new output records until any key is pressed; the stream is bound to the session generation resolved now, so a replaced session is never followed", "session: optional session/resource ID, provider session ID, or a bare list row number; defaults to the current session in endpoint and session scope, and is required in workspace scope", "workspace scope: a row number selects from the rendered table, whose rows already carry their own endpoint, so no cd is needed; a literal session ID is resolved across every endpoint, and one matching sessions on several endpoints is refused instead of guessed", "a list row is readable even when it has no generation or is unverified, because an output read addresses persisted provider data rather than a live process; unlike cd, logs reads both live and unverified sessions, and an unverified row is read with an empty generation", "a bare ASCII number selects the session shown at that row of the most recently rendered list; a numeric token that is not a row number is retried as a provider session ID", "logf: shorthand for logs -f, so follow is implied and needs no flag; every other argument is accepted unchanged, and a repeated follow flag is still rejected"}, []string{"logs", "logs -n 0250", "logs 1", "logs res_abc", "logs -f", "logs --follow 1", "logf", "logf -n 0250"}},
	"events":          {"events [--max-events N] [--event-types P] [--exclude-event-types P] [--all] [-f|--follow] [session]", "stream provider events for one session until a key is pressed, or until a bounded count is reached", []string{"the provider event channel has no replay, so this is not a history query: a bounded read reports what happens next, up to the event count or the budget, and an empty result means nothing happened while watching rather than nothing ever happened", "-f, --follow: stream until any key is pressed; a dropped link resumes from the current moment, so the events produced while the link was down are lost and the stream never claims to be complete", "--max-events N: stop after N events; mutually exclusive with --follow, because one stops after a count and the other never stops", "the default view hides the provider's high-volume tool-call payload events, so a stream is readable without asking; the reduced view is always announced once per stream, and --json carries the same fact as a field because a machine consumer cannot see that line", "--all: show every event type, including the tool-call payload events the default view hides", "--event-types P: comma-separated inclusion filter; it replaces the default view rather than narrowing it, because an operator who names the types they want has stated what they want to see", "--exclude-event-types P: comma-separated exclusion filter; it composes with the default view instead of replacing it, so the provider's own exclusions still apply", "session: optional session/resource ID, provider session ID, or a bare list row number; defaults to the current session in endpoint and session scope, and is required in workspace scope", "unlike logs, this command needs a verified generation, because the event channel addresses a live process; a row whose liveness was not verified is refused with the real reason and a logs hint, never with an empty stream", "a bare ASCII number selects the session shown at that row of the most recently rendered list; a numeric token that is not a row number is retried as a provider session ID"}, []string{"events", "events -f", "events --max-events 20", "events --all", "events --event-types tool_call.start,tool_call.end", "events --exclude-event-types llm.delta", "events 1"}},
	"project":         {"project [endpoint] | project add <folder> [name] | project remove [<row|project-id>]", "list the managed projects of one endpoint as standard Project resources, or register and remove one registry entry; the catalog is a live provider read", []string{"endpoint: optional endpoint ID or hostname; defaults to the current endpoint, and workspace scope prompts when omitted", "PROJECT_ID is the opaque Cluster identity; provider row numbers and registry files are never identities. The interactive table hides this column because the value is long and opaque, so select a project by its row number; the standalone project command still prints it, and project remove still accepts it as a selector", "add: registers one folder in the endpoint's project registry; the folder must resolve inside the endpoint's configured project root, and an endpoint with no configured root refuses with project_root_unconfigured", "remove: deletes one registry entry only; the folder on disk is never deleted, and the confirmation says so", "project remove with no selector: render the endpoint project catalog and ask which entry to remove, so the operator sees what is registered before choosing; an empty answer keeps the registry unchanged", "a row number resolves against the catalog the operator last saw, so run project first; a project ID is resolved against a fresh catalog read", "both mutations are mutating and ask for confirmation, and both require the control scope on the endpoint", "--json: rejected in interactive mode"}, []string{"project", "project endpoint-1", "project ai-dev", "project add /work/gamma gamma", "project remove 2", "project remove prj_alpha"}},
	"history":         {"history [endpoint]", "read bounded provider session history for one endpoint and render it as a numbered table; the result is a live provider read, never a persisted projection", []string{"endpoint: optional endpoint ID or hostname; defaults to the current endpoint, and workspace scope prints the numbered online endpoints and reads one answer, because a history query is a live provider read that a disconnected machine can only fail", "a hostname shared by several endpoints is rejected with the candidate list", "history row numbers are a separate namespace from list row numbers, and a history render replaces the list row numbers", "a row that the inventory join could not resolve to a live resource and generation cannot be entered with cd; it is reported instead of fabricating a generation", "--json: rejected in interactive mode"}, []string{"history", "history endpoint-1", "history ai-dev"}},
	"messages":        {"messages [-c N] [-t N] [session]", "read one session's conversation; messages are persisted provider data, so a stopped session can still be read", []string{"session: optional provider session ID or a bare row number; defaults to the current session, and workspace scope requires it", "a bare ASCII number selects the row shown at that row of the most recently rendered table, either the list or the history table; a numeric token that is not a row number is retried as a provider session ID", "a list row is readable even when it has no generation or is unverified, because a conversation read addresses persisted provider data rather than a live process", "workspace scope resolves the row's own endpoint; a token matching sessions on several endpoints is rejected", "unlike cd and resume, this command reads both live and stopped sessions, because it addresses persisted provider data rather than a live process", "read-only: it never changes the selected session, the list row numbers, or the history row numbers, so several rows can be read in sequence", "--max-chars N (or -c N): shorten each message body to N characters and mark it with an ellipsis; the word and token counts still describe the whole message, because they are measured before the bound is applied", "--max-tokens N (or -t N): shorten each message body to N model tokens and mark it with an ellipsis; the default is 5000, so a long conversation is bounded without asking, and 0 means no token bound; the token count in the header still describes the whole message, because it is measured before the bound is applied", "both bounds apply together, and the tighter one wins for a given body; a body shortened by either bound is marked with the same ellipsis", "the block layout is this cluster's own presentation and is not a copy of the provider's human-readable format; a provider's layout is presentation, so it must not shape what the cluster shows", "a structured body is rendered as readable text rather than raw JSON, whatever the message role or type, and the bound is applied to that rendered text so a bounded body stays readable", "a bounded window is always labelled; a shortened conversation is never presented as complete", "--json: rejected in interactive mode"}, []string{"messages", "messages 3", "messages 20261013131753", "messages -c 2000 3", "messages -t 500 3"}},
	"model":           {"model [session] [profile] | model set [<row|model-profile-id>]", "list the models one endpoint offers to launches and mark the one in use, declare which one a launch from this endpoint should use, list the model profiles one session can select, or apply one profile to that session; every read is a live provider query, never a persisted projection", []string{"with no argument outside session scope: read the endpoint model registry, which lists the models a launch from this endpoint can use and marks the one a launch would use now; workspace scope asks which endpoint to read, because a registry belongs to one machine, and endpoint scope reads the current one", "with no argument in session scope: list the profiles of the current session, because the scope already names the session", "model set with no selector: render the endpoint model registry and ask which model a launch from this endpoint should use, so the operator sees what the machine offers before choosing; an empty answer keeps the current launch default", "model set <row|model-profile-id>: declare that model without asking; it changes a machine-wide declaration rather than a running process, so it takes no session and is refused in session scope, where model <profile> already applies a profile to the session", "model set resolves a bare number against the registry the operator last saw, and resolves a model_profile_id or a display name against a fresh registry read; a number that is not in the last rendered registry is rejected and never retried as an identifier, so a request can never address a model the operator did not see", "model set is mutating and asks for confirmation; it refuses an unavailable model before asking, so a refusal proves nothing was written", "model set drops the rendered registry row numbers after a change, because the table the operator saw no longer describes the machine", "session: optional session/resource ID, provider session ID, or a bare list row number; defaults to the current session in session scope, and outside session scope a token is required to read a session catalog", "profile: optional profile row number, model_profile_id or display name; a profile selector only resolves against the catalog the operator last saw, so run model first", "in session scope a bare number is a profile selector, because the scope already names the session; outside session scope a number is a session token, because a provider session ID may itself be all digits", "the registry states where the selection came from, because a machine that resolves a model per project folder can use different models in different folders; a machine-wide default and a folder override are therefore reported as different sources instead of one value being presented as the whole truth", "an endpoint whose selection cannot be resolved is reported as such, and an endpoint with no registry-capable adapter is reported as an integration gap instead of an empty registry", "a profile number that is not in the last rendered catalog is rejected and never retried as an identifier, so a request can never address a profile the operator did not select", "model profile numbers are a separate namespace from list and history row numbers, and a catalog or registry render replaces both; a registry render records its own row numbers because model set selects from them", "applying a profile is mutating and asks for confirmation; it carries the session generation, so a replaced session is refused instead of retargeted", "an unavailable profile stays in the table with its standard reason, because the operator asked which profiles exist, and selecting it is refused with that reason", "an empty catalog or an empty registry is a real answer and is stated plainly; an endpoint with no capable adapter is reported as an integration gap instead, never as an empty table", "a bounded provider window is always labelled; a shortened catalog or registry is never presented as complete", "--json: rejected in interactive mode"}, []string{"model", "model 1", "model res_abc", "model 2", "model res_abc 2", "model set", "model set 1", "model set mp_alpha"}},
	"profile":         {"profile [endpoint]", "list the launch profiles one endpoint offers to launches, with the launch profile ID and revision that start requires; the read is a live provider query, never a persisted projection", []string{"endpoint: optional endpoint ID or unique hostname; workspace scope asks which endpoint to read, because a launch profile belongs to one machine, and endpoint scope reads the current one", "launch_profile_id: the opaque Cluster identity to pass to start --profile; it is minted by the endpoint on demand, so it is read live rather than cached", "revision: the launch profile revision to pass to start --profile-revision; it is printed beside the profile because start requires the two as one pair, and a revision read from elsewhere could combine two values that were never offered together", "an endpoint with no start-capable adapter is reported as a configuration fact instead of an empty table, because the remedy is to configure an adapter rather than to retry", "an empty catalog is a real answer and is stated plainly, never as an empty table that looks like a rendering fault", "--json: rejected in interactive mode"}, []string{"profile", "profile endpoint-1"}},
	"personalization": {"personalization [endpoint]", "show the markdown one endpoint injects into an agent's system prompt at startup, with each configured file's path, size and readability, followed by the content of every readable file; the read is a live endpoint read of the endpoint's own configuration, never a persisted projection", []string{"endpoint: optional endpoint ID or unique hostname; workspace scope asks which endpoint to read, because personalization belongs to one machine, and endpoint scope reads the current one", "the files are the endpoint's own PERSONALIZATION_FILES configuration, so the read answers what this machine injects rather than what a provider offers", "a file that cannot be read is reported with its reason and never aborts the document, because one bad path must not hide the files that are readable", "an endpoint with no configured file is a real answer and is stated plainly, never as an empty table that looks like a rendering fault", "a file larger than the endpoint's bound is reported as truncated and labelled, never as a complete body", "--json: rejected in interactive mode"}, []string{"personalization", "personalization endpoint-1"}},
	"send":            {"send [text]", "send a message to the selected session; an explicit text submits directly, and only a bare send reads a multi-line message and asks for confirmation", []string{"text: message text, or a JSON object with a text field; an explicit text is submitted without a confirmation question, because the command word and the payload are already stated", "without text: read a multi-line message and finish it with a standalone EOF line or Ctrl+D; the terminator is never part of the message", "a bare send echoes the assembled block verbatim and then asks send.confirm[y/N]> before submitting, because the block was never shown as a whole; the echo keeps the block's own line breaks so the operator verifies exactly what is sent, and an empty multi-line message is rejected instead of submitting nothing", "after a completed send: start the same live tail as logs -n 10 -f, so the tail reads the 10 most recent lines instead of the REPL budget, then force one collection for the selected endpoint and revalidate only the selected session, so a later list reads a newer document; the tail opens on the next prompt and any key stops it, and both steps are reported as diagnostics and never turn the accepted send into a failure", "when the client cannot stream or the input mode cannot observe a keypress, the tail degrades to one bounded output snapshot that reads the same 10 lines and says so, because a live tail that cannot be stopped is worse than a snapshot"}, []string{`send hello world`, `send {"text":"hello"}`}},
	"endpoints":       {"endpoints [endpoint-id]", "list every registered endpoint with its connection state, observation time and capability revision; JSON output (--json) is available only in the standalone non-interactive command", []string{"endpoint-id: optional endpoint ID filter; an unknown filter renders an empty table", "read-only: it never forces provider discovery and never changes the list row numbers"}, []string{"endpoints", "endpoints endpoint-1"}},
	"status":          {"status <command-id>", "show the durable result of a command", []string{"command-id: submitted command identifier"}, []string{"status cmd_123"}},
	"refresh":         {"refresh [endpoint] [-a|--all]", "force a fresh collection for online Endpoints and wait for it to be committed, then render the committed inventory", []string{"endpoint: optional exact Endpoint ID; an explicit Endpoint is attempted even when it is offline", "-a, --all: include Endpoints that are not online; the default skips them without issuing a request"}, []string{"refresh", "refresh endpoint-1", "refresh --all"}},
	"watch":           {"watch [interval] [--force] [-a|--all] [-t|--trigger[=<path>]] [-b|--bell]", "re-render the list on a timer until any key is pressed; it collects once immediately on start, the default re-reads the persisted inventory every 5s, and --force performs a forced collection with a 10s floor; --trigger runs a script when a session starts waiting for input, and --bell rings the terminal bell on any state change", []string{"interval: optional positive duration, such as 5s or 500ms; the projection mode requires at least 1s", "--force: perform a forced Endpoint collection on every tick instead of re-reading the persisted inventory; requires at least 10s because each tick launches one provider discovery per selected Endpoint", "-a, --all: include Endpoints that are not online; the default skips them without issuing a read or forced-collection request", "-t, --trigger: run a script when a session changes from running to waiting_input; a bare flag uses the default script, and -t=<path> or --trigger=<path> names one explicitly", "the default script is $HOME/.topsailai/topsailai-agent-cluster.on-state-change.trigger; a missing default script is reported once and is not an error, while an explicit path that is missing or not executable is refused", "the script receives AGENT_CLUSTER_EVENT, AGENT_CLUSTER_STATE, AGENT_CLUSTER_PREVIOUS_STATE, AGENT_CLUSTER_ENDPOINT_ID, AGENT_CLUSTER_CLUSTER_SESSION_ID, AGENT_CLUSTER_PROVIDER_SESSION_ID, AGENT_CLUSTER_SESSION_NAME, AGENT_CLUSTER_PROVIDER_GENERATION, AGENT_CLUSTER_ADAPTER_ID, AGENT_CLUSTER_PROJECT_WORKSPACE, AGENT_CLUSTER_UNVERIFIED, AGENT_CLUSTER_STALE and AGENT_CLUSTER_OBSERVED_AT_MS, and inherits no other variable, so a script never receives a cluster credential", "the script runs directly without a shell, in its own process group, with a 5s timeout; its output never reaches the terminal, and a failure is reported once instead of being retried", "two watch instances armed on the same trigger script do not both run it: before a script runs the instance takes a non-blocking exclusive operating-system file lock on a lock file beside the trigger script, so the lock follows the configured trigger path; the instance that wins the lock runs the script, an instance that finds the lock held skips the transition silently with no diagnostic, no retry and no wait, and the kernel releases the lock when the holding process dies", "a trigger fires only on a real transition: the first observation of a session and a changed provider generation only record a baseline, so starting the loop never fires a script for a session that was already waiting", "-b, --bell: ring the terminal bell once on any state change, which is a wider rule than --trigger; it is written by the editor to the operator's own terminal, so it works over ssh, while a trigger script's output is captured and never reaches the terminal", "the bell rings once per tick even when several sessions changed, because three bells in a row cannot be told apart from one event ringing three times", "the first collection only records a baseline, so arming the loop never rings for sessions that were already there; a session that appears later, and a session whose provider generation was replaced, both ring because the table gained a row the operator has not seen", "a tick that prints nothing still rings when a change was observed, because the bell answers whether something changed while the suppression answers whether the table looks different", "the bell is a terminal BEL byte, so whether it is heard or shown as a flash is decided by the operator's own terminal; a multiplexer such as tmux or screen may swallow a bell from a window that is not current", "the delay is the Endpoint collection interval, not the watch interval, and a transition that completes between two collections is never observed", "the first table is printed immediately, before the first tick, so the current inventory appears at once", "the table layout is re-read on every render, so resizing the terminal during the loop is honoured on the next tick", "the MSG counts are read live and cached for 30s, so a tick reuses a recent measurement instead of reading the provider once per row per tick; a row whose counts were never measured renders -", "any keypress stops the loop before the key is applied", "a refresh that changes the row set prints one rebinding diagnostic, so a row number never changes silently", "an online endpoint that fails to report is named beside the table instead of replacing it, so one unexpected failure never hides the endpoints that answered", "unavailable in session scope, because a forced refresh can invalidate the pinned session", "--json: rejected in interactive mode"}, []string{"watch", "watch 2s", "watch --all", "watch --force", "watch 10s --force --all", "watch --trigger", "watch -t", "watch 2s --trigger=/path/to/script", "watch 2s -t=/path/to/script", "watch --bell", "watch -b", "watch 2s -t -b"}},
	"help":            {"help [command]", "show the command overview or detailed help for one command", []string{"command: optional command name, or scope for the scope model"}, []string{"help", "help list", "help scope"}},
	"quit":            {"quit", "leave interactive mode; outside workspace scope it returns to workspace scope instead", nil, []string{"quit", "q"}},
	"exit":            {"exit", "leave interactive mode from every scope", nil, []string{"exit"}},
}

var commandHelpOrder = registeredCommandNames()

// registeredCommandNames derives help ordering from the command registration matrix.
func registeredCommandNames() []string {
	names := make([]string, 0, len(commandScopeMatrix))
	for _, rule := range commandScopeMatrix {
		names = append(names, rule.Name)
	}
	return names
}

// scopeHelpOrder is the fixed group order used by the scope-grouped overview.
var scopeHelpOrder = []ScopeKind{ScopeWorkspace, ScopeEndpoint, ScopeSession}

// scopeCommandDescriptions holds per-scope wording only. Availability always
// comes from commandScopeMatrix so the two can never disagree.
var scopeCommandDescriptions = map[ScopeKind]map[string]string{
	ScopeWorkspace: {
		"list":            "list sessions across all endpoints",
		"endpoints":       "list every registered endpoint with its connection state and freshness",
		"cd":              "navigate to an endpoint or session",
		"show":            "show endpoint or session details",
		"info":            "show session detail by row number or session ID",
		"history":         "read provider session history for one endpoint and number its rows",
		"project":         "list managed projects for one endpoint",
		"logs":            "show one session's output by row number or session ID; -n <lines> bounds the trailing lines and -f streams until a key is pressed",
		"events":          "stream one session's provider events by row number or session ID; the default view hides tool-call payload events, --all shows them, and -f streams until a key is pressed",
		"messages":        "read one session's conversation by row number or session ID",
		"model":           "list the models one endpoint offers to launches and mark the one in use, declare which one a launch should use with model set, or list the model profiles one session can select by row number or session ID",
		"profile":         "list the launch profiles one endpoint offers to launches, with the launch profile ID and revision that start requires",
		"personalization": "show the markdown this endpoint injects into an agent's system prompt at startup, with each configured file and the content of every readable one",
		"resume":          "resume a stopped session by row number; a bare resume needs exactly one unknown session",
		"stop":            "stop a session by row number or session ID",
		"drive":           "manage a session driver by row number or session ID; drive stop leaves the agent running",
		"status":          "show command result",
		"refresh":         "refresh inventories",
		"watch":           "re-render the list on a timer until any key is pressed; --trigger runs a script when a session starts waiting for input, and --bell rings the terminal bell on any state change",
		"help":            "show help",
		"quit":            "leave interactive mode",
	},
	ScopeEndpoint: {
		"list":            "list sessions in the current endpoint",
		"cd":              "navigate to a session or back to workspace",
		"show":            "show endpoint or session details",
		"info":            "show session detail in this endpoint by row number or session ID",
		"logs":            "show session logs",
		"events":          "stream provider events for one session in this endpoint; the default view hides tool-call payload events, --all shows them, and -f streams until a key is pressed",
		"history":         "read provider session history for the current endpoint and number its rows",
		"project":         "list managed projects for the current endpoint",
		"messages":        "read one session's conversation in this endpoint by row number or session ID",
		"model":           "list the models this endpoint offers to launches and mark the one in use, declare which one a launch should use with model set, or list the model profiles one session can select by row number or session ID",
		"profile":         "list the launch profiles this endpoint offers to launches, with the launch profile ID and revision that start requires",
		"resume":          "resume a stopped session by row number or session ID; a bare resume needs exactly one unknown session",
		"personalization": "show the markdown this endpoint injects into an agent's system prompt at startup, with each configured file and the content of every readable one",
		"stop":            "stop a session in this endpoint by row number or session ID",
		"drive":           "manage a session driver in this endpoint by row number or session ID; drive stop leaves the agent running",
		"status":          "show command result",
		"refresh":         "refresh the current endpoint",
		"watch":           "re-render the endpoint table on a timer until any key is pressed; --trigger runs a script when a session starts waiting for input, and --bell rings the terminal bell on any state change",
		"help":            "show help",
		"quit":            "q: same command; outside workspace scope both return to workspace scope",
		"exit":            "leave interactive mode from every scope",
	},
	ScopeSession: {
		"list":      "list sessions in the current endpoint; an explicit endpoint must match it",
		"cd":        "bare cd or cd /: workspace; cd ..: endpoint; cd <target>: navigate",
		"show":      "show the current session, or an explicit endpoint/session target",
		"info":      "show the current session detail, or another session in this endpoint",
		"logs":      "show current session output, or another session in this endpoint; -n <lines> bounds the trailing lines and -f streams until a key is pressed",
		"events":    "stream the current session's provider events, or another session in this endpoint; the default view hides tool-call payload events, --all shows them, and -f streams until a key is pressed",
		"messages":  "read the current session's conversation; messages are persisted provider data, so a stopped session can still be read",
		"model":     "list the model profiles the current session can select, or apply one by row number; the read is a live provider query, and the launch default is changed with model set outside session scope",
		"send":      "send a message to the current session; an explicit text submits directly, and a bare send asks for confirmation; unrecognized text offers this action",
		"stop":      "stop the current session",
		"btw":       "inject context into the current session",
		"interrupt": "interrupt the current session",
		"drive":     "manage the current session driver; drive stop leaves the agent running",
		"status":    "explicit ID: command result; omitted: last submitted command, otherwise current session state",
		"refresh":   "reload the current endpoint table and revalidate the current session",
		"help":      "show help",
		"quit":      "q: same command; outside workspace scope both return to workspace scope",
		"exit":      "leave interactive mode from every scope",
	},
}

const (
	// helpLineIndent is the leading indent of one command line in a help block.
	helpLineIndent = "  "
	// helpDescriptionGap separates the syntax cell from its description.
	helpDescriptionGap = "   "
	// helpSyntaxColumn caps the aligned description column, so one long syntax
	// never pushes every other description far to the right.
	helpSyntaxColumn = 40
)

// helpColumnWidth returns the description column for one block. A cell wider than
// the cap hangs its description on the next line, so it never widens the column.
// Hanging is only worth it when the over-cap cells are a minority: when most cells
// exceed the cap, hanging would double the block height without aligning anything,
// so the widest cell wins and every description stays inline.
func helpColumnWidth(cells []string) int {
	width := 0
	widest := 0
	overCap := 0
	for _, cell := range cells {
		cellWidth := displayWidth(cell)
		if cellWidth > widest {
			widest = cellWidth
		}
		if cellWidth > helpSyntaxColumn {
			overCap++
			continue
		}
		if cellWidth > width {
			width = cellWidth
		}
	}
	if width == 0 || overCap*2 > len(cells) {
		width = widest
	}
	return width
}

// formatHelpLine renders one aligned help line. A cell that fits the block column
// keeps its description on the same line. A cell wider than the cap keeps the
// description on the next line, indented to the same description column, so one
// long syntax never pushes every other description to the right and every
// description in the block still starts at one column.
func formatHelpLine(cell, description string, width int) string {
	column := helpLineIndent + strings.Repeat(" ", width) + helpDescriptionGap
	if displayWidth(cell) <= width {
		return helpLineIndent + cell + strings.Repeat(" ", width-displayWidth(cell)) + helpDescriptionGap + description
	}
	return helpLineIndent + cell + "\n" + column + description
}

// formatHelpBlock renders one aligned block from parallel cell and description
// slices, so every help surface shares the same column policy.
func formatHelpBlock(cells, descriptions []string) []string {
	return formatHelpBlockAt(cells, descriptions, helpColumnWidth(cells))
}

// formatHelpBlockAt renders one aligned block at an explicit description column,
// so several blocks printed together can share one column instead of each
// choosing its own.
func formatHelpBlockAt(cells, descriptions []string, width int) []string {
	lines := make([]string, 0, len(cells))
	for index, cell := range cells {
		lines = append(lines, formatHelpLine(cell, descriptions[index], width))
	}
	return lines
}

// formatHelpBlockColumns renders one aligned block with an optional middle column,
// such as the scope list in help all. The middle column is padded to its own shared
// width, so the trailing description starts at one column on every line instead of
// shifting with the length of the scope list.
func formatHelpBlockColumns(cells, middles, descriptions []string) []string {
	width := helpColumnWidth(cells)
	middleWidth := 0
	for _, middle := range middles {
		if middleWidth < displayWidth(middle) {
			middleWidth = displayWidth(middle)
		}
	}
	lines := make([]string, 0, len(cells))
	for index, cell := range cells {
		description := descriptions[index]
		if middles[index] != "" {
			description = middles[index] + strings.Repeat(" ", middleWidth-displayWidth(middles[index])) + helpDescriptionGap + description
		}
		lines = append(lines, formatHelpLine(cell, description, width))
	}
	return lines
}

// CommandHelpLines returns the interactive command descriptions in registration order.
func CommandHelpLines() []string {
	cells := make([]string, 0, len(commandHelpOrder))
	descriptions := make([]string, 0, len(commandHelpOrder))
	for _, name := range commandHelpOrder {
		entry := commandHelpCatalog[name]
		cells = append(cells, entry.syntax)
		descriptions = append(descriptions, entry.description)
	}
	return formatHelpBlock(cells, descriptions)
}

var nonInteractiveHelpOrder = []string{"list", "refresh", "project", "history", "messages", "model", "profile", "personalization", "endpoints", "show", "info", "logs", "events", "status", "send", "btw", "interrupt", "ctl", "exec", "start", "resume", "stop", "clean", "drive", "help", "interactive"}

// nonInteractiveHelpAliases maps accepted standalone spellings to the advertised
// command. The advertised list keeps one spelling per surface, while an accepted
// alias still resolves to the same detailed help.
var nonInteractiveHelpAliases = map[string]string{"control": "ctl", logsFollowAlias: "logs", listFullAlias: "list", listBriefAlias: "list"}

// NonInteractiveCommandHelpLines returns only commands dispatched by the standalone CLI.
func NonInteractiveCommandHelpLines() []string {
	cells := make([]string, 0, len(nonInteractiveHelpOrder))
	descriptions := make([]string, 0, len(nonInteractiveHelpOrder))
	for _, name := range nonInteractiveHelpOrder {
		entry := nonInteractiveHelpEntry(name)
		cells = append(cells, entry.syntax)
		descriptions = append(descriptions, entry.description)
	}
	return formatHelpBlock(cells, descriptions)
}

// PrintNonInteractiveCommandHelp renders help matching standalone CLI dispatch and flag placement.
func PrintNonInteractiveCommandHelp(out io.Writer, target string) error {
	target = strings.ToLower(strings.TrimSpace(target))
	if target == "" {
		for _, line := range NonInteractiveCommandHelpLines() {
			if _, err := fmt.Fprintln(out, line); err != nil {
				return err
			}
		}
		return nil
	}
	advertised := target
	if alias, ok := nonInteractiveHelpAliases[target]; ok {
		advertised = alias
	}
	if !containsCommand(nonInteractiveHelpOrder, advertised) {
		return fmt.Errorf("unknown help command %q; available commands: %s", target, strings.Join(nonInteractiveHelpOrder, ", "))
	}
	entry := nonInteractiveHelpEntry(advertised)
	// The standalone surface shares the canonical renderer so a command's help
	// cannot drift between the two surfaces. The scope line is suppressed
	// because the standalone CLI has no scope model. The heading is the spelling
	// the operator typed, so an alias never answers with a name they did not use.
	if err := printCommandDetail(out, target, advertised, entry, false); err != nil {
		return err
	}
	if advertised != target {
		_, err := fmt.Fprintf(out, "Alias of: %s (accepted spelling %q)\n", advertised, target)
		return err
	}
	return nil
}

func containsCommand(names []string, target string) bool {
	for _, name := range names {
		if name == target {
			return true
		}
	}
	return false
}

func nonInteractiveHelpEntry(name string) commandHelp {
	canonical := canonicalCommandName(name)
	entry := commandHelpCatalog[canonical]
	switch name {
	case "start":
		// start only overrode its syntax, so the standalone body inherited the
		// interactive catalog entry: a wizard-only endpoint list, a rejected
		// --json and no --yes, all three false here because the standalone surface
		// has no wizard and does accept --json. The whole body is replaced for the
		// same reason logs and events replace theirs. The --folder wording is the
		// one 95f7897 corrected, kept verbatim because it states a measured fact.
		entry.syntax = "agent-cluster-cli [options] " + name + " <endpoint> <resource> [text]"
		entry.description = "start an agent through one endpoint; the launch profile and its revision are required as one pair, and the folder is required"
		entry.parameters = []string{"endpoint: endpoint ID", "resource: compatibility resource identifier", "--profile: launch profile ID (required)", "--profile-revision: launch profile revision (required)", "--folder: working folder; it is required, because the provider refuses an empty folder with agent.start folder is required, and that refusal arrives as effect unknown on a zero exit status rather than as a usage error", "--task: optional literal initial task text; no JSON is required", "without --task and without a positional task: read a multi-line task from stdin and finish it with a standalone EOF line or Ctrl+D; the terminator is never part of the task, and a positional task suppresses this read entirely; a lone - in either slot means read the task from stdin", "an empty multi-line task is rejected instead of submitting nothing", "--yes: confirm the start, which is required because it launches a provider process", "--json: write the structured receipt instead of the rendered one"}
		entry.examples = []string{"--yes start endpoint-1 ignored-resource --profile profile-1 --profile-revision revision-1 --folder /work/alpha", `--yes start endpoint-1 ignored-resource --profile profile-1 --profile-revision revision-1 --folder /work/alpha --task "summarize the open issues"`}
	case "resume":
		// resume exists on both surfaces, but the standalone form addresses the
		// session by resource ID or by provider session handle because it has no
		// rendered history table, so the syntax and parameters differ from the
		// interactive row-number form. The handle form exists for the same reason it
		// exists interactively: a session the Endpoint has not discovered yet has no
		// cluster resource ID, and that is exactly the session resume is for.
		entry.syntax = "agent-cluster-cli [options] resume <endpoint> <resource> | resume <endpoint> -s <session-id> [--generation <generation>]"
		entry.description = "resume a stopped session identified by resource ID or by provider session ID; the endpoint must prove from a complete fresh inventory that the session has no live generation"
		entry.parameters = []string{"endpoint: endpoint ID", "resource: session/resource ID or provider session ID of the stopped session", qualifierHelpParameter, "-s <session_id> (or --session <session_id>): name the provider session identifier directly, for a session the endpoint has not discovered and therefore has no resource ID for; the client does not check whether the session exists, because the operator named the exact target and the endpoint mints the mapping when the command arrives", "--generation: optional explicit non-live authority evidence; generation is never positional", "a handle and a positional resource are mutually exclusive, because they are two ways to name one target", "--yes: confirm the resume, which is required because it starts a provider process", "--json: write the structured receipt instead of the rendered one"}
		entry.examples = []string{"--yes resume endpoint-1 res_abc", "--yes resume endpoint-1 -s 20261013131753", "--yes resume endpoint-1 -s 20261013131753 --generation gen-1"}
	case "stop":
		// stop only overrode its syntax, so the standalone body inherited the
		// interactive catalog entry: a bare row number, a current-session default
		// and a rejected --json, all three false here because the standalone
		// surface has no rendered table and does accept --json. The whole body is
		// replaced for the same reason logs and events replace theirs.
		entry.syntax = "agent-cluster-cli [options] stop <endpoint> <resource>"
		entry.description = "stop one session after explicit confirmation; the CLI resolves a verified generation because a stop addresses a live process"
		entry.parameters = []string{"endpoint: endpoint ID", "resource: session/resource ID or provider session ID from the persisted inventory; a row number is not accepted, because a row number only exists after an interactive render", qualifierHelpParameter, "--generation: optional explicit override; otherwise the CLI resolves the verified generation from committed inventory", "--yes: confirm the stop, which is required because it terminates a running agent", "--json: write the structured receipt instead of the rendered one"}
		entry.examples = []string{"--yes stop endpoint-1 res_abc"}
	case "clean":
		entry.syntax = "agent-cluster-cli [options] clean <endpoint> <resource>"
		entry.description = "delete provider-owned expired artifacts for one exact session after explicit confirmation"
		entry.parameters = []string{"endpoint: endpoint ID", "resource: session/resource ID or provider session ID from the persisted inventory", qualifierHelpParameter, "--generation: optional explicit non-live authority evidence", "--yes: required confirmation for this destructive operation", "--json: write the structured receipt instead of the rendered one"}
		entry.examples = []string{"--yes clean endpoint-1 res_abc"}
	case "drive":
		// The standalone form has no rendered table and no current session, so it
		// states both mandatory arguments and never accepts a row number: a row
		// number only exists after an interactive render. It also states the
		// confirmation and generation requirements, because a mutating drive
		// action refuses without them and the interactive body does not mention
		// either.
		entry.syntax = "agent-cluster-cli [options] drive <start|stop|status> <endpoint> <session>"
		entry.description = "manage the resident driver of one session; a driver injects input on the operator's behalf and is not the agent, so drive stop leaves the agent running"
		entry.parameters = []string{"start: start a driver for the target session; the driver runs autonomously, so it is mutating and requires --yes; generation is resolved automatically", "stop: stop only the driver controller; the agent keeps running, and the action requires --yes; it uses non-live controller authority and needs no generation", "status: report the standard drive state from the persisted inventory; it never probes the provider, so it takes no generation", "endpoint: endpoint ID", "session: session/resource ID or provider session ID from the persisted inventory", "--qualifier <value>: select one row when the session token matches several inventory rows, by the provider session qualifier the candidate list prints, such as task; drive start and drive stop accept it, and drive status refuses it because it reads the persisted inventory", "--generation: optional explicit override for drive start; drive stop and status need no generation", "--json: write the structured document instead of the rendered one"}
		entry.examples = []string{"drive status endpoint-1 res_abc", "drive status endpoint-1 20261013131753", "--yes drive start endpoint-1 res_abc", "--yes drive stop endpoint-1 res_abc"}
	case "logs":
		// The standalone form has no rendered table and no current session, so it
		// states both mandatory arguments and never accepts a row number. The
		// inherited interactive body advertised a row number, a current-session
		// default and a rejected --json, and all three are false here.
		entry.syntax = "agent-cluster-cli [options] [-n <lines>] [--lines <lines>] [--follow] logs <endpoint> <session>"
		entry.description = "show bounded output for one session, or stream it until the process is interrupted"
		entry.parameters = []string{"endpoint: endpoint ID", "session: opaque session/resource ID from the persisted inventory; a row number is not accepted, because a row number only exists after an interactive render", "-n N (or --lines N): maximum number of trailing output lines; defaults to 100, and stating both spellings with different values is refused instead of resolved by precedence", "-f (or --follow): stream new output records until the process is interrupted; an interrupt is a normal stop, not a failure", "--max-bytes N: bound one followed record; an oversized record is truncated and labelled rather than ending the stream", "logf: shorthand for logs -f, so follow is implied and needs no flag; every other argument is accepted unchanged, and a repeated follow flag is still rejected", "--json: write the snapshot document instead of the rendered text; a failed read exits non-zero instead of printing an empty document"}
		entry.examples = []string{"logs endpoint-1 res_abc", "logs endpoint-1 res_abc -n 50", "logs endpoint-1 res_abc --lines 50", "logs endpoint-1 res_abc --follow", "logs endpoint-1 res_abc -f -n 20"}
	case "events":
		// The standalone form has no rendered table and no current session, so it
		// states both mandatory arguments and never accepts a row number. The
		// inherited interactive body advertised a row number, a current-session
		// default and a rejected --json, and all three are false here.
		// Every placeholder is angle-bracketed, because the standalone help parser
		// derives the command word by skipping fields that start with "-", "[" or
		// "<". A bare "N" or "P" would be read as the command name, so the line would
		// advertise a command called "N]" and the real command would look
		// unadvertised. The logs line uses <lines> for the same reason.
		entry.syntax = "agent-cluster-cli [options] [--max-events <n>] [--event-types <list>] [--exclude-event-types <list>] [--all] [--follow] events <endpoint> <session>"
		entry.description = "stream provider events for one session until the process is interrupted, or until a bounded count is reached"
		entry.parameters = []string{"endpoint: endpoint ID", "session: opaque session/resource ID from the persisted inventory; a row number is not accepted, because a row number only exists after an interactive render", "the provider event channel has no replay, so this is not a history query: a bounded read reports what happens next, and an empty result means nothing happened while watching rather than nothing ever happened", "--max-events N: stop after N events; mutually exclusive with --follow, because one stops after a count and the other never stops", "-f (or --follow): stream until the process is interrupted; an interrupt is a normal stop, not a failure, and a dropped link resumes from the current moment so the events produced while the link was down are lost", "--all: show every event type, including the tool-call payload events the default view hides", "--event-types P: comma-separated inclusion filter; it replaces the default view rather than narrowing it", "--exclude-event-types P: comma-separated exclusion filter; it composes with the default view instead of replacing it", "--max-bytes N: bound one streamed batch; an oversized batch is truncated and labelled rather than ending the stream", "--json: write one JSON object per line, with the reduced-view fact carried as a field because a machine consumer cannot see the terminal notice"}
		entry.examples = []string{"events endpoint-1 res_abc", "events endpoint-1 res_abc --max-events 20", "events endpoint-1 res_abc --follow", "events endpoint-1 res_abc --all", "events endpoint-1 res_abc --event-types tool_call.start,tool_call.end"}
	case "show":
		entry.syntax = "agent-cluster-cli [options] show <endpoint-or-session>"
	case "info":
		entry.syntax = "agent-cluster-cli [options] info <session-id>"
		// The standalone surface has no rendered list and no current session, so
		// the interactive default must not be advertised here.
		entry.description = "show session detail for one session identified by resource ID or provider session ID, including the provider_metadata and provider_runtime sections"
	case "status":
		entry.syntax = "agent-cluster-cli [options] status <command-id>"
	case "list":
		entry.syntax = "agent-cluster-cli [options] [--endpoint <id>] list [--clean] [-a|--all] [--full] [--brief] [--model] [--show-endpoint]"
	case "refresh":
		entry.syntax = "agent-cluster-cli [options] [--endpoint <id>] refresh [endpoint] [-a|--all]"
	case "project":
		entry.syntax = "agent-cluster-cli [options] project <endpoint-id-or-hostname> | project add <endpoint-id-or-hostname> <folder> [name] | project remove <endpoint-id-or-hostname> <project-id>"
		entry.description = "list the managed projects of one endpoint as standard Project resources, or register and remove one registry entry; the catalog is a live provider read"
		entry.parameters = []string{"endpoint-id-or-hostname: endpoint to query; a hostname shared by several endpoints is rejected with the candidate list", "add: register one folder in the endpoint's project registry; the folder must resolve inside the endpoint's configured project root, and an endpoint with no configured root refuses with project_root_unconfigured", "remove: delete one registry entry only; the folder on disk is never deleted", "both mutations are mutating and require the control scope on the endpoint", "--yes: confirm the mutation, which is required for add and remove because both change the endpoint's registry", "--json: write the project catalog document instead of the rendered table"}
		entry.examples = []string{"project endpoint-1", "project ai-dev", "--yes project add endpoint-1 /work/gamma gamma", "--yes project remove endpoint-1 prj_alpha"}
	case "history":
		// history exists on both surfaces, but the standalone form has no current
		// endpoint and no rendered table, so it states the mandatory endpoint
		// argument and writes the joined document instead of a numbered table.
		entry.syntax = "agent-cluster-cli [options] history <endpoint-id-or-hostname>"
		entry.description = "read bounded provider session history for one endpoint; the result is a live provider read, never a persisted projection"
		entry.parameters = []string{"endpoint-id-or-hostname: endpoint to query; a hostname shared by several endpoints is rejected with the candidate list", "--limit: maximum number of history rows returned; 0 keeps the provider's own window and a positive value never raises it", "--json: write the joined history document instead of the rendered table"}
		entry.examples = []string{"history endpoint-1", "history ai-dev"}
	case "messages":
		// The standalone form has no current endpoint and no rendered history
		// table, so it states both mandatory arguments and never accepts a row
		// number: a row number only exists after an interactive render.
		entry.syntax = "agent-cluster-cli [options] messages <endpoint-id-or-hostname> <session-id> [-c N|--max-chars N] [-t N|--max-tokens N]"
		entry.description = "read one session's conversation; messages are persisted provider data, so a stopped session can still be read"
		entry.parameters = []string{"endpoint-id-or-hostname: endpoint to query; a hostname shared by several endpoints is rejected with the candidate list", "session-id: provider session ID; a cluster resource ID is not accepted, because a stopped session has none", "--max-chars N (or -c N): maximum characters per message; 0 keeps the adapter default, a positive value never raises it, and a value above 100000 is rejected rather than clamped so the bound that was honoured is the bound that was asked for", "--max-tokens N (or -t N): maximum model tokens per message; an absent value uses the default of 5000, 0 means no token bound, and a value above 200000 is rejected rather than clamped", "both bounds apply together, so a body is shortened by whichever bound is tighter; the header counts still describe the whole message", "stating both spellings with different values is rejected instead of resolved by precedence, because either choice would silently ignore a bound the operator stated", "--json: write the conversation document instead of the rendered blocks"}
		entry.examples = []string{"messages endpoint-1 20261013131753", "messages ai-dev 20261013131753 --max-chars 2000", "messages ai-dev 20261013131753 -c 2000", "messages ai-dev 20261013131753 --max-tokens 500"}
	case "model":
		// The standalone form has no current endpoint and no rendered table, so
		// it states the mandatory arguments and never accepts a row number: a
		// profile number only exists after an interactive render. The optional
		// third argument applies one profile, and it is named by
		// model_profile_id or display name because no table was rendered here.
		//
		// The two subcommands are the machine-scoped forms the interactive surface
		// reaches with a bare "model" outside session scope and with "model set".
		// They are advertised here because the dispatcher accepts them: a syntax the
		// binary rejects would make this help a promise it cannot keep.
		entry.syntax = "agent-cluster-cli [options] model <endpoint-id-or-hostname> <session-id> [profile] [--duration 13m] | model registry <endpoint-id-or-hostname> | model set <endpoint-id-or-hostname> <model-profile-id-or-name>"
		entry.description = "list the models one endpoint offers to launches and mark the one in use, declare which one a launch from that endpoint should use, list the model profiles one session can select, or apply one profile to that session; every read is a live provider query, never a persisted projection"
		entry.parameters = []string{"endpoint-id-or-hostname: endpoint to query; a hostname shared by several endpoints is rejected with the candidate list", "session-id: session/resource ID or provider session ID; a row number is not accepted, because a row number only exists after an interactive render", "profile: optional model_profile_id or display name; a row number is not accepted here for the same reason, and the selector is resolved against a live catalog read so an unknown profile is rejected instead of submitted", "applying a profile is mutating and requires --yes, and it carries the session generation so a replaced session is refused instead of retargeted", "--duration: optional temporary-selection interval such as 13m, using Go duration syntax; it requires a profile, is capped at 30 days, and the Endpoint restores the previous profile automatically when it expires; omitting it keeps the permanent selection", "registry: read the models a launch from this endpoint can use and mark the one a launch would use now; it addresses the machine, so it takes no session", "set: declare which model a launch from this endpoint should use; it changes a machine-wide declaration rather than a running process, so it takes no session and no generation, and it is mutating so it requires --yes", "set resolves a model_profile_id or display name against a live registry read, so an unknown or unavailable model is refused before anything is submitted; a row number is rejected because no table was rendered here", "--json: write the catalog or registry document instead of the rendered table"}
		entry.examples = []string{"model endpoint-1 res_abc", "model ai-dev 20261013131753", "model endpoint-1 res_abc claude-sonnet", "model endpoint-1 res_abc claude-sonnet --duration 13m", "model registry endpoint-1", "model registry ai-dev", "--yes model set endpoint-1 claude-sonnet"}
	case "endpoints":
		entry.syntax = "agent-cluster-cli [options] [--endpoint <id>] endpoints [endpoint-id]"
	case "send":
		// The standalone entry replaces the interactive parameter list instead of
		// appending to it. The catalog entry rejects --json because the REPL has no
		// machine output, and appending would also repeat the "without text"
		// parameter that the catalog already states.
		entry.syntax = "agent-cluster-cli [options] send <endpoint> <resource> [text]"
		entry.description = "send a message to one session; without text it reads a multi-line message from stdin"
		entry.parameters = []string{"endpoint: endpoint ID", "resource: session/resource ID or provider session ID", qualifierHelpParameter, "text: message text, or a JSON object with a text field; an explicit text still needs --yes, because every mutating command is confirmed on this surface", "without text: read a multi-line message from stdin and finish it with a standalone EOF line or Ctrl+D; the terminator is never part of the message, and a positional text suppresses this read entirely; a lone - means read the message from stdin", "--generation: optional explicit override; when omitted, the CLI resolves the current generation from committed inventory and Endpoint/Provider revalidation still rejects a stale target", "--yes: confirm the send, which is required because it changes provider state", "--json: write the structured receipt instead of the rendered one"}
		// The examples are replaced too, because the catalog examples are the
		// interactive spelling: they carry no endpoint, no resource and no --yes,
		// so a copied standalone invocation would fail on the missing target.
		entry.examples = []string{`--yes send endpoint-1 res_abc "hello world"`, `--yes send endpoint-1 res_abc {"text":"hello"}`, `--yes --generation gen-1 send endpoint-1 res_abc "hello world"`}
	case "profile":
		// The standalone form has no current endpoint, so the endpoint is
		// mandatory here even though the interactive form defaults it. It states
		// the pair start requires, because a caller that reads one value and
		// guesses the other is exactly the failure this command exists to remove.
		entry.syntax = "agent-cluster-cli [options] profile <endpoint-id-or-hostname>"
		entry.description = "list the launch profiles one endpoint offers to launches, with the launch profile ID and revision that start requires; the read is a live provider query, never a persisted projection"
		entry.parameters = []string{"endpoint-id-or-hostname: endpoint to query; a hostname shared by several endpoints is rejected with the candidate list", "launch_profile_id: the opaque Cluster identity to pass to start --profile; it is minted by the endpoint on demand, so it is read live rather than cached", "revision: the launch profile revision to pass to start --profile-revision; it is printed beside the profile because start requires the two as one pair", "an endpoint with no start-capable adapter is reported as a configuration fact instead of an empty table, because the remedy is to configure an adapter rather than to retry", "an empty catalog is a real answer and is stated plainly, never as an empty table that looks like a rendering fault", "--json: write the catalog document instead of the rendered table"}
		entry.examples = []string{"profile endpoint-1", "profile ai-dev"}
	case "personalization":
		// The standalone form has no current endpoint, so the endpoint is
		// mandatory here even though the interactive form defaults it. The
		// parameter list is replaced rather than appended to, because the
		// interactive entry describes a machine-scoped read with a wizard and
		// this surface has neither.
		entry.syntax = "agent-cluster-cli [options] personalization <endpoint-id-or-hostname>"
		entry.description = "show the markdown one endpoint injects into an agent's system prompt at startup, with each configured file and the content of every readable one; the read is a live endpoint read of the endpoint's own configuration, never a persisted projection"
		entry.parameters = []string{"endpoint-id-or-hostname: endpoint to query; a hostname shared by several endpoints is rejected with the candidate list", "the files are the endpoint's own PERSONALIZATION_FILES configuration, so the read answers what this machine injects rather than what a provider offers", "a file that cannot be read is reported with its reason and never aborts the document, because one bad path must not hide the files that are readable", "an endpoint with no configured file is a real answer and is stated plainly, never as an empty table that looks like a rendering fault", "a file larger than the endpoint's bound is reported as truncated and labelled, never as a complete body", "--json: write the personalization document instead of the rendered table"}
		entry.examples = []string{"personalization endpoint-1", "personalization ai-dev"}
	case "btw":
		// btw is the only spelling of context injection, so the standalone entry
		// replaces the interactive parameter list instead of appending to it. The
		// catalog entry rejects --json because the REPL has no machine output, and
		// appending would also repeat the "without text" parameter that the
		// catalog already states.
		entry.syntax = "agent-cluster-cli [options] " + name + " <endpoint> <resource> [text]"
		entry.parameters = []string{"endpoint: endpoint ID", "resource: session/resource ID or provider session ID", qualifierHelpParameter, "text: literal context text; no JSON is required, and an explicit text still needs --yes, because every mutating command is confirmed on this surface", "without text: read a multi-line context block from stdin and finish it with a standalone EOF line or Ctrl+D; the terminator is never part of the context, and a positional text suppresses this read entirely; a lone - means read the context from stdin", "--generation: optional explicit override; when omitted, the CLI resolves the current generation from committed inventory and Endpoint/Provider revalidation still rejects a stale target", "--yes: confirm the injection, which is required because it changes provider state", "--json: write the structured receipt instead of the rendered one"}
		entry.examples = []string{"--yes btw endpoint-1 res_abc the deployment notes are in docs/", `--yes btw endpoint-1 res_abc {"text":"context"}`}
	case "interrupt":
		// interrupt is the only spelling of execution interruption, so the
		// standalone entry replaces the interactive parameter list instead of
		// appending to it. The catalog entry rejects --json because the REPL has
		// no machine output, while the standalone surface accepts it. The action
		// word is a subcommand with its own positional slot, so the message is a
		// separate slot and never has to be prefixed with an action word.
		entry.syntax = "agent-cluster-cli [options] " + name + " [soft|hard] <endpoint> <resource> [message]"
		entry.parameters = []string{"soft|hard: action word; hard is the default when it is omitted", "endpoint: endpoint ID", "resource: session/resource ID or provider session ID", qualifierHelpParameter, "message: optional literal message; both actions accept one, and the cluster forwards it without deciding which action may carry it", "--generation: optional explicit override; when omitted, the CLI resolves the current generation from committed inventory and Endpoint/Provider revalidation still rejects a stale target", "--yes: confirm the interrupt, which is required because it cannot be undone", "--json: write the structured receipt instead of the rendered one"}
		entry.examples = []string{"--yes interrupt endpoint-1 res_abc", "--yes interrupt soft endpoint-1 res_abc", `--yes interrupt soft endpoint-1 res_abc "stop and summarize now"`, "--yes interrupt hard endpoint-1 res_abc"}
	case "ctl":
		entry.syntax = "agent-cluster-cli [options] ctl <endpoint> <resource> <action> [json]"
		// The catalog entry is the interactive spelling, so its parameters
		// describe the REPL form and reject --json. The standalone surface
		// separates the payload by argv position and accepts --json, so both
		// lists are replaced instead of inherited.
		entry.parameters = []string{"endpoint: endpoint ID", "resource: session/resource ID or provider session ID", qualifierHelpParameter, "action: advertised control action name", "json: optional JSON object payload; empty sends no parameters", "--generation: optional explicit override; when omitted, the CLI resolves the current generation from committed inventory and Endpoint/Provider revalidation still rejects a stale target", "--yes: confirm the control action, which is required because it mutates the session", "--json: write the structured receipt instead of the rendered one"}
		entry.examples = []string{"--yes ctl endpoint-1 res_abc heartbeat", `--yes ctl endpoint-1 res_abc pause {"reason":"maintenance"}`}
	case "exec":
		// exec is a standalone-only spelling: it has no interactive command word
		// because the interactive form is the "!" input prefix. It therefore has
		// no scope-matrix entry, and its description is supplied here instead of
		// in the catalog, which must stay one-to-one with the matrix.
		entry.syntax = "agent-cluster-cli [options] exec <endpoint> <resource> -- <argv...> | exec <endpoint> -- <argv...>"
		entry.description = "run one allowlisted command; the argv array is taken from the shell's own word splitting and is never re-tokenized, and the allowlist decision is made by the endpoint. Naming a resource runs the command in that session's working directory; naming only the endpoint runs it on the machine itself, in the endpoint-configured command directory, which is the same form the interactive ! prefix uses in endpoint scope"
		entry.parameters = []string{"endpoint: endpoint ID", "resource: session/resource ID or provider session ID; omit it to run on the endpoint itself", qualifierHelpParameter, "--generation: optional explicit override for a session resource; omitted values are resolved from committed inventory, and the option is refused for endpoint-only execution", "--: separates the target from the argv array", "argv: program and arguments; the program must be allowlisted by the endpoint", "--yes: confirm the command, which is required because it runs a program on the endpoint", "--json: write the structured receipt instead of the rendered one"}
		entry.examples = []string{"--yes exec endpoint-1 res_abc -- git status", "--yes exec endpoint-1 res_abc -- ls -la", "--yes exec endpoint-1 -- git status"}
	case "help":
		entry.syntax = "agent-cluster-cli help [command]"
	case "interactive":
		// interactive is a standalone-only spelling: it has no interactive
		// command word because it is the REPL itself. It therefore has no
		// scope-matrix entry, and its description is supplied here instead of
		// in the catalog, which must stay one-to-one with the matrix.
		entry.syntax = "agent-cluster-cli [options] interactive"
		entry.description = "start the interactive REPL; equivalent to -i, and it requires a terminal on stdin"
		entry.parameters = []string{"-i: the same selection written as a global option", "--json, --yes: rejected, because the REPL renders its own output"}
		entry.examples = []string{"interactive", "agent-cluster-cli -i"}
	}
	return entry
}

// scopeCommandCells derives one scope group's syntax cells and descriptions from
// the availability matrix, so several groups can share one description column.
func scopeCommandCells(kind ScopeKind) ([]string, []string) {
	names := availableCommands(kind)
	cells := make([]string, 0, len(names))
	descriptions := make([]string, 0, len(names))
	for _, name := range names {
		entry := scopedHelpEntry(name, kind)
		description := scopeCommandDescriptions[kind][name]
		if description == "" {
			description = entry.description
		}
		cells = append(cells, entry.syntax)
		descriptions = append(descriptions, description)
	}
	return cells, descriptions
}

// scopeCommandLines derives one scope group from the availability matrix.
func scopeCommandLines(kind ScopeKind) []string {
	cells, descriptions := scopeCommandCells(kind)
	return formatHelpBlock(cells, descriptions)
}

// commandScopes lists the scopes that may run one command, in stable order.
func commandScopes(name string) []string {
	scopes := make([]string, 0, len(scopeHelpOrder))
	for _, kind := range scopeHelpOrder {
		if commandAllowed(name, kind) {
			scopes = append(scopes, kind.String())
		}
	}
	return scopes
}

// helpTarget normalizes one help argument: case, surrounding space, and the
// optional command prefix. The prefix is a form, so "help /send" must resolve
// exactly like "help send". The dotted control spelling is a form of ctl too, so
// "help ctl.heartbeat" resolves like "help ctl" instead of reporting an unknown
// command for a spelling the dispatcher accepts.
func helpTarget(target string) string {
	normalized := canonicalCommandName(trimCommandPrefix(strings.ToLower(strings.TrimSpace(target))))
	if _, dotted := ctlDottedAction(normalized); dotted {
		return "ctl"
	}
	// The logf shorthand is a form rather than an alias entry, so it is resolved
	// here for the same reason the dotted ctl form is: the dispatcher accepts the
	// spelling, so help must answer it instead of reporting an unknown command.
	if normalized == logsFollowAlias {
		return "logs"
	}
	// The lf and lb shorthands are forms rather than alias entries, so they are
	// resolved here for the same reason: the dispatcher accepts the spelling, so
	// help must answer it instead of reporting an unknown command.
	if normalized == listFullAlias || normalized == listBriefAlias {
		return "list"
	}
	return normalized
}

// helpSpelling returns the spelling the operator typed, normalized the same way
// helpTarget normalizes it but without alias canonicalization. An alias must
// answer with the name the operator used, so "help btw" is headed "btw" rather
// than the canonical command it resolves to.
func helpSpelling(target string) string {
	return trimCommandPrefix(strings.ToLower(strings.TrimSpace(target)))
}

// PrintCommandHelp renders overview or detailed help without ANSI styling.
func PrintCommandHelp(out io.Writer, target string) error {
	target = helpTarget(target)
	if target == "" {
		return printScopeHelpOverview(out)
	}
	if target == "scope" || target == "scopes" {
		return printScopeModelHelp(out)
	}
	entry, ok := commandHelpCatalog[target]
	if !ok {
		return fmt.Errorf("unknown help command %q; available commands: %s", target, strings.Join(commandHelpOrder, ", "))
	}
	return printCommandDetail(out, target, target, entry, true)
}

// PrintScopedCommandHelp renders context help or complete canonical help.
func PrintScopedCommandHelp(out io.Writer, target string, kind ScopeKind) error {
	spelling := helpSpelling(target)
	target = helpTarget(target)
	if target == "" {
		return printContextHelp(out, kind)
	}
	if target == "all" {
		return printAllCommandHelp(out)
	}
	if target == "scope" || target == "scopes" {
		return printScopeModelHelp(out)
	}
	entry, ok := commandHelpCatalog[target]
	if !ok {
		return fmt.Errorf("unknown help command %q; next: run help all", target)
	}
	entry = interactiveHelpEntry(target, kind)
	if target == "start" {
		return printInteractiveStartHelp(out, entry)
	}
	if err := printCommandDetail(out, spelling, target, entry, true); err != nil {
		return err
	}
	if target == "list" {
		_, err := fmt.Fprintln(out, "Row selection: invalid syntax or an invalid scoped filter preserves row bindings; a valid replacement that fails during loading, rendering, or diagnostics invalidates them. Run list or refresh before selecting a new row number.")
		return err
	}
	return nil
}

// printInteractiveStartHelp adds wizard guidance only to scoped interactive help.
func printInteractiveStartHelp(out io.Writer, entry commandHelp) error {
	if err := printCommandDetail(out, "start", "start", entry, true); err != nil {
		return err
	}
	_, err := fmt.Fprintln(out, "Project launch: start [endpoint] selects a live adapter and project (or manual folder), then asks for the initial task. Without an endpoint argument it prints a numbered endpoint list and accepts a bare number, so no endpoint identifier has to be typed. An empty task answer enters multi-line task mode: type the task, then finish it with a standalone EOF line or Ctrl+D, and the accepted task is echoed verbatim with colour so it can be verified before submission. Empty/cancel cancels. Legacy explicit --profile syntax and clients without launch queries use the endpoint/resource/profile/revision prompts; q quits, r refreshes, and help repeats guidance.")
	return err
}

// tableFieldHelp returns the field list a command must print, or nil when the
// command prints no table. Every command that renders a table is listed here
// rather than only list, because an operator who runs help watch is asking about
// the table they are looking at, and a field list reachable only through help list
// leaves that question unanswered. The set is explicit instead of a prefix or
// scope test so a new table command has to be added deliberately, and a command
// that prints no table never inherits a field list that describes columns it does
// not show.
//
// The two tables get separate lists because they are separate layouts: a history
// row has no generation and no data-status stamp, so lending it the session list
// would document columns it never prints. Returning the list rather than a boolean
// keeps the choice of layout and the choice of documentation in one place, so a
// command cannot be gated on one table while documented with the other.
func tableFieldHelp(target string) []string {
	switch target {
	case "list", "refresh", "watch":
		return fieldHelp
	case "history":
		return historyFieldHelp
	case "endpoints":
		return endpointFieldHelp
	case "model":
		return modelFieldHelp
	default:
		return nil
	}
}

// printCommandDetail renders one canonical command. The heading is the spelling
// the operator asked for, while target stays canonical so the scope line and the
// field list are looked up by the command that actually owns them. The scope line
// is optional because the standalone surface has no scope model: printing
// "Available in:" there would advertise an interactive concept the caller cannot
// use. Both surfaces share this renderer so a command's help cannot drift between
// them.
func printCommandDetail(out io.Writer, heading, target string, entry commandHelp, withScopes bool) error {
	if withScopes {
		if _, err := fmt.Fprintf(out, "%s\n\nSyntax: %s\nAvailable in: %s\nDescription: %s\n", heading, entry.syntax, strings.Join(commandScopes(target), ", "), entry.description); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintf(out, "%s\n\nSyntax: %s\nDescription: %s\n", heading, entry.syntax, entry.description); err != nil {
		return err
	}
	if len(entry.parameters) > 0 {
		if _, err := fmt.Fprintln(out, "Parameters:"); err != nil {
			return err
		}
		for _, parameter := range entry.parameters {
			if _, err := fmt.Fprintf(out, "  %s\n", parameter); err != nil {
				return err
			}
		}
	}
	if len(entry.examples) > 0 {
		if _, err := fmt.Fprintln(out, "Examples:"); err != nil {
			return err
		}
		for _, example := range entry.examples {
			if _, err := fmt.Fprintf(out, "  %s\n", example); err != nil {
				return err
			}
		}
	}
	if fields := tableFieldHelp(target); len(fields) > 0 {
		if _, err := fmt.Fprintln(out, "Fields:"); err != nil {
			return err
		}
		for _, field := range fields {
			if _, err := fmt.Fprintf(out, "  %s\n", field); err != nil {
				return err
			}
		}
	}
	return nil
}

// printContextHelp renders only canonical commands executable in the current scope.
func printContextHelp(out io.Writer, kind ScopeKind) error {
	if _, err := fmt.Fprintf(out, "Current scope: %s\n\nCommands:\n", kind); err != nil {
		return err
	}
	names := availableCommands(kind)
	cells := make([]string, 0, len(names))
	descriptions := make([]string, 0, len(names))
	for _, name := range names {
		entry := interactiveHelpEntry(name, kind)
		description := scopeCommandDescriptions[kind][name]
		if description == "" {
			description = entry.description
		}
		cells = append(cells, entry.syntax)
		descriptions = append(descriptions, description)
	}
	for _, line := range formatHelpBlock(cells, descriptions) {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(out, "\nAliases: "+scopeAliasHelp(kind)); err != nil {
		return err
	}
	workflow := "Next: list -> <number> or cd <number> -> show/logs. Run help list for row selection rules."
	if kind == ScopeEndpoint {
		// Endpoint scope can run the same prefix form as session scope, but the
		// command runs on the machine rather than in a session, so the working
		// directory is Endpoint configuration. Naming the setting here is the only
		// way an operator can discover why the form is refused on a node that has
		// not configured it.
		workflow = "Next: list -> <number> or cd <number> -> show/logs. Run help list for row selection rules.\n" +
			"A line beginning with ! runs one allowlisted command on this endpoint, in the directory configured by AGENT_CLUSTER_ENDPOINT_COMMAND_DIR; the endpoint decides the allowlist, and the form is refused when that directory is not configured.\n" +
			"A bare ! prints the ten most recent ! commands as a numbered list; enter a number to run that command, or leave the answer empty to cancel.\n" +
			"Actions require adapter capability support; scope availability alone does not guarantee support."
	}
	if kind == ScopeSession {
		workflow = "Bare cd or cd / returns to workspace; cd .. returns to endpoint. A bare number here is message text, and only the explicit cd <number> form is rejected as unavailable in session scope.\n" +
			"Entering a session starts the same live tail as logs -f immediately, using the REPL line budget (0300 by default, or the startup --lines value); any key stops it. A client that cannot stream, or an input mode that cannot observe a keypress, renders one bounded snapshot instead and says so.\n" +
			"Session selectors use internal resource IDs or unique names; the provider SESSION_ID is hidden from the interactive table, but logs, stop, drive and the standalone show command still accept it.\n" +
			"Type > <text> to send a message to the current session without spelling the command; the prefix is disjoint from every command word.\n" +
			"Text that matches no command is offered as a send message; declining keeps the unknown-command diagnostic.\n" +
			"A line beginning with ! runs one allowlisted command in the session working directory; the endpoint decides the allowlist.\n" +
			"A bare ! prints the ten most recent ! commands as a numbered list; enter a number to run that command, or leave the answer empty to cancel.\n" +
			"Actions require adapter capability support and fresh session data; scope availability alone does not guarantee support."
	}
	example := "Start example: start <endpoint> <resource> --profile <id> --profile-revision <revision>"
	if kind == ScopeSession {
		example = "Session example: show or logs; type > <text> to send a message; use cd .. before starting another agent."
	}
	for _, line := range []string{"", workflow, example, commandPrefixHelp, "Run help all for every command and scope."} {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return nil
}

// printAllCommandHelp renders all canonical commands and their scope restrictions.
func printAllCommandHelp(out io.Writer) error {
	if _, err := fmt.Fprintln(out, "All commands:"); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out, "Bare ASCII numbers are shorthand for cd <number> in workspace and endpoint scopes; in session scope a bare number is message text and only the explicit cd <number> form is rejected."); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out, commandPrefixHelp); err != nil {
		return err
	}
	cells := make([]string, 0, len(commandHelpOrder))
	middles := make([]string, 0, len(commandHelpOrder))
	descriptions := make([]string, 0, len(commandHelpOrder))
	for _, name := range commandHelpOrder {
		entry := commandHelpCatalog[name]
		cells = append(cells, entry.syntax)
		middles = append(middles, "scopes: "+strings.Join(commandScopes(name), ", "))
		descriptions = append(descriptions, entry.description)
	}
	for _, line := range formatHelpBlockColumns(cells, middles, descriptions) {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(out, "\nAliases: "+commandAliasHelp()); err != nil {
		return err
	}
	return nil
}

// commandAliasHelp renders accepted aliases from the canonical alias registry.
func commandAliasHelp() string {
	aliases := make([]string, 0, len(commandAliases))
	for alias, canonical := range commandAliases {
		aliases = append(aliases, alias+"="+canonical)
	}
	sort.Strings(aliases)
	return strings.Join(aliases, ", ")
}

// scopeAliasHelp renders the aliases usable in one scope, so the first-use
// overview names them instead of hiding them until help all. An alias outside
// the current scope is omitted, because advertising a spelling the scope rejects
// would send the operator straight into a scope error.
func scopeAliasHelp(kind ScopeKind) string {
	aliases := make([]string, 0, len(commandAliases))
	for alias, canonical := range commandAliases {
		if commandAllowed(alias, kind) {
			aliases = append(aliases, alias+"="+canonical)
		}
	}
	sort.Strings(aliases)
	return strings.Join(aliases, ", ")
}

// printScopeHelpOverview renders one command group per scope. All groups share one
// description column, so the overview reads as a single aligned document instead
// of three blocks that each pick their own column.
func printScopeHelpOverview(out io.Writer) error {
	if _, err := fmt.Fprintln(out, "Commands by scope:"); err != nil {
		return err
	}
	groupCells := make([][]string, 0, len(scopeHelpOrder))
	groupDescriptions := make([][]string, 0, len(scopeHelpOrder))
	allCells := make([]string, 0)
	for _, kind := range scopeHelpOrder {
		cells, descriptions := scopeCommandCells(kind)
		groupCells = append(groupCells, cells)
		groupDescriptions = append(groupDescriptions, descriptions)
		allCells = append(allCells, cells...)
	}
	width := helpColumnWidth(allCells)
	for index, kind := range scopeHelpOrder {
		if _, err := fmt.Fprintf(out, "\n%s:\n", kind); err != nil {
			return err
		}
		for _, line := range formatHelpBlockAt(groupCells[index], groupDescriptions[index], width) {
			if _, err := fmt.Fprintln(out, line); err != nil {
				return err
			}
		}
	}
	return nil
}

// printScopeModelHelp documents the scope model and every navigation form.
func printScopeModelHelp(out io.Writer) error {
	lines := []string{
		"Scope model:",
		"",
		"  workspace  the root scope; shows all endpoints and sessions",
		"  endpoint   entered with cd <hostname> or cd <hostname>/<endpoint-id>",
		"  session    entered with cd <session> or cd <hostname>/<endpoint-id>/<session>; entering starts the same live tail as logs -f, or one bounded snapshot when the client cannot stream",
		"",
		"Navigation:",
		"  cd                    return to workspace scope",
		"  cd /                  return to workspace scope",
		"  cd ..                 go up one scope",
		"  cd <hostname>         enter an endpoint (prompts when the hostname is ambiguous)",
		"  cd <hostname>/<id>    enter a specific endpoint",
		"  cd <session>          enter a session inside the current endpoint",
		"  cd <hostname>/<id>/<session>  enter a session directly",
		"  quit, q               outside workspace scope: return to workspace scope; in workspace scope: leave interactive mode",
		"  exit                  leave interactive mode from every scope",
		"",
		"Commands differ by scope; run help to see the commands available in each scope.",
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return nil
}

// HelpCommandNames returns command names in stable display order.
func HelpCommandNames() []string {
	result := append([]string(nil), commandHelpOrder...)
	sort.Strings(result)
	return result
}

// scopedHelpEntry describes session status without changing standalone command help.
func scopedHelpEntry(name string, kind ScopeKind) commandHelp {
	entry := commandHelpCatalog[name]
	if name == "quit" && kind != ScopeWorkspace {
		// Outside workspace scope quit and its q alias navigate back instead of
		// leaving the REPL, so the scoped help must not advertise them as a quit.
		entry.description = "return to workspace scope and re-render the list; in workspace scope it leaves interactive mode"
		entry.parameters = []string{"q: the same command, so it behaves identically in every scope", "use exit to leave interactive mode from any scope"}
		entry.examples = []string{"quit", "q"}
	}
	if name == "status" && kind == ScopeSession {
		entry.syntax = "status [command-id]"
		entry.description = "show an explicit command result; without an ID, use the last command submitted in this CLI, otherwise show current session state"
		entry.parameters = []string{"command-id: optional submitted command identifier", "without an ID: last submitted command takes precedence over current session state"}
		entry.examples = []string{"status", "status cmd_123"}
	}
	if name == "resume" && kind == ScopeWorkspace {
		// A session identifier is accepted only in endpoint scope, because the
		// operator has already named one machine there. Workspace scope keeps the
		// row-number contract, so its help must not advertise a form it rejects.
		entry.syntax = "resume [row]"
		entry.description = "resume a stopped session selected from the most recently rendered table; the endpoint must prove from a complete fresh inventory that the session has no live generation"
		entry.parameters = []string{"row: bare row number from the most recently rendered table, either the list or the history table; omitted only when exactly one listed session is unknown, because that is the only case where the choice is unambiguous", "a list row is accepted only when the provider reported the session as unknown and reported no generation, because that is the only case where a session is visible but cannot be entered", "a history row is accepted only when the adapter reports it as resumable; a read-only row, or a row the adapter reports as non-resumable, is rejected with the adapter's reason", "a live row is rejected instead of resumed; run list or history again to refresh the row numbers", "a bare resume with no unknown session, or with several unknown sessions, is rejected and names the candidate row numbers", "a session identifier is accepted only in endpoint scope; run cd <endpoint> first to name one", "after a completed resume: force one collection for the resumed endpoint, then enter the resumed session scope and start the same live tail as logs -f, so the operator does not type cd afterwards; the entry happens after the collection because resume submits no generation, so the generation is minted by the collection, and any key stops the tail", "no entry happens when the receipt proves the effect was not applied, when the collection fails, when the session is not visible yet, when its generation is unverified, or when the client cannot force a collection; the reason is reported as a diagnostic, the scope is left unchanged, and the accepted resume still stands", "--json: rejected in interactive mode"}
		entry.examples = []string{"resume", "resume 3"}
	}
	if name == "send" || name == "btw" {
		// The REPL takes the rest of the line as literal content, so these two
		// commands accept no options at all. --help is not an option here: it is
		// sent as literal text, and help <command> is the only help entry. The
		// standalone command keeps --help, because argv position separates the
		// command word from the payload there.
		entry.parameters = append(entry.parameters, "no options: the rest of the line is literal content, so "+name+" --help sends the text --help; run help "+name+" for this help")
	}
	return entry
}

// interactiveHelpEntry extends scopedHelpEntry for the interactive REPL only.
// The REPL remembers the last command it submitted, so no interactive scope
// requires a command ID; the standalone CLI has no such memory and keeps the
// mandatory form.
func interactiveHelpEntry(name string, kind ScopeKind) commandHelp {
	entry := scopedHelpEntry(name, kind)
	if name != "status" || kind == ScopeSession {
		return entry
	}
	entry.syntax = "status [command-id]"
	entry.description = "show the durable result of a command; without an ID it reports the last command submitted in this CLI"
	entry.parameters = []string{"command-id: optional submitted command identifier; omit it to reuse the last command submitted in this CLI"}
	entry.examples = []string{"status", "status cmd_123"}
	return entry
}
