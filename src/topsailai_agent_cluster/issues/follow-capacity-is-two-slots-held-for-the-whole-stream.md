---
maintainer: AI
author: DawsonLin
workspace: .
ProjectFolder: .
ProjectRootFolder: ../..
ProjectCode: AGENT_CLUSTER
programming_language: go
status: open
severity: medium
---

# A follow pool of two slots, each held for the whole stream, refuses the third tail

## Symptom

`logf` and the automatic tail after `send` / `start` / `cd` frequently end immediately with

```text
log.follow> follow ended: adapter_busy
```

The operator reads a capacity refusal as a broken stream, and retrying usually fails again for as
long as the competing tails live.

## Measured evidence

Endpoint log on the affected node, six refusals inside seven minutes, all with the same error text:

```text
error_code=adapter_busy
error="adapter capacity unavailable: provider adapter capacity exhausted: follow after 5s"
```

Times: `13:22:48`, `13:22:58`, `13:25:30`, `13:25:56`, `13:26:46`, `13:28:25`.

At `13:30` two live Provider follow children existed, both children of the Endpoint process
`3041081`, both addressing the same session `wa-467d19de654d`:

```text
29589  ppid 3041081  13:18:31  agent-cluster-provider-topsailai
29595  ppid 29589    uv run cli/topsailai_cli.py runtime logs -s wa-467d19de654d -p 3567214 -n 300 --follow
90312  ppid 3041081  13:29:47  agent-cluster-provider-topsailai
90318  ppid 90312    uv run cli/topsailai_cli.py runtime logs -s wa-467d19de654d -p 3567214 -n 300 --follow
```

Two live follows is exactly the pool size, so every further follow was refused.

## Cause

Three facts multiply into the symptom.

1. **The effective follow pool is two, not eight.** The Endpoint admits
   `maxConcurrentFollows = 8` (`internal/endpoint/service.go:108`), but the adapter narrows it:
   `genericCLIConcurrency = {Total: 9, Discovery: 2, Mutation: 1, Follow: 2}`
   (`src/main/agent-cluster-endpoint/adapter_factory.go:70`), and the Provider advertises
   `Follow: 4` (`providers/topsailai/src/descriptor.go:53`). `effectiveConcurrency` takes the
   minimum, so the real bound is `min(2, 2, 4) = 2`. The Endpoint's own 8 is unreachable and
   therefore misleading to anyone reading the Endpoint limit alone.

2. **A follow slot is held for the whole stream, not for admission.** `FollowOutput` takes the slot
   and `defer release()`s it around `runner.invokeStream`
   (`internal/adapter/genericcli/adapter.go:422`), so the slot lives as long as the tail. The tail is
   bounded by `AGENT_CLUSTER_ENDPOINT_FOLLOW_TIMEOUT`, default 30 minutes
   (`internal/config/config.go:223`). One forgotten tail therefore removes half the pool for up to
   half an hour.

3. **The REPL arms a tail automatically, so tails accumulate without the operator asking.** A follow
   intent is armed after `send` (`internal/tui/interactive_ops.go:725`), after `start`
   (`:1048`) and on navigation (`internal/tui/navigation.go:123`). Two REPL windows on one session,
   or one window whose previous tail has not yet been cancelled, reach two concurrent tails with no
   deliberate `logf` at all.

Admission is deliberately non-blocking and bounded by `followAdmissionBudget = 5 * time.Second`
(`internal/adapter/genericcli/adapter.go:139`). The budget is short on purpose, because a busy follow
slot is usually busy for minutes rather than milliseconds, so waiting longer would only delay the
refusal. The refusal is therefore correct behaviour for a full pool; the defect is that the pool is
two and that tails are armed automatically.

## Why the refusal is not a Provider fault

`adapter_busy` is raised before any Provider process starts, so it proves nothing about the Provider.
`internal/endpoint/follow.go` maps `adapter.ErrBusy` to `protocol.AdapterBusy` and deliberately
places that case before the `default` branch, because the default is what previously misreported a
capacity refusal as `provider_error`. The code is retryable by contract
(`internal/protocol/capabilities.go:193`).

## Cancel propagation is present and working

Both deployed binaries carry the cancel path: the Endpoint dispatches `FrameOutputFollowCancel`
(`internal/endpoint/service.go:703`) into `cancelFollow` (`internal/endpoint/follow.go:337`), and the
Server sends it when the caller's context is cancelled (`internal/channel/server.go:1028`). A keypress
that stops a tail therefore does release the slot. The two measured children were both live children
of the Endpoint, so they were not leaked orphans; they were two genuinely open streams.

## Impact

- An operator who watches one session in two windows, or who sends twice before the first tail is
  cancelled, loses the second tail with a message that reads like a fault.
- The failure is silent in the direction that matters: the stream ends with a terminal frame, so the
  client reports it as a completed stream rather than as a refusal to start.
- The Endpoint advertises 8 concurrent follows while serving 2, so any capacity reasoning based on
  the Endpoint constant is wrong by a factor of four.

## Candidate remedies, not yet decided

- Make the adapter follow bound match the Endpoint bound, or make the Endpoint bound the single
  stated number and derive the adapter bound from it, so one fact has one source.
- Report the effective bound in the refusal message, so the operator learns the real limit instead of
  a bare code.
- Decide whether an automatic tail should be armed when the pool is already full, or whether it
  should degrade to one bounded snapshot with a diagnostic, which is the behaviour the REPL already
  uses when the reader cannot observe a keypress.
- Consider whether two tails for the same session should share one Provider child instead of
  consuming two slots.

## Verification of the diagnosis

The error text `follow after 5s` names both the class and the budget, and it can only be produced by
`acquireWithinBudget`'s budget-expiry branch (`internal/adapter/genericcli/scheduler.go:157`). The
live process listing shows two Provider follow children under the Endpoint, which is the pool size.
The two facts together account for every refusal in the log window.
