---
maintainer: AI
status: active
---

# Engineering Contract

## Boundary map

Agent Cluster has four relevant channel boundaries:

- Operator request to Server HTTP API.
- Server to one addressed Endpoint over one authenticated WebSocket peer.
- Endpoint to Server over the same peer connection.
- Candidate connection to established authoritative peer during handshake.

The Server remains a router and the Endpoint remains the local authority. A channel timeout changes transport custody only; it does not change operation authorization, provider behavior, command identity, or effect certainty.

## Seam index

| Seam ID | Sides | Direction | Transport | Owner |
|---|---|---|---|---|
| `S-01` | Server and established Endpoint peer | bidirectional | authenticated WebSocket frames | `internal/channel` |
| `S-02` | Server and candidate Endpoint connection | bidirectional | bounded WebSocket handshake | `internal/channel` |
| `S-03` | Operator request and shared peer write | request to transport | HTTP cancellation plus WebSocket write | Server channel service |
| `S-04` | Operator and any installed binary | request to standard output | process argv and stdout | `internal/version` and each provider module |
| `S-05` | TopsailAI Provider and Endpoint inventory | provider observation to standard inventory | Provider CLI stateless control action | `providers/topsailai` and `internal/protocol` |
| `S-06` | Standalone CLI and Endpoint mutation authority | inventory read to immutable intent | Server HTTP read and command submission | `src/main/agent-cluster-cli` and `internal/endpoint` |
| `S-07` | Two operator CLI processes on one trigger path | concurrent trigger attempt to exclusive run | operating-system file lock beside the trigger script | `internal/tui` |
| `S-08` | Endpoint and preferred Server channel listener | Endpoint probe to liveness answer | authenticated HTTPS GET of the channel listener's `/healthz` route | `internal/channel` |
| `S-09` | TopsailAI Provider and Endpoint inventory | provider observation to standard inventory | provider attribute `model_name` on a Session observation | `providers/topsailai` and `internal/protocol` |
| `S-10` | Operator, Server, and Endpoint temporary model control | authenticated command and bounded state read | Server-routed command/query plus Endpoint-local durable timer | `internal/endpoint` and `internal/storage/endpoint` |
| `S-11` | TopsailAI Provider and Endpoint inventory | provider observation to standard inventory | provider attribute `current_turn_ms` on a Session observation | `providers/topsailai` and `internal/protocol` |

## S-01 Established peer writes

### Exchanged semantics

A frame is addressed to one exact peer identified by Endpoint identity, connection generation, and connection object. Writes to that connection are serialized. Different peers do not share write custody.

### Error behavior

- A write timeout or transport failure retires the exact peer connection.
- Cleanup must not remove a newer replacement peer.
- Existing disconnect cleanup releases pending requests and persists the offline projection.
- A failed mutating write is never replayed automatically because delivery may be uncertain.
- Command journal and deduplication rules remain the only recovery authority.

### Timeout and retry principle

Every established-peer write has a positive transport budget shorter than both sides' liveness failure window. The default is 10 seconds. There is no transport-level automatic retry.

### Compatibility rule

Changing the timeout or logging behavior does not change frame schemas, command IDs, operation schemas, storage formats, or provider contracts.

## S-02 Candidate handshake

### Exchanged semantics

The complete attempt includes transport dialing or acceptance, hello, acknowledgement, attachment confirmation, and authoritative installation. A candidate is not routable until the handshake state required by its direction is complete.

### Error behavior

A failed or timed-out attempt closes only the candidate connection, stops its candidate worker, and removes it only if it became the exact installed peer. A failed candidate must not replace or remove an already healthy peer.

### Timeout and retry principle

One attempt has one total deadline. Individual handshake steps do not each receive a fresh full budget. Reconnection policy may start a later new attempt after the previous candidate has been completely released.

### Compatibility rule

Protocol major/minor negotiation and connection-generation fencing remain unchanged.

