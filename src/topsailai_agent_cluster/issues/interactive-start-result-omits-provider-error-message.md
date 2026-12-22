---
maintainer: AI
author: DawsonLin
---

# An interactive start result hides the provider's refusal reason

## Symptom

`renderInteractiveStartResult` prints CommandID, Status, DeliveryBoundary, EffectCertainty,
ErrorCode and the provider response, but not `ErrorMessage`. `renderCommandExecResult` does print
it. When a provider refuses a request before dispatch, the Cluster records the refusal in
`ErrorMessage` and the operator sees only `Status: executing` with an empty `ErrorCode`, so the
actual reason never reaches the screen.

## Reachability

Any interactive action whose provider exits non-zero without a JSON response, for example a
target-less `agent.model.set` refused by the provider envelope validator. The operator then has
no way to tell a refused command from one still in flight.

## Expected

The interactive start result reports the recorded error message the same way the command-exec
renderer does, so a refusal names its reason.
