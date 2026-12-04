---
maintainer: AI
author: DawsonLin
status: resolved
created: 2026-11-30
---

# A control action omitted the process selector, so it reached the manager

## Symptom

`ctl.<action>` on a member agent row appeared to succeed while acting on the manager. The operator
selected a task agent, the receipt reported `provider_outcome: succeeded`, and the action had been
written to the manager's control socket instead.

## Root cause

`controlCatalog.args` (`providers/topsailai/src/mutation_control.go`) expanded the configured template
with `{session}` and `{payload}` only. The provider builds the control socket path as
`{session}.{pid}.session` (`cli/cli_topsailai/runtime_operations.py:133-144`), so a session-only argv
resolves whichever row the provider finds first, which is the manager. The manager exists, so the
provider answered successfully.

The catalog contract was the reason the selector was missing: a template could only name the session
and the payload, so no operator configuration could have supplied the PID even if the operator wanted
to.

## Why it was invisible

Every other row-addressed operation already carried the selector, because they share
`runtimeDeliveryArgs` and `runtimeLogArgs`. Only the control path built its own argv, and a wrong-target
success produces no error, no log line and no distinguishable receipt.

## Fix

The Provider appends the selector itself, so no template can omit it:

- `controlSelectorArgs` appends `-p <pid>` and, for a task agent row, `--is-task`.
- A row that reports no PID is refused with `invalid_request` before any argv exists, because a
  session-only fallback would silently control the manager.
- `validateControlCommand` refuses a template that names `-p`, `--pid` or `--is-task`, because the
  provider CLI rejects a repeated `-p` with a usage error.

Appending rather than substituting keeps the catalog contract unchanged: an operator template still
names only the action and the payload.

## Evidence

| Check | Result |
|---|---|
| Member row through the built binary with a recording stub | `runtime control hard_interrupt -s s-1 -a {} --json -p 77 --is-task` |
| Manager row through the same binary | `runtime control hard_interrupt -s s-1 -a {} --json -p 42` |
| Removing `controlSelectorArgs` | three tests fail, naming the argv without the selector |
| Removing the PID guard | the refusal test fails with `-p 0` in the argv |
| Removing the template guard | the rejection test fails on `-p` |

## Related

`issues/done/interrupt-omits-pid-and-is-task-for-member-agent.md` is the same defect class in a
hand-written argv builder. `issues/done/model-catalog-omits-is-task-for-member-agent.md` is the same
class in a read path.
