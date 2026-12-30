---
maintainer: AI
author: DawsonLin
status: discussion-draft
created: 2026-10-27
---

# Adapter Mapping, Delivery Plan and Discussion

## This document is the only place provider detail belongs

Every section below describes how one adapter reaches one provider. That is the correct place for it,
and it is the only place it belongs.

The cluster contract is defined elsewhere and independently: `docs/agent-cluster-protocol.md` names
the abstract resources, operations, payloads, result documents, safety classes and error codes, and
`docs/agent-cluster-architecture.md` states the rule that the cluster defines the abstraction first.
Nothing in this document may change that contract. If a provider cannot satisfy a standard operation,
the answer is an explicit capability gap reported by the adapter, never a reshaped cluster operation
that happens to fit the provider.

Two habits follow, and both are mandatory when adding an adapter:

- Read the cluster contract first and ask what the adapter must supply to satisfy it. Do not read the
  provider first and ask what operation the cluster could offer instead.
- Keep provider vocabulary out of every other document. A provider flag, registry file, index or
  record format named in `internal/protocol`, in a Server route, in a stored document or in a CLI
  help body is a defect, even when it is only a comment.

## A provider implements the standard Adapter CLI

A provider is an independently built, tested and versioned project. It implements the Adapter CLI
wire protocol defined by Agent Cluster and owns every translation between that standard and its
concrete runtime. The Endpoint contains one generic CLI Adapter; it does not contain one compiled Go
package per provider.

```mermaid
flowchart LR
    Endpoint["Endpoint service"] --> Contract["Standard Adapter functions"]
    Contract --> Generic["Generic CLI Adapter"]
    Generic -->|"direct local process invocation"| ProviderCLI["Provider CLI"]
    ProviderCLI --> Backend["Provider-selected backend"]
    Backend --> Runtime["Provider business/runtime"]
```

The provider-selected backend is intentionally opaque to Agent Cluster. A provider CLI may invoke a
business CLI, call HTTP or an SDK, read provider-owned state, or use another implementation. For
TopsailAI, `providers/topsailai` invokes the installed TopsailAI business CLI. The generic CLI Adapter
must not know or reproduce those commands.

### Repository projects

The first two provider projects live under the Agent Cluster repository while remaining independent
components:

```text
providers/
├── topsailai/  # Standard Adapter CLI implementation for TopsailAI
└── mock/       # Reference provider and controlled test faults
```

Each project has its own build metadata, dependencies, unit tests, version and executable artifact. It
does not import Agent Cluster `internal/` packages and is not linked into `agent-cluster-endpoint`.
Co-location is source-management convenience, not an in-process integration model.

The production package boundary follows the component boundary:

| Package or artifact | Role | Default production installation |
|---|---|---|
| `agent-cluster-endpoint` | Endpoint service and generic CLI Adapter | Yes |
| `agent-cluster-provider-topsailai` | Optional TopsailAI provider executable | Only on nodes that use TopsailAI |
| Mock provider artifact | Conformance, integration and fault-injection tests | No |

The Endpoint package does not depend on the TopsailAI provider package or any future concrete provider.
Provider packages install one executable at a fixed path per Provider type and do not restart or
reconfigure the Endpoint. Because the path carries no version, installing the package replaces the
executable an Adapter runs, and a rollback is a reinstall of the previous package. The maintainer
script proves the installed bytes are the packaged bytes by comparing the manifest digest and by
running the binary's own `describe` request. The mock must not be included in default production
packages, images or node installation recipes.

The mock provider serves three purposes:

- a readable conforming reference implementation;
- deterministic inventory, execute, query and output behavior for Endpoint integration tests;
- locally configured broken modes for malformed framing, correlation mismatch, timeout, output limits,
  generation mismatch, false capability claims and incomplete streams.

A remote Adapter request can never select a mock fault mode. Test fixtures or local process-launch
configuration select it, so production input cannot activate a testing bypass.

### Provider CLI implementation rules

1. Implement the Cluster-defined protocol; never redefine operation names, query names, states, error
   codes or effect certainty from provider vocabulary.
2. Keep provider command names, flags, files, state labels and response formats inside the provider
   project. They must not appear in the Generic CLI Adapter or Endpoint service.
3. Read one request from stdin and write protocol data only to stdout. Write logs and diagnostics to
   stderr, within the advertised and enforced byte budget.
4. Echo the request ID and protocol version in every response or stream frame. Reject an unsupported
   major version before performing provider work.
5. Advertise only operations, Cluster-registered queries and control actions the provider CLI can
   actually implement. Return `unsupported` instead of emulating one operation with another.
6. Return provider-private resource keys and generation evidence. Never mint, persist or interpret
   Cluster resource IDs. Keep a resource key stable across restarts, repeated discovery and every
   claimed protocol-compatible upgrade; an unavoidable identity change requires an approved alias,
   mapping migration or new Adapter identity.
7. Revalidate `expected_generation` in the same execution path that performs a mutating operation; a
   previous `inspect` result alone is not sufficient.
8. Return provider evidence, not a complete Cluster receipt. Preserve uncertainty when delivery or
   provider effects are not confirmed.
9. Accept executable, business configuration, secrets and testing modes only from local administrative
   configuration. A remote request cannot replace them.
10. Exit when the request finishes or its input closes. For streaming operations, stop on cancellation
    and emit exactly one terminal frame when the channel remains writable.
11. Treat invocation helpers as children owned by the current call. A durable Agent or other business
    resource may outlive the provider CLI only after an explicit independent custody handoff; return
    unknown effect rather than acknowledged success when that handoff is uncertain.
12. Report truthful total, discovery, mutation and follow concurrency constraints. The Endpoint applies
    them per Adapter instance together with its stricter hard and local limits; the provider process must not
    assume an in-memory lock coordinates separate invocations.
13. Pass executable conformance without an Endpoint, Server, channel or Cluster database.
14. Declare `descriptor_revision` in the `describe` result and change it whenever the implementation
    changes. The Endpoint publishes that value as the advertised capability revision, copied through
    unchanged; it is never derived from the capability set and never replaced by the Adapter
    configuration's `revision`. The field is required, so an empty value is refused before any
    capability is published. Only the Provider knows when its own implementation changed, so a new
    implementation shipped under an unchanged revision makes the cluster report a stale fact.

### Trust model

