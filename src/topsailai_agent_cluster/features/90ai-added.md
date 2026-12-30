---
maintainer: AI
author: DawsonLin
ProjectFolder: /TopsailAI/src/topsailai_agent_cluster
ProjectRootFolder: /TopsailAI
ProjectCode: AGENT_CLUSTER
programming_language: go
---

# AI-added capabilities

Capabilities added autonomously during implementation, recorded so the feature
inventory stays complete. Each entry names the capability, why it exists, the key
logic, and its effect on the system.

## Operator permission scopes

`internal/security/scopes.go` adds the five operator scopes `view`, `read_output`,
`send_message`, `control` and `endpoint_admin`, and `AuthorizeOperation` decides
whether a scope set may perform an operation. Command admission in
`internal/server/commands.go` now reads the permission each capability declares and
returns 403 `permission_denied` when the caller does not hold it. An empty scope set
means unrestricted, preserving the single-administrator deployment, and any `ctl.*`
operation that declares no permission is rejected so a sensitive action cannot
become reachable because an Endpoint omitted the declaration.

## Endpoint command allowlist

`internal/endpoint/allowlist.go` gates the `command.exec` operation behind a
line-based policy file, matched as a prefix of the argv array, with the 16 programs
that can execute other programs requiring at least two tokens. `allowlist_file.go`
loads the file at startup and reloads it on `SIGHUP`, parsing the whole document
before swapping so a malformed edit keeps the previous policy in force. A missing
file disables the operation with an explicit error rather than falling back to an
unrestricted shell, and the deployment scripts install a default policy so a fresh
node starts with the feature available. That default is the common operational set
an operator needs to inspect a node and prepare a workspace: read-only inspection
(`ls`, `cat`, `grep`, `du`, `df`, `free`, `ps`, `uname`, `id`, `date`, `lscpu`,
`lsblk`, `hostname` and similar), network diagnostics (`ping`, `nc`, `ss`,
`netstat`), filesystem mutation confined to the session directory (`mkdir`,
`touch`), the git entries needed to publish work, and one bare `make` entry that
permits every target, including a bare `make` with no target at all. Destructive
programs (`rm`, `mv`, `cp`, `dd`, `kill`, `truncate`, package managers) are
deliberately absent. That default is not a sandbox: it includes `git push`,
`git pull`, `git fetch`, `hostname`, `nc`, `ping` and `make`, whose permissive
forms are recorded in `conf/command-allowlist.conf.example`. The `make` entry is
deliberately broad rather than a target list, so it also permits `make -f` and
`make -C`, which run a Makefile outside the session directory.

## Allowlisted command execution

`internal/adapter/topsailai/exec_*.go` implements `command.exec`: it confines the
argv array, resolves the session directory from `project_workspace` then `pwd`,
runs the program without a shell in its own process group with a minimal
environment, and bounds both output and lifetime. A non-zero exit is reported as a
legitimate result, while a timeout reports unknown effects because the program may
have acted. The receipt distinguishes `not_started`, `submitted` and `acknowledged`
so a transport acknowledgement is never presented as task completion.

## Provider control channel

`internal/adapter/topsailai/ctl_actions.go` advertises the ten reviewed provider
control actions as `ctl.<action>` operations, each with its own required
permission, so the operator reaches the provider's control surface through the
standard API instead of a provider-specific passthrough. The reviewed list is
static because `Describe` is called per command and a live registry query would
spawn a provider subprocess each time; a test parses the provider's own fallback
registry so drift is caught rather than silently ignored.

## Dotted control spelling in session scope

`internal/tui/interactive_ctl.go` accepts `ctl.<action>` as a form of the `ctl`
command, so the operator names the action in the command word and skips the action
prompt. The dotted word is resolved before alias and scope resolution and rewritten
to `ctl`, so it inherits the session-only scope rule, the confirmation gate and the
capability preflight instead of becoming a second command. The spaced `ctl <action>`
and bare prompting forms are unchanged, and `help ctl.<action>` resolves to the `ctl`
entry.

## Guided control parameters instead of interactive JSON