## S-03 Request cancellation and shared transport

### Exchanged semantics

An operator request owns its result wait but does not own the shared Endpoint connection. The Server service lifecycle owns the connection and its transport write custody.

### Error behavior

- Cancelling an operator request stops that request's wait and pending registration.
- Cancellation alone must not close a healthy shared connection.
- A genuine transport timeout retires the connection even if the originating operator request still exists.
- Server shutdown cancels both pending waits and in-progress transport work promptly.

### Timeout and retry principle

Business request budgets and channel write budgets are separate. A transport write derives from the service/peer lifecycle and its own write timeout, not directly from an HTTP request cancellation signal.

### Compatibility rule

Existing API timeout responses and machine error codes remain stable unless a separate API change is approved.

## Ownership and invariants

- One authoritative writer exists for peer registry mutations: `internal/channel.Server`.
- A peer is removed by exact identity, never by a stale Endpoint ID lookup alone.
- Each pending request remains bound to the Endpoint and connection generation it was sent through.
- Slow-write logging observes duration only and never records frame payloads, credentials, signatures, tokens, or provider documents.
- A timeout is evidence that the transport is unusable, not evidence that a provider operation was not applied.
- The Server process remains alive when one peer is retired.
- Endpoint isolation remains intact: no frame from one Endpoint can satisfy or influence another Endpoint's pending request.

## Forbidden crossings

- No HTTP request cancellation may directly own or close a shared Endpoint connection.
- No transport helper may automatically resend a mutation on a replacement connection.
- No Server channel code may inspect Provider-private payload content to decide timeout or retry behavior.
- No peer failure may trigger a broad process or container restart.
- No stale peer cleanup may remove a newer replacement peer.
- No handshake candidate may be exposed as routable before the required attachment state is complete.

## S-04 The version document

### Exchanged semantics

The operator asks an installed binary which build it is, and the binary answers with
one document. The document carries nine facts: `component`, `version`, `commit`,
`treeState`, `buildDate`, `toolchain`, `compiler`, `os` and `arch`. The human-readable
form is six lines and the first line is `{component} {version}`. The machine form is
one JSON object with exactly those nine keys, requested by `--json`.

### Ownership

The binary owns the answer. No Server, Endpoint or channel participates, so the
version answer is available on a node whose Server is unreachable and on a binary
that cannot start. Each provider module owns its own implementation because a
provider is an independent module that must not import the cluster packages; the
contract is the shared fact, not the shared code.

### Invariants

- `version` is the release version and never carries a packaging marker. A build
  from an uncommitted tree states that fact in `treeState`, not in `version`.
- `commit` is the complete hash, so it can be passed to git without translation.
- `toolchain` carries no platform suffix, because `os` and `arch` carry the platform.
- A fact the build did not supply is reported as `unknown`, and `version` becomes
  `0.0.0-unpackaged`. No field is ever fabricated.
- The answer exits zero, writes only to standard output, writes nothing to standard
  error, emits no colour, and ends with one newline.

### Failure behaviour

The version answer cannot fail. It is produced before configuration is read, so a
binary with a missing or invalid configuration still answers. A request that is not
recognised as a version request is not answered, and the binary continues to its
normal behaviour.

### Compatibility

The nine field names and their order are the contract. Adding a field is a contract
change that requires a new decision; renaming or removing one breaks every consumer
that parses the document. The human-readable layout is stable at six lines so a
consumer may read the first line alone.

## S-05 Session LLM activity summary

### Exchanged semantics

A Session resource may carry one optional LLM activity summary with five independent measured
components: requests per minute, request p95 duration in milliseconds, and trailing-five-minute
counts for request failures, tool-call failures, and content mistakes. It also carries the
observation time. The Provider fills the summary from one periodic workspace-list result; the
Cluster forwards and validates it, and operator list surfaces render it.

### Ownership