Provider CLIs are locally trusted components for the MVP. This trust allows them to call provider
business tools and access provider-owned local state. Their separate process supplies dependency and
failure isolation, not a security sandbox. A provider running as the Endpoint OS identity may be able
to read files available to that identity; conformance cannot prove otherwise.

The provider contract still forbids modifying Endpoint databases, journals, credentials and Cluster
resource mappings. That is a correctness and integration obligation. Treating a provider as hostile
would require a future sandbox design and is outside this MVP.

### Configuration and executable ownership

Each Adapter instance names one locally approved provider executable and fixed launch configuration. The generic
CLI Adapter validates common fields, starts that executable directly with an argv array and no shell,
passes the Endpoint process environment through explicitly, applies bounded stdin/stdout/stderr, and
terminates only the exact process group it created.

The environment is passed rather than narrowed to a whitelist, and the reason is the architecture
rather than convenience. A Provider's own configuration is delivered through the process environment:
the packaged launcher exports `AGENT_CLUSTER_TOPSAILAI_CONTROL_ACTIONS` and
`AGENT_CLUSTER_TOPSAILAI_EXECUTABLE` before the Endpoint starts, and the Provider reads them at its own
process boundary. A whitelist would therefore have to name those variables inside the Endpoint, which
is exactly the provider vocabulary the cluster contract forbids, and a whitelist of generic variables
only would silently drop the configuration the operator exported. Narrowing the environment is also
not a security boundary here: the Provider runs as the same operating-system identity as the Endpoint
and is a locally trusted component, so it can already read anything that identity can read. The
inheritance is made explicit in code so the dependency is visible instead of implicit, and the trust
model below states what that does and does not protect.

Provider business configuration and secrets are local provider startup configuration, not an arbitrary
`settings` map copied into each request. The per-request protocol contains the adapter ID, function,
provider-private target, operation or query, payload, deadline and budgets. An operator request cannot
supply an executable, base argv, working directory, config path, environment override or test mode.

### Standard functions, queries and streams

The Endpoint calls the Adapter interface functions `describe`, `discover`, `inspect`, `execute`,
`query`, `query_command`, `read_output`, `follow_output` and optional `watch`. That interface is an
in-process Go contract, but the only implementation behind it is the Generic CLI Adapter, which
translates every call into one Provider CLI process invocation. Provider CLIs implement the process
protocol, not the Endpoint's Go interface.

`query` is one read-only framing function. Query names and their request/result schemas are a closed
Cluster registry. A provider may support `launch.options`, `project.catalog`, `history.messages`, `model.catalog` or
`session.messages`, but it may not add an arbitrary provider-namespaced query. Mutations use `execute`;
approved provider-specific actions use `ctl.<action>`.

Request/response operations use one JSON document in each direction. Streaming operations use JSON
Lines with a start frame, zero or more records and one terminal frame. A provider must not print a
banner, progress text or log line to stdout, because one non-protocol byte makes the response invalid.
The schemas and examples live in `docs/agent-cluster-protocol.md`; prose and conformance tests change
together.

### Project catalog mapping

`project.catalog` is the only Provider query used by the Cluster `project` command and the interactive
start wizard. For TopsailAI it invokes `topsailai project list --json` and returns each registered
project as a Provider observation. The Provider key is a stable digest of the project path, so a
display-name change does not mint a new Cluster identity. The Endpoint maps that key to an opaque
`project_id`; no TopsailAI row number, command spelling or registry-file detail enters the Cluster
contract. `launch.options` returns launch profiles only.

### Project registration mapping

`project.add` and `project.remove` are the only Provider mutations that change the project registry.
For TopsailAI they invoke `topsailai project add <folder> [name]` and `topsailai project del <folder>`.
Neither command touches project data: `project add` appends one registry entry and `project del`
removes one, and the Provider passes no flag that could delete the folder. The Cluster confirmation
text states that difference so an operator never reads a successful removal as a lost project.

`project.add` is the only standard mutation without a target, because the resource does not exist yet.
The Provider accepts that shape for this one named operation and refuses a target-less request for
every other mutation, so the exception cannot spread.

Both operations are confined to `AGENT_CLUSTER_ENDPOINT_PROJECT_ROOT`. The Provider resolves the
configured root once at startup and refuses registration when it is unusable, so an unconfigured root
disables the capability instead of falling back to a default. The folder is resolved with
`EvalSymlinks` and compared against the root, which refuses `..`, an absolute escape and a symlink
escape. The Endpoint performs the same check before dispatch, so the Provider's check is the second
half of a two-sided rule rather than the only one.

`project.remove` addresses the registry entry through the Cluster `project_id`. The Cluster mapping key
is a digest of the folder and cannot be reversed, so the caller carries the exact folder in the opaque
`provider_target` slot. The Provider recomputes the digest from that folder and refuses a mismatch,
which binds caller-supplied evidence to the durable identity the Cluster addressed. A slot naming a
different folder therefore cannot remove an entry the caller never selected.

### Identity and result translation

```mermaid
sequenceDiagram
    participant E as Endpoint
    participant G as Generic CLI Adapter
    participant P as Provider CLI
    participant T as Provider business tool

    E->>E: map Cluster ID to provider key and expected generation
    E->>G: call standard Adapter function
    G->>P: versioned JSON request
    P->>T: provider-specific command/API/SDK call
    T-->>P: provider-native result
    P-->>G: standard provider evidence
    G-->>E: validated internal result
    E->>E: update mapping or compose Cluster receipt
```

Discovery returns provider observations. The Endpoint alone converts them into standard public
resources through `ResourceMapper`. Execute returns provider operation evidence. The Endpoint alone
combines it with journal state, Cluster command identity and Endpoint instance facts to build the
complete `ExecutionReceipt`.

### Control actions

The provider CLI descriptor reports implemented `ctl.<action>` names and payload schemas. Endpoint
local policy approves the exposed subset and required permissions. Effective advertised actions are
the intersection. Provider-native argv construction belongs inside the provider project; the target
configuration contains no provider command template.

The Endpoint control-action catalog with `command` templates was removed by `2b58a0a2`, so it is
history rather than a compatibility seam. The policy keeps only action approval and permission;
provider-native command construction belongs to `providers/topsailai`.

### Adapter implementations

