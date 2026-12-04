---
maintainer: AI
author: DawsonLin
status: resolved
created: 2026-11-30
---

# The model catalog instruction omits `--is-task`, so a member agent is unreachable

## Symptom

In interactive CLI session scope, `model` on a session whose selected row is a member (task) agent
fails with an opaque server error:

```text
session[topsail/wa-2a7e50633380]> model
error: server request failed (502): provider_error: provider model catalog read failed
```

The same command works for a manager row. The message names no cause, because the Server maps every
unrecognised provider code to one catch-all.

## Root cause

Two independent defects combine, and the first one alone is enough to fail.

### 1. `onlineModels` builds an argv without `--is-task`

`query.go:357-382` calls `modelInstructionKwargsWithPID` (`model_current.go:101-114`), which emits:

```text
runtime control call_instruction -s <session> [-p <pid>] -a <json> --json
```

`providerSessionTarget.IsTask` is decoded from the opaque `provider_target` slot
(`read.go:115-130`) and carried all the way to `onlineModels`, then dropped. Every other runtime
surface appends the flag: `runtimeLogArgs` (`output.go:60-61`) and `runtimeDeliveryArgs`
(`mutation_argv.go:141-142`). `modelInstructionArgs` (`model_current.go:138-152`), used by
`modelSelectArgs` (`mutation_argv.go:175-188`), has the same omission, so `agent.model.select` is
affected too.

The provider's own resolver defaults to the session stdout kind
(`cli/cli_topsailai/runtime_target.py:169-216`, `is_task: bool = False`), and
`_STDOUT_SUFFIXES` (`runtime_target.py:132`) maps `.session.stdout` to `False` and `.task.stdout` to
`True`. A member agent writes `{session}.{pid}.{task_id}.task.stdout`, so without the flag the
provider enumerates only `.session.stdout` files and the row is invisible.

`runtime control` does accept the flag: it is registered at `cli/cli_topsailai/runtime_cli.py:111`
and consumed at `:279`.

### 2. The online branch is chosen on `PID > 0` without a liveness check

`query.go:351-354` routes to `onlineModels` whenever the slot is exact and `PID > 0`. A row whose
process has exited still carries a positive PID from the last committed inventory, so a dead row is
sent to a live-process instruction instead of the offline fallback. `offlineModels`
(`query.go:384-398`) would have succeeded, because it reads `models list --json` and
`session info`.

## Evidence

Session `wa-2a7e50633380` on host `topsail` owns two rows: manager `977656` (`is_task=false`) and
member `1712357` (`is_task=true`). Both processes are dead (`kill -0` fails for each).

| Call | Result |
|---|---|
| manager row, no `--is-task` | `error_code: stale_target` |
| member row, **no** `--is-task` (today's argv) | `error_code: target_not_found` |
| member row, **with** `--is-task` | `error_code: stale_target` |
| `models list --json` (offline path) | succeeds, full registry |
| `session info wa-2a7e50633380 --json` | succeeds |

The member row changes from `target_not_found` to `stale_target` when the flag is added, which proves
the flag is what makes the row visible at all. `stale_target` then proves the process is gone, which
is the second defect.

## Fix

1. Thread `IsTask` into `modelInstructionKwargsWithPID` and `modelInstructionArgs`, appending
   `--is-task` when the target is a task row, mirroring `runtimeDeliveryArgs`. Cover both
   `onlineModels` and `modelSelectArgs`.
2. Do not route to `onlineModels` on `PID > 0` alone. Fall back to `offlineModels` when the online
   instruction reports `target_not_found` or `stale_target`, so a dead row still answers.
3. Add a test asserting the exact argv contains `--is-task` for a task target, and prove it fails
   when the flag is removed. A test that only asserts the session-only form cannot see this defect.

## Related

The Server's catch-all at `internal/server/model.go:103-104` collapses `target_not_found`,
`stale_target` and genuine provider faults into one `502 provider_error` message. That is a separate
reporting defect in the Cluster project, and it is why the operator could not see the real cause.

## Resolution

Fixed in `d70e4917`.

1. `modelInstructionSelector` (`model_current.go`) now builds the shared selector prefix once and
   appends `--is-task` for a task row. `modelInstructionKwargsWithPID` and `modelInstructionArgs` both
   use it, so `onlineModels` and `modelSelectArgs` carry the flag and the two forms cannot drift.
2. `models()` (`query.go`) attempts the online read and falls back to `offlineModels` only when the
   provider reports `target_not_found` or `stale_target`. `instructionFailure` classifies those codes
   from the provider's own envelope, which the provider prints even when it exits non-zero, and every
   other failure keeps the provider's reason instead of being masked.
3. `model_member_agent_test.go` asserts the exact argv for a member row and for a manager row, and
   proves the dead-row fallback. Removing the flag fails three tests naming the missing `--is-task`;
   removing the fallback fails the fallback test with `provider target process has exited`.

Verified end to end with the built binary: the live manager row returns 9 profiles with exactly one
`current_state: yes`. The member row that produced the original report lives on another host, so it
could not be re-probed locally; the member case is covered by the exact-argv test instead.

The Server catch-all at `internal/server/model.go:103-104` was left unchanged. The provider now
answers a dead row from the offline catalog, so those codes no longer reach the Server, and adding a
mapping for them would create an unreachable branch.
