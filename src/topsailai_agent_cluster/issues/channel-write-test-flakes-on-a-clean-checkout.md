---
maintainer: AI
author: DawsonLin
workspace: .
ProjectFolder: .
ProjectRootFolder: ../..
ProjectCode: AGENT_CLUSTER
programming_language: go
status: open
severity: low
---

# A channel write test fails intermittently on a clean checkout

## Symptom

`make test-unit-common` fails intermittently with

```text
--- FAIL: TestServerWriteKeepsHealthyPeerAfterCallerCancellation (0.03s)
    server_write_test.go:355: write after a cancelled request failed:
    failed to write JSON message: failed to marshal JSON: failed to write msg:
    use of closed network connection, so the shared channel did not survive
```

## Measured rate

The test was run repeatedly on two independent trees, and it fails on both:

| Tree | Changes present | Runs | Failures |
|---|---|---|---|
| Clean detached worktree at `staging` (`8cb223f`) | none | 20 | 2 |
| Clean detached worktree at `staging` (`8cb223f`) | none | 40 | 4 |
| Primary worktree, `main` | the follow-pool change | 40 | 8 |

The clean tree reproduces it, so the defect predates the follow-pool change and is not caused by it.
The follow-pool patch touches no file under `internal/channel`; `grep -c 'internal/channel'` over the
patch returns zero.

## Suspected mechanism

`server_write_test.go:344-357` writes a 1 MiB `FrameInventory` payload and then immediately writes a
`FrameHeartbeatAck` on the same connection. The reader goroutine started at `:326` drains frames until
the peer closes. A 1 MiB frame is large enough that the second write can land while the transport is
still draining the first, and the failure text is `use of closed network connection`, which means the
connection was already closed when the second write was attempted.

The test asserts a real and important property: a caller's cancellation must not close the shared
channel. That property is not in question here. What is unproven is whether the second write is
racing the reader goroutine's own teardown, or whether the 1 MiB payload is exceeding a transport
buffer and causing the library to close the connection.

## Why it was not fixed in this change

The follow-pool change is unrelated to the channel write path, and repairing this test would require
deciding which of the two mechanisms above is real. That decision needs its own investigation and its
own deliberate break, so it is recorded rather than guessed at.

## Consequence for verification

A `make test-unit-common` run that fails only on this test is not evidence of a regression in an
unrelated change. Confirm by running the same test on a clean checkout of the base commit before
attributing the failure to the change under review.

## Next

1. Determine whether the second write races the reader goroutine's teardown or exceeds a transport
   buffer, by instrumenting the write path rather than by re-running the test.
2. Make the assertion wait for the property it checks, or reduce the payload so the two writes cannot
   overlap, whichever the investigation supports.
3. Prove the repair by widening the window deliberately and confirming the test then fails
   deterministically.