Exactly one Adapter implementation ships: the Generic CLI Adapter. It is provider-neutral and contains
no TopsailAI-specific command construction, JSON decoding, state translation, model/history/drive
mapping or output handling. All of that lives in the provider project.

Two Provider CLIs exist:

- `providers/topsailai` is the production provider. It is a separate Go module, is packaged
  independently, and drives the installed TopsailAI business CLI.
- `providers/mock` is a test-only provider. It is never packaged and never deployed. It exists so
  protocol conformance, BDD and integration checks can exercise the Generic CLI Adapter without a real
  TopsailAI installation.

The in-process TopsailAI adapter and the legacy `CommandAdapter` were removed rather than kept as
fallbacks, parity oracles or rollback targets. A configuration that still names either of them is
refused at Endpoint startup, because a silent fallback would run a provider CLI against a command line
written for a different adapter and the operator would see a provider error instead of a configuration
error.

Rollback reinstalls the previous package for the same `adapter_id`; it never restores the command-based
or compiled-in Adapter.

Endpoint accepts zero configured Adapters and remains connected while waiting for local configuration.
A local `agent-clusterctl` action drives an Endpoint per-adapter replace operation, which re-describes
one Adapter instance without restarting Endpoint or disturbing another instance.

The sections below describe verified TopsailAI behavior that `providers/topsailai` must satisfy. They
do not authorize Agent Cluster to keep or reintroduce TopsailAI-specific translation.

## Verified TopsailAI integration surface

This table describes help/documentation inspected on 2026-10-27, not successful live operations. Installed behavior and compatibility must be verified before implementing an adapter release.

| Abstract need | Documented CLI entry | Constraint |
|---|---|---|
| Discover session/task rows | topsailai workspace list --json --local | One document with host, pwd, home, task_dir, items and total; no verified pagination/checkpoint. `--local` keeps only rows recorded on this host, which is the scope one Endpoint owns; the flag is accepted only on the `list` subcommand, and the parent `workspace --format json` form parses unknown flags silently and would ignore it |
| Session locator | item session_id and pid | Row no is presentation only; PID alone is not stable identity |
| Provider relationships | is_task, session_name, project_workspace | Parent relations and stable task IDs need live fixtures; do not infer solely from display names |
| Submit input | topsailai runtime send -s SESSION -p PID --message=TEXT --json | pipe_written is delivery, not consumption; 1 MiB UTF-8 body bound and standalone EOF-line restriction |
| Queue side context | topsailai runtime btw -s SESSION -p PID --message=TEXT --json | injection_queued is not LLM consumption; append is not fully covered by transport timeout |
| Invoke approved control | topsailai runtime control ACTION -s SESSION -p PID -a JSON --json | Correlated control acknowledgement is not completion of asynchronous business work |
| Inspect channel health | runtime control heartbeat with exact selectors | Alive control channel is not Agent/LLM progress |
| Read recent session stdout | topsailai runtime logs -s SESSION -p PID -n N --json | One bounded snapshot; not follow, not task stdout or stderr |
| Follow session stdout | topsailai runtime logs -s SESSION -p PID -n N --follow | Live tail of plain text lines; `--json` is rejected together with `--follow` |
| Read session context | runtime control get_session_messages with exact selectors | Sensitive data; separate permission, bounded output and schema validation required |

Host scope differs between reads, deliberately, and the difference is per read rather
than per phase. Three reads pass `--local` and two do not:

| Read | `--local` | Why |
|---|---|---|
| `discover` | yes | The inventory lists only what this Endpoint can control. |
| `resolveWorkspaceTarget` | yes | `follow`, `output` and `query` act on this host's output and state. |
| `workspaceAuthority` | yes | Mutation authority stays host-local; see below. |
| `inspect` | no | Liveness must be answerable for a row recorded on another host. |
| `sessionAuthority` | no | The session registry is not host-scoped. |

`inspect` omits `--local` because resume authorizes on the absence of a live target:
a session recorded on another host is absent from a `--local` read, so a local
inspection would report it as not found and admit the resume while claiming the
target does not exist. A task directory shared between hosts is exactly the case
where resuming another host's session is intended, and the provider applies no
hostname filter to resume. Such a row reports `process_generation` as `null`,
because this host cannot verify a process it cannot see, so it is found but not
live and remains a valid resume candidate.

`workspaceAuthority` keeps `--local` on purpose, and this is a policy decision
recorded by the human on 2026-11-16. It is the revalidation read for a row-scoped
resume, `agent.drive.stop`, `workspace.clean`, every `ctl.<action>` and every
default mutation. Those operations change or delete provider state, so they are
confined to rows this host can see and confirm. The consequence is explicit: a
row-scoped target whose workspace row is recorded on another host is reported as
not found, and `requireLiveGeneration` reports its liveness as unverified. Both are
refusals rather than admissions, so the failure direction is safe.

Cross-host work therefore has one supported path: `agent.resume` with a
session-scoped key, which reads the session registry through `sessionAuthority` and
never passes `--local`. An operator who needs to reach another host's session uses
`resume -s <session_id>`; `clean` and `drive.stop` stay local by design and must not
be widened to compensate.

A workspace session identifier can now appear in several rows. The adapter maps
each row independently with its provider-returned opaque row key plus the private
selectors `session_id`, `pid` and `is_task`; those values are encoded only inside
the Endpoint resource mapping and never become a cluster ID or a Server routing
field. The adapter stores the row key verbatim and never parses its file-like
shape. `session_qualifier` is
forwarded as descriptive data so the CLI can render `[qualifier]session_name`.
An empty qualifier leaves the name unchanged.

Output reads always use the provider interface rather than opening provider files.
The adapter invokes `runtime logs -s SESSION -p PID`; an `is_task=true` row adds
`--is-task`. Snapshot and follow use the same selectors. Provider errors remain
provider errors and are never bypassed by reading log paths in the cluster. Other
provider operations continue to receive the clean session selector required by
their public CLI contract.

A row-scoped key can be resolved without a discovery subprocess, and the proof
happens entirely inside the provider project. The provider key is a digest over
`(session_id, provider_row_key, is_task)`, and `provider_row_key` is the stdout
filename, so a filename determines the key completely. The provider therefore
recomputes the digest for each stdout file in its own task directory and accepts
the key only when exactly one file reproduces it. This is a proof, not a guess: a
key whose file no longer exists matches nothing and falls back to discovery, and a
key that matches two files is refused rather than resolved to the first. The
cluster never parses a filename, never reads a log path and never learns the
directory layout; it only receives the provider's answer.