The Provider owns the measurement source, extraction from workspace-list statistics, and unit
conversion. The Cluster owns the normalized field names, bounds, presence rule, fixed failure
count order, and presentation contract. The summary never carries a Provider action name, raw
Provider document, or Provider-specific envelope.

### Invariants

- Absence and a measured zero are different facts. A missing, unavailable, invalid, or failed
  statistic is absent, never invented as zero.
- Periodic discovery performs one workspace-list business command and never performs a
  statistics control call for each row.
- One row's missing or invalid statistic does not fail the inventory or remove another valid
  component from that row.
- The summary is an observation taken at collection time; a render never reads a live value.
- A non-zero failure suffix always carries all three counts in request, tool, content order.

### Compatibility

The three failure counters are additive optional fields inside the existing optional summary.
Older Providers omit them, and older Servers or CLIs ignore them. There is no schema version
bump or migration.

## Failure principles

- Slow success is logged and the connection remains usable.
- Timeout or transport failure is logged and the exact connection is retired.
- Failure to persist an offline transition is logged separately from the transport failure.
- A missing terminal transport acknowledgement remains an uncertain boundary; it is not rewritten as confirmed failure or success.

## Compatibility and release status

The project is under maintenance and has deployed nodes. This change must preserve existing frame and API compatibility. Configuration aliases, if renamed from Endpoint-specific to channel-wide names, require an explicit deprecated mapping and tests during the compatibility window.

## Non-goals

- Active-active Server authority.
- Exactly-once command execution.
- Provider-specific retry or reconciliation behavior.
- Cross-Endpoint relay.
- A new durable queue for channel frames.

## S-06 Standalone mutation generation

### Exchanged semantics

A standalone live-process mutation names an Endpoint and a target token that is either a Cluster
resource ID or a provider session ID. Unless the caller states `--generation`, the CLI reads the
matching committed inventory row and copies its `provider_generation` plus opaque Provider target
evidence into the immutable intent. A former generation positional is not part of the standalone
grammar.

### Ownership and invariants

- The inventory read supplies evidence only. The Endpoint remains the mutation authority and
  revalidates the generation before invocation; the Provider repeats the check in the execution path.
- Automatic resolution searches the Cluster resource ID namespace first and the provider session ID
  namespace second. A provider session ID that matches exactly one row resolves to that row's Cluster
  resource ID. It must not choose the first of several matches, because one Provider session may have
  several independently addressable rows; several matches are refused with the candidate rows.
- `--qualifier <value>` narrows the provider session ID namespace only, matching the qualifier each
  candidate row carries. It never widens the search: a value that leaves no row, or that contradicts
  the qualifier of an explicitly named Cluster resource ID, is refused locally before admission, and
  several rows left after narrowing are still refused with the remaining candidates. Commands that
  address no session row refuse the flag.
- A missing row or empty generation fails locally for a live-process operation. The CLI never submits
  an empty generation and relies on the Endpoint to discover what the caller meant.
- `--generation` is an explicit override and is forwarded unchanged. It never suppresses Endpoint or
  Provider revalidation.
- Non-live operations retain their own authority rules and do not gain a generation merely because an
  inventory row has one.

### Failure behavior

A replacement between lookup and execution produces `target_generation_mismatch` with
`effect_certainty=not_applied`. The durable receipt remains authoritative and retains the existing
zero process exit status; the standalone human-readable surface adds a diagnostic that identifies the
stale-generation refusal and its remedy. Syntax and local lookup failures occur before admission and
exit nonzero.

### Compatibility rule

The wire target and generation checks do not change. Existing automation may keep using
`--generation`. Positional generation spellings are intentionally removed because retaining them
preserves the text/generation ambiguity this seam exists to eliminate. The interactive REPL remains
unchanged.

## S-07 Trigger path exclusivity

### Exchanged semantics