The interactive `ctl` surface never asks for a JSON document. After the action is
resolved, `promptCtlParameters` asks for `key=value` pairs separated by spaces, and an
empty answer sends the empty object, which is what an action without arguments
expects. `ctlParameterValue` keeps a JSON scalar type when the value parses as one, so
`timeout_seconds=300` reaches the provider as a number, while a double-quoted value is
sent as literal text. `ctlParameterSummary` echoes the parameters in the same guided
form at the confirmation gate, so the operator verifies what will be sent without
reading JSON.

The prompt is offered only when no parameter was supplied on the command line, and it
runs after the capability preflight, so an action the Endpoint never advertised is
refused before the operator is asked to fill anything. The prompt is always offered
when parameters are missing because the Endpoint advertises no per-action field
schema, so the client cannot know which actions take arguments and must not guess. The
standalone `agent-cluster-cli ctl` surface keeps its explicit `[json]` argument, which
is the non-interactive-first contract; only the interactive convenience layer changed.

## Drive command in workspace and endpoint scope

`internal/tui/interactive_drive.go` accepts `drive [start|stop|status] [session]` in
workspace, endpoint and session scope, so an operator can manage a session driver
from a fleet or endpoint listing instead of first entering the session. The first
token is read as an action only when it names one, so `drive <row>` and
`drive <session-id>` are the literal target form and report controller state. A
target is required outside session scope and rejected inside it, matching `stop`.
The exact-target resolver moved into `internal/tui/session_target.go` so `stop` and
`drive` share one authority check; workspace scope resolves the row's own endpoint
and rejects a token matching several endpoints rather than guessing. `status`
remains a read of the persisted projection and never admits a command, while
`start` and `stop` keep the confirmation gate and revalidate the exact generation.

## Multi-row interactive input block

`internal/tui/terminal_editor.go` renders the current edit as a soft-wrapped block
instead of one horizontally scrolled row, so a long message keeps its head visible
and the operator can review the whole input. `internal/tui/line_edit_view.go`
replaced `viewport` with `wrapViewport`, which returns every wrapped row plus the
cursor row and column; the first row shares its width with the prompt and
continuation rows use the full width with one reserved column. The block is bounded
by the terminal height reported through the output boundary, so a block taller than
the screen scrolls by whole rows and the cursor row stays visible. Each redraw
erases the previously rendered block first, so a shrinking block leaves no stale
row, and submit/interrupt/EOF move the cursor to the block end before writing the
newline. A Tab completion candidate list is printed below the erased block so the
next redraw cannot erase it. Unsafe runes are dropped, matching `sanitizeTerminal`.

## Session list drive marker

`internal/tui/table.go` prefixes `SESSION_NAME` with `[drive] ` when the Provider reports a verified running drive controller. “Running” describes the controller, not the session, so the marker remains on a waiting-input session while its controller is verified running. Unverified, stale, exited, failed, none, unknown and absent drive observations add no marker; their detail remains available through `drive status` and `info`.

The session list has no separate `DRIVER` column. `SessionRow.Drive` still carries the summary from `protocol.Session.Drive`, which the adapter already populated, so this display change requires no protocol, JSON, Server, storage or adapter change. The existing wide `SESSION_NAME` layout keeps the complete marked name in the narrow labelled layout, and removing the old column returns more framed-table width than the marker consumes.

## Config-file-driven ctl catalog

History: this section records a mechanism that no longer exists. `0391ba56` deleted the
Endpoint-local catalog in full, so `internal/adapter/topsailai/ctl_config.go` is gone,
`AGENT_CLUSTER_ENDPOINT_CONTROL_ACTION_FILE` is read by nothing, and the paragraphs below describe what
was built and why, not what the Endpoint does today. The mechanism that replaced it is described at the
end of this section.

`internal/adapter/topsailai/ctl_config.go` made the `ctl.<action>` surface entirely
configuration-driven. The catalog file named by `AGENT_CLUSTER_ENDPOINT_CONTROL_ACTION_FILE` was the
only source of control actions: each entry defined the action name, the permission scope, the payload
schema and the provider argv template, so adding, changing or removing an action required no adapter
rebuild and no Server change. `ctl_actions.go` carried no compiled-in action list, permission map or
schema map; `controlActionCapabilities` iterated the catalog and `controlActionArgs` built argv from the
configured template. That design was deleted with the rest of the Endpoint-local catalog.

