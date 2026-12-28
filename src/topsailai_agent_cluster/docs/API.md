---
maintainer: AI
author: DawsonLin
created: 2026-11-07
---

# Server HTTP API

This document describes the Server HTTP surface implemented in `internal/server`. It is a
reference for the current implementation, not a proposal. The abstract protocol, resource model
and command lifecycle are specified in `docs/agent-cluster-protocol.md`; this document only
records the concrete routes, parameters and response shapes that exist today.

The Server is the only network boundary an operator client uses. A client never calls an Endpoint
directly and never invokes a provider CLI.

## Common response envelope

Every JSON response uses the same envelope.

| Field | Type | Meaning |
|---|---|---|
| `code` | int | `0` on success; a non-zero value is a business error code |
| `message` | string | Human-readable message |
| `data` | any | Payload, or `null` on error |
| `request_id` | string | Correlation identifier, also returned in the `X-Request-ID` header |
| `timestamp` | int64 | Server response time in UTC epoch milliseconds |

Errors carry a stable machine-readable `code` string in the `code` field and a meaningful HTTP
status. Clients must branch on the code, not on the message text.

## Authentication

Every route except `/healthz` and `/readyz` requires a bearer token.

```text
Authorization: Bearer <token>
```

A missing or wrong token returns `401 unauthorized`. The token is configured through
`AGENT_CLUSTER_SERVER_AUTH_TOKEN`; see `docs/Environment_Variables.md`.

The Server token authenticates the CLI but does not grant operation permissions. The Server verifies
that the requested Endpoint exists and has a live channel, then forwards the request without making
an authorization decision.

Operation authorization belongs to the target Endpoint. The CLI presents that Endpoint's credential
in the `X-Endpoint-Auth` header for read requests and in the forwarded command frame for commands.
The header carries either a signed credential or, for compatibility, a plain bearer token; a plain
token may also still be sent in `X-Endpoint-Token`. The Server forwards the credential without
validating it. An Endpoint that cannot authenticate the credential returns the machine code
`credential_rejected` with HTTP `401`; an Endpoint that authenticated the caller but refuses the
operation returns `policy_denied` with HTTP `403`. See
`docs/agent-cluster-endpoint-access-policy.md`.

## Health and readiness

