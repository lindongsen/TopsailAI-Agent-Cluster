---
maintainer: AI
author: DawsonLin
status: active
created: 2026-11-07
---

# Environment Variables

Every variable below is read once at the process boundary and converted into typed
configuration. The Server and Endpoint read theirs through
`internal/config/config.go`; the operator CLI reads its own configuration in
`src/main/agent-cluster-cli/main.go` and
`src/main/agent-cluster-cli/input_history.go`. Business logic receives explicit parameters and never
reads the environment directly.

Almost every variable also has a command-line flag. The flag takes precedence over
the environment variable, and the environment variable takes precedence over the
built-in default. `AGENT_CLUSTER_ENDPOINT_ADAPTERS` is the exception: it carries a JSON array
and has no flag, so the launcher exports it. The launcher
`scripts/agent-clusterctl` reads a shell configuration file and passes values as
flags, so a bundle deployment does not depend on inherited environment variables.

## Configuration sources

The same variables reach a process through three different deployment paths, and the path decides
which of them is authoritative:

| Deployment | Configuration source | Consequence |
|---|---|---|
| Bundle | `conf/<role>/node.conf`, read by `scripts/agent-clusterctl` and passed as flags | the selected role conffile is authoritative for every key the launcher forwards |
| Debian package | `/opt/agent-cluster/conf/<role>/node.conf` and role-scoped TLS material, installed by the role config package and registered as conffiles | an upgrade does not replace the operator's file or certificate |
| Container image | `ENV` in `docker/Dockerfile` plus `-e` at run time | no conffile exists, so the environment is the only source |

Node deployments use `conf/<role>/node.conf`; `conf/node.server.conf.example` and
`conf/node.endpoint.conf.example` are the role templates the config package copies into place. The
binary packages carry no configuration, so `agent-cluster-config-server-<site>` and
`agent-cluster-config-endpoint-<site>` are the only artifacts that differ between machines. The site
suffix is part of the package name because two sites build packages with the same role and version
but different contents, so an unsuffixed name would let dpkg accept the wrong site's package
silently.

The launcher forwards a fixed set of keys, so a key present in `node.conf` but absent from that set is
silently ignored rather than passed to the process. `CONTROL_ACTION_FILE` was such a key until it was
added to the set: the template shipped it and the binary accepted it, but the launcher never read it,
so a packaged node advertised no `ctl.` action. That key has since been removed entirely, because the
`ctl.` family is now advertised from the adapter document instead of an Endpoint-local catalog, so the
launcher no longer resolves or forwards it. A key that must reach the process regardless of the
launcher can be exported directly, because the binary reads the environment as well.

A container image carries no `conf/` directory at all. `internal/config/config.go` reads only the
process environment, so a `node.conf` placed in the image would be inert, and the image fixes the
database path and the three TLS paths in `ENV` rather than shipping a file. A variable set with `-e`
overrides the image default, which is the same precedence the flag has over the environment in a
package deployment. See `docs/agent-cluster-architecture.md` for the container directory tree and the
mount points.

The CLI is unaffected by the deployment form: it resolves its configuration from the sources
listed under "CLI configuration file precedence" regardless of whether the Server runs as a package or
a container.

## Shared

| Variable | Flag | Default | Purpose |
|---|---|---|---|
| `AGENT_CLUSTER_DATABASE_PATH` | `--database-path` | `.tmp/server.sqlite` for the Server, `.tmp/endpoint.sqlite` for the Endpoint | SQLite database file |
| `AGENT_CLUSTER_CHANNEL_DIRECTION` | `--channel-direction` | `endpoint-initiated` | Which side dials the channel: `endpoint-initiated`, `server-initiated` or `bidirectional`; read by both the Server and the Endpoint |
| `AGENT_CLUSTER_TLS_CA_FILE` | `--tls-ca-file` | empty | CA bundle used to verify peers |
| `AGENT_CLUSTER_TLS_CERTIFICATE_FILE` | `--tls-certificate-file` | empty | Node certificate |
| `AGENT_CLUSTER_TLS_KEY_FILE` | `--tls-key-file` | empty | Node private key |
| `AGENT_CLUSTER_TLS_REVOKED_SERIALS_FILE` | `--tls-revoked-serials-file` | empty | Revoked certificate serial list |
| `AGENT_CLUSTER_TLS_SERVER_NAME` | `--server-name` | `agent-cluster-server` | Server certificate identity verified by the Endpoint and by the Server in shared-certificate mode |
| `AGENT_CLUSTER_LOG_OUTPUT` | `--log-output` | `stderr` | Log destination: `stderr` or `file` |
| `AGENT_CLUSTER_LOG_PATH` | `--log-path` | empty | Log file path when `file` output is selected |
| `AGENT_CLUSTER_LOG_MAX_SIZE_MB` | `--log-max-size-mb` | `100` | Maximum log file size before rotation |
| `AGENT_CLUSTER_LOG_MAX_BACKUPS` | `--log-max-backups` | `10` | Maximum retained log backups |
| `AGENT_CLUSTER_LOG_MAX_AGE_DAYS` | `--log-max-age-days` | `30` | Maximum log backup age |

## Server

| Variable | Flag | Default | Purpose |
|---|---|---|---|
| `AGENT_CLUSTER_SERVER_API_LISTEN_ADDR` | `--api-listen-addr` | `:8080` | Bearer-authenticated operator API address |
| `AGENT_CLUSTER_SERVER_CHANNEL_LISTEN_ADDR` | `--channel-listen-addr` | `:8443` | mTLS Endpoint channel address; unused in the `server-initiated` direction |
| `AGENT_CLUSTER_SERVER_ENDPOINT_DIAL_ADDRESSES` | `--endpoint-dial-addresses` | empty | Comma-separated `endpoint_id=wss://address` pairs the Server dials in the `server-initiated` and `bidirectional` directions |
| `AGENT_CLUSTER_SERVER_TLS_SHARED_CERTIFICATE` | `--tls-shared-certificate` | `false` | Every Endpoint presents the Server certificate; the certificate no longer proves Endpoint identity |
| `AGENT_CLUSTER_SERVER_AUTH_TOKEN` | `--auth-token` | `development.key` | Operator credential the API validates; a `key_id.secret` pair in `hmac` mode, a bare secret in `bearer` mode |
| `AGENT_CLUSTER_SERVER_AUTH_MODE` | `--auth-mode` | `hmac` | Authentication scheme the API accepts: `hmac` or `bearer`; one mode is in force at a time and a failed HMAC never falls back to bearer |
| `AGENT_CLUSTER_SERVER_SIGNATURE_WINDOW` | `--signature-window` | `60s` | Positive duration a signed request's timestamp may differ from the Server clock; also the nonce retention bound |
| `AGENT_CLUSTER_SERVER_ENDPOINT_EXPIRY` | `--endpoint-expiry` | `24h` | Positive offline-retention duration after which the Server removes Endpoint inventory; Endpoint metadata is also removed when no retained command references it |
| `AGENT_CLUSTER_SERVER_COMMAND_RETENTION` | `--command-retention` | `720h` | Positive retention duration for terminal command records; purging them is what lets an expired Endpoint metadata row be removed |
| `AGENT_CLUSTER_SERVER_CHANNEL_WRITE_TIMEOUT` | `--channel-write-timeout` | `10s` | Positive duration one Server-to-Endpoint channel write may block before it fails and the peer is retired. It must be strictly shorter than `AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW`, because a longer bound would let the Endpoint declare the Server unhealthy before the write could fail, so the reconnect path would never run first |
| `AGENT_CLUSTER_SERVER_CHANNEL_SLOW_WRITE_THRESHOLD` | `--channel-slow-write-threshold` | `2s` | Duration above which a completed Server-to-Endpoint channel write is logged with its measured duration and frame type; `0` disables the report, and a negative value is rejected |
| `AGENT_CLUSTER_SERVER_CHANNEL_HANDSHAKE_TIMEOUT` | `--channel-handshake-timeout` | `10s` | Positive duration one complete Server-side handshake attempt may take, covering the transport upgrade, the hello exchange and the attach confirmation. It must be strictly shorter than `AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW`, because a candidate that outlives the liveness judgement is never discarded by it |