`is_task` is part of that identity rather than a display hint, because it selects
the filename family: a task row reads `.task.stdout` and a session row reads
`.session.stdout`. One session identifier can own both, so a wrong flag reads the
wrong file. The provider derives the flag from the filename it proved, which is
why the cluster contract needs no `is_task` field for this path.

Workspace JSON items are documented with no, filename, session_name, session_id, is_task, pid, status, created_at and project_workspace. Provider metadata paths must not be exposed by default in cluster summaries. Status values and reliability require fixture validation; do not map a generic status directly to task success.

Runtime JSON fields are documented as ok, exit_code, action, session_id, pid, delivery_state, error_code, message, bytes_written, request_id, response and delivery_unknown. Normalize by parsing the document and checking its semantics as well as process exit. Preserve precise provider error codes in a bounded namespaced detail.

`runtime logs` accepts 1–10000 lines, defaults to 20, and scans with an 8 MiB budget. Its response has lines, requested_lines, returned_lines, total_lines nullable, truncated, scan_limited, bytes_read and snapshot_size_bytes, plus selected filename. An empty scan-limited result is not proof of an empty file. Reflect truncation/limits to the user.

Both session and PID selectors mean a strict intersection. Ambiguous, stale or mismatched targets fail; do not retry using a looser selector or select the newest session. CLI local checks do not prove authenticated process generation. Endpoint maintains its own generation mapping and revalidates available evidence, but cannot manufacture provider guarantees.

The TopsailAI mapping for standard `workspace.clean` invokes `workspace clean -s SESSION -p PID --yes --json`. The adapter obtains both selectors from the Endpoint-private durable resource mapping; neither appears in the cluster payload. An empty session ID or non-positive PID fails with `exact_target_required` before provider execution, and the adapter never retries with only one selector. The provider JSON receipt remains the opaque `provider_response`, including deleted, empty, partial and rejected outcomes.

Prefer the unified `topsailai runtime` wrapper rather than the legacy `topsailai_send_control`: the latter documentation allows multiple targets/broadcast and success if at least one target responds. Cluster commands must not inherit that ambiguity. Do not expose all dynamically registered control actions merely because a CLI can invoke them; map only reviewed standard semantics into the public Endpoint API; provider-only actions remain local.

Platform distinction: network protocol and management services should be portable; the documented TopsailAI FIFO/Unix-domain control transports have platform constraints. Capabilities must reflect the actual host support. Do not advertise Windows delivery support on the strength of generic HTTP portability.

"Actual host support" means reachability, not the strongest available guarantee. A host that can
perform an operation through a weaker mechanism still supports it, and the weaker mechanism is
reported in the result rather than used to withhold the capability. The rule and its consequences are
stated in `docs/agent-cluster-protocol.md` under "A capability claim describes reachability, not the
strongest available guarantee".

The `agent.stop` gate is the worked example. It requires a readable process table, because the target
identity must be verified before a signal is delivered. It does not require a pidfd: when the pidfd
bindings are unavailable the provider CLI re-verifies the process identity immediately before
signalling, and the receipt reports `binding=identity_recheck` instead of `binding=pidfd`. Requiring
the pidfd here would hide an operation the deployment can serve, which is exactly what happened before
this rule was written.

## TopsailAI mutation argv mapping

Every row-scoped mutation addresses one exact agent, so the argv carries the
session identifier together with the row's own PID. A session identifier alone
names a session, not an agent: one session may run a manager and several task
agents at once, and the provider derives both the input pipe
(`{session}.{pid}.session.pipe`) and the injection file
(`{session}.{pid}.session.agent2llm_inject_messages.jsonl`) from the PID it
resolves. A session-only selector therefore always resolves the manager row, and a
message intended for a task agent is written to the manager's file where the task
agent never reads it.

| Standard operation | Provider argv |
|---|---|
| `message.send` | `runtime send -s SESSION -p PID [-m=MESSAGE] --json` |
| `context.inject` | `runtime btw -s SESSION -p PID [-m=MESSAGE] --json` |
| `agent.stop` | `runtime stop -s SESSION -p PID --json` |
| `workspace.clean` | `workspace clean -s SESSION -p PID --yes --json` |

`--is-task` is appended when the resolved row reports `is_task:true`, because that
flag selects the `.task.stdout` filename family. One session identifier can own
both a session row and a task row, so the flag is part of the address rather than a
display hint. This is the same selector pair `runtime logs` already carries, so one
spelling of "address this exact agent" serves every runtime surface.

`agent.stop` is the one exception, and it is the provider's rule rather than a
choice made here: `runtime stop` rejects `--is-task` with a usage error, because the
stdout kind is decided by the row that authorized the target and a global override
would address a different file than the evidence came from. The PID alone therefore
names the process, which is why this operation is classified as PID-only rather than
exact. `runtime stop` reuses the `workspace kill` evidence chain, so candidate
collection, identity verification, pidfd binding and the classified failure
vocabulary are the same code, and the two commands cannot disagree about which
process is authorized or how the signal is delivered. Its receipt carries the same
`signal_sent` delivery state, so the Cluster-side mapping is unchanged.

`agent.stop` uses `-p` rather than `-g`. The provider's `-g` compares
`item.generation == expected_generation`, and a generation is the process start
time in clock ticks: two processes started inside the same tick share it, so `-g`
reports `multiple_live_instances` and refuses the whole group. A PID names exactly
one process, which is the only selector that distinguishes siblings in that case.
The Cluster's own generation check still runs before any argv exists, so the two
selectors answer different questions: the generation proves the row is still the
live row the operator saw, and the PID proves which sibling it is.

A row that reports no PID is refused before any argv is built. Falling back to a
session-only selector would silently address the manager and return a successful
receipt for a message the intended agent never received.

## TopsailAI event stream mapping

`events.stream` maps onto the provider's `runtime events` subcommand. It is a stream, not a snapshot,
and the provider's own channel retains nothing, so the mapping carries no cursor and no replay
parameter: there is nothing to ask for.