| Method | Path | Purpose |
|---|---|---|
| GET | `/healthz` | Liveness; unauthenticated |
| GET | `/readyz` | Readiness; unauthenticated, returns `503 not_ready` when storage is unavailable |

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/endpoints` | List Endpoint summaries |
| PUT | `/api/v1/endpoints` | Register or update one Endpoint |
| GET | `/api/v1/endpoints/{endpoint_id}/session-state` | Read the persisted latest inventory document |
| PUT | `/api/v1/endpoints/{endpoint_id}/session-state` | Submit a full inventory report |
| POST | `/api/v1/endpoints/{endpoint_id}/session-state/refresh` | Force one fresh Endpoint collection |
| GET | `/api/v1/endpoints/{endpoint_id}/capabilities` | Read standard capability descriptors |

`GET /api/v1/endpoints` accepts `offset`, `limit`, `sort_key` and `order_by`. `offset` defaults to
`0` and `limit` to `1000`.

`GET .../capabilities` accepts an optional `name` query parameter. When `name` is supplied and the
capability is not advertised, the response is `501 unsupported` rather than an empty success, so a
caller cannot mistake an absent capability for a supported one with no detail.

### Inventory submission and latest-only storage

`PUT .../session-state` accepts one complete inventory document. The Server validates it and
atomically replaces the single stored document for that Endpoint. There is no per-session row and
no snapshot history. A report that is not newer than the stored document is ignored by storage.

The document carries `schema_version`, `source_generation`, `snapshot_revision`, `observed_at_ms`,
`report_complete`, `collection_status`, `adapters` and `sessions`. `collection_status` is one of
`succeeded`, `partial`, `failed` or `unknown`.

### Forced collection

`POST .../session-state/refresh` forces one fresh collection and waits for it to be committed. The
response `data` is the document re-read from storage, so it always equals a following
`GET .../session-state`. This is the only route that makes the operator's next view fresh; `GET`
remains a read-only projection of the persisted document.

The Server request budget is 30 seconds, which exceeds the Endpoint collection budget so the inner
component reports its own failure first.

| Status | Code | Meaning |
|---|---|---|
| 200 | `success` | The committed document is at least as new as the report this request forced |
| 503 | `unavailable` | No forced-collection channel is configured |
| 503 | `endpoint_unavailable` | Transport failure, disconnect, or the request deadline expired |
| 503 | `not_committed` | The committed document could not be read back |
| 409 | `not_committed` | Storage ignored the report, so freshness is not proven |

The `409` case exists because storage silently ignores a report that is not newer than the stored
document. A submitted report alone therefore cannot prove freshness, so the handler compares the
committed observation time and snapshot revision against the submitted report and fails closed.

A refresh response confirms only that a newly attempted collection was committed. It does not claim
that every adapter source was freshly observed; degraded sections keep their own freshness metadata.

## Commands

| Method | Path | Purpose |
|---|---|---|
| POST | `/api/v1/commands` | Admit one target-bound intent |
| GET | `/api/v1/commands` | List recent commands |
| GET | `/api/v1/commands/{command_id}` | Read durable delivery and result evidence |
| POST | `/api/v1/commands/{command_id}/cancel` | Cancel a command that has not been dispatched |

`GET /api/v1/commands` accepts `endpoint_id`, `resource_id` and `limit`. `limit` defaults to `20`
and is clamped to `100`.

### Admission

A command request is one immutable intent. The client supplies `command_id`, `endpoint_id`,
`operation`, `operation_version`, `capability_revision`, `payload_schema_version`, `payload`,
`execute_before_at_ms` and either a `target` or a `launch_profile_id` with `profile_revision`.

The Server derives the issuer identity from authentication and rejects a client-supplied
`issuer_id` that disagrees with it (`403 issuer_mismatch`). The Server never accepts authority
claims from the request body.

`202 Accepted` means Server admission only. It is not delivery and not execution. A repeated
`command_id` with an identical canonical intent returns the prior record; a changed intent returns
`409 intent_conflict`. An intent whose `execute_before_at_ms` has already passed is recorded and
immediately expired rather than dispatched.

`execute_before_at_ms` is an absolute UTC epoch-millisecond deadline. A value of `0` means the
intent carries no deadline: the Server does not expire it on admission, the age-based reconciliation
sweep skips it, and the Endpoint does not bound the provider call by it. A positive value is a hard
bound, and the two sides report its violation with distinct codes:

| Code | Raised by | Meaning |
|---|---|---|
| `expired_before_execution` | Endpoint, before admission completes | The deadline had already passed when the command arrived, so the provider was never consulted |
| `expired_after_validation` | Endpoint, after admission and before the provider call | The deadline passed while the command was being validated, so the provider was never consulted |

Both codes are terminal and both carry `effect_certainty = not_applied` and `outcome = expired`,
because in both cases the provider was provably never called. They are distinct because the remedy
differs: `expired_before_execution` means the caller's deadline was already stale on arrival, while
`expired_after_validation` means the Endpoint's own validation consumed the remaining budget.

A zero deadline is therefore not a way to express "expire immediately". A caller that wants a
command to be refused rather than executed must send a positive deadline that has already passed.

### Command record

A command record separates lifecycle from provider evidence. It carries `command_id`,
`request_hash`, `endpoint_id`, `operation`, `status`, `phase`, `delivery_boundary`,
`effect_certainty`, `exit_confirmed`, `error_code`, `error_message`, `provider_response`,
`provider_response_truncated`, `deadline_at_ms` and `create_at_ms`.

`error_message` is the Endpoint's own explanation of a refusal, stored verbatim and omitted when
the Endpoint supplied none. It is separate from `error_code` because the two answer different
questions: the code is the stable machine classification, while the message names the setting or
the evidence that was missing. A refusal that carried only a code left the operator with a symptom
and no remedy, which is why the message is persisted rather than discarded at the storage boundary.

`provider_response` is the provider's own return document, bounded to 64 KiB, stored and returned
verbatim. The Server never parses it. `provider_response_truncated` marks a shortened document so a
partial provider answer is never presented as complete evidence.

Reads converge commands that are still `executing` past their immutable deadline into the terminal
`unconfirmed` state with `unknown` effect certainty. Convergence is idempotent and never rewrites a
command that already reached a terminal state.

Cancellation succeeds only before dispatch. A command that was already dispatched returns
`409 too_late_to_cancel`, because a cancellation request cannot claim that provider effects stopped.

### Operation families

Admission validates the requested operation against the permission the Endpoint advertises for it.
Two standard families are defined; both are versioned operations with fixed payload schemas, not a
passthrough for provider-specific instructions.

| Family | Operation | Payload | Required permission |
|---|---|---|---|
| Provider control | `ctl.<action>` | JSON object forwarded as the action arguments | `read_output` for actions that return conversation content, otherwise `control` |
| Command execution | `command.exec` | `{"argv": ["..."]}` | `control` |
| Workspace cleanup | `workspace.clean` | `{}` | `control` |
| Project registration | `project.add` | `{"folder": "<absolute path>", "name": "<optional label>"}` | `control` |
| Project deregistration | `project.remove` | `{}` | `control` |

`ctl.<action>` is advertised one capability per action, so an action the Endpoint does not serve is
absent from the inventory and is refused at admission with `403 permission_denied`. The action name is
an opaque standard identifier: the Server never interprets provider semantics or routes by adapter.

`workspace.clean` targets one opaque Session resource and deletes only provider-owned expired artifacts. It is destructive and requires explicit client confirmation before submission. Its public payload is empty: the Endpoint resolves and validates the provider-private exact selectors. A target with no live generation is accepted only when authoritative inspection confirms that exact mapped record still exists. Provider cleanup counts and partial-failure details remain in the opaque `provider_response`.

`command.exec` carries an argv array and never a command string, because the Endpoint must not parse
or split a string. `argv` is required, is limited to 64 tokens, each token is limited to 4096 bytes,
and no token may be empty or contain a control character. The Endpoint matches the array against an
Endpoint-global allowlist by prefix and executes it in the session `project_workspace`, falling back
to the session `pwd`. When neither resolves, or when no allowlist is configured, the operation fails
closed with `policy_denied` rather than falling back to an unrestricted or inherited directory.

The result document carries `argv`, `exit_code`, `stdout`, `stderr`, `truncated`, `observed_at_ms`
and an optional `error_code`. It is one bounded snapshot, not a stream: `truncated` marks output that
exceeded the capture limit, and a non-zero `exit_code` is a legitimate result rather than a transport
failure.

### Project registration

`project.add` and `project.remove` change one Endpoint's project registry entry. They never create,
modify or delete project data on disk: registration is configuration, and removal leaves the folder
and its contents untouched. The client confirmation text states that difference, because an operator
who expects a deletion would otherwise read a successful removal as a lost project.

`project.add` is the only standard mutation that carries no target, because the resource it creates
does not exist yet. It is a named exception rather than a relaxation of the target rule: every other
`execute` still requires a target, and the Endpoint resolves the Adapter with the same "exactly one
capable Adapter" rule `command.exec` uses, refusing with `adapter_not_configured` when none publishes
the capability and `target_ambiguous` when several do.

The payload carries `folder`, an absolute path, and an optional `name` label. The resolved folder must
lie inside `AGENT_CLUSTER_ENDPOINT_PROJECT_ROOT`. An unconfigured root is a refusal, never a default,
so the capability is unavailable until an operator enables it explicitly. Confinement is decided on
the resolved path, so `..`, an absolute escape and a symlink escape are all refused. The Endpoint
checks before dispatch and the Provider re-checks before writing its registry, which closes the window
between validation and the write.

`project.remove` targets one opaque `project_id` and carries no generation. The Endpoint's durable
mapping lookup already refuses an unknown project ID as `target_not_found`, so reaching the executor
proves the exact mapped row exists; a project is not a session, so no provider liveness inspection is
issued. The caller carries the exact folder in the opaque `provider_target` slot, because the Cluster
mapping key is a digest and cannot be reversed. The Provider recomputes the key from that folder and
refuses a mismatch, so a slot naming a different folder cannot remove an entry the caller never
addressed.

Both operations require the `control` scope. They are available in workspace and Endpoint scope and
never in Session scope.

| Code | Meaning |
|---|---|
| `project_root_unconfigured` | No project root is configured, so registration is unavailable |
| `project_folder_invalid` | The folder is not an absolute path or contains a control character |
| `project_path_outside_root` | The resolved folder escapes the configured root |
| `project_path_not_directory` | The resolved path does not exist or is not a directory |
| `project_already_registered` | The Provider already lists this folder |
| `project_not_found` | The addressed project ID has no durable mapping |
| `project_registry_write_failed` | The Provider could not change its registry |

## Output snapshots

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/output` | Read one bounded output snapshot |

