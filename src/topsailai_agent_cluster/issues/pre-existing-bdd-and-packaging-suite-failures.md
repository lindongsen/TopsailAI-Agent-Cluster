---
maintainer: AI
author: DawsonLin
workspace: /github/lindongsen/TopsailAI-Agent-Cluster/src/topsailai_agent_cluster
ProjectFolder: /github/lindongsen/TopsailAI-Agent-Cluster/src/topsailai_agent_cluster
ProjectRootFolder: /github/lindongsen/TopsailAI-Agent-Cluster
ProjectCode: AGENT_CLUSTER
programming_language: go
---

# The full suite fails at HEAD in `tests/bdd` and `tests/packaging`

## Trigger

Found on 2026-12-26 while verifying an unrelated change (the CLI wait-timeout
notice, commit `3f3f125`). `go test ./... -count=1` reported 22 packages ok and
two failing packages. Both failures were reproduced at HEAD `280d08e` in a
temporary worktree, so they pre-exist that change.

## Symptom

`tests/bdd` — 8 of 176 scenarios fail:

- 3 scenarios fail with `start process .../.tmp/test-build/agent-cluster-server:
  no such file or directory`. This is the already-recorded
  `harness-cleanup-test-deletes-the-shared-build-dir` issue.
- 2 cancellation scenarios fail: `cancel status=409 too_late_to_cancel` and
  `dispatch winner provider invocation count=0, want 1`.
- 2 `standalone btw` scenarios fail with `unexpected arguments "bdd provider
  response probe generation-1"`.
- 1 scenario fails: `TUI stop without generation is rejected` with
  `generation rejection evidence missing`.

`tests/packaging` — `TestDebProviderManifestDescribesTheShippedBinary` fails:
the built manifest reports `descriptor_revision: topsailai-provider-v10` while
the test expects `topsailai-provider-v9`.

## Root cause

- `tests/bdd/steps_provider_response.go:202` still passes the generation as a
  positional argument to `btw`, which commit `8f41f9d` removed from the command
  surface.
- `tests/packaging/deb_provider_test.go:116` pins the literal
  `descriptor_revision` value `topsailai-provider-v9`; the provider descriptor
  revision has since advanced to `v10`.
- The cancellation and TUI-stop scenarios are not yet diagnosed.

## Impact

The full suite cannot be used as a green gate until these are fixed. They are
outside the scope of the wait-timeout change and were left untouched.

## Next

Fix the two stale test fixtures (`steps_provider_response.go`,
`deb_provider_test.go`) and diagnose the cancellation and TUI-stop scenarios.