### `AGENT_CLUSTER_SERVER_ENDPOINT_EXPIRY`

The Server owns expiry because it owns the persisted fleet projection. The value is a positive Go duration such as `1h`, `24h`, or `168h`; zero and negative values are rejected. A cleanup runs once at Server startup and then at a bounded interval of at most one minute.

When an Endpoint has remained offline beyond the configured duration, measured from its dedicated `offline_since_at_ms`, the Server removes its `endpoint_session_state` row so stale sessions no longer appear in `list`. The Server also removes the Endpoint metadata row when no retained command references it. If command evidence exists, the metadata row remains so historical command lookup retains its Endpoint identity. Online and recently disconnected Endpoints are never selected. This retention setting is independent of the connection heartbeat timeout and is not an Endpoint retirement or credential-revocation operation.

### `AGENT_CLUSTER_SERVER_COMMAND_RETENTION`

The Server owns command retention because it owns the command journal. The value is a positive Go
duration such as `24h`, `720h`, or `8760h`; zero and negative values are rejected. The same sweep that
expires offline Endpoints purges terminal command records older than this window, and it runs once at
Server startup and then at a bounded interval of at most one minute.

Only terminal statuses whose effect is known are purged: `finished`, `rejected`, `failed`, `expired`
and `cancelled_before_execution`. The list is an allowlist rather than a denylist, so a status added
later is retained until someone decides it is safe to delete. `unconfirmed` is deliberately excluded
even though it is terminal for polling: delivery happened and the exit was never confirmed, so an
operator investigating an unknown effect still needs the row, and it is retained until an explicit
reconciliation resolves it. In-flight statuses are never purged by age.

The purge runs before Endpoint expiry in the same sweep, so a metadata row blocked only by a
now-purgeable command is removed in that sweep instead of surviving one extra cycle. A failed purge
aborts the sweep and is logged, because reporting a partial sweep as a complete one would hide the
failure. Deleting a command row does not weaken duplicate detection: the immutable deadline, not the
stored row, is what prevents a replayed expired command from executing, because admission re-inserts
the row and immediately expires it once its deadline has passed.

### `AGENT_CLUSTER_SERVER_AUTH_TOKEN`

The built-in default `development.key` is a development convenience, not a
deployment value. A Server started without an explicit token accepts that known
credential from any reachable client. Always set a real token, and restrict the API
listener to a trusted address.

The default is a `key_id.secret` pair because the default authentication mode is
`hmac`, which cannot use a bare secret: the key identifier is what lets the verifier
select the right secret without trying every configured one. A deployment that
selects `bearer` supplies a bare secret instead, and the pair form is then rejected
rather than silently split.

### `AGENT_CLUSTER_SERVER_CHANNEL_WRITE_TIMEOUT` and `AGENT_CLUSTER_SERVER_CHANNEL_SLOW_WRITE_THRESHOLD`

These two values bound and observe one Server-to-Endpoint channel write. They exist
because the Server writes on the same channel the Endpoint writes on, and before
these reads existed only the Endpoint consumed the bound. An operator who configured
`AGENT_CLUSTER_ENDPOINT_CHANNEL_WRITE_TIMEOUT` therefore believed both directions
were bounded while every Server write stayed unbounded.

The failure this removes is the mirror image of the Endpoint case. A Server write to
a peer that keeps its socket open but stops consuming does not fail: it fills the
transport buffer and then blocks until the kernel gives up, which can take minutes.
The heartbeat acknowledgement travels the same path and is written inside the read
loop, so an unbounded write there stalls the loop itself: the Server stops reading
that peer's heartbeats, the Endpoint's own unhealthy window expires, and a healthy
Server looks silent to a healthy Endpoint. The Server's silent-peer sweep would
eventually close the connection, but only after its own liveness window, and the log
would name the symptom rather than the cause.

`AGENT_CLUSTER_SERVER_CHANNEL_WRITE_TIMEOUT` bounds one write. When the bound is
reached the write fails, the connection is closed, and the peer's own read loop
performs the authoritative removal, so the existing reconnect path runs. The bound
must be strictly shorter than `AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW`, because a
bound at or above that window would let the Endpoint declare the Server unhealthy
before the write could fail. A non-positive value is rejected at startup rather than
treated as "no bound", because "no bound" is exactly the defect.

The write context deliberately does not inherit the caller's cancellation. An
operator request owns its own wait, not the shared connection: the websocket library
closes the whole connection when the context it was handed expires, so inheriting a
request context would let one cancelled `history` read close a channel that other
operators and background acknowledgements are using. Service shutdown still ends the
write promptly, because closing the connection makes an in-flight write return
immediately.

A failed write retires only the exact peer it was written to. It never exits the
process, never touches another Endpoint, and never replays the frame: delivery may be
uncertain, so the command journal and deduplication rules remain the only recovery
authority.

`AGENT_CLUSTER_SERVER_CHANNEL_SLOW_WRITE_THRESHOLD` reports a write that succeeded
but took longer than the threshold. It logs `channel write was slow` with the
direction, Endpoint identity, connection generation, frame type, request ID and the
measured duration. The frame type is included because a heartbeat acknowledgement and
a full inventory report have very different expected durations, so the number is only
interpretable with the type beside it. A failed write is reported separately as
`channel write failed` with the elapsed time, the budget and the error. `0` disables
the slow-write report; a negative value is rejected, because it would report every
write as slow and turn the diagnostic into noise on a healthy link.

The bound is safe to implement with a child context because the websocket library
clears its own write deadline when a write completes, so cancelling the child context
after a successful write cannot close the connection.

### `AGENT_CLUSTER_SERVER_CHANNEL_HANDSHAKE_TIMEOUT` and `AGENT_CLUSTER_ENDPOINT_CHANNEL_HANDSHAKE_TIMEOUT`

A handshake is not an established peer, so it needs its own bound. During a handshake
nothing is installed in the authoritative peer map yet, which means the silent-peer
sweep cannot see a candidate that stalls: the sweep only expires peers that were
already installed. Before this setting existed, a peer that completed the transport
upgrade and then stopped answering held the attempt open until the process exited. On
the dialing side the case was worse, because the attempt reused the service-lifetime
context, so a stalled dial outlived every liveness judgement.

The bound covers one complete attempt, not one step. A handshake has several steps —
transport upgrade, hello, acknowledgement, attach confirmation — and giving each step
its own budget would let a stalled peer accumulate the sum of them. One deadline for
the whole attempt means the worst case is the configured value, whatever step stalls.

It must be strictly shorter than the unhealthy window for the same reason the write
bound must be: a candidate that outlives the liveness judgement is never discarded by
it, so the attempt would end only when the kernel gives up. A non-positive value is
rejected at startup, because it would restore the unbounded behaviour.

A stalled candidate is discarded, not retired. The distinction matters: retiring
applies to an established peer whose removal must be published as an offline
transition, while a candidate never became a peer, so there is no transition to
publish and no pending request bound to it.

### Removed Server environment names

The names below are no longer read. They were fallback aliases for one compatibility cycle, and that
cycle is over. A process that still exports one of them starts with the documented default instead of
the exported value, and no warning is printed, because the name is not read at all.