Required query parameters are `endpoint_id` and `resource_id`. Optional parameters are
`provider_generation`, `provider_target`, `max_bytes` and `max_lines`.

`provider_target` is the opaque, bounded Provider-owned exact-target evidence copied from the
committed inventory row. When present, the Provider reads the exact row without scanning the task
directory or running workspace discovery; when absent, it resolves the target from the durable
mapping key. The Cluster forwards the value unchanged and never interprets it, and the Provider
refuses a slot that does not match the durable Provider resource key.

`max_bytes` defaults to 64 KiB and is clamped to 1 MiB. `max_lines` is optional; an absent or
invalid value keeps the provider default, and an explicit value is clamped to the provider range of
10000 lines. The two budgets are independent because providers differ: a line-oriented provider
uses `max_lines`, a byte-oriented provider uses `max_bytes`.

A snapshot longer than `max_bytes` is truncated on a UTF-8 boundary and labelled `truncated: true`,
so a shortened payload never ends in half a character. The follow route uses the same truncation
rule, because a caller that receives invalid UTF-8 cannot tell a corrupt provider from a truncated
read.

The result is one bounded snapshot with its observation time. It is not a stream, not a follow and
not a durable subscription. A provider that cannot answer returns `503` with the provider's error
code, so an unavailable read is never reported as an empty successful read.