| Standard need | Provider argv |
|---|---|
| bounded stream | `runtime events -s SESSION -p PID [--is-task] [--event-types CSV] [--exclude-event-types CSV] [--max-events N] [--no-tool-calls]` |
| follow stream | `runtime events -s SESSION -p PID [--is-task] [--event-types CSV] [--exclude-event-types CSV] [--no-tool-calls] -f` |

Four guards apply, and each one exists because omitting it produces a valid command that does the
wrong thing rather than an error.

**`--is-task` is part of the address.** A member agent writes only
`{session}.{pid}.{task_id}.task.stdout`, so without the flag the provider resolves the manager row and
the stream carries the wrong agent's events. The argv is therefore built by the shared selector helper
that `runtime logs` and the mutation builders already use, never spelled locally: a builder that
writes its own argv is the one that omits a selector.

**`--json` is never passed.** The provider rejects it together with `events`, because the output is
already one JSON object per line. A guard test asserts the exact argv across several payload shapes,
so a later change cannot reintroduce the flag.

**A non-positive PID is refused before any argv exists**, with `requires an exact PID`. A
session-only selector is a valid command that silently addresses the manager, which is a wrong-target
success rather than a visible failure.

**`--no-tool-calls` is the provider's own spelling of the quiet view.** The Cluster carries one
provider-neutral `quiet` flag and never names an event type, because which types are high-volume
payload is the Provider's judgement. The provider's choice to keep `tool_call.warning` while
withholding `tool_call.start`, `tool_call.end` and `tool_call.denied` is inherited rather than
re-derived: an operator who hides tool payloads has not asked to hide warnings about tools.

`--no-tool-calls` composes **additively** with `--exclude-event-types`, which is the provider's own
behaviour. The adapter must not turn it into a replacement, because that would silently discard an
exclusion the operator wrote.

`--event-types` is applied by the provider's server side and `--exclude-event-types` by its client
side, and the exclusion runs **before** the event count is incremented. That ordering is why the
Cluster forwards both verbatim instead of filtering locally: a Cluster-side filter would make
`max_events` count events the operator never receives.

Each stdout line is one JSON object. The adapter reads `event_type` and `timestamp` to build the
standard envelope, and forwards the `payload` member as **raw bytes**. It never decodes and re-encodes
the payload, because a typed round trip drops every member the adapter does not model and the operator
would read a trimmed record as the whole one. A line that cannot be decoded is dropped without ending
the stream; a line that was truncated is additionally labelled, because an unlabelled drop reaches the
operator as a complete stream that silently lost an event.

The provider writes warnings to stderr, never to stdout, so a warning can never be mistaken for an
event.

## TopsailAI detail seam mapping

The standard `session.detail` query carries two provider documents. This section is the only place
that records which provider command produces each one, because that mapping is provider detail.

The mapping has two branches, and which one runs is decided by whether the caller supplied an exact
row. The CLI supplies one, because it passes the inventory row's `provider_target`
(`internal/tui/commands_info.go:57`, `internal/tui/detail.go:84`) and that slot carries the PID
(`providers/topsailai/src/read.go:307-309`). The fallback exists for a caller that named no row, or a
row whose PID is zero.

| Branch | Standard seam | Provider entry |
|---|---|---|
| exact row with a PID | `provider_metadata` | `topsailai runtime info -s <session_id> -p <pid>`, every member except `runtime` |
| exact row with a PID | `provider_runtime` | the same document's `runtime` member |
| no exact row, or PID zero | `provider_metadata` | `topsailai session info <session_id> --json`, the whole stdout document |
| no exact row, or PID zero | `provider_runtime` | `topsailai workspace list --json --local -s <session_id> --include-runtime`, the `items[row].runtime` envelope |

The exact-target branch costs one provider call, because `runtime info` publishes that row's whole
record and its runtime observation together. Asking `session info` first would spend a second call to
recover fields the first document already carried. The split is `splitRuntimeMember`
(`providers/topsailai/src/query.go:830`), which gives the `runtime` member to the runtime seam and
every other member to the metadata seam, in the order the provider published them.

The fallback branch costs two calls, because `session info` answers for the session while the runtime
envelope is a per-row observation. `session info` is the metadata source there rather than
`workspace list`, because `workspace list` reports one row per output file and a session may own
several rows, while `session info` answers for the session itself. The runtime envelope is the
opposite case: it is a per-row observation, which is why it comes from the row the MESSAGES column
already selected, through the same `runtimeRow` selector, so the two surfaces cannot disagree about
which row they read.

Both branches forward every document as raw bytes rather than through a typed round trip. The adapter
models only the fields it needs to select a row; re-encoding a document from that model would silently
drop every field it does not name, and the operator would read a trimmed record as the whole one. A
field the provider adds or renames therefore reaches the operator without an adapter change.

Host scope differs per seam and per branch, and the difference is a property of the provider command
rather than of the seam:

| Branch | `provider_metadata` | `provider_runtime` |
|---|---|---|
| exact row with a PID | host-scoped: `runtime info` scans this host's task directory | host-scoped, same document |
| no exact row, or PID zero | not host-scoped: `session info` omits `--local` | host-scoped: the read passes `--local` |

`runtime info` carries no `--local` flag; it is host-scoped by construction, because it discovers rows
from this host's task directory (`cli/cli_topsailai/runtime_info.py:174-208`). So a session recorded on
another host has no exact row here, and the fallback branch describes it with a metadata document and
no runtime envelope. That is an unobservable row rather than a provider failure, so the seam stays
empty and the surface reports `not reported`. A provider call that actually fails is returned as an
error instead, because an empty field would present a failed read as a row nobody measured.

The adapter enforces no size bound of its own. The bound is a Cluster contract, so a provider-side
limit would create a second, invisible one: an operator who raised the Endpoint bound would still be
refused by the adapter, and the refusal would arrive as a generic provider error that sends the
investigation to a provider behaving correctly.

A document with no `runtime` member is returned whole as metadata with an empty runtime seam, because
that is the provider reporting no observation rather than a document that lost a field. The two cases
are deliberately not collapsed: an absent observation is reported as not reported, while a lost member
would be indistinguishable from a provider that never published one.

## Adapter execution policy