| Removed name | Replacement |
|---|---|
| `AGENT_CLUSTER_API_LISTEN_ADDR` | `AGENT_CLUSTER_SERVER_API_LISTEN_ADDR` |
| `AGENT_CLUSTER_CHANNEL_LISTEN_ADDR` | `AGENT_CLUSTER_SERVER_CHANNEL_LISTEN_ADDR` |
| `AGENT_CLUSTER_ENDPOINT_DIAL_ADDRESSES` | `AGENT_CLUSTER_SERVER_ENDPOINT_DIAL_ADDRESSES` |
| `AGENT_CLUSTER_TLS_SHARED_CERTIFICATE` | `AGENT_CLUSTER_SERVER_TLS_SHARED_CERTIFICATE` |
| `AGENT_CLUSTER_AUTH_TOKEN` | `AGENT_CLUSTER_SERVER_AUTH_TOKEN` |
| `AGENT_CLUSTER_SERVER_NAME` | `AGENT_CLUSTER_TLS_SERVER_NAME` |

## Endpoint

| Variable | Flag | Default | Purpose |
|---|---|---|---|
| `AGENT_CLUSTER_ENDPOINT_ID` | `--endpoint-id` | empty | Endpoint identity announced to the Server |
| `AGENT_CLUSTER_ENDPOINT_INSTANCE_ID` | `--instance-id` | `default` | Endpoint instance identity |
| `AGENT_CLUSTER_ENDPOINT_CHANNEL_ADDRESS` | `--channel-address` | empty | Server WSS address the Endpoint dials; unused in the `server-initiated` direction |
| `AGENT_CLUSTER_ENDPOINT_CHANNEL_ADDRESSES` | `--channel-addresses` | empty | Ordered comma-separated Server WSS addresses the Endpoint tries in turn; the first reachable one wins, and it takes precedence over `AGENT_CLUSTER_ENDPOINT_CHANNEL_ADDRESS` when both are set |
| `AGENT_CLUSTER_ENDPOINT_CHANNEL_LISTEN_ADDR` | `--endpoint-channel-listen-addr` | empty | mTLS listen address the Endpoint accepts the Server on in the `server-initiated` and `bidirectional` directions |
| `AGENT_CLUSTER_ENDPOINT_HEARTBEAT_ACK_TIMEOUT` | `--heartbeat-ack-timeout` | `3s` | Positive duration one heartbeat waits for the Server's acknowledgement; a heartbeat that is not acknowledged within this bound counts as one failure |
| `AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW` | `--unhealthy-window` | `30s` | Positive duration of consecutive unacknowledged heartbeats after which the Endpoint declares the Server unhealthy and closes the connection so the ordered address list is walked again |
| `AGENT_CLUSTER_ENDPOINT_CHANNEL_WRITE_TIMEOUT` | `--channel-write-timeout` | `10s` | Positive duration one channel write may block before it fails. It must be strictly shorter than `AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW`, because a longer bound would let the Server expire the peer before the write could fail, so the reconnect path would never run first |
| `AGENT_CLUSTER_ENDPOINT_CHANNEL_SLOW_WRITE_THRESHOLD` | `--channel-slow-write-threshold` | `2s` | Duration above which a completed channel write is logged with its measured duration and frame type; `0` disables the report, and a negative value is rejected |
| `AGENT_CLUSTER_ENDPOINT_CHANNEL_HANDSHAKE_TIMEOUT` | `--channel-handshake-timeout` | `10s` | Positive duration one complete accepted handshake attempt may take, covering the hello read, the acknowledgement write, the confirm read and the attach write. It must be strictly shorter than `AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW`, because a candidate that outlives the liveness judgement is never discarded by it |
| `AGENT_CLUSTER_ENDPOINT_CHANNEL_FAILBACK_ENABLED` | `--channel-failback-enabled` | `true` | Whether the Endpoint returns to the first configured Server address after that Server answers again while it is attached to another one. It is on by default because the reconnect path only walks the address list after the working link fails, so a recovered primary Server otherwise never pulls the Endpoint back. Set it to `false` to keep the Endpoint on the Server it reached |
| `AGENT_CLUSTER_ENDPOINT_CHANNEL_FAILBACK_INTERVAL` | `--channel-failback-interval` | `30s` | Positive duration between two probes of the first configured Server address while the Endpoint is attached to another one. The probe is a plain GET of the channel listener's `/healthz` route carrying the same client certificate the dial presents, bounded to 5 seconds, and a healthy answer closes the current link so the existing reconnect walks the address list from the first entry. A non-positive value is rejected at startup |
| `AGENT_CLUSTER_ENDPOINT_ADAPTERS` | none | empty | JSON array of adapter bindings |
| `AGENT_CLUSTER_ENDPOINT_COMMAND_ALLOWLIST_FILE` | `--command-allowlist-file` | empty | Endpoint-global command allowlist file |
| `AGENT_CLUSTER_ENDPOINT_COMMAND_DIR` | `--command-dir` | empty | Endpoint-local working directory for a `command.exec` request that carries no session target; empty disables the endpoint-scope form |
| `AGENT_CLUSTER_ENDPOINT_PROJECT_ROOT` | `--project-root` | empty | Endpoint-local directory that bounds every folder a remote `project.add` may register and every folder `project.remove` may address; empty disables remote project registration entirely. Launcher value is `PROJECT_ROOT` |
| `AGENT_CLUSTER_ENDPOINT_PERSONALIZATION_FILES` | `--personalization-files` | empty | Comma-separated list of absolute paths of the personalization markdown files injected into every agent this Endpoint starts; the order is the injection order, and empty injects nothing. Launcher value is `PERSONALIZATION_FILES` |
| `AGENT_CLUSTER_ENDPOINT_ACCESS_POLICY_DIR` | `--endpoint-access-policy-dir` | empty | Endpoint-local directory holding one access policy file per caller token; empty means every caller is permitted |
| `AGENT_CLUSTER_ENDPOINT_REPLACE_REQUEST_FILE` | `--replace-request-file` | empty | Endpoint-local request document that activates one Provider CLI version for one adapter; empty disables activation entirely |
| `AGENT_CLUSTER_ENDPOINT_COLLECTION_DELAY_MS` | none | `5000` | Positive post-collection delay in milliseconds; launcher value is `COLLECTION_DELAY_MS` |
| `AGENT_CLUSTER_ENDPOINT_SOURCE_CACHE_EXPIRY` | none | `10m` | Positive duration retaining each Adapter's last successful source snapshot; older source cache is deleted before collection, while resource mappings and command evidence are preserved; launcher value is `SOURCE_CACHE_EXPIRY` |
| `AGENT_CLUSTER_ENDPOINT_AUTH_MODE` | `--auth-mode` | `hmac` | Authentication scheme the Endpoint accepts for caller credentials: `hmac` or `bearer`; one mode is in force at a time and a failed HMAC never falls back to bearer |
| `AGENT_CLUSTER_ENDPOINT_SIGNATURE_WINDOW` | `--signature-window` | `60s` | Positive duration a signed caller request's timestamp may differ from the Endpoint clock; also the nonce retention bound |
| `AGENT_CLUSTER_ENDPOINT_DETAIL_MAX_BYTES` | `--detail-max-bytes` | `0` | Maximum accepted size in bytes of one provider detail document; `0` uses the protocol default of 1 MiB, and the value may not exceed the 2 MiB contract ceiling. A document above the bound is refused with `detail_response_too_large` rather than truncated |
| `AGENT_CLUSTER_ENDPOINT_TASK_MAX_BYTES` | `--task-max-bytes` | `0` | Maximum accepted size in bytes of one `agent.start` task; `0` uses the protocol default of 64 KiB, and the value may not exceed the 96 KiB contract ceiling. This is the only authority for the task bound: the CLI deliberately prechecks at the ceiling instead of carrying its own setting, so raising this value always takes effect rather than being refused earlier by the client. A task above the bound is refused with `task exceeds the maximum length` before any Provider invocation |
| `AGENT_CLUSTER_ENDPOINT_FOLLOW_TIMEOUT` | `--follow-timeout` | `30m` | Positive duration one streaming follow may run before it is stopped. It is deliberately separate from the adapter call timeout, because a follow is a live tail rather than a one-shot call: sharing the call timeout ended every follow at that bound while the operator was still watching. Expiry is reported as `follow_timeout`, never as `cancelled`, so an operator can tell a budget expiry from a deliberate stop. `0` falls back to the adapter call timeout, which restores the defect this setting exists to remove |