Two operator CLI processes on one host may arm `watch --trigger` on the same trigger script. The
trigger path is the coordination key: before a script runs, the process takes a non-blocking
exclusive operating-system file lock on a lock file in the directory of the configured trigger
script. The process that wins the lock runs the script; a process that finds the lock held skips
the transition silently, with no diagnostic, no retry and no wait.

### Ownership

The trigger path owns the lock, and the lock file lives beside the script, so a configured path
carries its own lock instead of a fixed location. Each script has its own lock file, so two
scripts in one directory do not block each other. The operating system owns the lock lifetime:
the kernel releases it when the holding process dies, so no hand-written PID file is used and a
crashed watch cannot leave the path blocked.

### Invariants

- At most one trigger run per trigger path is in flight at a time across processes.
- The lock is released when the script finishes, before the in-flight slot is cleared.
- The lock file is never removed, because unlinking it would let a second process lock a
  different inode at the same path.
- A lock that cannot be created or taken stops the script and reports one diagnostic; the script
  never runs unlocked.
- A transition that arrives while this same process's script is still running keeps the existing
  dropped-overlap diagnostic.

### Failure behavior

Contention is not a failure: the losing process skips the transition with no diagnostic. A lock
file that cannot be opened or locked is reported once through the existing de-duplicating
diagnostic path, and the script does not run. A platform with no operating-system file lock
fails closed the same way rather than running unlocked.

### Compatibility rule

The trigger command surface, the payload variables, the child environment whitelist, the timeout
and the script execution contract do not change. The lock file is hidden and ends in `.lock`, so
a trigger directory that is also a repository ignores it without a second rule.

## S-08 Preferred Server liveness probe

### Exchanged semantics

The Endpoint's configured addresses are channel addresses, and the channel listener
answers a plain `GET /healthz` with `200` and `{"status":"alive"}` before the
WebSocket upgrade. The probe asks only whether the preferred Server is alive; it
carries the same client certificate the dial presents, because the channel listener
requires it, and it never installs a channel link.

### Ownership

The Endpoint owns the probe cadence and the decision to return. The Server owns the
answer: the route reports liveness only, the same question the API listener's
`/healthz` answers, and it does not report readiness, storage health, or admission.

### Invariants

- The probe is bounded to 5 seconds, so a Server that accepts a connection and never
  answers cannot hold the loop open.
- The probe never creates a peer, a generation, or a pending request.
- A healthy answer closes the current link; the existing reconnect walks the ordered
  address list from the first entry, so a first Server that answers a probe but
  refuses the channel falls through to the next address.
- The probe runs only while the Endpoint is attached to an address that is not the
  first configured one, and only when at least two addresses are configured.

### Failure behavior

A probe that fails, times out, or is refused is not an error: the Endpoint stays on
the Server it is attached to and probes again at the next interval. A probe that
succeeds while the Endpoint is already on the preferred address does nothing.

### Compatibility rule

The channel frame schemas, the handshake, the fencing rules, the address list
semantics and the existing reconnect path do not change. The route is additive: a
Server that does not serve it answers the upgrade refusal it answered before, which
the probe reads as "not healthy yet".

## S-09 Session model name

### Exchanged semantics

A Session resource may carry one optional model name describing the model the session is using
now. The Provider resolves it from the periodic workspace-list result it already reads, preferring
the live runtime model observation and falling back to the recorded metafile model name when the
runtime value has none. The Cluster forwards and validates the value, and operator list surfaces
render it as one column.

### Ownership

The Provider owns which source wins, the extraction from its own documents, and the decision that
an unavailable runtime value is not a name. The Cluster owns the normalized field name
(`model_name`), its byte bound, the refusal rule, and the presentation contract. The Cluster never
chooses or combines names, and the value never carries a Provider field path, document envelope or
action name.

### Invariants

- A missing name is reported as absent, never as an empty name, a dash literal, or a guessed
  Provider default. Operator surfaces render absence as `-`.
- Periodic discovery performs no additional provider call: the name comes from the workspace-list
  result already collected.