The template was an argv array executed directly, never a shell string. Two placeholders were
substituted per token so a placeholder never split into several arguments: `{session}` became the
provider session key and `{payload}` became the JSON payload. Each could appear at most once, and an
unknown or unterminated placeholder was rejected at load time. `payload_session_field` replaced the
earlier hardcoded `get_session_messages` special case, so the Endpoint filled the provider session key
from the revalidated target instead of asking the operator for a selector it already held. Those
substitution rules were deleted along with the catalog.

A nil or empty catalog advertised no action and refused every `ctl.` operation, which reversed the
earlier "nil means reviewed default set" behaviour: an Endpoint could not be talked into running an
action nobody configured. The catalog was reloaded on `SIGHUP`; a malformed document kept the previous
actions in force and was logged. Whole-line `#` comments were accepted so the shipped example could
explain itself. The reload path was deleted with the catalog.

Because the catalog decides which provider command runs, it is an authorization
surface. The Endpoint validates the configured capability list before its policy
hook runs, so an action absent from the catalog is rejected before any allowlist or
policy check. Neither deployment path installs a catalog: the catalog is Provider-side
configuration read through `AGENT_CLUSTER_TOPSAILAI_CONTROL_ACTIONS`, and
`conf/control-actions.conf.example` is a repository reference an operator copies by
hand. `conf/node.endpoint.conf.example` names no catalog at all, because the Endpoint
advertises only the `ctl.` capabilities its `ADAPTERS` document lists.

The interactive surface renders guided prompts from the advertised
`payload_schema` (`internal/tui/interactive_ctl_schema.go`): fields are asked one at
a time in name order, optional fields accept an empty answer, required fields reject
one, enum values are offered as choices, and an action without a schema falls back
to the generic `key=value` prompt so an older Endpoint still works. No interactive
path requires hand-written JSON.

A structured field is encoded as its real JSON type rather than as a string that
merely looks like one. `args` is written as space-separated words and becomes a JSON
array, with a double-quoted word keeping its inner spaces and an unterminated quote
refused; `kwargs` is written as space-separated `key=value` pairs and becomes a JSON
object, with a pair lacking `=` and a repeated key both refused. The prompt states
the shape for a structured field, because an operator cannot guess that a list is
written on one line. This matters for `call_instruction`, whose provider payload
carries `instruction`, `args` and `kwargs`: sending `args` as a string would be
rejected by the provider even though it reads like a list to a human.

The interactive REPL renders one bounded output snapshot when the operator enters
session scope, and that snapshot uses a 300-line budget instead of 100. The entry
budget is one quantity with one meaning, so the automatic entry snapshot, a bare
`logs` command and the degraded entry snapshot all read the same resolved value
(`internal/tui/interactive.go`, `internal/tui/navigation.go`). Two independent
literals previously decided the same number, which let the surfaces disagree.

The interactive REPL now starts a live tail after a completed `send` in session
scope, instead of rendering one bounded snapshot. It arms the same follow intent
that `logs -f` arms, through one shared helper, so the automatic step and the
explicit command cannot drift into two grammars, two announcements or two
capability checks (`internal/tui/interactive_ops.go`). The stream opens on the
next prompt and any key stops it, exactly like an explicit follow. A client that
cannot stream, or an input mode that cannot observe a keypress, degrades to a
bounded snapshot with a diagnostic that says so, because a live tail that cannot
be stopped is worse than a snapshot and a snapshot presented as a stream would
look complete while silently missing later output.

The post-`send` and post-`btw` tails read 10 trailing lines, so those two steps
behave as `logs -n 10 -f` rather than as a bare `logf`. The operator has just acted
on a session they were already reading, so the tail only has to show the effect of
that action; entering a session and `start` keep the REPL budget, because there the
operator is looking at the session for the first time. The two budgets meet in one
resolver (`outputBoundsForLines` in `internal/tui/navigation.go`), so a stream and
the snapshot that substitutes for it can never read a different amount. The 10 is
deliberately below the REPL minimum of 100, so it must not pass through the
startup-budget clamp, which would silently turn it into 100.

