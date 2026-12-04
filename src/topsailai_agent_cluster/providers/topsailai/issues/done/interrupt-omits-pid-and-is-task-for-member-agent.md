---
maintainer: AI
author: DawsonLin
status: resolved
created: 2026-11-30
---

# `execution.interrupt` omits the PID and the stdout kind, so it reaches the manager

## Symptom

An interrupt aimed at a member agent (a row with `is_task=true`) does not reach that agent. The
provider resolves the session's manager row instead, so the interrupt is delivered to the wrong
process and the receipt still reports success. The operator sees an accepted interrupt and no effect
on the member agent.

## Root cause

`interruptArgs` (`providers/topsailai/src/mutation_argv.go:237`) built its argv from the session
identifier alone:

```text
runtime control <action> -s <session_id> -a <json> --json
```

Both the PID and `--is-task` were absent. The provider's `resolve_runtime_target`
(`cli/cli_topsailai/runtime_target.py:169-216`) defaults `is_task` to `False` and filters candidate
rows by stdout kind through `_STDOUT_SUFFIXES = {".session.stdout": False, ".task.stdout": True}`
(`:132`). With no PID and no kind, the only row that can match is the manager row, so the interrupt
was addressed to the manager by construction.

This is strictly worse than the earlier model-catalog defect, which omitted only `--is-task`: there
the provider at least failed with `target_not_found`. Here the wrong target exists, so the operation
succeeds against the wrong process and no error is raised anywhere.

## Why the sweep found only this site

Every other row-addressed builder already carried the complete selector, because they share
`runtimeDeliveryArgs` (`mutation_argv.go:140-142`) or `runtimeLogArgs` (`output.go:54-68`).
`interruptArgs` was the one builder that spelled its own argv, and it spelled it incompletely.

| Surface | Builder | PID | `--is-task` | Verdict |
|---|---|---|---|---|
| `execution.interrupt` | `interruptArgs` | missing | missing | defect, fixed here |
| `message.send`, `context.inject` | `runtimeDeliveryArgs` | present | present | correct |
| `agent.stop` | `mutation_argv.go:97` | present | n/a | correct |
| `workspace.clean` | `mutation_argv.go:111` | present | n/a | correct |
| `output.snapshot`, `output.follow` | `runtimeLogArgs` | present | present | correct |
| `agent.model.select` | `modelInstructionArgs` | present | present | correct after `d70e4917` |
| `model.catalog` online | `modelInstructionKwargsWithPID` | present | present | correct after `d70e4917` |
| `session.detail` exact | `detailFromRuntimeInfo` | present | n/a | correct |
| `session.metrics*` | `workspace list --include-runtime` | n/a | n/a | correct |
| `agent.drive.start`, `.stop`, `agent.resume` | `mutation_argv.go:102-106` | intentionally none | none | correct by design |
| `ctl.<action>` | `mutation_control.go` template | no placeholder | no placeholder | limitation, see below |

## Fix

`interruptArgs` now takes the resolved target instead of a bare session identifier, and a new
`runtimeControlArgs` helper builds the argv the same way `runtimeDeliveryArgs` already does:

```text
runtime control <action> -s <session_id> -p <pid> [--is-task] -a <json> --json
```

A target with a non-positive PID is refused with `requires an exact PID` before any argv exists,
because a session-only selector would silently address the manager. That refusal is the same
fail-closed rule `agent.stop` and `workspace.clean` already apply.

## Evidence

- Removing `--is-task` failed the member-agent test with
  `unexpected CLI call: [runtime control hard_interrupt -s s-1 -p 77 -a {} --json]`.
- Removing the PID guard failed with
  `action soft_interrupt with no PID was accepted, want a rejection`.
- Both breaks were restored and confirmed byte-identical with `diff -q`.
- The built binary driven against a recording stub produced, without touching a live agent:
  - member row: `runtime control hard_interrupt -s s-1 -p 77 --is-task -a {} --json`
  - manager row: `runtime control soft_interrupt -s s-1 -p 42 -a {"message":"wrap up"} --json`
- `gofmt` clean, `go vet` clean, provider `make check` green, `make test-unit-endpoint` green.

## Limitation not fixed here

`ctl.<action>` cannot address a member agent at all. Its operator-configured template supports only
`{session}` and `{payload}` (`mutation_control.go:27-28`, validated at `:228-242`), so there is no
placeholder for a PID or a stdout kind. Fixing it means either extending the catalog contract with
new placeholders or documenting that `ctl.` is manager-scoped. That is a contract decision rather
than a mechanical fix, so it is recorded instead of changed.

## Related

Found while fixing `model-catalog-omits-is-task-for-member-agent.md`. Same class of defect, different
site: a selector is part of the address, and a builder that spells its own argv can omit part of it.
