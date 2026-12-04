---
maintainer: AI
author: DawsonLin
workspace: /TopsailAI/src/topsailai_agent_cluster
ProjectFolder: /TopsailAI/src/topsailai_agent_cluster
ProjectRootFolder: /TopsailAI
ProjectCode: topsailai_agent_cluster
programming_language: go
---

# The Server's channel write budgets and context ownership are inconsistent

## Trigger

Found while fixing the Endpoint side of
`issues/done/blocked-channel-write-outlives-server-liveness-window.md`. The Endpoint
now bounds every channel write. The Server writes through the same library, and its
write paths were not reviewed against the same rule.

## Corrected symptom

The failure is the mirror image of the Endpoint case, but it is narrower than the
first version of this record claimed.

A Server write to a peer that keeps its socket open but stops consuming does not
fail: it fills the transport buffer and then blocks until the kernel gives up, which
can take minutes. The heartbeat acknowledgement is written inside the read loop, so
an unbounded write there stalls that loop: the Server stops reading that peer's
heartbeats, the Endpoint's own unhealthy window expires, and a healthy Server looks
silent to a healthy Endpoint.

The Server's silent-peer sweep is a second, slower recovery path. It closes a peer
that has produced no frame for the heartbeat timeout plus one sweep interval, so an
established connection does recover in roughly 30 to 35 seconds even without a write
bound. The defect is therefore not "the connection never recovers"; it is that
recovery is slow, the reason is not recorded, and the background acknowledgement
frames have no bound of their own.

## What the evidence actually shows

Three corrections to the first version of this record, each verified in the source:

- **Not every Server write is unbounded.** The nine query paths (`messages`,
  `history`, `detail`, `model`, `model_registry`, `metrics`, `metrics_batch`,
  `project`, `launch`) already create a 9 to 10 second request context and pass it to
  `wsjson.Write`. Those writes are bounded by the request budget.
- **The genuinely unbounded writes are the background and handshake frames.** The
  heartbeat acknowledgement in `readLoop`, `SendCommand` (which carries commands,
  inventory acknowledgement, receipt acknowledgement and rejection, and every query
  request), the hello acknowledgement, the hello rejection, and the acceptor and
  dialer handshake writes all run on a context with no deadline.
- **Server logs do not travel over the blocked WebSocket.** Logging writes to stderr
  or a file. The real gap is that the heartbeat acknowledgement discarded its error
  with `_ = wsjson.Write(...)`, so the failure was never recorded at all.

## Root cause

Two separate defects share one symptom.

**Missing bound on background writes.** The heartbeat acknowledgement, inventory
acknowledgement, receipt acknowledgement and handshake frames have no deadline, so a
blocked write holds the read loop or the business worker until the kernel gives up.

**Inconsistent context ownership.** The query paths pass the HTTP request context
into a write on a shared connection. `coder/websocket` v1.8.14 registers
`context.AfterFunc(ctx, ...)` that closes the whole connection when the context
expires. A caller that cancels a `history` read while its write is in the network
therefore closes a channel that other operators and background acknowledgements are
using. A caller that cancels while only waiting for the connection's write lock fails
alone and leaves the earlier blocked write running.

## Scope of the failure

One blocked connection affects only its own Endpoint. Each peer has its own
connection, read loop, business worker and write lock; `coder/websocket` serialises
writes per connection, not across the Server. The first version of this record
claimed a blocked peer could delay an acknowledgement owed to a healthy peer, and
that claim is wrong.

Within one Endpoint, however, every Server-to-Endpoint frame queues behind the
blocked write, because they share one connection lock. So the impact is the whole
channel for that one Endpoint, not the fleet.

## What Unit 1 fixed

`internal/channel/server_write.go` adds `boundedPeerWrite`, which bounds one write,
reports a slow successful write, reports a failure with elapsed time and budget, and
retires only the exact peer on failure. It is used by the heartbeat acknowledgement,
`SendCommand`, and all nine query paths. The write context is derived with
`context.WithoutCancel`, so a cancelled operator request no longer closes the shared
connection. Configuration is read from
`AGENT_CLUSTER_SERVER_CHANNEL_WRITE_TIMEOUT` and
`AGENT_CLUSTER_SERVER_CHANNEL_SLOW_WRITE_THRESHOLD`.

## What remains open

The handshake writes are still unbounded and are not covered by Unit 1:

- `internal/channel/server.go` hello acknowledgement and hello rejection.
- `internal/channel/acceptor.go` handshake writes.
- `internal/channel/dialer.go` handshake writes.

The dialer is the worse case, because it reuses the service lifetime context: a dial
that stalls before the peer is installed is invisible to the silent-peer sweep, so
nothing closes it. A handshake needs its own attempt deadline covering dial, hello,
acknowledgement and attach as one budget, rather than one budget per step.

## Verification

Reproduce by making one peer's socket stop reading while the Server writes to it,
then confirm the write fails within the bound and the peer is removed instead of the
Server blocking. Prove the bound has teeth by removing it and observing the write
block until the kernel gives up. Prove isolation with two peers: retiring one must
leave the other authoritative and still writable. Prove cancellation ownership by
cancelling the caller while the write is blocked and asserting the write runs to its
own budget rather than ending at cancellation.

## Resolution

Fixed in three logical units and rolled out to the whole fleet.

| Unit | Commit | Scope |
|---|---|---|
| 1 | `29602fb3` | `boundedPeerWrite` for established peers: heartbeat acknowledgement, `SendCommand`, inventory acknowledgement, receipt acknowledgement and rejection, and the nine query request paths |
| 2 | `81312734` | One handshake attempt budget covering dial, hello, acknowledgement and attach, in both directions |
| 3 | `25619715` | Proof that a cancelled caller cannot close a healthy shared connection |

The handshake writes listed above are now bounded by `ChannelHandshakeTimeout`, and the dialer no
longer reuses the service lifetime context, so a stalled dial is discarded instead of outliving every
liveness judgement.

A write failure retires only the exact peer. The read loop performs the authoritative removal, which
releases that peer's pending requests as offline, and no other peer is touched. A write timeout changes
transport custody only: it never changes authorization, provider behaviour, command identity or effect
certainty, and it never resends a mutation.

The write budget is derived with `context.WithoutCancel`, so an operator cancelling one request cannot
close a connection other operators and background acknowledgements are still using. Service shutdown
still stops a blocked write immediately, because `Service.Close` closes every peer.

Defaults are 10 seconds for a write, 2 seconds for the slow-write warning and 10 seconds for one
complete handshake attempt. Configuration rejects a write or handshake timeout that is not strictly
shorter than the unhealthy window, because a bound that outlives the liveness judgement never runs.

## Rollout evidence

Endpoint packages `2:1.5.3+3936+g25619715-1` installed on all four nodes, every one
`install ok installed`, fleet `online(4)`, zero slow-write and zero write-failure log entries. The two
container Endpoints were not restarted: `StartedAt=2026-11-18T23:28:49` and `RestartCount=0` are
unchanged.

The Server runs as a container, so the image was rebuilt from HEAD as `agent-cluster-server:25619715`
and the container recreated with byte-identical configuration. The image was proven to contain the
bounding code before deployment, the running binary is the new inode with no `(deleted)` suffix, the
container is healthy, and a live `history` read through the new Server returned 30 rows. The previous
container is parked as `agent-cluster-server-primary-prev`, so a rollback is a rename away.

Full evidence is recorded in `.task/plan_20261201T001833_server-channel-write-budget.md` under Unit 5.
