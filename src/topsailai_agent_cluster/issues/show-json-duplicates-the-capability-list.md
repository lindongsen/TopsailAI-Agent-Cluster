---
maintainer: AI
author: DawsonLin
workspace: /TopsailAI/src/topsailai_agent_cluster
ProjectFolder: /TopsailAI/src/topsailai_agent_cluster
ProjectRootFolder: /TopsailAI
ProjectCode: topsailai_agent_cluster
programming_language: go
---

# `show --json` carries the capability list twice

## Trigger

Found in a 29-command read-only sweep of the standalone CLI, reported by the human on 2026-12-10,
wording normalized, meaning preserved:

> 之前 ac tool 的缺陷，你要派agent去做，项目是 topsailai_agent_cluster。让它分析合理性

## Symptom

`agent-cluster-cli show ac.topsail --json` writes 101,338 bytes. The top-level `capabilities` object
and `inventory.adapters[0].capabilities` are byte-identical, so one capability list travels twice in
one document. The same document also carries 20 command receipts, each spelling every field twice
(`Status`/`status`, `ProviderResponse`/`provider_response`).

## Cause

`internal/tui/model.go:110-118` defines `Detail` with both an embedded `Inventory` and a separate
`Capabilities` field. `internal/tui/commands.go:187` fills `Capabilities` from a second Server read
(`internal/server/http.go:602`), while the inventory already carries the same list per adapter.

The dual field spelling is deliberate legacy compatibility
(`internal/storage/server/commands.go:46-74`, locked by `internal/storage/server/db_test.go:244`) and
is not part of this issue.

## Why it is not fixed here

Removing either copy changes a documented `--json` shape, which is a design decision for the human.
The options are recorded in the task verdict document: drop the top-level copy, keep both and
document precedence, or make the top-level field a reference instead of a copy.

## Acceptance criteria

- One capability list per document, or a documented precedence rule when both are present.
- A consumer written against the current shape either keeps working or is told which field changed.
- The `command_history` cap of 20 is either documented or made configurable.
