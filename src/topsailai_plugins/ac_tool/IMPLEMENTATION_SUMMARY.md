# ac_tool Agent Record Management Implementation Summary

**Date**: 2026-12-17  
**Status**: Corrected

## Conclusion

The missing record was a defect, not intentional behavior. The existing lifecycle design says that starts issued through `execute_ac_command` create process-local records and confirmed stops remove them, but the command path only parsed stdout as a complete JSON receipt. A normal start returns a human-readable receipt unless the caller asks for `--json`, so successful ordinary starts were silently skipped.

## Root cause

- `execute_ac_command` attempted lifecycle bookkeeping only when stdout itself parsed as a JSON object.
- Ordinary rendered receipts exposed a command ID but were not followed back to the durable structured receipt.
- Start argument parsing looked for the nonexistent `--project-workspace` option instead of the CLI's `--folder` option.
- The store was keyed by one preferred identity, while a later stop could identify the same agent by the other identity.
- A graceful stop can return before `exit_confirmed` becomes true, so immediate receipt parsing alone cannot always prove that the agent has exited.

## Corrected behavior

- Both human-readable and JSON starts are tracked.
- For ordinary output, ac_tool extracts the command ID and reads `status --json` without changing the caller's argv or returned output format.
- Start records capture the provider session ID, Cluster resource ID when available, task, Endpoint, folder, and command ID.
- Record lookup and cleanup match either provider session ID or Cluster resource ID.
- A receipt with `exit_confirmed=true` clears the matching record immediately.
- When a graceful stop has not yet confirmed exit, ac_tool performs a bounded inventory refresh and clears the record only after fresh inventory proves there is no live generation for that provider session.
- If exit remains uncertain, the record is retained.

## Storage and query path

`list_agent_records` reads the module-level `AgentRecordStore` singleton from `plugin_ac_tool/agent_records.py`. The store is thread-safe and process-local; records do not survive a plugin-host restart and are not authoritative Cluster state.

## Files

- `docs/PRD.md` defines the approved lifecycle behavior and acceptance criteria.
- `plugin_ac_tool/ac_tool.py` executes CLI commands, reads structured receipts, and reconciles stop completion.
- `plugin_ac_tool/agent_lifecycle.py` parses lifecycle arguments and receipts and applies record updates.
- `plugin_ac_tool/agent_records.py` owns the process-local store and identity matching.
- `tests/unit/test_ac_tool_agent_records.py` covers ordinary start tracking, confirmed and uncertain stop behavior, and identity matching.

## Verification

The focused lifecycle suite passed with 36 tests. Live verification started a test session through `execute_ac_command`, observed `RECORD_COUNT_AFTER_START=1` through `list_agent_records`, stopped that agent through the same command tool, and observed `RECORD_COUNT_AFTER_STOP=0`.

The complete ac_tool suite reported `88 passed, 2 failed`. The two failures are unrelated existing version-policy checks: one expects product version `0.1.0` while the shared `VERSION` is `0.1.2`, and one expects the Makefile to force `semver-dev` although release packaging now permits the caller's scheme.

## Known limits

- Record management is best-effort and does not turn an otherwise successful Cluster command into a tool failure.
- Agents stopped outside `execute_ac_command` are not automatically removed from this process-local list.
- A start receipt with neither provider session ID nor Cluster resource ID cannot create a valid record and is logged instead.