## Output follow

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/output/follow` | Stream output records for one resource |

Required query parameters are `endpoint_id` and `resource_id`. Optional parameters are
`provider_generation`, `provider_target`, `max_bytes` and `max_lines`. `provider_target` carries the
same opaque exact-target evidence as the snapshot route, so a follow starts on the exact row instead
of reconstructing its identity. `max_bytes` defaults to 64 KiB and is clamped to 1 MiB;
`max_lines` keeps the provider default when absent or invalid and is clamped to 10000 lines.

`max_bytes` bounds one record, because one record is one chunk. A record longer than the budget is
truncated on a UTF-8 boundary and labelled `truncated: true`, and the stream continues with the next
record. An oversized record is therefore never reported as a provider failure, and it never hides
the records that follow it.

The response is `application/x-ndjson` with `Cache-Control: no-store`: one JSON record per line,
chunk records first and exactly one terminal record last. Each record carries `lines`,
`observed_at_ms`, `truncated`, `end` and an optional `error_code`. A consumer that stops receiving
records without a terminal record must treat the stream as interrupted rather than complete; the
client reports `stream_interrupted` in that case.

A transport that cannot stream returns `503` with `unsupported` rather than degrading into a
snapshot, because a snapshot presented as a stream would look complete while silently missing
everything written after it. The Endpoint admits at most 8 concurrent follows and rejects an excess
request with `too_many_follows` instead of queueing it, so a long follow cannot starve commands,
heartbeats or inventory reports on the shared channel. Cancelling the request stops the stream; it
does not stop the agent.

A follow is bounded by bytes and by its deadline, never by a record count, because a record count
truncates a healthy stream whose only fault is being long. When the local byte budget is exhausted the
terminal record carries `output_limit`, which names the local bound instead of reporting a provider
that behaved correctly as `provider_error`.

## Event stream

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/event-stream` | Stream agent events for one exact process |

The path is `event-stream` rather than `events` because `/api/v1/events` is already the Server-sent
event broker that invalidates the operator's cached inventory. The two are unrelated: that route
carries cluster state changes, this one carries provider events for one process. The name parallels
`output/follow`, which is the other live stream.

Required query parameters are `endpoint_id`, `resource_id` and `provider_generation`. The generation
is required, unlike the output routes, because an event stream addresses a live process: a session
whose liveness was never verified has no process to subscribe to, so the request is refused with
`generation_required` instead of returning an empty stream. An empty stream would read as "this agent
is idle", which is a claim nobody made.

Optional parameters are `provider_target`, `max_events`, `max_bytes`, `event_types`,
`exclude_event_types`, `quiet` and `follow`. `event_types` and `exclude_event_types` are
comma-separated lists forwarded to the provider verbatim; the Cluster never interprets an event type
name. `quiet` asks the provider to withhold its high-volume payload events, and `follow` keeps the
stream open until the process exits. `max_events` and `follow` are mutually exclusive, because one
bounds the stream by count and the other by process lifetime.

`quiet` is a request parameter rather than a rendering decision on purpose. The provider applies it
before counting, so `max_events` counts the events the operator actually receives. A Cluster-side
filter would make a request for 20 events print 15 and then end, which looks like a complete answer.

The response is `application/x-ndjson` with `Cache-Control: no-store`: one JSON record per line, chunk
records first and exactly one terminal record last. Each chunk carries `events`, `observed_at_ms`,
`truncated` and `end`. Each event carries `event_type`, `observed_at_ms`, `payload` and `truncated`;
`payload` is the provider's own bytes, forwarded verbatim and never re-encoded, because a typed round
trip would silently drop every member the Cluster does not model.

The terminal record repeats `quiet`, so a machine consumer can tell which view it received. A human
sees the same fact as one dim status line, but a script cannot see that line, and a filtered stream
that does not say it was filtered is a silent truncation.

**The contract is: `--json` is quiet by default, and a true `quiet` field means events were excluded.**
The terminal view and the machine view share one default rather than two, because two defaults for one
request are two behaviours to explain and to keep in step. Quiet is not a silent deception here,
because the terminal record states it: a consumer that needs the complete set reads `quiet` and either
reports the reduced view or re-requests with `--all`. A consumer that needs the complete set on the
first call passes `--all` and receives `quiet: false`.

**An event stream has no replay.** The provider publishes events to subscribers and retains nothing,
so a bounded read means "what happens next, up to this many events or this deadline", never "what
happened recently". An empty result means nothing occurred while the stream was open; it never means
nothing ever occurred. A `follow` stream that loses its link resumes from the current moment, so
events produced during the gap are lost. That is accepted behaviour, not a defect, and the surface
must not describe a follow stream as complete.

A transport that cannot stream returns `503` with `unsupported` rather than degrading into a snapshot,
because there is no snapshot to degrade into. The Endpoint admits at most 4 concurrent event streams
in a pool separate from the 8 output follows, and rejects an excess request with
`too_many_events_streams` instead of queueing it. The two pools are separate so a saturated follow
cannot refuse an event stream and vice versa. Cancelling the request stops the stream; it does not
stop the agent.

The stream is bounded by `AGENT_CLUSTER_ENDPOINT_FOLLOW_TIMEOUT`, the same budget the output follow
uses, because both are live streams and a second setting would be a second spelling of "how long a
stream may run". Expiry reports `follow_timeout`, which is distinct from `cancelled`: one is a bound
the deployment chose, the other is a decision somebody made.

## Launch options

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/launch-options` | Read the live start-capable handler catalog |

`endpoint_id` is required. The response `data` contains `handlers` (each with `adapter_id`,
`display_name` and `revision`) and an optional `error_code`. Project discovery is not part of this
seam.

## Project catalog

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/project-catalog` | Read the live managed-project catalog of one Endpoint |

