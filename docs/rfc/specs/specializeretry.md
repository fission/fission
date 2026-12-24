# Fetcher recovery

## Upload retries

`uploadretry` models two attempts to send a build artifact to storage.
An unsuccessful attempt must leave the source available and must preserve a sibling archive.
The recorded digest must describe the bytes sent even if the source changes during acknowledgement.
The model treats distinct contents as distinct digests.
It excludes server-side deduplication and a lost reply after a successful upload.

## Runtime specialization retries

`specializeretry` follows one executor request through at most two fetcher attempts.
The runtime startup budget is two abstract ticks.
A dial failure can consume a request body without delivering it.
`CompleteBody` checks that the next dial receives the original payload.
`InBudget` stops new attempts at the startup deadline.
The deadline covers dialing and backoff.
Once connected, the caller controls how long the runtime can load the function.
`SingleLoad` counts a connected request as delivered, including when the client loses the reply.
`PreparationRetry` checks that a transient preparation error still permits another attempt.
This model excludes independent executor calls, image-volume pods that bypass the fetcher and retries by intermediaries.

The fetcher returns `X-Fission-Specialize-Retry: before-load` on preparation errors.
An updated executor retries transient responses only with this signal.
An older fetcher cannot supply the signal, so an updated executor stops on its HTTP errors.
Upgrade both components to retain preparation retries and prevent duplicate runtime calls.
This change leaves archive fetch and upload retries intact.
`TestSpecializeRuntimeRetry` checks the timer and both wire formats.
`TestSpecializationReplay` checks client retry decisions.
`TestSpecializeRetryProtocol` exercises both loops over HTTP.

## WebSocket events and idle eviction

`wsevent` models a cached pod and a previous pod with the same name.
The start, close and reconnect events can arrive repeatedly and in any order.
The model assumes distinct source times and checks the latest delivered event for the current UID.
It does not guarantee delivery, including during executor startup.
If two timestamps are equal, the Go implementation keeps the connection active.

Closing the last WebSocket releases its hold.
Only the idle reaper can evict the pod in this model.
It must check both the request count and the hold again under the pool lock after the scan.
The model abstracts other retention checks and does not cover forced deletion.

This change covers event production.
The model also describes the downstream executor checks for a separate change.

## Expected failures

- `uploadretry-keepsource.cfg` moves the only source before acknowledgement and violates `Retryable`.
- `uploadretry-hashstream.cfg` hashes a later revision of the source and violates `Consistent`.
- `uploadretry-ownstaging.cfg` overwrites the sibling archive and violates `Isolated`.
- `uploadretry-checkid.cfg` accepts an empty response ID and violates `Identified`.
- `wsevent-uid.cfg` accepts a previous pod's event and violates `CurrentPod`.
- `wsevent-order.cfg` accepts an older transition and violates `LatestState`.
- `wsevent-end.cfg` removes a busy pod on close and violates `NoBusyEviction`.
- `wsevent-scan.cfg` ignores a connection after the idle scan and violates `RecheckHold`.
- `specializeretry-reader.cfg` reuses a consumed body and violates `CompleteBody`.
- `specializeretry-late.cfg` retries after the startup budget and violates `InBudget`.
- `specializeretry-connected.cfg` repeats a connected POST and violates `SingleLoad`.
- `specializeretry-ambiguous.cfg` retries an uncertain response and violates `SingleLoad`.
- `specializeretry-redirect.cfg` forwards a second load and violates `SingleLoad`.
- `specializeretry-prepare.cfg` disables a safe preparation retry and violates `PreparationRetry`.
