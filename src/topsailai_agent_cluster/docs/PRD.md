---
maintainer: AI
status: active
---

# Product Requirements

## Original request

Make Agent Cluster channel failures recover promptly and visibly. A blocked network write must not leave a healthy process looking dead for an extended period. Both timeout handling and slow-write logging are required.

## Approved requirement

Agent Cluster must bound channel writes, report slow and failed writes without exposing payloads or credentials, and recover by replacing only the affected connection. A cancelled operator request must not destroy a healthy shared Endpoint connection. A channel handshake must also have a bounded total attempt time.

## Goals

- Fail a blocked channel write before either side's normal 30-second liveness window expires.
- Preserve availability of unrelated Endpoint connections.
- Make slow and failed writes diagnosable from logs.
- Bound incomplete handshakes and release every candidate resource they own.
- Preserve existing command journal, fencing, deduplication, reconnect, and uncertainty semantics.

## Non-goals

- Changing provider execution deadlines or Provider CLI process management.
- Changing SQLite write-liveness behavior.
- Adding automatic transport retries for mutating commands.
- Adding cross-Endpoint communication or active-active Server routing.
- Restarting containers that also host Agents.

## Roles and user stories

- As an operator, I want a blocked Endpoint connection to recover promptly so that a live process does not remain falsely offline.
- As an operator, I want logs to identify slow and failed channel writes so that I can distinguish transport delay from process failure.
- As an operator, I want one bad Endpoint connection to remain isolated so that other Endpoints continue working.
- As an API caller, I want cancelling my own request to stop my wait without breaking the shared Endpoint channel for other callers.

## Volume index

| Volume ID | Scope | Status | Owning module |
|---|---|---|---|
| `PRD-M01` | Bounded and observable bidirectional channel writes and handshakes | active | `internal/channel` |
| `PRD-M02` | One version document reported by every binary | active | `internal/version` and each provider module |
| `PRD-M03` | Session list shows each agent's LLM activity from the periodic inventory | active | `internal/protocol`, `providers/topsailai`, `internal/tui` |
| `PRD-M04` | Standalone mutations resolve live-process generation without positional generation arguments | active | `src/main/agent-cluster-cli` |
| `PRD-M05` | One trigger run per trigger path across concurrent watch instances | active | `internal/tui` |
| `PRD-M06` | Endpoint returns to the first configured Server after it recovers | active | `internal/channel`, `internal/endpoint` |
| `PRD-M07` | Session list marks a verified running drive controller in the session name | active | `internal/tui` |
| `PRD-M08` | Session list shows the model each session is using now | active | `internal/protocol`, `providers/topsailai`, `internal/tui` |
| `PRD-M09` | Temporarily switch one live session model and automatically restore the previous profile | active | `internal/endpoint`, `internal/storage/endpoint`, `internal/protocol`, `internal/tui` |
| `PRD-M10` | Session list shows how long the current turn has been running | active | `internal/protocol`, `providers/topsailai`, `internal/tui` |

## PRD-M02 One version document reported by every binary

Every binary the product ships answers `-v` and `--version` with one document that
states the same nine facts in the same order, in a human-readable form and, on
request, as one JSON object. The binaries are `agent-cluster-cli`,
`agent-cluster-server`, `agent-cluster-endpoint`, `agent-cluster-provider-topsailai`
and `agent-cluster-provider-mock`.

The nine facts are `component`, `version`, `commit`, `treeState`, `buildDate`,
`toolchain`, `compiler`, `os` and `arch`. `version` is the release version and never
carries a packaging marker. `treeState` states whether the binary was built from a
committed tree, so a build from an uncommitted tree is identifiable without
corrupting `version`. `commit` is the complete hash, so it can be handed to git
directly. `toolchain` is the version of the toolchain that produced the binary,
without a platform suffix, because the platform is reported separately.

