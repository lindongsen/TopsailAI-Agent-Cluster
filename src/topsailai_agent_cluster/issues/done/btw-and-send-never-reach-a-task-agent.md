---
maintainer: AI
author: DawsonLin
workspace: /TopsailAI/src/topsailai_agent_cluster
ProjectFolder: /TopsailAI/src/topsailai_agent_cluster
ProjectRootFolder: /TopsailAI
ProjectCode: topsailai_agent_cluster
programming_language: go
status: resolved
created: 2026-11-30
---

# `btw` and `send` never reach a task agent

## Trigger

Reported by the human on 2026-11-30: "对 member agent(task) 写 btw 的时候，它收不到。"

## Root cause

A session identifier names a session, not an agent. One session may run a manager
and several task agents at once, and the provider derives the delivery file from
the PID it resolves:

- `runtime send` writes `{session}.{pid}.session.pipe`
  (`cli/cli_topsailai/log_files.py:712-716`, `_build_pipe_path`).
- `runtime btw` writes `{session}.{pid}.session.agent2llm_inject_messages.jsonl`
  (`cli/cli_topsailai/runtime_operations.py:133-144`, `_endpoint`).

The receiving side reads the file named after **its own** PID:
`get_default_inject_message_file_path` (`workspace/agent/runtime_message_sources/file.py:37-40`)
uses `os.getpid()`.

The Cluster argv passed only `-s`, so the provider resolved the manager row and
wrote to the manager's file. The task agent reads
`{session}.{its own pid}.session.agent2llm_inject_messages.jsonl` and never saw the
message. The receipt still reported success, because the write itself succeeded —
it just landed in the wrong agent's file.

## Detection gap

`runtimeLogArgs` (`providers/topsailai/src/output.go:55-68`) already carried `-p`
and `--is-task`, so the read path addressed the exact row. The delivery path was
written separately and never compared against it, so the two surfaces disagreed
about what "address this agent" means. No test asserted the delivery argv for a
task row, and the manager case passed because a session-only selector does reach
the manager.

## Resolution

`providers/topsailai/src/mutation_argv.go` gained `runtimeDeliveryArgs`, which
mirrors `runtimeLogArgs`: it emits `-s <session> -p <pid>` and appends `--is-task`
when the resolved row reports `is_task:true`. `message.send` and `context.inject`
now build their argv through it, and a row that reports no PID is refused before
any argv exists, because falling back to a session-only selector would silently
address the manager.

`agent.stop` was aligned in the same unit: it now emits `workspace kill <session>
-p <pid>` instead of `-g <generation>`. The provider's `-g` compares
`item.generation == expected_generation`, and a generation is the process start
time in clock ticks, so two processes started inside the same tick share it and
`-g` refuses the whole group with `multiple_live_instances`. A PID names exactly
one process. The Cluster's own generation check still runs before any argv exists,
so the two selectors answer different questions.

## Evidence

- `make test-provider-topsailai` passes.
- `TestRuntimeDeliveryAddressesTheTaskAgentRow` asserts the task argv for `send`,
  `btw` and `stop`, and the manager argv for `send` in the same table, so a fix
  that appended `--is-task` unconditionally would fail.
- Breaking `if target.IsTask` made the two task cases fail; restoring it made them
  pass.
- `TestRuntimeDeliveryRefusesARowWithoutAPID` fails when the PID guard is removed
  (`operation "message.send" accepted a row without a PID`) and passes when it is
  restored.
- Live probes: `runtime send -s s-fake -p 999999 --is-task -m=hello --json` and
  `runtime btw -s s-fake -p 999999 --is-task -m=hello --json` both return
  `target_not_found` exit 3, proving the flags are accepted rather than rejected.
  `workspace kill s-fake -g 7 -p 999999` prints the mutually exclusive usage line,
  proving `-p` is a real selector.
- `make test-provider-schema`, `make test-conformance`, `make test-packaging`,
  `make test-unit-endpoint` and `make test-unit-cli` all pass.

## Known limitation

The defect is proven by source reading and CLI probes, not by an observed dropped
message: the live inventory on this host currently reports no task rows, so the
failure could not be reproduced end to end.
