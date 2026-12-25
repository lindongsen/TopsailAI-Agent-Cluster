---
maintainer: AI
author: DawsonLin
status: done
resolved: 2026-12-25
created: 2026-12-22
---

# CLI sticky selection now disagrees with a failback Endpoint fleet

## Symptom

`docs/agent-cluster-cli-server-failover-prd.md` F-004 keeps the CLI on the Server that last
answered, and the design note under "Why the CLI cannot copy the Endpoint's approach unchanged"
states the reason: an Endpoint only reconnects when its link fails, so after a primary recovers
the whole fleet stays on the secondary, and a CLI that probed from the head of the list would
return to the primary and report an empty fleet.

`PRD-M06` (Endpoint auto-failback, default on) removes that premise. The Endpoint now returns to
the first configured address once that Server answers again. A CLI whose sticky file still names
the secondary probes the secondary first, finds it healthy, selects it, and reads an empty
inventory while the fleet is on the primary — the failure F-004 was written to prevent, now
caused by F-004 itself.

## Reachability

Any operator whose CLI sticky file names the secondary after the primary recovered and the
Endpoint fleet returned to it. The sticky file is written on every successful group selection, so
the state is the normal case after a failover, not an edge case.

## Why it is not fixed here

The fix is a CLI-side decision, not an Endpoint one: either the CLI stops preferring the sticky
Server when the preferred Server is reachable, or the sticky preference is dropped once the
Endpoint fleet is observed on another Server. Both change a documented CLI requirement (F-004),
so the choice belongs to the human.

## Acceptance criteria

- The CLI's Server selection and the Endpoint fleet's Server agree after a primary recovery, or
  the disagreement is reported to the operator instead of reading as an empty fleet.
- The F-004 design note in `docs/agent-cluster-cli-server-failover-prd.md` no longer rests on the
  premise that the Endpoint fleet stays on the secondary.
- A test asserts the chosen behaviour for a sticky secondary while the primary is reachable.

## Resolution

The human chose the first option: the CLI probes the configured head first and keeps the
remembered Server as the first fallback. `preferStickyAfterHead` replaces `preferSticky`
(`src/main/agent-cluster-cli/server_sticky.go`), and `reportSelection` now emits the
retired-preference diagnostic only when the remembered name is absent from the configured
group. F-004 was renamed to "Head-first selection with remembered fallback" with AC-F004-01/02
rewritten and AC-F004-05 added; the design note no longer rests on the "fleet stays on the
secondary" premise. Tests: `TestSelectServerTargetPrefersRecoveredPrimary` and the control
`TestSelectServerTargetFallsBackWhenPrimaryIsDown`; the BDD scenario
"a restored first Server wins the startup probe while the second is remembered" passes.

## Status

Resolved in commit `1f7094c` on `staging`.