`endpoint_id` is required. The route is a live Provider read protected by `project.list` and the
Endpoint `view` scope. The response contains `projects`, `observed_at_ms`, `truncated` and an optional
`error_code`. Every project has an opaque Cluster `project_id`, `name` and `path`. Provider keys and
Provider row numbers never cross this API. The Server forwards the request and never reads Provider
commands, registry files or project identity rules.

The query is forwarded through the existing Endpoint channel, bound to the exact connection
generation and request ID, and waits at most 10 seconds. At most 64 launch queries may be pending.

## Session history

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/history` | Read one bounded live provider session-history window |

`endpoint_id` is required. The route is a live provider read, not a stored projection: it never
serves persisted inventory and never caches a result. The Server forwards the query verbatim and
returns the adapter's answer unchanged, so it does not interpret provider status words, re-derive
resumability or correlate rows with the inventory.

`limit` is optional and narrows the caller's view only. It is parsed at the Server boundary and
forwarded as an explicit protocol value, so the transport layer never re-reads the request. An absent,
non-numeric or negative value keeps the provider's own window instead of silently narrowing the read
to zero rows. A positive value can never raise the provider's own cap, and the adapter judges provider
truncation before applying it, so a narrowed view is never presented as a complete history.

Reading history requires the `view` scope. A history row carries the session name, the recorded task
text and the project workspace, which is metadata rather than session output, so `view` is the
required scope and reading a session's actual output still needs the separate `read_output` scope.
The check runs before the transport is consulted, so an unauthorized caller cannot infer Endpoint
reachability from the response.

The response `data` contains `rows`, `observed_at_ms` and an optional `truncated`. Each row carries
`provider_session_id`, an optional `resource_id`, descriptive `provider_display_name`, `provider_project_workspace`,
`task`, `provider_status`, `provider_no`, `created_at_ms`, `modified_at_ms`, `resumable` and an
optional `resume_blocked_reason`.

A history row is deliberately not a routable resource. It carries an opaque cluster handle so a
resume request can address it, but it never carries a provider generation, because a past session is
not running and therefore has no generation to validate. Routing still requires `resource_id` plus
`provider_generation`, and only the inventory join can supply that pair.

`truncated` reports that the provider returned its own capped window rather than everything that
exists, so a bounded window is never presented as a complete history. Accepted rows are bounded by
1000, the provider document by 512 KiB and one task text by 8192 bytes.

Failure outcomes keep their own status, because an unsupported adapter is not an outage and an empty
history is not an error:

| Status | Code | Meaning |
|---|---|---|
| 400 | `invalid_target` | `endpoint_id` is missing |
| 403 | `permission_denied` | The credential does not hold the `view` scope |
| 404 | `endpoint_not_found` | The endpoint identifier is not registered |
| 501 | `history_unsupported` | No configured adapter can list history |
| 502 | `provider_error` | The provider call failed |
| 502 | `history_response_too_large` | The provider document exceeded the configured bound |
| 503 | `unavailable` | The Server has no history query channel configured |
| 503 | `endpoint_unavailable` | The endpoint is registered but has no live connection |

The query is forwarded through the existing Endpoint channel, bound to the exact connection
generation and request ID, and waits at most 10 seconds.

## Session message counts

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/metrics` | Read one session's live message counts |
| POST | `/api/v1/metrics/batch` | Read a bounded set of sessions' message counts in one call |

Both routes are live provider reads, not stored projections. They never serve persisted inventory and
never cache a result, so a count describes the session at the moment the provider answered. A count is
an observation of how much context a running session currently holds, which is why a session with no
live process has no counts to report.

These routes are **not** how a table gets its counts. The periodic inventory report already carries
them, and every rendering surface reads that reported copy, because a render must never depend on an
Endpoint being reachable. These routes exist for the separate case where an operator explicitly asks
for the counts of a session right now, and paying one provider call for that is the operator's choice
rather than a cost every render pays.

`GET /api/v1/metrics` requires `endpoint_id` and `session_id`. The response `data` carries
`provider_session_id`, `messages` (`inbound` and `outbound`) and `observed_at_ms`.

`POST /api/v1/metrics/batch` takes a JSON body with `endpoint_id` and `provider_session_ids`. It is a
POST rather than a GET because the set is caller-supplied and can name many sessions, which does not
fit a query string without an arbitrary length limit; the route changes no state. The set is scoped to
one Endpoint, because a set spanning Endpoints would be several reads wearing one request, which is
the cost the route exists to remove. The set is bounded by 200 identifiers.

The batch answer is a partial success by design. Each member of `results` is a `SessionMetrics`, so a
member carries its own `error_code`. A member the provider could not measure is either absent from
`results` or present with an `error_code`; both mean "not measured", and neither is a count of zero. A
zero is a measured zero, so a caller must render an unmeasured member as unmeasured rather than as
`0/0`. The top-level `error_code` is reserved for a failure that applies to the whole request.

Reaching a provider costs a fixed amount that does not depend on how many sessions are asked about, so
a batch costs one read per Endpoint instead of one read per row. That is the reason the batch route
exists: an operator who explicitly wants current counts for many sessions pays one call per Endpoint
rather than one per session. It is not a rendering optimisation, because a render does not read counts
from here at all.