A binary that was built without release metadata reports the absence honestly
rather than inventing a value: `version` becomes `0.0.0-unpackaged`, and `commit`,
`treeState`, `buildDate` and `toolchain` become `unknown`. `compiler`, `os` and
`arch` are always known because the toolchain reports them.

The version answer is a diagnostic, so it must be available before any
configuration is read and must never fail: it exits zero, writes only to standard
output, writes nothing to standard error, emits no colour, and ends with one
newline. It must also be reachable when the binary would otherwise refuse to start,
because an operator asking which build is installed is usually doing so precisely
because it will not start.

Acceptance criteria:

- All five binaries report the same nine facts in the same order.
- The human-readable form is six lines, and the first line is `{component} {version}`.
- `--version --json` emits one JSON object with exactly those nine keys.
- `version` never contains a packaging marker such as `~dirty`.
- A build without release metadata reports `0.0.0-unpackaged` and `unknown` rather
  than a fabricated value.
- The answer exits zero with an empty standard error, before configuration
  validation, and after a positional argument.
- A `-v` that is another option's value is not a version request.

## PRD-M03 Session LLM activity in the operator list

An operator looking at the session table wants to see whether an agent is busy with model
requests right now, how slow those requests are, and whether requests, tools, or response
content failed in the trailing five minutes. The session list therefore carries one optional
LLM activity summary per session, collected by the Provider during periodic inventory from
the statistics already present in the Provider's workspace-list result, and rendered as one
compact column.

The summary has five independent measured components: requests per minute, p95 request
duration in milliseconds, and the trailing-five-minute request-failure, tool-call-failure,
and content-mistake counts. Each component is absent on its own when it was not measured. The
summary also carries the observation time.

Acceptance criteria:

- A session whose Provider reported rate and duration shows both components in their existing
  order, for example `3/m 18s`. Only the display rounds the duration to whole seconds; the
  measured millisecond value stays exact in the protocol and the persisted inventory.
- If any trailing-five-minute count is non-zero, the LLM cell appends all three positions in
  request-failure, tool-call-failure, content-mistake order, for example
  `3/m 18s ERR/5m:2,3,4`. If all three measured counts are zero, the suffix is omitted.
- On color-capable output, the complete `ERR/5m:2,3,4` suffix is red while rate and duration
  keep the row color. Color-disabled, non-terminal, and redirected output contains the same
  visible text without ANSI sequences.
- A session with no measurement, an unavailable Provider answer, or a failed row-statistics
  read shows `-` in the column, never invented zeroes. An unavailable answer and a measured
  zero are different facts, and one failed row does not fail the inventory.
- The list renders only the Server's persisted inventory; discovery obtains activity from the
  same workspace-list result and performs no per-row statistics control call.
- The Provider-neutral protocol carries only normalized field names and bounds; provider field
  locations and seconds-to-milliseconds conversion stay inside the Provider project.
- The LLM column is part of the brief column set used by `list --brief` and `lb`.
- Below the table, one dim summary line aggregates the LLM column over the running sessions
  only: a session that is not running (waiting_input, idle, unknown, and so on) issues no
  model requests, so it contributes neither rate nor p95. Request rates are summed. The p95
  values are added and divided by their count for an arithmetic mean, reported together with
  the maximum and minimum of the individual sessions so the spread stays visible; a p95 is a
  per-process quantile, so this mean is not a quantile of the merged samples, which is why it
  carries the `avg` label. It reads
  `LLM(rpm=<sum>,p95avg=<seconds>s,p95max=<seconds>s,p95min=<seconds>s)`, omits a component
  no running row measured, and is absent when no running row measured either component. Only
  the display rounds a duration to whole seconds; the protocol and persisted inventory keep
  milliseconds. It is emitted only when the layout prints the LLM column, so a layout without
  that column never summarises it.

## PRD-M04 Standalone generation resolution