### `AGENT_CLUSTER_ENDPOINT_HEARTBEAT_ACK_TIMEOUT` and `AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW`

These two values are the Endpoint's only bounded judgement of whether the Server it
is attached to is still alive. Before they existed the Endpoint had no such
judgement at all: the channel read had no deadline, so a Server whose process stayed
up but whose application stopped answering produced no error, and the Endpoint
stayed attached to it forever. A Server that exits or is killed is a different
failure, because the closed socket makes the read fail immediately.

The rule is consecutive failures, not a single one. Every heartbeat must be
acknowledged within `AGENT_CLUSTER_ENDPOINT_HEARTBEAT_ACK_TIMEOUT`; an
unacknowledged heartbeat counts as one failure and resets on the next acknowledged
one. When the accumulated unacknowledged time reaches
`AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW`, the Endpoint declares the Server
unhealthy, logs `heartbeat acknowledgement timed out`, and closes the connection.
Closing is the whole mechanism: the channel loop already treats a read error as
transport loss and reconnects through the ordered address list, so the Endpoint
walks back to the first reachable Server without any additional switch-back logic.

The acknowledgement timeout is deliberately shorter than the heartbeat interval, so
one slow acknowledgement is attributed to that beat instead of being confused with
the next one. The unhealthy window is deliberately longer than one beat, so a single
lost acknowledgement does not move a healthy Endpoint off a working Server.

Both values must be positive. A zero or negative value is rejected at startup rather
than silently disabling the rule, because a disabled rule is indistinguishable from
a healthy Server.

### `AGENT_CLUSTER_ENDPOINT_CHANNEL_WRITE_TIMEOUT` and `AGENT_CLUSTER_ENDPOINT_CHANNEL_SLOW_WRITE_THRESHOLD`

These two values bound and observe one channel write. They exist because a write
had no bound at all, and that produced a failure which looked like a network fault
while the Endpoint process was healthy.

The observed case: `ac.gd-dev` left the fleet view as offline at 17:38 and returned
by itself at 17:46:55, with no operator action. Its process never restarted and its
pid never changed. The Endpoint was inside a single write call to an unreachable
path, so no heartbeat was sent, and the Server's liveness window expired the peer.
The kernel eventually reported `write: no route to host`, the write returned, and
the existing reconnect path ran within a second. Nothing in the Endpoint log
explained the sixteen minutes, because writing a log line travels the same blocked
path.

`AGENT_CLUSTER_ENDPOINT_CHANNEL_WRITE_TIMEOUT` bounds one write. When the bound is
reached the write fails, and the reconnect path that already exists takes over. The
bound must be strictly shorter than `AGENT_CLUSTER_ENDPOINT_UNHEALTHY_WINDOW`: a
bound at or above that window would let the Server decide the Endpoint is silent
before the write could fail, so the reconnect path would never run first and the
original defect would remain. A non-positive value is rejected at startup rather
than treated as "no bound", because "no bound" is exactly the defect.

`AGENT_CLUSTER_ENDPOINT_CHANNEL_SLOW_WRITE_THRESHOLD` reports a write that
succeeded but took longer than the threshold. It logs `endpoint channel write was
slow` with the frame type and the measured duration. The frame type is included
because a heartbeat and a large inventory report have very different expected
durations, so the number is only interpretable with the type beside it. A failed
write is reported by its caller, so this report is about duration alone and never
duplicates a failure. `0` disables the report; a negative value is rejected,
because it would report every write as slow and turn the diagnostic into noise on a
healthy link.

The bound is safe to implement with a child context because the websocket library
clears its own write deadline when a write completes, so cancelling the child
context after a successful write cannot close the connection.

### `AGENT_CLUSTER_ENDPOINT_REPLACE_REQUEST_FILE`

Names the Endpoint-local document that asks the running Endpoint to activate one
Provider CLI version for one `adapter_id`. An empty value is fail-closed: an
Endpoint that names no file cannot be asked to swap the program it runs, so
activation is unavailable rather than silently permitted.

Activation is reachable only from this local file, never from a Server payload.
A Provider CLI version is an Endpoint deployment detail, and the Cluster contract
deliberately does not model it, so no remote request can change which executable
an Endpoint runs.

The file is watched while the Endpoint runs. A consumed request logs
`consumed replace request`; a successful activation logs
`activated provider cli version` with the adapter, request ID, previous and
effective version, effective revision, in-flight count and whether the change was
reverted; a failed activation logs `activate provider cli version` with the
adapter, request ID and error. A file that cannot be watched stops the Endpoint at
startup instead of leaving activation silently unavailable.

On the launcher side the matching `node.conf` entry is `REPLACE_REQUEST_FILE`,
which `agent-clusterctl` forwards as `--replace-request-file`.
`agent-clusterctl replace --adapter <id> --executable <path>` writes the request
and signals the Endpoint, and `agent-clusterctl doctor` prints the configured path
or `<disabled>`. The activation and rollback procedure itself is described in
`docs/agent-cluster-adapters.md` under Adapter implementations and is not repeated
here.

### `AGENT_CLUSTER_ENDPOINT_ADAPTERS`

A JSON array. Each element carries `adapter_id`, `provider_type`, `command`,
optional `args`, `timeout_ms` and optional `capabilities`. The `command` must be an
absolute path that exists on the node. An empty array is accepted: it configures the
Endpoint with no Adapter, which is the state a fresh install and a Provider CLI
rollout both pass through. Parsing rejects duplicate adapter IDs, a relative command
path and a non-positive timeout.

Adapters are supplied through the environment because no flag exists for them. The
launcher exports this variable from the `ADAPTERS` configuration entry.

`provider_type` must name a registered Adapter implementation. Exactly one is registered:
`genericcli`, the Generic CLI Adapter. Any other value, including the removed `topsailai`, `fixture`
and `command` names, is refused at Endpoint startup rather than falling back to a removed adapter.

`command` is the installed Provider CLI payload, not a business CLI. The provider package installs one
immutable directory per version under `/opt/agent-cluster/providers/<provider-type>/<package-version>/`,
so the path carries the version and cannot be derived from this document. List the installed versions
on the node and use the newest:

```text
ls -1dt /opt/agent-cluster/providers/topsailai/*/
```

The Endpoint package neither depends on nor recommends any Provider package, so a node may run with
zero Adapters and a Provider may be installed, upgraded or removed without touching the Endpoint. A
Provider is activated or rolled back per `adapter_id` through `agent-clusterctl replace`, which selects
a previously verified immutable version without restarting the Endpoint.

### Removed Endpoint environment names

The names below are no longer read. They were fallback aliases for one compatibility cycle, and that
cycle is over. A process that still exports one of them starts with the documented default instead of
the exported value, and no warning is printed, because the name is not read at all.

| Removed name | Replacement |
|---|---|
| `AGENT_CLUSTER_INSTANCE_ID` | `AGENT_CLUSTER_ENDPOINT_INSTANCE_ID` |
| `AGENT_CLUSTER_CHANNEL_ADDRESS` | `AGENT_CLUSTER_ENDPOINT_CHANNEL_ADDRESS` |
| `AGENT_CLUSTER_ADAPTERS` | `AGENT_CLUSTER_ENDPOINT_ADAPTERS` |
| `AGENT_CLUSTER_COMMAND_ALLOWLIST_FILE` | `AGENT_CLUSTER_ENDPOINT_COMMAND_ALLOWLIST_FILE` |
| `AGENT_CLUSTER_COLLECTION_DELAY_MS` | `AGENT_CLUSTER_ENDPOINT_COLLECTION_DELAY_MS` |