Reading counts requires the `metrics.read` operation permission on the Endpoint access policy. The
check runs at the Endpoint, so the Server forwards the caller token without interpreting it.

Failure outcomes keep their own status, because an unsupported adapter is not an outage and an
unmeasured member is not a failed request:

| Status | Code | Meaning |
|---|---|---|
| 400 | `invalid_target` | `endpoint_id` or the session identifiers are missing, or the set exceeds the accepted bound |
| 403 | `policy_denied` | The Endpoint token does not hold the `metrics.read` permission |
| 404 | `endpoint_not_found` | The endpoint identifier is not registered |
| 501 | `metrics_unsupported` | No configured adapter can read message counts |
| 502 | `provider_error` | The provider call failed |
| 503 | `unavailable` | The Server has no metrics query channel configured |
| 503 | `endpoint_unavailable` | The endpoint is registered but has no live connection |
| 503 | `adapter_busy` | Adapter capacity was unavailable, so the read was not attempted |

Both routes are forwarded through the existing Endpoint channel, bound to the exact connection
generation and request ID, and wait at most 10 seconds. The Endpoint bounds one batch read at 8
seconds and the channel at 9, so the innermost component is always the one that reports the failure.

## Session detail

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/detail` | Read one session's provider record and runtime observation |

`GET /api/v1/detail` requires `endpoint_id` and `session_id`. The response `data` carries
`provider_session_id`, `provider_metadata`, `provider_runtime` and `observed_at_ms`.

An optional `provider_target` selects the exact Provider row whose runtime document is returned.
Metadata stays session-scoped, because `session info` answers for the session rather than one row.
Without the parameter the runtime document is selected by the Provider's own session-scoped rule,
which is the compatibility path for a session that has no committed inventory row.

This is a live provider read, not a stored projection. It never serves persisted inventory and never
caches a result, so the documents describe the session at the moment the provider answered. The
record is provider state, so the route answers for a session that is no longer running; that is
precisely the case it exists for.

`session_id` is the provider's own session identifier, not a Cluster resource ID. A session with no
live process has no Cluster resource ID, so requiring one would make the route unusable for exactly
the sessions an operator needs detail about. A Cluster resource ID is refused with `invalid_target`
before any provider process starts.

`provider_metadata` and `provider_runtime` are opaque provider documents. The Server forwards and
returns them verbatim and never parses them, so adding or changing a provider requires no Server
code, schema or API change. Both are optional: a provider that reports neither is honest about it,
and a client must render the absence as `not reported` rather than as an empty record. Both are
bounded by the Endpoint's configured bound (default 1 MiB, ceiling 2 MiB, set through
`AGENT_CLUSTER_ENDPOINT_DETAIL_MAX_BYTES` or `--detail-max-bytes`), and an oversized document is
refused rather than truncated.

Reading detail requires the `detail.read` operation permission on the Endpoint access policy. The
check runs at the Endpoint, so the Server forwards the caller token without interpreting it.

Failure outcomes keep their own status, because an unsupported adapter is not an outage, a refused
caller is not a provider fault, and an oversized document is not a provider error:

| Status | Code | Meaning |
|---|---|---|
| 400 | `invalid_target` | `endpoint_id` or `session_id` is missing, or `session_id` is a Cluster resource ID |
| 403 | `policy_denied` | The Endpoint token does not hold the `detail.read` permission |
| 404 | `endpoint_not_found` | The endpoint identifier is not registered |
| 404 | `session_not_found` | The provider does not know this session |
| 501 | `detail_unsupported` | No configured adapter can read session detail |
| 502 | `detail_response_too_large` | A provider document exceeded the configured bound |
| 502 | `provider_error` | The provider call failed |
| 503 | `unavailable` | The Server has no detail query channel configured |
| 503 | `endpoint_unavailable` | The endpoint is registered but has no live connection |
| 503 | `adapter_busy` | Adapter capacity was unavailable, so the read was not attempted |

The route is forwarded through the existing Endpoint channel, bound to the exact connection
generation and request ID, and waits at most 10 seconds.

## Model catalog

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/model-catalog` | Read the model profiles one session can select |

`GET /api/v1/model-catalog` requires `endpoint_id` and `resource_id`. The response `data` carries
`profiles` and `observed_at_ms`; each profile carries `model_profile_id`, `provider_display_name`,
`current_state` (`yes`, `no` or `unknown`) and `available` with its `unavailable_reason`.

One optional parameter carries the Provider's own exact-target evidence for the session:

| Parameter | Meaning |
|---|---|
| `provider_target` | opaque, bounded Provider-owned addressing evidence copied from the committed inventory row |

The value is read from the committed inventory by the caller, so supplying it costs nothing. When it
is present the Provider addresses the exact row directly and one `agent.models` instruction returns
the catalog and current model; when it is absent the Provider resolves the target from the opaque
mapping key and uses its offline sources. The Cluster never interprets the value: it is bounded,
forwarded unchanged, and bound by the Provider to the durable Provider resource key, so a slot that
names a different row is refused before any Provider process starts.

