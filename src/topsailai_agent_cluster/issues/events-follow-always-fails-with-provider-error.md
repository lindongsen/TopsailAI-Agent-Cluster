---
maintainer: AI
author: DawsonLin
---

# `events -f` always ends with `provider_error`

## Symptom

The interactive REPL reports `events> events ended: provider_error` for a follow stream, and the
standalone form reports the same code:

```text
agent-cluster-cli --json events <endpoint-id> <session-id> -f
{"Events":null,...,"End":true,"ErrorCode":"provider_error"}
```

The bounded form is unaffected. `events --max-events N` returns `ErrorCode:""` on every Endpoint and
session tested, so the defect is specific to `-f`/`--follow`.

## Root cause

The Server injects a default event count into every request, including a follow request, and the
adapter refuses the resulting combination with an error the Endpoint cannot classify.

1. The CLI deliberately omits `max_events` for a follow stream, because a follow has no count.
   `EventsOptionsFromFlags` (`internal/tui/events.go`) sets `maxEvents = 0` when `follow` is true, and
   `APIClient.StreamEvents` (`internal/client/api.go:441`) only sends `max_events` when it is positive.
2. The Server replaces the absent value with the bounded default:
   `MaxEvents: parseInt(q.Get("max_events"), protocol.DefaultMaxEvents)`
   (`internal/server/http.go:408`). `parseInt` returns the fallback for an absent value, so a follow
   request reaches the Endpoint as `Follow=true, MaxEvents=100`.
3. The adapter refuses that pair before any Provider process starts:
   `eventsStreamPayload` returns `errors.New("max_events and follow are mutually exclusive")`
   (`internal/adapter/genericcli/adapter.go:538-540`).
4. That error is a plain `errors.New`, not an `adapter.StreamError` and not one of the sentinels the
   Endpoint matches, so `runEventsStream` falls through to `default: code = "provider_error"`
   (`internal/endpoint/events.go:168-171`).

The Provider itself agrees the pair is invalid, which is why the defect is invisible in a Provider-only
probe: `follow_events` with `follow=true, max_events=100` returns
`{"code":"invalid_request","message":"invalid request: max_events and follow are mutually exclusive"}`.
The adapter rejects it one layer earlier, so the Provider's precise code never reaches the Endpoint.

## Why the bounded form works

A bounded request carries a positive `max_events`, so `parseInt` returns the caller's own value and the
adapter's mutual-exclusion guard is not triggered.

## Detection gap

The Server's own test asserts the default is applied when `max_events` is absent
(`internal/server/events_test.go:218-219`), and it does so on a request that is not a follow. The
adapter's guard is tested in isolation. No test drives a follow request through the Server, so the two
correct behaviours were never compared on the one request shape where they disagree.

## Fix

The Server no longer invents a count for a follow stream. `eventStream` reads `follow` first and
passes `0` as the fallback for a follow request, so the Endpoint receives `Follow=true, MaxEvents=0`.
The adapter's guard is unchanged, because it correctly refuses a contradictory request from any other
caller, and a count the caller really sent is still forwarded rather than hidden.

This makes the Server agree with the rule the CLI already implements at
`EventsOptionsFromFlags` (`internal/tui/events.go:263-267`), which zeroes the count for a follow. The
Server was the only layer reintroducing it.

## Tests added

| Test | Proves |
|---|---|
| `TestEventStreamFollowCarriesNoInventedCount` | a follow request reaches the Endpoint with `MaxEvents=0` |
| `TestEventStreamFollowKeepsAnExplicitCount` | a count the caller sent is not silently discarded |
| `TestEventsStreamPayloadFollowCarriesNoCount` | the payload the Server now produces is the one the Provider accepts |
| `TestEventsStreamPayloadRefusesACountBesideFollow` | the adapter guard survives the Server-side fix |
| `TestEventsStreamPayloadKeepsABoundedCount` | the fix cannot be satisfied by dropping the field |

Both halves were proven to have teeth: reverting the Server fix fails
`TestEventStreamFollowCarriesNoInventedCount` with `max_events 100 on a follow request, want 0`, and
removing the adapter guard fails `TestEventsStreamPayloadRefusesACountBesideFollow`.

`eventsStreamPayload` previously had no test coverage at all, which is the second half of the
detection gap: the guard was never exercised on the shape the Server actually sent.

## A second defect on the same symptom: the local refusal was unclassified

The Server-side fix removes the trigger, but it does not explain why the symptom was
`provider_error` rather than a request fault. That was a separate defect, and it would have
reported any future local refusal the same way.

`eventsStreamPayload` returned a plain `errors.New`. The Endpoint classifies a stream failure by
matching sentinel errors and Provider codes through `providerStreamCode`
(`internal/endpoint/follow.go:193`), which reads an `adapter.StreamError` and reports whether a code
was found at all. A plain error matches nothing, so `runEventsStream` fell through to
`default: code = "provider_error"` (`internal/endpoint/events.go:168-171`).

The consequence is a misdirection, not just a vague message: the operator was told the Provider had
failed while the Provider was never started. The Provider returns `invalid_request` for exactly this
pair, so the accurate code existed one layer away and was discarded at the boundary.

The refusal now returns `&adapter.StreamError{Code: "invalid_request", ...}`, which makes the
Endpoint's existing `invalid_request` branch reachable from a local refusal. The branch already
existed and already had the right comment; nothing could reach it, because no local refusal carried a
code.

| Test | Proves |
|---|---|
| `TestEventsStreamPayloadRefusesACountBesideFollow` | the refusal is a `StreamError` carrying `invalid_request` |
| `TestEventsStreamLocalInvalidRequestIsNotProviderError` | the Endpoint reports `invalid_request`, not `provider_error` |

Both were proven to have teeth. Reverting the adapter to `errors.New` fails the first with
`refusal ... is not a StreamError, so the Endpoint can only report it as provider_error`. Removing the
Endpoint's `invalid_request` branch fails the second with
`error_code="provider_error" want invalid_request`.

This is the same class as the recorded lesson about a single failure message for a family of errors:
the code was correct at the layer that raised it and wrong at the layer that reported it, so the
investigation started at the Provider instead of at the request.

## Evidence

| Probe | Result |
|---|---|
| `events --max-events 2`, six sessions across three Endpoints | `ErrorCode:""` every time |
| `events -f`, three sessions across three Endpoints | `ErrorCode:"provider_error"` every time |
| REPL `events -f` under a real PTY | `events> events ended: provider_error` |
| Provider protocol `follow=true, max_events=100` | `invalid_request: max_events and follow are mutually exclusive` |
| Provider protocol `follow=true, max_events=0` | clean `started` then `end` |
| `make test-unit` after the fix | every component group green |
| `make test-bdd` after the fix | every BDD group green |

## Not yet verified on the live deployment

The fix is verified by unit and BDD tests, not by a live `events -f`. The Server runs on the host and
this workspace is a container with no SSH to it, so the rebuilt binary has not been deployed. The
live check is: rebuild, restart the Server, then run `events -f` on each Endpoint and confirm a clean
end rather than `provider_error`.