- One row's missing or unusable name never fails the inventory.
- The value is an observation taken at collection time; a render never reads a live value.
- A task row carries its own model, never the manager row's value.

### Compatibility rule

The field is additive and optional inside the existing Session resource. Older Providers omit it
and older Servers or CLIs ignore it, so there is no schema version bump and no migration.


## S-10 Endpoint-owned temporary model control

### Exchanged semantics

The operator extends the existing per-session `agent.model.select` intent with optional Cluster duration and expiry metadata. The Server authenticates and routes that initial request exactly once. The Endpoint observes the previous profile, executes the requested selection, and, only after an acknowledged effect, durably owns one pending restore for the Cluster session. A bounded read query returns the Endpoint-owned state through the Server without moving ownership to the Server.

The Provider boundary does not change: an adapter receives the existing selected profile mapping only. Duration, expiry, status, generation fencing, cleanup, and automatic execution are Cluster semantics and never provider vocabulary.

### Ownership and invariants

- The Endpoint database is the sole authoritative writer of pending restores. The Server neither persists the state nor stores a credential that could perform the restore.
- One Cluster session has at most one row. A later acknowledged temporary selection atomically replaces the earlier pending intent.
- The row binds to the exact Cluster session resource and provider generation observed for the initial switch.
- Automatic restore first observes the live catalog. It may select the previous profile only when the temporary profile is still current; a different current profile is a newer human choice and supersedes the row.
- The internal restore uses normal Endpoint target locking, capability validation, mapping, generation fencing, journaling, and receipt evidence, but it does not invent external caller authority or invoke Server admission.
- Terminal status and bounded error evidence remain readable for a bounded retention period. Cleanup cannot delete pending rows.

### Error behavior

A missing, closed, or replaced session is `skipped`. A changed current profile is `superseded`. An unavailable previous profile, provider failure, or failed post-restore observation is `failed`. No outcome silently deletes the record, retries a mutation without bounded policy, or falls back to an Endpoint-wide model default.

### Timeout and retry principle

The Endpoint runs a bounded due-row batch and periodic sweep, including one startup catch-up pass. Each provider observation and restore uses an explicit deadline. A transient failure is retained as `failed` evidence rather than retried forever; an operator can submit a newer temporary or permanent choice.

### Compatibility rule

A model selection with neither duration nor expiry keeps the existing permanent per-session behavior. `agent.model.set`, which controls the Endpoint-wide launch default, is unchanged. Older callers remain valid; an older Endpoint that does not advertise the new payload version must reject rather than ignore temporary metadata.


## S-11 Session current turn runtime

### Exchanged semantics

A Session resource may carry one optional current turn runtime describing how long the session's
current turn has been running, in milliseconds. The Provider resolves it from the runtime
observation it already reads during periodic discovery, and reports it only when the provider's own
open-turn marker is present. The Cluster forwards and validates the value, and operator list
surfaces render it as one column.

### Ownership

The Provider owns whether a turn is open, the extraction from its own runtime document, and the
decision that an idle session is absence rather than a zero. The Cluster owns the normalized field
name (`current_turn_ms`), its millisecond unit, its bound, the refusal rule, and the presentation
contract. The Cluster never converts the unit, never defaults an absent value to zero, and the
value never carries a Provider field path, document envelope or action name.

### Invariants

- A missing runtime is reported as absent, never as zero, a dash literal, or a guessed Provider
  default. Operator surfaces render absence as `-`.
- A measured zero is a real measurement and is never collapsed into absence.
- Periodic discovery performs no additional provider call: the runtime comes from the
  workspace-list result already collected.
- One row's missing or unusable runtime never fails the inventory.
- The value is an observation taken at collection time; a render never reads a live value.
- A duration outside the accepted bounds is refused by inventory validation rather than rendered.

### Compatibility rule

The field is additive and optional inside the existing Session resource. Older Providers omit it
and older Servers or CLIs ignore it, so there is no schema version bump and no migration.
