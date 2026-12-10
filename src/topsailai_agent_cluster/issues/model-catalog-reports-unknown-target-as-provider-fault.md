---
maintainer: AI
author: DawsonLin
workspace: /TopsailAI/src/topsailai_agent_cluster
ProjectFolder: /TopsailAI/src/topsailai_agent_cluster
ProjectRootFolder: /TopsailAI
ProjectCode: topsailai_agent_cluster
programming_language: go
---

# A model catalog read reports an unknown target as a provider fault

## Trigger

Found while fixing the identifier contract of `model` on 2026-12-10. The identifier fix made a
provider session ID resolve correctly, which exposed the remaining classification defect.

## Symptom

`agent-cluster-cli model ac.topsail wa-b21ff0e0dcfa` fails with:

```text
server request failed (502): provider_error: provider model catalog read failed
```

That provider session ID owns two inventory rows, so the CLI correctly refuses to guess and forwards
the token unchanged. The Endpoint then cannot resolve it and reports a provider fault, which names
the wrong layer: the provider was never asked.

## Cause

`internal/endpoint/model.go:65-66` maps `ErrResourceNotFound` to `ModelCatalogProviderError`, and
`internal/endpoint/executor.go:848-862` classifies it the same way, so a routing miss becomes a
provider failure at `internal/server/model.go:104`.

## Why it is not fixed here

The fix changes an error code an operator or a script may match on, so it is reported rather than
applied silently. The convention to reuse already exists:
`resolutionFailure("target_not_found", err)` (`internal/endpoint/executor.go:753`, used at `:582`).

## Acceptance criteria

- An unresolvable target reports `target_not_found`, not `provider_error`.
- A genuine provider failure still reports `provider_error`.
- A test asserts both, so the two causes cannot collapse into one code again.