- Configure the provider CLI executable and provider roots locally per Adapter instance, never from a remote command payload. The generic CLI Adapter checks the Adapter CLI protocol at Adapter initialization; `providers/topsailai` separately checks the TopsailAI business CLI version/schema and reports degraded health on incompatible output.
- Invoke a fixed executable with an argv array and no shell. Messages beginning with a dash use the literal assignment form; no concatenated shell strings. Preserve Unicode and whitespace; validate encoded byte length and provider framing rules.
- Run discovery once per Adapter instance per cycle for periodic full Session reporting. Server-initiated fresh pulls use the same collector but are not coalesced with a periodic cycle: each refresh runs its own discovery, and only composition and publication are serialized, so never return stale cached data as a fresh pull result. Collect each Adapter instance independently from its Adapter CLI returned results, retain failed-source last-known data with explicit unknown/stale status, and assemble one structurally complete standard inventory with descriptive adapter metadata; Server then atomically replaces the SQLite sessions_json field only after validation. Bound historical provider inventory processing. The current full-output discovery may require a provider CLI enhancement for large histories.
- Query logs only on explicit requests; opening a panel must not start periodic snapshot polling. MVP does not require periodic stdout snapshot refresh. No fake stdout cursor, heuristic line-deduplication or promise of complete historical output.
- Follow is a separate capability from snapshot, and the adapter implements it with `runtime logs --follow`. The provider rejects `--json` together with `--follow` (`runtime_cli.py`), so the follow path consumes plain text lines and never passes `--json`; the snapshot path keeps its JSON envelope. The two paths therefore never share a decoder, and a follow record carries no provider envelope fields.
- The provider buffers stdout when it is not a terminal, so a follow child is started with `PYTHONUNBUFFERED=1` and any inherited value is stripped first. Without it every record would arrive at process exit instead of as it is written, which would make a live tail look like a hang. Measured on this host: a plain piped child delivers all lines at exit (0.93s), while the unbuffered child delivers them at 0.02/0.32/0.62s.
- A follow child is a bounded child process like any other: it is started with an argv array and no shell, its lifetime is bounded by the caller context, and it is terminated as a process group on cancellation. Stopping the follow child stops the tail, not the agent.
- Task stdout, stderr, cursor-based follow, stable task detail/progress and transactionally consistent discovery are not established by the inspected runtime interface; keep these capability gaps explicit. Noninteractive launch/resume/stop is also not established, but is now a mandatory MVP integration requirement: verify a safe existing public provider lifecycle entry point or propose a separately authorized provider enhancement before declaring MVP complete. Do not emulate resume by starting a fresh conversation or stop by merely interrupting a turn.
- Enforce outer process budgets and capture bounded stdout/stderr. If a killed or timed-out process might have acted, report unknown effects; stopping the CLI is not cancellation of provider work. Clean up only exact controller-owned CLI invocation helpers and descriptors; never treat reachable Agents as owned children or terminate their process trees. Provider CLI start/resume must support an independent Agent lifecycle rather than relying on Endpoint supervision.
- Normalize pipe_written, injection_queued and control_acknowledged without upgrading them to agent consumption or task completion. Honor delivery_unknown; never automatically resend mutating operations after uncertain results.
- Keep error context sufficient for diagnosis without logging prompts, secrets, raw environment or full output. Correlate the stable opaque invocation ID with a provider request reference where available; do not expose Cluster journal authority or assume generic provider idempotency.

## TUI interaction design

The operator runs a cluster CLI/TUI connected only to Server. Confirmed independent executable commands: `agent-cluster-server`, `agent-cluster-endpoint` and `agent-cluster-cli`; no role subcommands under a unified executable. Service names are `agent-cluster-server` and `agent-cluster-endpoint`; the product is Agent Cluster and the project is `topsailai_agent_cluster`. The third command is `agent-cluster-cli` rather than `agent-cluster-tui` because it serves both the interactive REPL/TUI and the noninteractive subcommands.

Fleet view: Endpoint, connectivity/freshness, standard resource labels, active session count, waiting-input count if supported, error/degraded summary. Cached data renders immediately with freshness, not an implied live guarantee.

Detail view: selected Endpoint -> Agent/Session -> optional Tasks. A lower panel can show explicitly requested bounded output snapshots; it must not periodically refresh them. Continuous follow is implemented as an explicit operator action (`logs -f`), not as a background refresh: the panel streams only while the operator asked for it, shows each record's observation time, and stops on the first keypress. Selection uses immutable IDs, not row positions.

Action panel: show only supported and permitted semantic operations. Confirm target identity and generation before submit; destructive controls need an explicit confirmation. Prompt input and side-context injection are distinct actions. Render only standard API forms with semantic descriptions and risk labels; provider-specific controls remain Endpoint-local.

Command panel: show admitted, dispatched, endpoint accepted, execution evidence and uncertain effects. A transport-acknowledged message must be displayed as delivered/queued, not task succeeded. Offline controls are disabled under the default policy; submitting during a disconnect race returns a durable status to inspect.

MVP provides start/resume/stop actions in both TUI and noninteractive CLI, with target authorization and destructive-action confirmation where applicable. It can also provide noninteractive list/show/message/command-status/explicit-output-snapshot operations alongside TUI so automation does not scrape terminal output. These operations share Server APIs and auth, not alternate provider paths.

## Post-start collection for immediate visibility

A successful `agent.start` forces one fresh collection for the Endpoint that
accepted it, in both the interactive REPL and the noninteractive CLI, so the
operator's next list already contains the launched session instead of waiting for
the periodic collection. The collection is scoped to that single Endpoint: a
workspace-wide collection would multiply provider discovery cost by the fleet size
for one launch. The client waits within the existing forced-collection budget, so
no new timeout is introduced.

The refresh is a convenience, not a readiness claim. Three outcomes are distinct:

- The collection returns the launched session, and the table shows it.
- The collection succeeds but omits the session. This is reported as
  `session submitted but not yet visible`, because a background launch is reported
  as submitted rather than started, and a session only becomes routable once its
  process is observed holding the output file. An immediate collection can
  therefore legitimately miss it. This is never reported as a launch failure and
  never triggers polling; the next periodic collection picks it up.
- The collection fails. The failure is a diagnostic on stderr and does not change
  the exit status, because the admission already succeeded.

A request the provider did not apply is not collected, since no session was
created. A client without the forced-collection seam keeps its read-only
behaviour. A `--json` caller receives the receipt alone, so the machine-readable
document is never corrupted by an appended table. The pending-visibility decision
compares standard session IDs before and after the collection, so it needs no
provider-specific parsing and no additional protocol field.