This is a live provider read, not a stored projection. It never serves persisted inventory and never
caches a result, so the catalog describes the registry at the moment the provider answered. The
current-model column is a second provider observation and is deliberately non-fatal: an unavailable
observation reports every profile as `unknown` rather than failing the read, because a catalog that
cannot prove the current model is still a usable menu.

Reading the catalog requires the `agent.model.list` operation permission on the Endpoint access
policy. The check runs at the Endpoint, so the Server forwards the caller token without interpreting
it.

| Status | Code | Meaning |
|---|---|---|
| 400 | `invalid_target` | `endpoint_id` or `resource_id` is missing, or `provider_target` exceeds its bound |
| 403 | `policy_denied` | The Endpoint token does not hold the `agent.model.list` permission |
| 404 | `endpoint_not_found` | The endpoint identifier is not registered |
| 501 | `model_catalog_unsupported` | No configured adapter can read a model catalog |
| 502 | `model_catalog_too_large` | The provider catalog exceeded the configured bound |
| 502 | `provider_error` | The provider call failed |
| 503 | `unavailable` | The Server has no model catalog channel configured |
| 503 | `endpoint_unavailable` | The endpoint is registered but has no live connection |
| 503 | `adapter_busy` | Adapter capacity was unavailable, so the read was not attempted |

The route is forwarded through the existing Endpoint channel, bound to the exact connection
generation and request ID, and waits at most 10 seconds.


## Model registry

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/model-registry` | Read the models one Endpoint offers to launches, and which one a launch would use |

`GET /api/v1/model-registry` requires `endpoint_id` and deliberately accepts no `resource_id`. A
registry describes the machine, not one session: accepting a resource identifier would let a caller
believe the answer was about that resource while the Endpoint had to ignore it. A caller that wants
one session's catalog uses `/api/v1/model-catalog`, which is a different question with a different
subject.

The response `data` carries `entries`, `current_profile_id`, `current_source`, `project_overrides`,
`observed_at_ms` and `truncated`:

| Field | Meaning |
|---|---|
| `entries` | the models a launch from this Endpoint can use; each carries `model_profile_id`, `provider_display_name`, `available` and its `unavailable_reason` |
| `current_profile_id` | the profile a launch from this machine would use now; empty when no entry is marked selected |
| `current_source` | which declaration produced `current_profile_id`; a closed vocabulary |
| `project_overrides` | folder-specific declarations that differ from the machine default |
| `observed_at_ms` | when the Endpoint observed the registry, in UTC epoch milliseconds |
| `truncated` | the provider returned its own capped window rather than every entry |

`current_profile_id` is empty when no entry is marked selected. That is an observation, not an error:
a machine may list usable models while declaring no default, and the surface reports the model in use
as unknown rather than inventing one. `current_source` exists because a machine that resolves a model
per project folder can use different models in different folders, so a machine-wide default and a
folder override are reported as different sources instead of one value being presented as the whole
truth.

An empty `entries` list is a real answer meaning the machine has no model configured. It is
deliberately different from an Endpoint that cannot answer at all, which reports
`model_registry_unsupported`. Collapsing the two would make an unconfigured adapter look like a
machine with no models.

This is a live provider read, not a stored projection. It never serves persisted inventory and never
caches a result.

Reading the registry requires the `agent.model.registry` operation permission on the Endpoint access
policy. The check runs at the Endpoint, so the Server forwards the caller token without interpreting
it.

| Status | Code | Meaning |
|---|---|---|
| 400 | `invalid_target` | `endpoint_id` is missing |
| 403 | `policy_denied` | The Endpoint token does not hold the `agent.model.registry` permission |
| 404 | `endpoint_not_found` | The endpoint identifier is not registered |
| 409 | `model_registry_selection_invalid` | The Endpoint holds a model selection that cannot be resolved |
| 501 | `model_registry_unsupported` | No configured adapter can read a model registry |
| 502 | `model_registry_too_large` | The provider registry exceeded the configured bound |
| 502 | `provider_error` | The provider call failed |
| 503 | `unavailable` | The Server has no model registry channel configured |
| 503 | `endpoint_unavailable` | The endpoint is registered but has no live connection |
| 503 | `adapter_busy` | Adapter capacity was unavailable, so the read was not attempted |

The route is forwarded through the existing Endpoint channel, bound to the exact connection
generation and request ID, and waits at most 10 seconds.

## Personalization

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/personalization` | Read the markdown one Endpoint injects into an agent's system prompt at startup |

`GET /api/v1/personalization` requires `endpoint_id` and deliberately accepts no `resource_id`.
Personalization belongs to one machine: it is that machine's own configuration, so a resource
identifier would let a caller believe the answer was about one session while the Endpoint answered
about the machine.

The response `data` carries `files` and `observed_at_ms`:

| Field | Meaning |
|---|---|
| `files` | the configured markdown files in injection order; each carries `path`, `size_bytes`, `readable`, `read_error`, `content` and `truncated` |
| `observed_at_ms` | when the Endpoint composed the document, in UTC epoch milliseconds |

