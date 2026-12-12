---
maintainer: AI
author: DawsonLin
workspace: /TopsailAI/src/topsailai_agent_cluster
ProjectFolder: /TopsailAI/src/topsailai_agent_cluster
ProjectRootFolder: /TopsailAI
ProjectCode: topsailai_agent_cluster
programming_language: go
---

# `logs -n 0` silently means 20 while the help documents 100

## Trigger

Found in a 29-command read-only sweep of the standalone CLI, reported by the human on 2026-12-10,
wording normalized, meaning preserved:

> 之前 ac tool 的缺陷，你要派agent去做，项目是 topsailai_agent_cluster。让它分析合理性

## Symptom

`agent-cluster-cli logs <endpoint> <session> -n 0 --json` exits 0 and returns 19 lines, exactly what
`-n 20` returns and fewer than `-n 100` returns 99 lines. The help text states the bound "defaults to
100" (`internal/tui/help.go:412`), so the operator who states `0` receives neither 0 lines nor the
documented default.

## Cause

Three layers interpret `0` differently:

- `--lines` defaults to `100` while `-n` defaults to `0`
  (`src/main/agent-cluster-cli/main.go:114,122`), so `-n 0` is indistinguishable from "not supplied"
  and `reconcileLines` (`:797`) returns `0`.
- The provider rewrites `0` to a magic `20` (`providers/topsailai/src/output.go:26-28`, and the same
  in `follow.go:95`).
- The Server maps `<= 0` to "provider default" (`internal/server/http.go:650-661`).

The CLI's own comment claims "every consumer reads a non-positive value as no bound"
(`src/main/agent-cluster-cli/main.go:741-747`), which none of the three layers actually does.

## Why it is not fixed here

Choosing what `0` means changes a documented flag contract, which is a design decision for the
human. The options are recorded in the task verdict document: reject `0` as ambiguous, document it
as the provider's own window, or make it mean the documented default of `100`.

## Acceptance criteria

- One documented meaning for `-n 0`, and every layer implements that same meaning.
- The CLI comment about non-positive values matches what the provider and Server actually do.
- A test asserts the chosen meaning, so the three layers cannot drift apart again.