The interactive REPL goes one step further and arms the same live tail as
`logs -f` for the session that appeared, so the operator watches the new session
without typing `logf`. The tail is armed after the collection, because the
launched session's cluster identity and generation are minted by that collection;
arming earlier would bind an empty generation, which the Endpoint rejects with
`generation_required`. The launched session is identified by the same
before-and-after comparison, never by parsing the receipt, because the receipt's
provider document is opaque to the Server and must stay opaque to the TUI. No
session appeared, more than one appeared, or the generation is unverified: no tail
is armed and the reason is reported. The noninteractive CLI keeps its existing
behaviour and receives no extra output.

## Questions for the next discussion

### Scope and topology

- Confirmed: Endpoint is machine-scoped; one OS Endpoint process hosts multiple adapters for different agents. Local multi-account execution policy still needs specification.
- Server active pull is required and can use the existing outbound-established connection. Whether direct remote Endpoint HTTP access is also needed remains open; it is not a prerequisite for active pull.
- Confirmed: start/resume/stop agents is required in the first release. Automatic task scheduling/placement is a separate, unapproved feature.
- Which real second agent provider should prove the abstraction? A provider with materially different semantics is more useful than a second copy of TopsailAI.

### Interaction and safety

- Which instruction types are essential: user input, context injection, soft interrupt, request-level retry, stop process, or others? These are not interchangeable operations.
- Confirmed: no periodic stdout snapshot refresh is required. Confirmed: continuous follow is required in both the interactive REPL and the standalone command, and it is implemented as an explicit `logs -f` action. Task stdout, stderr and a cursor-based historical replay remain unverified capability gaps.
- Is a single-user deployment sufficient initially, or are multiple operators/tenants required? Recommended: single administrative domain with authenticated operator scopes; retain tenant scoping seams but do not claim multi-tenant isolation yet.
- Should commands ever queue while an Endpoint is offline? Recommended: no for MVP; avoid stale intent surprises.

### Engineering choices

- SQLite support and latest-only Session JSON persistence are confirmed requirements. Confirm or replace the remaining Go + HTTP/OpenAPI + WebSocket + SSE proposals.
- Confirm fleet/history/concurrency assumptions, retention and latency budgets before treating them as acceptance commitments.
- Confirm MVP single active Server; HA, task scheduling, automatic failover/reassignment and cross-endpoint resource placement are separate projects/features, not implied by centralized visibility.

## Current conclusion

The recommended abstraction is a capability-based management protocol plus Endpoint adapter contract, not a universal wrapper around CLI strings. Preserve provider truth, target identity and uncertain execution boundaries. MVP includes observation, exact instruction routing and agent start/resume/stop through one machine-scoped Endpoint with multiple adapters. Periodic stdout snapshot refresh is not required. Prove portability with another provider before claiming heterogeneous compatibility; automatic scheduling remains separate.

## Planning reference

Implementation phases, verification plans and execution evidence are maintained separately in `.task/plan_20261027T153140_agent-cluster-delivery.md` (project-relative path), not in the design documents.

## Confirmed Session synchronization

Endpoint periodically reports the full standard Session list (internally collected from sources such as TopsailAI workspace inventory); Server validates and commits the latest list to one SQLite JSON TEXT field per Endpoint. Server can actively request a fresh list. Both paths share revision checks and atomic replacement; no Session history or per-Session SQL rows. TUI refreshes current inventory after post-commit notifications, independently of stdout. Independent entry points are `agent-cluster-server`, `agent-cluster-endpoint` and `agent-cluster-cli`.

## Adapter privacy and resource routing

Server has no adapter table, adapter execution selector or provider-specific operation. Adapter identifiers and standard summaries may be reported inside sessions_json for display and generic filtering. Endpoint owns the private registry and maps public resource IDs/generations or launch_profile_id/profile_revision to the appropriate local adapter. TopsailAI command names, PID/provider mappings, capability translation and configuration in this document describe Endpoint internals only. Standard inventory normalizes local observations and includes adapter summaries plus Session adapter_id associations, rather than unvalidated raw CLI documents. Adding a second adapter requires no Server code, table or public schema change. Endpoint exposes aggregate collection failure and may report bounded per-adapter health summaries; Server does not independently probe or interpret adapter internals.

## Controller-only collection contract

Endpoint invokes the configured Adapter CLI and formats its returned data. It does not decide which provider records exist, scan processes/files independently, adopt Agent processes or implement automatic restarts. Adapter commands determine collection scope and facts, including running/exited/resumable entries; preserve evidence and unknown fields under the agreed formatting contract without inventing readiness or progress. Standard resource mapping is a controller reference, not Agent ownership. Agent lifecycle is independent of Endpoint in the control sense: explicit start/resume/stop are requests sent through the corresponding CLI only, and the Endpoint never supervises or adopts an Agent. That independence does not extend to process survival when both share one lifecycle boundary, such as a container that hosts the Endpoint and its Agents together; see `docs/agent-cluster-architecture.md`. Collection failures have isolated budgets and never block other Adapter publication.

## TopsailAI drive mapping

The provider exposes a resident session driver that submits input on the
operator's behalf. The adapter maps it onto the standard drive operations and the
standard Session `drive` summary; Server never parses a provider driver field.

| Standard need | Provider entry | Constraint |
|---|---|---|
| Start a controller | `workspace driver start -s SESSION --json` | The provider selects the unique live row and rejects an ambiguous target itself; the adapter passes no PID because a cluster generation is not a provider PID |
| Stop a controller | `workspace driver stop -s SESSION --json` | Addresses the recorded controller, including a residual record whose process is gone, so it does not require a live target |
| Observe controller state | the `driver` object in `workspace list --json --local` | `null` means no observation, not a confirmed absence |

Provider state mapping: `ON` becomes `running`, `STALE` becomes `stale`, `EXIT`
becomes `exited`, `FAIL` becomes `failed`, `-` becomes `none`, and `?` or any
unrecognized value becomes `unknown`. A state other than `running` is never
reported as verified, so an unverified record can never be presented as an active
controller.

Provider outcome mapping: `launched`, `already_running` and `status_read` are an
acknowledged submission; `stopped` and `already_stopped` are an acknowledged
signal with a confirmed exit; `rejected` and `failed` are not applied;
`unconfirmed` keeps unknown effect certainty and is never retried automatically.
The provider prints its outcome document on stdout even when it exits non-zero, so
the adapter preserves that document instead of flattening every failure to a
generic error.