### `AGENT_CLUSTER_ENDPOINT_COMMAND_ALLOWLIST_FILE`

Gates the `command.exec` operation, which backs the operator `!` command. Paths are
resolved relative to the bundle root by the launcher.

The file is line-based. Each line is one entry matched as a prefix of the argv
array, so `git status` permits `git status --short` but not `git commit`. Blank lines
and `#` comments are ignored.

Programs that can execute other programs require at least two tokens, because a
single-token entry would authorise the whole program. The rejected set is `git`,
`find`, `awk`, `sed`, `xargs`, `env`, `docker`, `kubectl`, `sh`, `bash`,
`python`, `python3`, `perl`, `ruby` and `node`. Such an entry is rejected when the
file is loaded, so a configuration mistake fails at startup rather than at the first
execution.

`make` is deliberately not in that set, so the shipped policy can carry one bare
`make` entry that permits every target, including a bare `make` with no target at
all. See the shipped-default table below for the accepted breadth of that entry.

An unset value disables command execution entirely. The Endpoint refuses
`command.exec` with an explicit error rather than falling back to an unrestricted
shell.

Both deployment paths install a default policy, so a fresh node starts with the
shipped allowlist in force rather than refusing to start. The bundle installs
`conf/command-allowlist.conf.example` as `conf/command-allowlist.conf`; the Debian
package installs it as `/opt/agent-cluster/conf/command-allowlist.conf` and registers it
as a conffile, so an upgrade does not replace the operator's policy.

The shipped default is the common operational set an operator needs to inspect a
node and prepare a workspace, grouped by purpose:

| Group | Entries |
|---|---|
| Read-only inspection | `ls`, `pwd`, `cat`, `head`, `tail`, `wc`, `grep`, `stat`, `file`, `du`, `df`, `free`, `ps`, `uptime`, `uname`, `whoami`, `id`, `date`, `nproc`, `lscpu`, `lsblk`, `hostname` |
| Network diagnostics | `ping`, `nc`, `ss`, `netstat` |
| Filesystem mutation | `mkdir`, `touch` |
| Git | `git status`, `git log`, `git diff`, `git show`, `git push`, `git pull`, `git fetch`, `git worktree list` |
| Make | `make` (one bare entry, so every target is permitted, including a bare `make` with no target) |

The `make` entry is deliberately one bare token rather than a list of targets. The
operator requires every target to be reachable, including a bare `make` that runs the
default goal, so `make` is not in the loader's command-executing set and a
single-token entry is accepted. The consequence is that the entry also permits
`make -f <file>` and `make -C <dir>`, which run a Makefile outside the session
directory. That breadth is accepted for the same reason `git pull` is accepted: both
run code the operator did not write in this session.

`git worktree list` is the only worktree entry, because it is the only worktree
subcommand that is a query: it reports the worktrees that already exist and changes
nothing. `add`, `lock`, `move`, `prune`, `remove` and `unlock` create, relocate or
delete a worktree and its administrative files, so they stay absent for the same
reason `rm` is absent. The entry names three tokens, so
`git worktree list --porcelain` is permitted while a bare `git worktree` is not.

Destructive entries are deliberately absent: `rm`, `mv`, `cp`, `dd`, `kill`,
`truncate` and the package managers are not listed, so this surface cannot delete or
overwrite. Add them only as an explicit local decision, because prefix matching cannot
restrict what they act on.

Arguments are confined to the session working directory: an absolute path or a `..`
element is rejected before the program runs. `df -h` and `du -sh .` are therefore
usable, while `df /` and `cat /etc/passwd` are refused. Confinement is not a sandbox: a
program that reads a fixed location without an operand, such as `df` with no argument,
still reports the whole machine.

The default is not a sandbox. `git push` accepts `--receive-pack` and
`git fetch`/`git pull` accept `--upload-pack`, both of which run a local command;
`git pull` also runs the repository's `post-merge` hook and any configured merge
driver; `git show` honours `--output` and textconv filters declared in
`.gitattributes`; `hostname NAME` renames the machine when the Endpoint runs as root;
`nc` can listen, connect and transfer arbitrary data; `ping -f` floods a target;
`mkdir`/`touch` create entries in the session directory; and the bare `make` entry
runs the Makefile in the session working directory with the Endpoint's authority, so a
modified Makefile is arbitrary code execution, while `make -f` and `make -C` reach a
Makefile outside that directory. Prefix matching cannot distinguish those forms, so an
entry is only as narrow as its first tokens and every entry is reachable by anyone holding
the `control` scope.

The file is reloaded on `SIGHUP`. A reload parses the whole file before replacing
the active set, so a malformed edit keeps the previous entries in force and is
logged. A reload that would remove every entry is refused unless the file contains
the explicit empty directive. Each successful reload logs the entry count.

### `AGENT_CLUSTER_ENDPOINT_COMMAND_DIR`

Sets the working directory for a `command.exec` request that carries no session
target, which is the endpoint-scope form of the operator `!` command. Paths are
resolved relative to the bundle root by the launcher.

A session-scoped `command.exec` takes its directory from provider evidence: the
Endpoint asks the provider where the session lives. Endpoint scope has no session to
ask, so the directory has to be Endpoint configuration instead. This setting is that
configuration, and it is the only source: the Endpoint never falls back to its own
process working directory, because that directory is a location the operator never
selected and running there would be a silent wrong-place execution rather than a
visible failure.

An unset value disables the endpoint-scope form. The Endpoint refuses the request with
`command_directory_unavailable` and a message naming this setting, so an operator learns the
remedy instead of reading a directory failure. That code is deliberately distinct from
`session_directory_unavailable`, which reports that a session-scoped request found no usable
working directory in provider evidence: the two sources are different authorities, so one shared
code named a session directory the endpoint-scope form never addressed and sent the investigation
to the wrong component. Session-scope behaviour is unaffected by this setting.

A configured value must be an absolute path to an existing directory. A relative path
is rejected at startup, because it would resolve against the process working directory,
which is exactly the implicit location this setting exists to replace. Symlinks are
resolved once at startup, so the directory the operator configured and the directory
commands run in are the same fact.

Argument confinement is computed relative to this directory, so the choice of directory
decides how much of the filesystem an argument can address. A narrow directory keeps
`df /` and `cat /etc/passwd` refused; a directory at the filesystem root would make
every absolute path confined and remove that protection. The allowlist is still
consulted first, so this setting widens the reachable paths and never the permitted
programs.

### `AGENT_CLUSTER_ENDPOINT_PROJECT_ROOT`

Sets the directory that bounds every folder a remote `project.add` may register and
every folder `project.remove` may address. Paths are resolved relative to the bundle
root by the launcher, which forwards the value as `PROJECT_ROOT`.

This is the security boundary for remote project registration, and it is the only
one. `project.add` lets a remote caller append one entry to the Provider's project
registry, so without a root the caller could register `/` or `/etc` and a later
`start` would run an agent in a directory nobody approved. The root is what turns
that into "any folder below a location the operator chose".

An unset value disables remote project registration entirely. `project.add` is
refused with `project_root_unconfigured`, and the refusal names this setting so an
operator learns the remedy instead of reading a path failure. There is deliberately
no default root: a default would silently grant the authority this setting exists to
withhold, and the capability is meant to be an explicit deployment decision.

A configured value must be an absolute path to an existing directory. A relative path
is rejected at startup, because it would resolve against the process working
directory. Symlinks are resolved once at startup, so the directory the operator
configured and the directory confinement is computed against are the same fact.