A caller using the standalone CLI should identify a session by its Cluster resource ID or by the
provider session ID the session list renders, and should not have to copy the session's process
generation into a positional argument. A provider session ID that matches exactly one inventory row
resolves to that row's Cluster resource ID; one that matches several rows is refused with the
candidate rows rather than guessed, and the caller may narrow the candidates with `--qualifier
<value>` instead of looking up the Cluster resource ID. For a mutation that addresses
a live process, the CLI reads the generation from the Server's committed inventory immediately before
submission. An explicit `--generation` remains available for automation that deliberately pins one
observed generation.

The lookup does not weaken the execution boundary. The Endpoint and Provider still revalidate the exact
generation before applying the mutation, so a session replaced after the CLI lookup is rejected with
`target_generation_mismatch`. A row absent from inventory or carrying no verified generation is refused
locally rather than submitted without process identity evidence.

Acceptance criteria:

- Standalone live-process mutations accept the Endpoint and either a Cluster resource ID or a
  provider session ID without a positional generation and submit the generation from the matching
  committed inventory row; an ambiguous provider session ID is refused with its candidate rows.
- A caller facing several candidate rows for one provider session ID narrows them with
  `--qualifier <value>`; exactly one remaining row is selected, several remaining rows are still
  refused with the remaining candidates, and a value no candidate carries is refused with the rows
  that exist. Commands that address no session row, such as `drive status` and the endpoint-only
  `exec` form, refuse the flag.
- Former positional generation arguments are rejected as syntax, eliminating the text/generation slot
  ambiguity that could silently swap a message and a generation.
- `--generation` overrides automatic lookup and preserves the existing explicit pinning behavior.
- Non-live mutations such as resume, cleanup, and driver stop keep their operation-specific authority
  checks and do not acquire a generation they do not require.
- A generation mismatch remains a durable rejected receipt and retains the existing zero exit status,
  but the standalone human-readable surface emits a direct diagnostic explaining that no mutation ran
  and that automatic resolution is available.
- Interactive REPL grammar and behavior do not change.

## PRD-M05 One trigger run per trigger path

Two interactive `watch --trigger` instances that name the same trigger script must not both run
it for the same transition. Before a trigger runs, the instance takes a non-blocking exclusive
operating-system file lock whose file lives beside the trigger script, so the lock follows the
configurable trigger path instead of a fixed location. The instance that wins the lock runs the
script; an instance that finds the lock held skips the transition silently, with no diagnostic,
no retry and no wait. The lock is released when the script finishes, and the operating system
releases it when the holding process dies, so a crashed watch cannot leave the trigger path
blocked.

Acceptance criteria:

- Two watch instances armed on the same trigger script observe the same transition, and exactly
  one runs the script while the other skips it without a diagnostic.
- The lock file is created in the directory of the configured trigger script, not at a fixed
  path, and two different scripts in one directory do not block each other.
- The lock is released when the script finishes, so a later transition runs again.
- A process that dies while holding the lock does not leave the trigger path blocked.
- A lock that cannot be created or taken stops the script and reports one diagnostic naming the
  lock failure, instead of running the script unlocked.
- A transition that arrives while this same instance's script is still running keeps the
  existing dropped-overlap diagnostic.

## PRD-M06 Endpoint returns to the first configured Server after it recovers

An Endpoint configured with an ordered list of Server addresses prefers the first
entry. When that Server is unreachable the Endpoint moves to the next one, and it
must return to the first entry once that Server answers again, without an operator
restarting the Server it is attached to. The behaviour is controlled by one
configuration switch that is on by default, so a deployment that prefers the
Endpoint to stay where it reached can turn it off.

Acceptance criteria:

- While attached to a Server that is not the first configured address, the Endpoint
  probes the first address periodically and returns to it when it answers.
- The return uses the existing reconnect path: the ordered address list is walked
  from the first entry, so a first Server that answers a probe but refuses the
  channel falls through to the next address instead of leaving the Endpoint offline.