Explicit gaps: `drive log` and `drive meta` exist only in the provider's
interactive loop, so a cluster command cannot reach them without a provider
non-interactive surface; the adapter must not read provider record files instead.
The driver task goal is provider-environment-only with no `--task-goal` flag, so
MVP accepts no goal and the provider default applies; smuggling an
operator-supplied goal through a process environment variable would let a remote
payload control provider execution through an implicit channel.

## TopsailAI environment model mapping

The provider keeps two different model surfaces, and the adapter maps each onto a different
standard operation. They are not interchangeable: one describes what a single session can switch
to, the other describes what a future launch on this machine would use.

| Standard need | Provider entry | Constraint |
|---|---|---|
| `agent.model.registry` — list the models this machine can launch with | `models list --json` | One read answers the whole registry, including which entry is selected |
| `agent.model.set` — declare the model a launch should use | `models set <id> --json` | The provider validates the identifier itself; the adapter runs an availability preflight first so a refusal proves nothing was written |

### The registry keys on the provider identifier, the catalog keys on the display name

`models list --json` reports both `id` and `name`, and they are different values. The provider
derives the identifier from the display name, so `models add "My Model"` produces
`id=my-model` and `name=My Model`.

The environment registry keys on **`id`**, because the provider's selection file is keyed by the
identifier and `models current` reports `model_id`. The session catalog keys on **`name`**, because
that is what the session-scoped selection command accepts. The two key spaces are deliberately
separate: re-keying the session catalog would orphan every mapping already persisted, and matching
a selection by display name would silently fail to find the model in use whenever the two differ.

`provider_id` travels beside the Cluster profile ID so the Cluster can compare the selection
without parsing the profile identifier.

### The selection is read from the same document as the list

`selected` is the provider's own answer to "is this the model in use", and it is read from the same
`models list --json` document that supplies the entries. The adapter does not call
`models current` as well.

That is a correctness decision, not an optimisation. When the selected model is disabled, the two
provider surfaces disagree: `models list --json` reports every entry as `selected:false`, while
`models current` reports `selection_invalid`. A disabled model is not what a launch would use, so
`selected:false` is the true answer and `selection_invalid` describes a stale record. Reading one
document makes the disagreement structurally impossible and removes a provider call.

All entries `selected:false` means the machine declares no default, and the Cluster reports the
model in use as unknown. Two entries `selected:true` is refused rather than resolved to the first,
because "which model is in use" must have exactly one answer.

### `project_overrides` is deliberately absent

The provider can answer "which model does this one folder resolve to" through
`models list --project PATH`, and that read does reflect a project override. What no provider
command can do is **enumerate** which folders carry an override, so the adapter cannot fill a
per-project list without reading the provider's private selection file.

The adapter therefore omits the field rather than guessing. The Cluster contract allows it to be
absent, and the surface reports the machine-level answer with its source stated, so an operator is
never told that one value applies to every folder on the machine.

### The availability preflight runs before the write

`agent.model.set` maps onto `models set <id> --json`. Before that argv is built, the adapter reads
`models list --json` and refuses an identifier that is absent or disabled.

The preflight exists so a refusal proves nothing was written. The provider's own validation still
runs inside `models set`, so this is a preflight rather than a substitute: a model disabled between
the two calls is still refused by the provider, and the receipt carries that refusal.

The provider's `--project` flag is never passed. One standard operation must not mean two scopes,
and a machine-wide declaration is the only thing `agent.model.set` expresses.

## TopsailAI session model name mapping

The standard Session resource carries one optional `model_name` for the model a session is using
now. The Provider fills it during periodic discovery from the same
`workspace list --json --local --include-runtime` document it already reads, so the column costs no
provider call and `list` still renders only the persisted inventory.

Provider extraction is a two-source rule, and both sources are per row:

| Source | Field | When it wins |
|---|---|---|
| runtime observation | `runtime.data.model.name` | when the runtime envelope is `ok`, `data` is `ok`, and the name is a real value |
| metafile record | `metafile.model_name` | when the runtime source has no usable value |

Three provider details matter here and none of them crosses the Cluster boundary:

- The provider emits the literal `unavailable` when the runtime attribute is missing or null. That
  literal is not a model name, so the Provider maps it to absent and falls back to the metafile.
- The item's top-level `model_name` is deliberately NOT used. It is the session-database column
  merged from a batched lookup, and on live data it has disagreed with both the metafile and the
  runtime, reporting a stale model while both per-row sources agreed. Task rows carry no
  top-level field at all.
- A task row resolves from its own metafile and its own runtime envelope, never from the manager
  row that shares its session identifier.

The Provider emits the resolved value as the `model_name` session attribute. The Cluster validates
its 256-byte bound and renders it; it never decides which source wins and never combines two
values.


## TopsailAI current turn runtime mapping

The standard Session resource carries one optional `current_turn_ms` for how long the session's
current turn has been running. The Provider fills it during periodic discovery from the same
`workspace list --json --local --include-runtime` document it already reads, so the column costs no
provider call and `list` still renders only the persisted inventory.

The Provider reads the row's own runtime envelope and requires all of the following before it
publishes a value:

| Condition | Meaning |
|---|---|
| envelope `state` is `ok` | the row's process answered the control channel |
| `data.ok` is true | the provider reported an active agent for the row |
| `data.session.runtime.turn_started_at` is non-null and non-blank | a turn is open |
| `data.session.runtime.current_turn_seconds` is a finite non-negative number | the provider measured the turn |

The provider's own `turn_started_at` marker is what decides whether a turn is open. A null marker
means no turn is running, so `current_turn_seconds` is the provider's idle zero rather than a
measurement, and the value stays absent. That distinction is the whole point of the column: an idle
session and a turn that just started are different facts, and collapsing them would make every idle
row look busy.

The Provider converts seconds to milliseconds with rounding, refuses a negative or unbounded
duration as absence rather than publishing a value the Cluster contract would reject, and emits the
result as the `current_turn_ms` session attribute. The Cluster validates the bound and renders it in
whole seconds; it never converts the unit and never defaults an absent value to zero.

A row whose runtime envelope is absent, refused, or carries no session timing reports no value, and
one unusable row never fails the inventory.