`size_bytes` is `-1` when the size could not be read, because zero is a measurement nobody made.
`readable` is false when the file could not be read at composition time, and `read_error` then
carries the bounded reason. A file that cannot be read is reported per entry rather than failing the
whole document, because one unreadable file must not hide the rest of the configuration the operator
is inspecting. `truncated` is true when `content` is a capped window rather than the whole file, so a
bounded window is never presented as a complete document.

An empty `files` list is a real answer meaning the Endpoint injects no personalization. It is
deliberately not an error and not an unsupported code: an Endpoint with no configured list is a
healthy node whose operator wrote no personalization.

This is a live read of the Endpoint's own configuration, not a stored projection and not a provider
read. The Server holds no copy of the configured list, so the read never consults an adapter and
never starts a provider process.

Reading personalization requires the `personalization.read` operation permission on the Endpoint
access policy. The check runs at the Endpoint before the filesystem is read, so a refused caller
cannot infer whether this Endpoint has personalization configured at all. The Server forwards the
caller token without interpreting it.

| Status | Code | Meaning |
|---|---|---|
| 400 | `invalid_target` | `endpoint_id` is missing |
| 403 | `policy_denied` | The Endpoint token does not hold the `personalization.read` permission |
| 404 | `endpoint_not_found` | The endpoint identifier is not registered |
| 502 | `personalization_too_large` | The assembled document exceeded the configured bound |
| 503 | `unavailable` | The Server has no personalization channel configured |
| 503 | `endpoint_unavailable` | The endpoint is registered but has no live connection |

The route is forwarded through the existing Endpoint channel, bound to the exact connection
generation and request ID, and waits at most 10 seconds.

## Declaring the launch model

`agent.model.set` is a standard mutating command operation, so it uses `POST /api/v1/commands` rather
than a dedicated route. It carries no target: it changes a machine-wide declaration, not a running
process, so the profile it names travels in the payload as an opaque Cluster identifier and the
Endpoint resolves that identifier to the adapter that minted it.

```json
{
  "operation": "agent.model.set",
  "payload": {
    "model_profile_id": "mp_alpha"
  }
}
```

| Field | Meaning |
|---|---|
| `model_profile_id` | the opaque Cluster profile identifier the Endpoint minted for one provider entry |

The payload rejects unknown fields, so a caller cannot smuggle provider vocabulary onto the wire. The
identifier must resolve to a mapping this Endpoint minted; an identifier it never minted is refused
with `unknown_model_profile` before any provider call, so a typo cannot become a provider-side guess.

The operation is `mutating` and requires the `control` permission. It refuses an unavailable profile
before the write, so a refusal proves nothing was written.

| Code | Meaning |
|---|---|
| `unknown_model_profile` | the identifier is not one this Endpoint minted |
| `model_profile_unavailable` | the profile exists but cannot be selected now |
| `model_set_unsupported` | no configured adapter can change the environment default |
| `provider_error` | the adapter's provider call failed |

The result is a standard `ExecutionReceipt`. It does not return the post-change registry; a caller
that wants the new state reads `/api/v1/model-registry` again.

## Events and manifest

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/events` | Server-sent events of latest-state invalidations |
| GET | `/api/v1/manifest` | Current endpoint IDs and snapshot revisions |

`/api/v1/events` is a `text/event-stream` response. Each event carries `type`, `endpoint_id`,
`snapshot_revision`, `server_instance_id` and `sequence`. An event is a lightweight invalidation
emitted after a commit, not authoritative data: a client reloads the current document rather than
treating the event as the document. Events never contain historical session payloads or stdout.

`/api/v1/manifest` returns `server_instance_id` and one entry per Endpoint with its current
`snapshot_revision`. It reconciles a missed final notification while connected. A changed
`server_instance_id` means the Server restarted, so the client must resynchronize.

Both routes are registered only when an event broker is configured.

## Method and body handling

An unsupported method on a known route returns `405 method_not_allowed`. An unknown path returns
`404 not_found`.

Request bodies are limited to 4 MiB and decoded strictly: unknown fields are rejected and trailing
JSON values are rejected. A malformed body returns `400 invalid_request`.

## Related documents

- `docs/agent-cluster-protocol.md`: abstract resources, capability contract and command lifecycle.
- `docs/agent-cluster-architecture.md`: boundaries, authority and storage decisions.
- `docs/agent-cluster-database.md`: Server business tables and retention.
- `docs/Environment_Variables.md`: configuration read by the binaries.

## Temporary model restore state

| Method | Path | Purpose |
|---|---|---|
| GET | `/api/v1/model-pending` | Read one session's Endpoint-owned temporary model restore state |

`GET /api/v1/model-pending` requires `endpoint_id` and `session_resource_id`. The response carries `found`; when true, `revert` carries `session_resource_id`, `previous_profile_id`, `selected_profile_id`, `expires_at_ms`, `status`, optional `last_error`, and `updated_at_ms`. Status is one of `pending`, `fired`, `failed`, `superseded`, or `skipped`.

This route is a live bounded read of Endpoint storage. The Server does not persist the row and does not retain or reuse the caller's Endpoint credential. Reading it requires the `agent.model.pending` view permission.