Confinement is decided on the resolved path, not on the text the caller sent. A
folder is accepted only when it resolves to a location inside this root, so `..`
traversal, an absolute path elsewhere and a symlink that points outside are all
refused with `project_path_outside_root`. The Endpoint checks before dispatch and the
Provider re-checks before writing its registry, so the window between validation and
the registry write cannot be used to swap the target.

`project.add` and `project.remove` change the registry entry only. They never create,
modify or delete project data on disk, and `project.remove` never deletes the folder.

### `AGENT_CLUSTER_ENDPOINT_PERSONALIZATION_FILES`

Sets the personalization markdown injected into every agent this Endpoint starts.
The value is a comma-separated list of absolute paths, and the launcher resolves
each entry relative to the bundle root before forwarding the list as
`PERSONALIZATION_FILES`.

The list is a list rather than one path because an endpoint may carry more than
one markdown file, and the separator matches the prompt seam the files are
injected through, so the value is forwarded without a second spelling. The order
is the order the files are injected in, so it is preserved rather than sorted:
reordering the list silently changes which file the agent reads first.

An unset value injects nothing, which is the fail-closed default and the normal
state of a node whose operator has written no personalization. There is
deliberately no default file: a default would inject text no operator chose into
every agent this node starts.

Every entry must be an absolute path to an existing regular file, and each one is
validated at startup. The files are opened by the agent's prompt seam while the
agent is starting, so a missing entry would otherwise fail every launch with an
error that names neither this setting nor the file. Symlinks are resolved once at
startup, so the path the operator configured and the path the seam opens are the
same fact.

The value reaches two independent readers. The Endpoint reads it to report the
configured files and to validate them, and the Provider reads the environment
variable of the same name because it is a separate process that never sees the
Endpoint's flags and because it is the Provider that builds the agent launch
argv. The launcher therefore forwards both the flag and the export.

### Control actions

The `ctl.<action>` family is advertised from the adapter document, not from an
Endpoint-local catalog. Each `ctl.` capability listed in `ADAPTERS` is one action
this node serves, and the Provider CLI that implements it owns the argv, the
payload schema and the safety class. The Endpoint keeps the operator decision: the
`required_permission` in the adapter document is what a caller must hold, and a
provider-declared permission is ignored rather than trusted.

An adapter document that names no `ctl.` capability advertises none and refuses
every `ctl.` operation. That is the fail-closed default, not an error: an Endpoint
cannot be talked into running an action nobody configured.

The former key `AGENT_CLUSTER_ENDPOINT_CONTROL_ACTION_FILE` and its flag
`--control-action-file` are no longer read. A `node.conf` that still carries
`CONTROL_ACTION_FILE` is harmless rather than an error, and the shipped template no
longer sets it. The catalog file itself is now Provider-side configuration: the
TopsailAI Provider CLI reads `AGENT_CLUSTER_TOPSAILAI_CONTROL_ACTIONS` at its own
process boundary, so the action surface stays an operational decision without the
Endpoint parsing a provider argv template.

`AGENT_CLUSTER_TOPSAILAI_CONTROL_ACTIONS` is resolved by the packaged launcher
before the Endpoint starts, so a relative value in `node.conf` is read relative to
the role configuration directory rather than to whatever directory the controller
was invoked from. The launcher then exports the resolved value, because the Provider
CLI inherits the Endpoint process environment and no flag carries this setting.
`agent-clusterctl doctor` prints the resolved value as `catalog`, so an operator can
see it before starting the node. A value that names a file the Provider cannot read
is a failed launch rather than a lost capability: the Provider exits, and the
Endpoint refuses to start when the Provider cannot describe itself.

`AGENT_CLUSTER_TOPSAILAI_EXECUTABLE` names the TopsailAI business CLI the Provider
invokes. It must be an absolute path. The Provider falls back to the bare name
`topsailai` and resolves it from `PATH`, and `PATH` belongs to the shell that
launched the controller rather than to the node configuration. The same package set
therefore collected on one node and failed on another with
`exec: "topsailai": executable file not found in $PATH`, and the only symptom was a
stale inventory: the Endpoint stayed online, the adapter stayed `healthy`, and the
collection status was `failed`. The launcher does not resolve this value, because it
is a Provider setting rather than a path inside the product root; it is exported
from `node.conf` unchanged, so write it as an absolute path.

## Provider package

The Provider CLI package is optional and independent of every role package. It
installs one executable at a fixed path,
`/opt/agent-cluster/providers/<provider-type>/agent-cluster-provider-<provider-type>`,
with its `manifest.json` beside it. The path carries no version, so a site
configuration names one executable and never has to be rewritten when the package
version changes.

The maintainer script verifies the installed bytes and deletes nothing. It compares
the installed file against the digest recorded in the manifest at build time, and it
runs the installed binary's `describe` request to confirm the identity it reports
matches the manifest. Both checks matter more with a fixed path than with a
versioned one: dpkg accepts a same-version replacement silently, so the path alone
never proves that the file at that path is the packaged file.

Installing this package replaces the executable an Adapter runs. That is the
accepted cost of the fixed layout: a versioned directory made "installed" different
from "activated", but it also wrote the package version into every `node.conf`, so
each Provider release required a configuration package rebuild, and a forgotten
rewrite left a healthy Endpoint running the previous binary with no error. dpkg also
removed the previous directory on upgrade, so the rollback the versioned layout
promised was never available. A rollback is now a reinstall of the previous package.

The package reads no environment variables. The two retention settings that bounded
superseded version directories are gone with the directories themselves.

## Client

The operator CLI reads these variables at its own process boundary. They are not
read by the Server or the Endpoint, so a bundle deployment configures them per
operator rather than per node. History settings have no flags; the environment or
CLI configuration files override their built-in defaults.

| Variable | Flag | Default | Purpose |
|---|---|---|---|
| `AGENT_CLUSTER_CLI_SERVER_URL` | `--server-url` | `http://127.0.0.1:8080` | Server API URL the CLI connects to |
| `AGENT_CLUSTER_CLI_SERVER_TOKEN` | `--token` | empty | Operator credential the CLI presents to the Server; a `key_id.secret` pair in `hmac` mode, a bare secret in `bearer` mode |
| `AGENT_CLUSTER_CLI_AUTH_MODE` | `--auth-mode` | `hmac` | Authentication scheme the CLI signs with; must match the Server's mode, because a mismatch is reported as an authentication failure rather than retried in the other scheme |
| `AGENT_CLUSTER_CLI_SERVER_PROFILES` | none | empty | Comma-separated `name=url` map defining named Server profiles |
| `AGENT_CLUSTER_CLI_SERVER_PROFILE_TOKENS` | none | empty | Comma-separated `name=token` map giving each profile its bearer token |
| `AGENT_CLUSTER_CLI_SERVER_PROFILE` | `--server-profile` | empty | Profile name, or a comma-separated ordered group of names, to select when no flag is given |
| `AGENT_CLUSTER_CLI_SERVER_PROFILE_STICKY_FILE` | none | `${HOME}/.topsailai/.topsailai_agent_cluster.server-profile` | File that remembers the last Server profile that answered |
| `AGENT_CLUSTER_CLI_ENDPOINT_TOKENS` | `--endpoint-token` for one selected Endpoint | empty | Comma-separated `endpoint_id=token` map used for Endpoint authorization |
| `AGENT_CLUSTER_CLI_HISTORY_FILE` | none | `${HOME}/.topsailai/.topsailai_agent_cluster.history.jsonl` | Persistent JSONL file for accepted interactive input |
| `AGENT_CLUSTER_CLI_HISTORY_MAX_ENTRIES` | none | `100` | Maximum trailing history records read at startup and maximum commands retained for Up/Down recall |
| `AGENT_CLUSTER_CLI_HISTORY_MAX_SIZE_MB` | none | `1` | Maximum active history-file size before rotation |
| `AGENT_CLUSTER_CLI_HISTORY_MAX_BACKUPS` | none | `1` | Maximum retained rotated history files |

