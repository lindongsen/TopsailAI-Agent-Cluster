---
maintainer: AI
author: DawsonLin
---

# A `ctl.stop` catalog entry would dry-run and still be reported as succeeded

## Symptom

The TopsailAI provider's `stop` control handler requires an explicit confirmation. A
request without it is a **dry run**: it returns `status: "ok"` with
`state: "dry_run"` and `confirmed: false`, and terminates nothing
(`src/topsailai/workspace/control_handlers/stop.py:56,106,122`).

The Cluster classifies a mutation by process exit status only. A zero exit becomes
`EffectCertainty = acknowledged` and `ProviderOutcome = "succeeded"`
(`providers/topsailai/src/mutation.go`, `runMutation`). A dry run therefore reaches the
operator as a successful stop while the process is still running.

## Reachability

Not reachable through the shipped configuration. `conf/control-actions.conf.example`
contains no `stop` entry, and `agent.stop` uses `runtime stop`
(`providers/topsailai/src/mutation_argv.go:109`), which the provider documents as
sending SIGTERM **without** confirmation once one exact process instance is verified
(`src/topsailai/cli/docs/usage/topsailai.md:940`).

The gap is latent because the catalog is operator-editable configuration. An operator
who adds a `stop` entry — a plausible edit, since `stop` is a registered control
handler — gets `ctl.stop` that silently does nothing and reports success. The Cluster
never sends `confirm`, because `controlPayload` forwards the operator payload verbatim
and defaults an empty payload to `{}`
(`providers/topsailai/src/mutation_control.go`, `controlPayload`).

## Why the other two actions are unaffected

`pause` and `soft_interrupt`/`hard_interrupt` have no confirmation step in the provider
(`src/topsailai/workspace/control_handlers/pause.py:114`,
`src/topsailai/workspace/control_handlers/interrupt.py:184,231`), so the Cluster's
existing argv is already correct for them.

## Prevention rule

When a provider action gains a handler-level confirmation, check whether the Cluster can
distinguish "the provider accepted the request" from "the provider applied it". An exit
status cannot express that difference, so a confirmation-gated action must either be
unreachable from the Cluster or carry its confirmation explicitly. Do not rely on the
shipped catalog staying unchanged: the catalog is configuration, and a new entry is not
a code review event.
