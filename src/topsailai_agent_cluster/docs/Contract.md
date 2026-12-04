---
maintainer: AI
status: active
---

# Engineering Contract

## Boundary map

Agent Cluster has four relevant channel boundaries:

- Operator request to Server HTTP API.
- Server to one addressed Endpoint over one authenticated WebSocket peer.
- Endpoint to Server over the same peer connection.
- Candidate connection to established authoritative peer during handshake.

The Server remains a router and the Endpoint remains the local authority. A channel timeout changes transport custody only; it does not change operation authorization, provider behavior, command identity, or effect certainty.

## Seam index

| Seam ID | Sides | Direction | Transport | Owner |
|---|---|---|---|---|
| `S-01` | Server and established Endpoint peer | bidirectional | authenticated WebSocket frames | `internal/channel` |
| `S-02` | Server and candidate Endpoint connection | bidirectional | bounded WebSocket handshake | `internal/channel` |
| `S-03` | Operator request and shared peer write | request to transport | HTTP cancellation plus WebSocket write | Server channel service |

## S-01 Established peer writes

### Exchanged semantics

A frame is addressed to one exact peer identified by Endpoint identity, connection generation, and connection object. Writes to that connection are serialized. Different peers do not share write custody.

### Error behavior

- A write timeout or transport failure retires the exact peer connection.
- Cleanup must not remove a newer replacement peer.
- Existing disconnect cleanup releases pending requests and persists the offline projection.
- A failed mutating write is never replayed automatically because delivery may be uncertain.
- Command journal and deduplication rules remain the only recovery authority.

### Timeout and retry principle

Every established-peer write has a positive transport budget shorter than both sides' liveness failure window. The default is 10 seconds. There is no transport-level automatic retry.

### Compatibility rule

Changing the timeout or logging behavior does not change frame schemas, command IDs, operation schemas, storage formats, or provider contracts.

## S-02 Candidate handshake

### Exchanged semantics

The complete attempt includes transport dialing or acceptance, hello, acknowledgement, attachment confirmation, and authoritative installation. A candidate is not routable until the handshake state required by its direction is complete.

### Error behavior

A failed or timed-out attempt closes only the candidate connection, stops its candidate worker, and removes it only if it became the exact installed peer. A failed candidate must not replace or remove an already healthy peer.

### Timeout and retry principle

One attempt has one total deadline. Individual handshake steps do not each receive a fresh full budget. Reconnection policy may start a later new attempt after the previous candidate has been completely released.

### Compatibility rule

Protocol major/minor negotiation and connection-generation fencing remain unchanged.

## S-03 Request cancellation and shared transport

### Exchanged semantics

An operator request owns its result wait but does not own the shared Endpoint connection. The Server service lifecycle owns the connection and its transport write custody.

### Error behavior

- Cancelling an operator request stops that request's wait and pending registration.
- Cancellation alone must not close a healthy shared connection.
- A genuine transport timeout retires the connection even if the originating operator request still exists.
- Server shutdown cancels both pending waits and in-progress transport work promptly.

### Timeout and retry principle

Business request budgets and channel write budgets are separate. A transport write derives from the service/peer lifecycle and its own write timeout, not directly from an HTTP request cancellation signal.

### Compatibility rule

Existing API timeout responses and machine error codes remain stable unless a separate API change is approved.

## Ownership and invariants

- One authoritative writer exists for peer registry mutations: `internal/channel.Server`.
- A peer is removed by exact identity, never by a stale Endpoint ID lookup alone.
- Each pending request remains bound to the Endpoint and connection generation it was sent through.
- Slow-write logging observes duration only and never records frame payloads, credentials, signatures, tokens, or provider documents.
- A timeout is evidence that the transport is unusable, not evidence that a provider operation was not applied.
- The Server process remains alive when one peer is retired.
- Endpoint isolation remains intact: no frame from one Endpoint can satisfy or influence another Endpoint's pending request.

## Forbidden crossings

- No HTTP request cancellation may directly own or close a shared Endpoint connection.
- No transport helper may automatically resend a mutation on a replacement connection.
- No Server channel code may inspect Provider-private payload content to decide timeout or retry behavior.
- No peer failure may trigger a broad process or container restart.
- No stale peer cleanup may remove a newer replacement peer.
- No handshake candidate may be exposed as routable before the required attachment state is complete.

## Failure principles

- Slow success is logged and the connection remains usable.
- Timeout or transport failure is logged and the exact connection is retired.
- Failure to persist an offline transition is logged separately from the transport failure.
- A missing terminal transport acknowledgement remains an uncertain boundary; it is not rewritten as confirmed failure or success.

## Compatibility and release status

The project is under maintenance and has deployed nodes. This change must preserve existing frame and API compatibility. Configuration aliases, if renamed from Endpoint-specific to channel-wide names, require an explicit deprecated mapping and tests during the compatibility window.

## Non-goals

- Active-active Server authority.
- Exactly-once command execution.
- Provider-specific retry or reconciliation behavior.
- Cross-Endpoint relay.
- A new durable queue for channel frames.