`AGENT_CLUSTER_CLI_SERVER_TOKEN` has no built-in default, unlike the Server's development
token. A CLI started without it omits the `Authorization` header entirely, so the
Server rejects the request instead of the client silently using a known development
value.

A Server profile is one URL and one token under one name, because the two are a single
credential pair rather than two independent settings. An operator who moves an Endpoint
to a different Server has to change both at once, and changing them separately is how
one Server's token ends up being presented to another Server.

```shell
AGENT_CLUSTER_CLI_SERVER_PROFILES='primary=http://127.0.0.1:8080,secondary=https://other.example.test'
AGENT_CLUSTER_CLI_SERVER_PROFILE_TOKENS='primary=token-a,secondary=token-b'
AGENT_CLUSTER_CLI_SERVER_PROFILE=secondary
```

The selection may come from `AGENT_CLUSTER_CLI_SERVER_PROFILE` or from
`--server-profile`; the flag wins, so one invocation can override a script's choice
without editing the environment. A profile cannot be combined with an explicit
`--server-url` or `--token`: that combination is refused rather than merged, because a
stale flag in a shell alias would silently redirect the profile's token to a different
machine and nothing in the output would show that the pair had been split. The
environment defaults for those two settings are not a conflict, because they are the
fallback for an invocation that selects no profile.

A token configured for a profile that has no URL is rejected at load time. The
alternative is a later "unknown profile" failure that describes the symptom while the
configured token sits unused. A profile with no token is valid and yields an empty
token, which means the CLI omits the `Authorization` header rather than inventing a
default.

### CLI Server failover

`AGENT_CLUSTER_CLI_SERVER_PROFILE` accepts a comma-separated ordered group. Position
expresses preference, so `primary,secondary` means "use primary, and use secondary only
when primary cannot serve the request".

```shell
AGENT_CLUSTER_CLI_SERVER_PROFILES='primary=http://127.0.0.1:8080,secondary=https://other.example.test'
AGENT_CLUSTER_CLI_SERVER_PROFILE_TOKENS='primary=token-a,secondary=token-b'
AGENT_CLUSTER_CLI_SERVER_PROFILE='primary,secondary'
```

A single name is a group of one and behaves exactly as before: no probe, no sticky
state, no new failure mode. An invocation that selects no profile has one unnamed
Server and therefore nothing to fail over to.

Reachability is decided by `GET /readyz` with no credential attached. The probe is
credential-free on purpose: HMAC is the default mode, so probing with a credential
would sign a request with one Server's key and present it to a Server that has not
been selected. The readiness route bypasses authentication, so no Server change is
needed.

Only unreachability causes a switch:

| Answer | Action |
|---|---|
| Transport failure, probe timeout, or `503` from the readiness route | Try the next candidate |
| `401` or `403` | Stop and report; fix the credential instead of falling back |
| Any other non-2xx | Stop and report; the Server is reachable and answered |
| `2xx` | Use this candidate |

A credential refusal stops the walk because falling back would present a second
credential to a Server that already refused the first, and the operator would never
learn that the credential is wrong. Any other answer stops the walk because replacing
a real answer with a second, equally real answer hides what the first Server said.
The configured head is probed first, and the last Server that answered is remembered in
`AGENT_CLUSTER_CLI_SERVER_PROFILE_STICKY_FILE` as the first fallback. Probing the head
first mirrors the Endpoint's auto-failback: an Endpoint returns to the first configured
address once that Server answers again, so a CLI that let a remembered secondary
displace the head would read the secondary while the fleet had already returned to the
primary, and the empty inventory would read as a total outage. The remembered name is
recorded only after a Server answered, so a failed invocation never moves the preference.
A remembered name that is no longer configured is ignored and reported. The file holds a
profile name only, never a URL or a token, and is created with mode `0600`.

Every skipped candidate and the final choice are reported on the diagnostics stream,
never on stdout, so a `--json` document stays machine-readable. A group of one reports
nothing, because there is nothing to choose.

The Server is chosen once per invocation, before any request. A sent write is never
retried: a write that reached a Server may have been admitted and dispatched, and
re-sending it to a second Server creates a second intent while that Server has no
channel to the Endpoint. The operator would see a failure for an operation that
actually ran, and for `agent.stop` or `workspace.clean` that duplicate is destructive.

Failover makes the CLI able to connect; it does not make the cluster continuous. Two
Servers are independent deployments with independent databases and independent command
history, so a command admitted on one Server is not visible on the other. Confirm that
no command is in flight before moving an Endpoint between Servers.

Interactive history stores every accepted nonblank submission as one JSON object per
line. REPL commands use `kind=command`; confirmation, guided-choice and wizard answers
use `kind=answer`. Only commands enter Up/Down recall. The file is created with mode
`0600`, startup reads only a bounded tail, and a missing, unreadable or malformed file
is reported without preventing the interactive CLI from starting. A configured numeric
bound must be a non-negative integer; zero uses the built-in default.

### CLI configuration file precedence

The CLI resolves its configuration from five sources. `prepareExecutableEnv` runs
in `main` before flag parsing, so the files are loaded first. The Server URL and token
flags are then parsed with the resolved values as their defaults; history settings have
no flags and are resolved once from the resulting environment.

| Rank | Source | Mechanism |
|---|---|---|
| 1 | Explicit flag | `--server-url`, `--token`; no history flags |
| 2 | Process environment | `os.LookupEnv` before the CLI starts |
| 3 | Executable-local file | `/opt/agent-cluster/bin/.env.local` |
| 4 | Per-user file | `${HOME}/.topsailai/.topsailai_agent_cluster.env` |
| 5 | Built-in default | `http://127.0.0.1:8080` for the URL, empty for the token |

Prefer the per-user file. It is written by `agent-cluster-node-setup --token`,
which is the intended configuration source and the supported path for a token
rotation. The installer does not write it, because the node configuration carries
no CLI credential. Use the executable-local file only when the per-user file
cannot be used, because it is read first and therefore overrides the per-user
file.

Each file only fills keys that are still unset, so the first source to define a key
wins and a later source cannot override it. The executable-local file is read
before the per-user file, so its presence makes the per-user file inert for any key
it defines. Neither file reports which source supplied a value, and no diagnostic
command prints the resolved origin, so a stale executable-local file is not
visible from the CLI output.

An empty assignment still occupies the key while the files are loaded, because
`os.LookupEnv` reports an empty value as present. CLI value resolution then treats a
blank component-owned name as unset and uses the built-in default. An empty
`AGENT_CLUSTER_CLI_SERVER_URL` therefore suppresses that key in later files and
selects the built-in URL. An empty `AGENT_CLUSTER_CLI_SERVER_TOKEN` selects no token,
so the CLI sends no `Authorization` header.

The built-in URL default is `http://127.0.0.1:8080`, while the shipped Server
configuration listens on `127.0.0.1:53680`. An unconfigured CLI therefore fails to
connect rather than reporting that it is unconfigured.

The following names are no longer read. They were fallback aliases for one compatibility cycle, and
that cycle is over. A CLI that still exports one of them uses the built-in default instead, and no
warning is printed, because the name is not read at all.

