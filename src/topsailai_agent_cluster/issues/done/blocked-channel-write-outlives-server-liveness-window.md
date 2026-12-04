---
maintainer: AI
author: DawsonLin
workspace: /TopsailAI/src/topsailai_agent_cluster
ProjectFolder: /TopsailAI/src/topsailai_agent_cluster
ProjectRootFolder: /TopsailAI
ProjectCode: topsailai_agent_cluster
programming_language: go
---

# A blocked channel write holds an Endpoint silent for longer than the Server liveness window

## Trigger

Observed during the read-only live test of the 1.5.3 release on 2026-11-30. `ac.gd-dev` went from
`online` to `offline` at 17:38 and returned to `online` at 17:46:55 without any operator action.

## Symptom

The fleet read `online(3) | offline(1)` with `ac.gd-dev` last observed at 17:30:12. The Server logged:

```text
2026-11-30T09:30:12.975Z WARN expireStaleEndpointPeers liveness.go:53
expired silent endpoint connection endpoint_id=ac.gd-dev connection_generation=2
last_seen_at_ms=1796030981630
```

The Endpoint process was alive the whole time and never restarted: pid 2374649, the same pid started
at 16:58:42. The Server container also never restarted (`StartedAt=2026-11-30T08:53:37Z`,
`RestartCount=0`).

## What the evidence shows

| Fact | Evidence |
|---|---|
| The Endpoint logged nothing between 17:30 and 17:46:54 | exactly one reconnect line in that window, at 17:46:54 |
| The channel write was blocked, not deadlocked | one ESTABLISHED socket to `172.19.1.1:53943` with 121727 bytes queued in send-q; all 14 threads in `futex_wait_queue` with one in `ep_poll`; no child processes |
| The kernel eventually reported the path unreachable | `write tcp 192.168.2.3:53786->172.19.1.1:53943: write: no route to host` |
| The Endpoint reconnected immediately after the write failed | `endpoint channel connected address=wss://172.19.1.1:53943 generation=3` at 17:46:55.838 |
| The Server accepted the new link | `endpoint online endpoint_id=ac.gd-dev generation=3` at 09:46:55.846Z |
| The path is healthy now | `ping 172.19.1.1` 0% loss, 20-26 ms |
| No error after recovery | 0 ERROR lines in the gd-dev endpoint log from 17:47 onward |

The four ERROR lines at `17:46:54.72` are the teardown of the dead link, all within the same
millisecond, immediately before the successful reconnect. They describe the failure that was already
ending.

## Root cause

A channel write to an unreachable peer blocks until the kernel gives up on the path. During that
block the Endpoint emits no heartbeat and no log line, so the Server's 30-second liveness window
expires the peer while the Endpoint is still inside a single write call.

The Endpoint therefore cannot distinguish "the peer is gone" from "the path is temporarily
unreachable", and it cannot report either, because reporting requires the same blocked write. The
Server's expiry is correct given the silence it observed; the silence itself is the defect.

## Why this matters

The operator sees an Endpoint that went offline for 16 minutes and recovered by itself. Nothing in the
fleet view or the Endpoint log explains the gap, because the only evidence is a send-q depth and a
kernel error that arrives at the end of the block. A longer block, or a path that never returns an
error, would hold the Endpoint offline indefinitely while its process stays healthy.

## Scope

Pre-existing. `internal/channel` and `internal/endpoint` are byte-identical to `81c40271`, so this
behaviour is unchanged by the 1.5.3 release. The trigger was a transient network path failure to the
Server bridge address, not a code change in this run.

## Suggested direction

Bound the channel write with a deadline so a blocked write fails and the reconnect path runs, instead
of waiting for the kernel's own timeout. The reconnect logic already works correctly once the write
returns an error, so the missing piece is a bound on the write itself rather than new recovery logic.

A second, independent improvement is to make the gap observable: a write that exceeds a threshold
should be logged when it finally returns, with its duration, so the next occurrence is explainable
from the log alone rather than from a send-q inspection.

## Verification

Reproduce by making the Server bridge address unreachable while the Endpoint is connected, then
confirm the Endpoint reconnects within the write deadline instead of waiting for the kernel. Prove the
bound has teeth by removing it and observing the original multi-minute silence.

## Resolution

Both halves of the suggested direction are implemented.

`EndpointClient.boundedWrite` (`internal/channel/endpoint.go`) wraps every channel
write in a child context bounded by `WriteTimeout`, and both `SendFrame` and
`SendHeartbeat` go through it. The bound defaults to 10 seconds, which is strictly
shorter than the 30-second unhealthy window, so a blocked write fails and the
existing reconnect path runs before the Server can expire the peer. The child
context is safe because the websocket library clears its own write deadline when a
write completes, so cancelling it after a successful write cannot close the
connection.

`SlowWriteThreshold` and `OnSlowWrite` report a write that succeeded but took
longer than the threshold. The Endpoint logs `endpoint channel write was slow` with
the frame type and the measured duration, so the next occurrence is explainable
from the log alone instead of from a send-queue inspection.

Configuration is `AGENT_CLUSTER_ENDPOINT_CHANNEL_WRITE_TIMEOUT` /
`--channel-write-timeout` and `AGENT_CLUSTER_ENDPOINT_CHANNEL_SLOW_WRITE_THRESHOLD` /
`--channel-slow-write-threshold`. Validation rejects a non-positive write bound and
a bound at or above the unhealthy window, because either value would leave the
defect in place.

Verification: `internal/channel/write_timeout_test.go` drives a Server that keeps
its socket open and stops reading, which is the shape that produces no error
without a bound. Removing the bound makes the test hang until the Go test timeout,
which is the original defect reproduced. Disabling the slow-write callback fails
the report test with `reports = 0, want 1`, and removing the threshold comparison
fails the silence test with `reports = 1, want 0`. `internal/config/config_test.go`
pins the defaults, the flag-over-environment precedence, and every rejected value.

Scope: this fixes the Endpoint side only. The Server's own writes
(`internal/channel/server.go` heartbeat acknowledgement and command dispatch, and
the `detail.go` / `history.go` / `launch.go` query replies) still have no bound and
carry the same defect in the opposite direction. That is recorded as a separate
follow-up rather than silently included here.
