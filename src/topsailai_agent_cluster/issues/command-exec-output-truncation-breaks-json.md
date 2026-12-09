---
maintainer: AI
author: DawsonLin
---

# A `command.exec` result larger than 64 KiB is truncated into invalid JSON

## Symptom

An operator runs `!git status` in the interactive REPL and receives:

```text
output unavailable: unexpected end of JSON input
```

The command itself succeeded. The receipt fields print correctly, and only the output
section is replaced by that diagnostic. The operator is told the output exists but is
unusable, and no stdout is shown at all.

## Root cause

Two bounds disagree, and the smaller one is applied to a document a typed decoder must
read.

1. `commandexec.Execute` captures each stream up to `MaxStreamBytes = 256 << 10`
   (`internal/commandexec/runner.go:19`), so `CommandExecResult.Stdout` may be 256 KiB.
2. `commandexec.Receipt` marshals that struct to JSON and then passes the document
   through `adapter.BoundedProviderResponse`
   (`internal/commandexec/commandexec.go:217-218`), which cuts it at
   `MaxProviderResponseBytes = 64 << 10` (`internal/protocol/command.go:189`).
3. Cutting a JSON document at a byte offset lands inside the `stdout` string, so the
   result is not JSON. `BoundedProviderResponse` preserves UTF-8 rune boundaries
   (`internal/adapter/provider_response.go:22-24`), which keeps the bytes valid UTF-8
   but does not make the document parseable.
4. `renderCommandExecResult` unmarshals the document into `protocol.CommandExecResult`
   and reports the failure as `output unavailable: %v`
   (`internal/tui/interactive_shell.go:285-288`).

Measured threshold: a `CommandExecResult` envelope fits while `stdout` is at most
**65424 bytes**; the first `stdout` size that breaks it is **65425 bytes**. Every larger
value fails with `unexpected end of JSON input`.

`git status` in this repository produces **211762 bytes** across 2329 lines, so the
envelope is 216539 bytes and is truncated to 65536. The failure is deterministic, not
intermittent.

## Why the truncation label does not help

`renderCommandExecResult` never reads `receipt.ProviderResponseTruncated`. A grep for
that field across `internal/tui/interactive_shell.go`, `internal/tui/render.go` and
`internal/tui/provider_response.go` returns nothing. So the one fact that would explain
the failure — that the document was shortened — is discarded, and the operator sees a
JSON parse error instead of "the output was too large to carry".

## Why this is a contract defect, not a display defect

`docs/cli-command-surface-rules.md:160-163` states that "a truncated answer is invalid
JSON by construction" and that such a document is printed unchanged. That rule is
correct for the generic provider document, whose consumer only displays bytes.

`command.exec` is different: its document has a typed consumer. `CommandExecResult` is
decoded by the renderer and by `internal/commandexec/commandexec_test.go:194`. Applying
the display-oriented bound to a document that must remain parseable makes the two
requirements mutually exclusive, and the bound silently wins.

## Fix direction

Bound the payload fields, not the envelope. Either:

- bound `Stdout` and `Stderr` inside `CommandExecResult` before marshalling, so the
  envelope is always valid JSON and `Truncated` carries the evidence; or
- keep the envelope intact and let `MaxProviderResponseBytes` apply only to documents
  whose consumer does not decode them.

The first is preferred because it keeps one bound per fact: `Truncated` already exists
to report that a stream was shortened, so a second truncation of the envelope is a
second, invisible bound on the same data.

Independently, `renderCommandExecResult` must check `ProviderResponseTruncated` and say
so, because a shortened document must never be presented as complete evidence.

## Verification

Reproduced without a live Endpoint by marshalling the real struct shape and applying the
real bound:

```text
stdout= 64000 envelope= 64112 truncated=false -> OK
stdout= 65000 envelope= 65112 truncated=false -> OK
stdout= 66000 envelope= 66112 truncated=true  -> FAIL: unexpected end of JSON input
stdout=200000 envelope=200112 truncated=true  -> FAIL: unexpected end of JSON input
```

