---
maintainer: AI
author: DawsonLin
workspace: /TopsailAI/src/topsailai_agent_cluster
ProjectFolder: /TopsailAI/src/topsailai_agent_cluster
ProjectRootFolder: /TopsailAI
ProjectCode: topsailai_agent_cluster
programming_language: go
---

# A model catalog read on an unverified session returns 502 instead of generation_required

> **Correction, 2026-11-30: the root cause recorded below is wrong. This issue is superseded and
> moved to `issues/undo/`. Do not implement the suggested fix.**
>
> The real cause is that the deployed Provider builds the model-catalog instruction without
> `--is-task`, so a member (task) agent row is invisible to the provider's resolver. That defect is
> recorded and resolved in
> `providers/topsailai/issues/done/model-catalog-omits-is-task-for-member-agent.md` and fixed by
> `d70e4917`.
>
> The generation hypothesis below is disproved by three facts:
>
> | Fact | Evidence |
> |---|---|
> | A query frame deliberately does not require a generation | `internal/adapter/genericcli/adapter.go:491` calls `providerTarget(ctx, query.Target, false)`; the `true` form is used only for operations that need a live generation (`:957`) |
> | A manager row with an **empty** generation succeeds | probe against the deployed `9941b573` binary: `{"ok":true,"query_result":{"profiles":[...]}}` |
> | A member row fails even with a **non-empty** generation | same binary, same request shape, `provider_error: target_not_found` |
>
> Adding a `generation_required` guard to `modelCatalogFrame` would therefore refuse reads that
> currently succeed, which is a capability loss rather than a fix. The lesson is recorded in
> `LEARN.md` as a defect claim that was not verified against the producer.

## Trigger

Found during the read-only live test of the 1.5.3 release on 2026-11-30, while checking that the
model surfaces still worked after the Provider upgrade.

## Symptom

`agent-cluster-cli model ac.topsail res_3a3cad44a5fc11d8cf24b05702660a57` fails with:

```text
server request failed (502): provider_error: provider model catalog read failed
```

The target is an `unknown` session whose `provider_generation` is empty. The same command against a
running session on the same Endpoint succeeds and renders the full profile table, so this is not an
outage, a credential problem or a policy refusal.

The Endpoint log records the provider-level cause:

```text
query adapter model catalog
provider provider_error: TopsailAI CLI failed: run TopsailAI CLI:
exit status 3: target_not_found: Runtime operation failed
```

## Root cause

The query frame path has no empty-generation guard, while the command path does.

| Fact | Evidence |
|---|---|
| The command path rejects an empty generation | `internal/endpoint/executor.go:241` returns `generation_required` before revalidation |
| The reason the guard exists | the comment at that site: revalidation compares the requested generation with the observed one, and two empty strings compare equal, so without the guard an unverified session would pass the comparison and reach the provider as if it were live |
| The query frame path has no such guard | `internal/endpoint/model.go:52-79` forwards `frame.ModelCatalogQuery` to the adapter after only the policy check |
| The Provider therefore receives an unresolvable target | it answers `target_not_found` with exit status 3 |
| The Endpoint maps that provider error to a 502 | `readFailureCode(err, result.ErrorCode, protocol.ModelCatalogProviderError)` |

The protocol states the required behaviour: an empty generation cannot prove which process an
operation would reach, so every operation that addresses a live process fails closed with
`generation_required`, and `agent.resume` is the sole exception because it addresses the session by
handle. A model catalog read addresses a live session, so it belongs to the guarded set.

## Why this is a defect rather than a provider limitation

The Provider is behaving correctly. It was handed a target it cannot resolve, and it said so. The
defect is that the Endpoint forwarded a target it already knew was unverifiable, so the operator
receives a provider error and a 502 where the contract defines a precise local refusal.

The failure direction is also misleading. `target_not_found` reads as "the session does not exist",
while the session does exist and is merely unverified. The operator is sent to investigate identity
mapping and storage instead of the liveness evidence that is actually missing.

## Scope

Pre-existing. `internal/endpoint` is byte-identical to `81c40271`, so the defect is reachable on the
previous release as well and was not introduced by the 1.5.3 Provider change.

## Suggested fix

Add the same empty-generation check to `modelCatalogFrame` that `executor.go` already performs, and
return `generation_required` as the frame's error code before the adapter is consulted. The check
belongs before the adapter call, so a refused read cannot reveal whether the Endpoint can list model
profiles at all.

The other frame-level reads that address a live session should be audited in the same change, because
a guard that exists on one frame path and not on its siblings is the same defect wearing a different
name. `session.metrics`, `session.messages` and `session.detail` all address a live session.

## Verification

A regression test must assert that a query whose target carries an empty generation returns
`generation_required` and that the adapter is never called. Prove it by removing the guard and
confirming the test fails, because a test written after the fix passes by construction.