The startup `--lines` option sets the budget when entering interactive mode and is
bounded to 100-1000. An explicit value outside that window is rejected with an error
naming the range rather than silently clamped, because an operator who asked for
5000 lines and received 1000 would believe the terminal showed everything
(`resolveInteractiveLines` in `src/main/agent-cluster-cli/main.go`). The value is
validated before the editor takes the terminal, so a rejected value never leaves the
screen in raw mode. The standalone `logs` command keeps its own 100-line default and
still accepts any positive count, and a per-command `logs -n 7` inside the REPL
still wins over the startup budget.

## Remote project registration

`project.add` and `project.remove` let an operator change one Endpoint's project registry from the
Cluster CLI instead of logging into the node. Both are standard `control` operations, and both are
configuration operations: `project.add` appends one registry entry and `project.remove` removes one,
and neither creates, modifies or deletes project data on disk. The confirmation text states that
difference, because an operator who expects a deletion would otherwise read a successful removal as a
lost project.

`project.add` is the only standard mutation that carries no target, because the resource it creates
does not exist yet. The exception is named once per re-validating layer — the request schema, the
Provider CLI decoder, the Generic CLI Adapter and each Provider — so every other `execute` still
requires a target. The Endpoint resolves the Adapter with the same "exactly one capable Adapter" rule
`command.exec` uses.

Both operations are confined to `AGENT_CLUSTER_ENDPOINT_PROJECT_ROOT`. The root has no default: an
unconfigured root disables registration with `project_root_unconfigured` rather than falling back to a
directory nobody approved. The folder is resolved with `EvalSymlinks` and compared against the root, so
`..`, an absolute escape and a symlink escape are all refused. The Endpoint checks before dispatch and
the Provider re-checks before writing its registry, which closes the window between validation and the
write.

`project.remove` addresses the registry entry through the opaque Cluster `project_id` and carries no
generation, because a project is not a session and has no process to revalidate. The caller carries the
exact folder in the opaque `provider_target` slot, because the Cluster mapping key is a digest and
cannot be reversed; the Provider recomputes the key from that folder and refuses a mismatch, so a slot
naming a different folder cannot remove an entry the caller never selected.

## Endpoint auto-failback to the preferred Server

An Endpoint configured with an ordered address list now returns to the first entry on its own once
that Server answers again, instead of staying on the Server it failed over to until an operator
restarts that Server. While attached to another address the Endpoint probes the first address's
channel listener health route (`GET /healthz`, answered before the WebSocket upgrade) with the same
client certificate the dial presents, and when the Server answers it closes the current link so the
existing reconnect walks the list from the first entry. No second reconnect path is introduced.

The behaviour is controlled by `AGENT_CLUSTER_ENDPOINT_CHANNEL_FAILBACK_ENABLED` (default `true`)
and `AGENT_CLUSTER_ENDPOINT_CHANNEL_FAILBACK_INTERVAL` (default `30s`), forwarded by
`agent-clusterctl` as `--channel-failback-enabled` and `--channel-failback-interval`. A single
configured address, or a direction in which the Endpoint does not dial, starts no probe loop.

## Session model name column

The session table now carries a MODEL column showing the model each session is using now, between
LLM and PROJECT_WORKSPACE, and the brief layout keeps it alongside MSG and LLM. The value is one
provider-neutral bounded string (`model_name`, 256 bytes) on the Session resource, collected by the
Provider during periodic inventory from the workspace-list result it already reads; the Provider
prefers the runtime model observation and falls back to the recorded metafile model name when the
runtime value has none. Inventory validation refuses an oversized value rather than truncating it,
and an unreported row renders `-`. The column is part of the persisted inventory, so rendering never
reads a provider.

## Session current turn runtime column

The session table now carries a CTS column showing how long each session's current turn has been
running, between MODEL and PROJECT_WORKSPACE, and the brief layout keeps it alongside MSG and LLM.
The value is one provider-neutral bounded integer (`current_turn_ms`, milliseconds) on the Session
resource, collected by the Provider during periodic discovery from the runtime observation it
already reads; the Provider reports it only when its own open-turn marker is present, so an idle
session is absence rather than a zero. Inventory validation refuses a duration outside the accepted
bounds rather than rendering it, an absent value renders `-`, and a measured zero renders `0s`. The
column is part of the persisted inventory, so rendering never reads a provider.