The existing test `TestBoundedProviderResponseTruncatesAtRuneBoundary`
(`internal/adapter/provider_response_test.go:27`) asserts only that the bytes stay valid
UTF-8. It does not assert that the document remains parseable, so it passes for the
defect it is adjacent to.

## A legal request can overflow the envelope with no output at all

The bound is not only reachable through stdout. `CommandExecMaxArgv = 64` and
`CommandExecMaxTokenBytes = 4096` (`internal/protocol/exec.go:12-16`) admit an argv array
of 64 tokens of 4096 bytes each, which is 262144 bytes of argument text. Measured with
empty `Stdout` and `Stderr`, that envelope is **262421 bytes** against a 65536-byte bound,
so `budget = bound - len(base) = -196885`.

A fix that bounds only the output fields therefore still emits an undecodable document
for a request the contract permits. The argv array must be bounded too, and the choice of
how matters: dropping trailing tokens loses the token count and the position of each
argument, which is part of the evidence of what ran. Shortening every token proportionally
keeps the count and the order, so a shortened token still proves "this argument existed
and was long" while a dropped token proves nothing.

## Halving the budget wastes about half the available room

The first implementation retried with `budget /= 2` whenever the encoded document
overshot. That converges, but it discards roughly half of the remaining capacity on every
retry, because the overshoot is caused by JSON escaping rather than by the budget being
twice too large: a newline becomes two bytes and a control character six, so the encoded
size is a content-dependent multiple of the raw size.

Measured on one 108894-byte stdout: halving carried **32707** bytes, while scaling the
budget by the measured expansion carried **54484** bytes. The bound is a contract, so
leaving half of it unused is a capability loss with no safety gain.

The correction that works is to scale by the observed ratio and keep one byte of headroom
so a rounding difference cannot land exactly on the bound and loop forever:

```go
next := budget - 1
if len(encoded) > len(base) {
    next = budget * (protocol.MaxProviderResponseBytes - len(base) - 1) / (len(encoded) - len(base))
}
if next >= budget {
    next = budget - 1
}
budget = next
```

## The document's own truncation flag must report this shortening

`CommandExecResult.Truncated` reports that the runner stopped capturing a stream at
`MaxStreamBytes`. A second shortening performed while fitting the envelope is a different
event, and leaving the flag false would present a shortened snapshot as a complete one —
the same defect this issue is about, moved one layer down. Every shortened path therefore
sets `Truncated = true`, including the empty-output fallback.

The receipt-level `ProviderResponseTruncated` and the document-level `Truncated` answer
different questions and must both be visible: the first says the wire document was
shortened, the second says the captured stream was. The renderer prints them as separate
lines for that reason.

## Verified fix

`internal/commandexec/commandexec.go` now bounds the fields before marshalling
(`boundedCommandExecDocument`, `splitBoundedOutput`, `boundedArgvTokens`), and
`internal/tui/interactive_shell.go` reads `ProviderResponseTruncated` on both the
parse-failure and the successful-decode path.

End-to-end with `sh -c "seq 1 20000"` (108894 raw stdout bytes):

```text
provider_response bytes: 65535 (bound 65536)
receipt truncated flag: true
DECODE OK: exit_code=0 argv=[sh -c seq 1 20000] stdout_bytes=54484 truncated=true
```

Edge cases measured, all decodable and all within the bound:

| Case | Document bytes | stdout bytes |
|---|---|---|
| control characters (6x escape) | 65530 | 10907 |
| newlines (2x escape) | 65534 | 32723 |
| multi-byte UTF-8 | 65533 | 65445 |
| stdout and stderr together | 65535 | 32723 |
| argv only, 64 x 4096 tokens | 61569 | 0 |
| argv plus output | 61569 | 0 |

Both regression tests were observed to fail before the fix and to pass after it, and both
renderer guards were replaced with `if false` and observed to fail, so the tests
discriminate rather than merely passing.
