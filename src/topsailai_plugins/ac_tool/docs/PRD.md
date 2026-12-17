---
maintainer: AI
workspace: src/topsailai_plugins/ac_tool
ProjectFolder: src/topsailai_plugins/ac_tool
ProjectRootFolder: .
ProjectCode: AC_TOOL
programming_language: python
---

# ac_tool product requirements

## Original request

Agents started through `execute_ac_command` must be tracked by `list_agent_records`, and a later `stop` through the same tool must process and clean up their records after exit is confirmed.

## Approved requirement

When `execute_ac_command` successfully starts an agent, ac_tool records the launched agent in process-local memory regardless of whether the caller requested human-readable or JSON CLI output. The record includes every identity and launch fact available from the command and receipt: provider session ID, Cluster resource ID, task, Endpoint, project folder, and command ID.

When a later `stop` executed through the same tool confirms that the agent exited, ac_tool removes the matching record by either provider session ID or Cluster resource ID. A submitted signal or another uncertain stop result does not authorize removal. The records are a local lifecycle aid rather than authoritative Cluster state and do not survive a plugin-host process restart.

## Goals

- Track every successfully started agent that exposes a provider session ID or Cluster resource ID.
- Expose the tracked lifecycle facts through `list_agent_records`.
- Remove the matching record only after exit is confirmed.
- Preserve the caller's argv, selected CLI output format, confirmation behavior, and tool return shape.

## Non-goals

- Persisting records across plugin-host process restarts.
- Treating the local records as authoritative Cluster inventory.
- Cleaning records for agents stopped outside `execute_ac_command`.

## Roles and user stories

- As a manager agent, I want starts issued through ac_tool recorded so that I can see which agents I launched.
- As a manager agent, I want confirmed stops to remove their records so that the local list does not retain agents known to have exited.

## Volume index

| Volume ID | Scope | Status | Owning module |
|---|---|---|---|
| `PRD-M01` | Process-local lifecycle records for agents started through ac_tool | active | `plugin_ac_tool` |

## Priority

`PRD-M01` is required because missing start records make `list_agent_records` report false emptiness and prevent stop from completing the intended local lifecycle cleanup.

## Global acceptance criteria

- A successful ordinary `start` call creates one record without requiring the caller to add `--json`.
- `list_agent_records` returns that record with the available launch fields.
- A stop receipt with confirmed exit removes the same record when either identity matches.
- A stop receipt without confirmed exit leaves the record intact.
- Record management does not change caller argv, CLI output format, command confirmation, or the tool return shape.

## Assumptions and constraints

- The Agent Cluster command journal can return the structured receipt for a command ID shown in ordinary output.
- Record management is best-effort and must not convert a successful Cluster command into a tool failure.
- Contract impact: none. No public tool parameter or return field changes.