- The switch is on by default; setting it to false starts no probe loop at all.
- A single configured address, or a direction in which the Endpoint does not dial,
  starts no probe loop, because there is no other Server to return to.
- A probe is bounded, carries the same client certificate the dial presents, and
  never installs a channel link of its own.
- The return is logged with the address it returned to, so an operator can tell it
  from a reconnect caused by the Server it was on going away.

## PRD-M07 Drive marker in the session list

The session table marks a session whose Provider reported a verified running drive controller by prefixing its displayed session name with `[drive] `. The table does not dedicate a separate `DRIVER` column to controller detail. “Running” refers to the drive controller, not to the session lifecycle state, so a waiting-input session keeps the marker while its controller is verified running.

The marker is a display projection of the existing persisted drive summary. It changes no inventory, JSON, persistence, authorization, or controller behavior. Non-running and unverified drive details remain available through `drive status` and `info` rather than occupying a column in every list row.

Acceptance criteria:

- A verified running drive controller prefixes `SESSION_NAME` with `[drive] ` regardless of the session lifecycle state.
- An absent, unverified, stale, exited, failed, none, unknown, or empty drive observation adds no marker.
- The session table has no `DRIVER` column on either the interactive or standalone surface.
- The marker composes with the existing Provider session qualifier and remains visible under the existing table width rules.
- The change is display-only and does not alter protocol, JSON, persisted inventory, or drive behavior.

## PRD-M08 Session model name in the operator list

An operator looking at the session table wants to see which model each session is using now.
The session list therefore carries one optional model name per session, collected by the Provider
during periodic inventory from the workspace-list result it already reads, and rendered as one
compact column between `LLM` and `PROJECT_WORKSPACE`.

Which source wins is the Provider's decision and never the Cluster's. The Provider prefers the live
runtime model observation and falls back to the recorded metafile model name when the runtime value
has none, so the column names the model in use rather than a stale record. A task row reports its
own model rather than the manager's.

Acceptance criteria:

- A session whose Provider reported a runtime model name shows that name in the MODEL column.
- A session with no runtime model name, or one the Provider reports as unavailable, shows the
  recorded metafile model name instead.
- A session for which the Provider reported neither shows `-`, never an invented value and never
  an empty cell.
- The protocol carries one provider-neutral bounded string (`model_name`) on the Session resource;
  a value longer than the bound is refused by inventory validation rather than truncated.
- The list renders only the Server's persisted inventory; discovery obtains the name from the same
  workspace-list result and performs no per-row provider call.
- The MODEL column is opt-in for the brief column set used by `list --brief` and `lb`: it is
  omitted by default and returns only with `--model`, and `help list` documents the field.


## PRD-M09 Temporary session model selection

An operator can temporarily switch one live session from its currently observed model profile to another available profile for a positive bounded duration. The normal per-session model-selection command remains permanent when no duration is supplied. For a temporary selection, the Endpoint records the previous profile and expiry only after the initial switch is acknowledged, then automatically restores that previous profile when the duration expires.

The operator's newer choice always wins. Before automatic restore, the Endpoint verifies that the addressed session is still the same process generation and is still using the temporary profile. A replaced or closed session is skipped, while a different current profile supersedes the older pending restore. Restarting the Endpoint does not lose an active restore: an overdue row is processed by a bounded catch-up sweep after startup. Failures remain visible as terminal state with a bounded diagnostic rather than being silently dropped.

Acceptance criteria:

- `model <endpoint> <session> <profile> --duration 13m` submits a positive duration and absolute expiry for the existing per-session `agent.model.select` operation; omitting `--duration` keeps the existing permanent behavior.
- A successfully acknowledged temporary switch records exactly one pending restore for that Cluster session, including the previous and temporary profile identifiers, exact session generation, expiry, status, and bounded last error.
- On expiry, automatic restore runs only when the same session generation exists and the temporary profile is still current; successful restore is confirmed by a fresh model-catalog observation of the previous profile.
- A session closed or replaced before expiry becomes `skipped`; a newer manual model choice becomes `superseded`; an unavailable previous profile or execution/verification failure becomes `failed` with a retained error.
- Multiple temporary selections for one session use one slot and the latest acknowledged selection wins.
- Endpoint restart performs a bounded catch-up sweep. Server restart loses no authoritative state because the Server is not the pending-state owner.
- A bounded read surface exposes Cluster session ID, previous and temporary profile IDs, expiry, status, and last error without provider-private identifiers or credentials.
- Terminal records are retained only for a bounded period and cleaned without affecting active pending rows.

## PRD-M10 Current turn runtime in the operator list

An operator looking at the session table wants to see how long each session's current turn has been
running, so a long-running turn is visible without opening the session. The session list therefore
carries one optional turn runtime per session, collected by the Provider during periodic inventory
from the runtime observation it already reads, and rendered as one compact column between `MODEL`
and `PROJECT_WORKSPACE`.

The Provider decides whether a turn is open. It reports the runtime only when the provider's own
open-turn marker is present, so an idle session is reported as absent rather than as a turn that
just started. The Cluster converts nothing: the Provider publishes milliseconds and the display
rounds to whole seconds.

Acceptance criteria:

- A session whose Provider reported an open turn shows that turn's runtime in the CTS column, in
  whole seconds such as `42s`.
- A session with no open turn, no live process, or a Provider that could not measure the runtime
  shows `-`, never `0s` and never an empty cell.
- A measured turn of zero seconds shows `0s`, because a turn that just started is a real
  measurement and not absence.
- The protocol carries one provider-neutral bounded integer (`current_turn_ms`) on the Session
  resource; a negative or impossible duration is refused by inventory validation rather than
  rendered.
- The list renders only the Server's persisted inventory; discovery obtains the runtime from the
  workspace-list result already collected and performs no per-row provider call.
- The CTS column is part of the brief column set used by `list --brief` and `lb`, and
  `help list` documents the field.

## Priority

`PRD-M01` is high priority because the defect has already produced an extended false-offline incident and can prompt an unnecessary process or container restart.

## Global acceptance criteria

- A blocked established-connection write fails within the configured write timeout, which is positive and shorter than the liveness window it protects.
- The failed write retires only the exact affected peer; a replacement peer and unrelated peers remain active.
- No mutating frame is automatically replayed after uncertain delivery.
- A successful write crossing the slow-write threshold emits one warning with direction, Endpoint identity, generation, frame type, elapsed time, and threshold, but no payload or credential.
- A write failure emits a diagnostic and causes the affected connection to be retired through the existing authoritative cleanup path.
- Cancelling one operator request does not close an otherwise healthy shared Endpoint connection.
- Endpoint-initiated and Server-initiated handshakes each have one bounded total attempt time and leave no routable peer or worker after failure.
- Service shutdown cancels in-progress channel work promptly rather than waiting for the full normal timeout.
- Component and integration verification runs through documented Makefile targets.
- Deployment replaces Endpoint or Server processes only as required and never restarts a container that shares an Agent lifecycle boundary.

## Assumptions and constraints

- The normal liveness window is 30 seconds; the default write timeout is 10 seconds and the default slow-write threshold is 2 seconds.
- Writes to one WebSocket connection are serialized, while different Endpoint connections are independent.
- A transport timeout can make delivery uncertain and therefore cannot authorize an automatic command retry.
- The project is under maintenance; each logical unit requires reviewed evidence before commit and rollout.

## Open questions

- Whether one channel-wide environment variable should replace the current Endpoint-worded variable is decided in the engineering contract and compatibility review before implementation.
- Whether handshake timeout should reuse the channel write timeout or have a separate setting is decided from the complete handshake budget, not from one write call.
