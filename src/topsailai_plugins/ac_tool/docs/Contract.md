---
maintainer: AI
workspace: src/topsailai_plugins/ac_tool
ProjectFolder: src/topsailai_plugins/ac_tool
ProjectRootFolder: .
ProjectCode: AC_TOOL
programming_language: python
---

# ac_tool engineering contract

## Boundary map

ac_tool is a process-local plugin boundary around the external `agent-cluster-cli`. The CLI and Agent Cluster remain authoritative for command execution and agent state. ac_tool owns only argument-safe invocation, sanitized command results, and its in-memory lifecycle record cache.

## Ownership and invariants

- Agent Cluster owns agent execution, provider session identity, Cluster resource identity, stop delivery, and durable command receipts.
- ac_tool owns lifecycle records created by successful starts issued through its own `execute_ac_command` tool.
- `list_agent_records` reads only the process-local store and does not claim to be Cluster inventory.
- A lifecycle record requires at least one usable identity: provider session ID or Cluster resource ID.
- ac_tool does not alter caller argv, command confirmation, or the caller-selected output format to perform lifecycle bookkeeping.
- A record is removed only when a receipt or fresh provider inventory confirms that the tracked agent exited.

## Failure behavior

Lifecycle bookkeeping is best-effort. Failure to parse or retrieve tracking evidence is logged and leaves the command result unchanged. Uncertain stop evidence retains the record rather than claiming cleanup.

## Compatibility

The public tool names, parameters, and return shapes remain unchanged. Lifecycle tracking applies equally to human-readable and JSON command output.

## Forbidden crossings

- ac_tool must not write directly to Agent Cluster storage.
- ac_tool must not treat its in-memory records as authoritative Cluster state.
- ac_tool must not remove a record merely because a stop request was submitted.