| Removed name | Component-owned name |
|---|---|
| `AGENT_CLUSTER_SERVER_URL` | `AGENT_CLUSTER_CLI_SERVER_URL` |
| `AGENT_CLUSTER_CLI_TOKEN` | `AGENT_CLUSTER_CLI_SERVER_TOKEN` |
| `AGENT_CLUSTER_TOKEN` | `AGENT_CLUSTER_CLI_SERVER_TOKEN` |
| `AGENT_CLUSTER_ENDPOINT_TOKENS` | `AGENT_CLUSTER_CLI_ENDPOINT_TOKENS` |
| `AGENT_CLUSTER_HISTORY_FILE` | `AGENT_CLUSTER_CLI_HISTORY_FILE` |
| `AGENT_CLUSTER_HISTORY_MAX_ENTRIES` | `AGENT_CLUSTER_CLI_HISTORY_MAX_ENTRIES` |
| `AGENT_CLUSTER_HISTORY_MAX_SIZE_MB` | `AGENT_CLUSTER_CLI_HISTORY_MAX_SIZE_MB` |
| `AGENT_CLUSTER_HISTORY_MAX_BACKUPS` | `AGENT_CLUSTER_CLI_HISTORY_MAX_BACKUPS` |


File format constraints:

- Values are literals. Variable expansion and command substitution are not
  supported, so `$HOST` stays the four characters `$HOST`.
- A leading `export ` is accepted, and a value may be single-quoted, double-quoted
  or unquoted. A quoted value must close on the same line and may only be followed
  by whitespace or a `#` comment.
- An unquoted value ends at the first ` #` sequence.
- Blank lines and lines starting with `#` are ignored.
- A file larger than 1 MiB is rejected rather than truncated.
- A syntax error aborts the CLI with exit status 2 before any command runs, so one
  malformed file prevents every command even when the other file is correct.
- A read error is always labelled `read .env.local`, including when the failing
  file is the per-user file, so that message does not identify the real source.
  Assignment errors instead carry the correct file label and line number.
- An unresolvable home directory is not an error. The per-user file is skipped
  silently and resolution continues to the built-in default.

## Test-only variables

These variables are read by the test harness and by the `Makefile`, never by a
Server, Endpoint or CLI process. They exist so a test run cannot write outside the
project tree, and so a killed run leaves its residue somewhere an operator can see
and remove it.

| Variable | Read by | Default | Purpose |
|---|---|---|---|
| `AGENT_CLUSTER_TEST_BUILD_DIR` | `tests/harness/sharedbuild.go` | `.tmp/test-build` | Directory holding the shared test binaries built once per run |
| `TMPDIR` | Go runtime, `t.TempDir()` | system temporary directory | Root for every scenario directory a test creates |
| `BDD_BUILD_DIR` | `Makefile` | `.tmp/test-build` | Passed to the BDD suite as `AGENT_CLUSTER_TEST_BUILD_DIR` |
| `TEST_TMP_DIR` | `Makefile` | `.tmp/test-tmp` | Passed to every test target as `TMPDIR` |
| `AGENT_CLUSTER_TEST_PROVIDER_TOPSAILAI_SOURCE_ROOT` | `providers/topsailai/src/repopath_test.go` | unset | TopsailAI project source root for the provider guards that read the business CLI |
| `TOPSAILAI_REPO` | `tests/manual/s5-real-start/*`, `tests/manual/s6-lifecycle/*`, `tests/manual/s7-streaming/*` | unset (required) | TopsailAI source root for the manual real-provider harnesses; the script refuses to start when unset |
| `TOPSAILAI_PYTHON` | same | unset (required) | `python3` interpreter (3.9 or newer) used to launch the loopback mock LLM wrapper and the harness helpers |

`AGENT_CLUSTER_TEST_BUILD_DIR` and `BDD_BUILD_DIR` default to the same path on
purpose. A direct `go test ./tests/bdd` and `make test-bdd` therefore share one
build location instead of creating two, and the harness reuses a binary that is
newer than every build input rather than rebuilding it.

The harness removes the build directory only when it created it. A directory named
by `AGENT_CLUSTER_TEST_BUILD_DIR` belongs to the caller, so `make test-bdd` keeps
its build across the six BDD groups and `make test-clean` is the only thing that
deletes it. Without that rule the first group would delete the cache the next five
groups depend on, and every group would pay the full build cost.

`TMPDIR` matters because Go removes a `t.TempDir()` tree when the test function
returns, so a killed, timed-out or interrupted run leaves the whole tree behind.
Under the system temporary directory that residue is invisible to `du` on the
project tree and accumulates until the filesystem fills. Pointing `TMPDIR` at
`.tmp/test-tmp` keeps it where `make test-clean` can remove it.

`make test-clean` removes both directories and refuses to run when either variable
is empty, because `rm -rf $(TEST_TMP_DIR)` with an empty value becomes `rm -rf /`.

`AGENT_CLUSTER_TEST_PROVIDER_TOPSAILAI_SOURCE_ROOT` exists because the provider guards read the
TopsailAI business CLI source, which is a separate project and not always checked
out beside this one. When it is unset the guards search the sibling layout and then
`/TopsailAI/src`, which is this machine's development default; a candidate is
accepted only when it contains `cli/cli_topsailai`. A configured value that does not
contain that directory fails the guard, because a wrong configuration must not
degrade into a silent skip. An unset value with no candidate found skips the guard
and names the variable, so a machine without the checkout reports a visible skip
instead of a failure unrelated to the code under test.

`TOPSAILAI_REPO` and `TOPSAILAI_PYTHON` are read by the manual harnesses under
`tests/manual/s5-real-start/`, `tests/manual/s6-lifecycle/` and `tests/manual/s7-streaming/`, which drive the real TopsailAI
business CLI through tmux. Neither has a default: a personal absolute path committed into a script is a
site value, and a wrong default would silently run the harness against a checkout nobody chose, so the
scripts refuse to start and name the variable. The provider guards above use a different rule because
they are read-only checks that can skip visibly; a harness that starts processes must not.

## Security consequences of leaving a value unset

| Variable | Consequence |
|---|---|
| `AGENT_CLUSTER_SERVER_AUTH_TOKEN` | The known development token is accepted |
| `AGENT_CLUSTER_CLI_SERVER_TOKEN` | The CLI omits the `Authorization` header and every request is rejected |
| `AGENT_CLUSTER_ENDPOINT_COMMAND_ALLOWLIST_FILE` | `command.exec` is unavailable |
| `AGENT_CLUSTER_ENDPOINT_COMMAND_DIR` | The endpoint-scope form of `command.exec` is unavailable; session-scope execution is unaffected |
| `AGENT_CLUSTER_ENDPOINT_PROJECT_ROOT` | Remote project registration is unavailable: `project.add` is refused with `project_root_unconfigured`, and `project.remove` cannot confine the folder it addresses |
| `AGENT_CLUSTER_ENDPOINT_ADAPTERS` with no `ctl.` capability | No `ctl.` action is advertised and every `ctl.` operation is refused |
| `AGENT_CLUSTER_ENDPOINT_PERSONALIZATION_FILES` | No personalization is injected into any agent this Endpoint starts |
| `AGENT_CLUSTER_ENDPOINT_ACCESS_POLICY_DIR` | Every caller is permitted, so the Endpoint has no authorization boundary |
| `AGENT_CLUSTER_TLS_*` | Remote listeners cannot verify peers |
| `AGENT_CLUSTER_ENDPOINT_ADAPTERS` | The Endpoint has no provider to collect from |

## Related documents

- `docs/agent-cluster-architecture.md`: security baseline, authority model and the implemented
  container deployment.
- `docs/agent-cluster-protocol.md`: `ctl.<action>` and `command.exec` operations.
- `conf/node.server.conf.example` and `conf/node.endpoint.conf.example`: launcher
  configuration examples.

### Temporary model capability version

An Endpoint that offers temporary per-session restore advertises `agent.model.select` as Cluster payload version `2` in `AGENT_CLUSTER_ENDPOINT_ADAPTERS`. The underlying Provider may continue to advertise version `1` or `v1`; the Generic CLI Adapter maps Cluster version 2 to the exact legacy spelling that Provider advertised and removes `duration_ms` and `expires_at_ms` before invocation. This is protocol capability configuration, not a new environment variable.
