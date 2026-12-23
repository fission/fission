# Router ownership and retry policy

## Route removal with a cluster-wide cache

`routetenant` models two namespaces with one route each.
One namespace leaves while a writer resolves an update and the router builds a mux.
The cache still lists both objects.
After cleanup, only active routes can enter the table.
A mux snapshot can predate cleanup, so the router must request another rebuild when cleanup changes the table.
The model checks the final mux after all pending work completes.
It assumes successful builds and one removal.
It excludes re-enrollment and requests already in flight.
`TestTenantRouteResync` checks public triggers, functions, aliases and versions before and after enrollment and removal.
`TestTenantPruneDuringResolve` checks late writes and unresolved references.

## Replacing an HTTPTrigger

`triggerowner` starts with route A.
Trigger B reuses the namespace, name and generation of A.
The model interleaves one stale reconciliation with replacement and a late delete by UID.
A stale read before replacement must fail its final ownership check.
A stale read after replacement must fail cache verification.
Only B may remain in the table and its reverse indexes after replacement.
The model assumes a current cache on verification and excludes name-only deletes, unresolved routes and mux publication.
`TestTriggerReplacementWithoutDelete` checks cleanup and delayed writes.
`TestIncrementalTriggerReplacement` checks both paths on the rebuilt mux.

## Matched trigger prefixes

`routerprefix` starts after route selection.
It checks exact, subtree and slash-terminated registrations for literal, templated and encoded prefixes.
`CorrectSuffix` requires the full path when `KeepPrefix` is set.
Otherwise it requires the path after removing the concrete prefix and normalizing the leading slash.
The model treats captures as decoded fragments.
See `TestMatchedTriggerPrefix` for matching, request headers and serialization over HTTP.

- The literal variant subtracts the declared pattern from the request.
- The separator variant also removes the slash added for subtree registration.
  A double slash exposes the resulting loss.

## Escaped paths on retry

`routerescape` checks two attempts for every prefix of one to four decoded bytes.
Each byte occupies one literal byte or three bytes in a percent escape.
`ExactBoundary` checks the offset where the encoded suffix starts.
`PreserveEscapes` checks that both attempts reach the same offset in the original path.
The model assumes valid escapes and leaves slash normalization and URL serialization to the Go tests.
See `TestRewriteEscapedSuffix`, `FuzzBackendSuffix` and `TestRetryPreservesFunctionPath`.

- The width variant counts every byte as a literal and violates `ExactBoundary`.
- The retry variant starts at the prior suffix and violates `PreserveEscapes`.

## Router retry accounting

`routerretry` models two address lookups for a classic or streaming request.
Each lookup can take a router slot or request an executor slot for a refreshed Function.
A failed dial can abandon the first address before the retry delay.
`StablePath` checks that a second address lookup preserves the first backend path.
The model covers a direct internal route and single and repeated trigger prefixes.
`HeldThroughBody` requires one slot until the proxy finishes the response or the upgraded connection closes.
`ExactOwner` checks the release mode, lookup and Function generation.
`NoLeak` compares issued releases and held slots with admissions.
`NoLateLookup` checks that cancellation during backoff prevents another lookup.
The model counts an asynchronous UnTap when the router issues it.
It excludes network delivery, executor failover and repeated dials of the same admission.
See `TestRetryPreservesFunctionPath`, `TestResolutionAccounting`, `TestCanceledResolutionBackoff`, `TestClassicResponseHoldsSlotUntilDrain` and `TestWebSocketShutdownDrain`.

- `routerretry-path.cfg` rewrites the previous backend path and violates `StablePath`.
- `routerretry-headers.cfg` returns a classic slot at headers and violates `HeldThroughBody`.
- `routerretry-stream.cfg` drops the first streaming RPC slot and violates `NoLeak`.
- `routerretry-stale.cfg` releases against the handler snapshot and violates `ExactOwner`.
- `routerretry-cancel.cfg` schedules a retry after cancellation and violates `NoLateLookup`.

## Service address families

`routefamily` models a synced leader with one or two pod addresses.
The Service starts with either IPv4 or IPv6 and can add the other family during a check.
The second slice may appear before or after that change.
`NoExtra` checks that an unused family cannot block a single-stack probe.
`Addressed` checks that a ready report covers every family in the last observed Service.
`Converged` allows an in-flight report to use an old snapshot.
With fair polling it requires the probe to match the final Service, pod addresses and available slices.
The model assumes successful API reads and excludes leadership changes.
See `TestExecutorServiceFamilies` and `TestExecutorMissingPodFamily`.

- `routefamily-pod.cfg` requires both pod addresses for a single-stack Service and violates `NoExtra`.
- `routefamily-address.cfg` accepts a missing pod address and violates `Addressed`.

## Executor route checks

`routecheck` starts with a ready replica and one blocked EndpointSlice request.
It considers both choices of stalled family.
`NoStale` requires readiness to clear when the round expires.
`Isolated` requires the healthy family to finish its check by then.
`RetryScheduled` requires another round to remain possible.
With fair scheduling and eventual API recovery, `Restored` checks that a fresh round restores readiness.
The model assumes the healthy request finishes within one interval and the transport respects cancellation.
It abstracts each deadline as an event and excludes leadership changes.
See `TestExecutorRouteTimeout` for the timed Go test.

- `routecheck-deadline.cfg` keeps the old probe result and violates `NoStale`.
- `routecheck-parallel.cfg` serializes checks behind the stalled call and violates `Isolated`.
- `routecheck-retry.cfg` stops checking after timeout and violates `RetryScheduled`.

## Expected failures

- `routerretry-path.cfg` rewrites the previous backend path and violates `StablePath`.
- `routerretry-headers.cfg` returns a classic slot at headers and violates `HeldThroughBody`.
- `routerretry-stream.cfg` drops the first streaming RPC slot and violates `NoLeak`.
- `routerretry-stale.cfg` releases against the handler snapshot and violates `ExactOwner`.
- `routerretry-cancel.cfg` schedules a retry after cancellation and violates `NoLateLookup`.
- `routefamily-pod.cfg` requires both pod addresses for a single-stack Service and violates `NoExtra`.
- `routefamily-address.cfg` accepts a missing pod address and violates `Addressed`.
- `routecheck-deadline.cfg` keeps the old probe result and violates `NoStale`.
- `routecheck-parallel.cfg` serializes checks behind the stalled call and violates `Isolated`.
- `routecheck-retry.cfg` stops checking after timeout and violates `RetryScheduled`.
- `routetenant-late.cfg` publishes an old resolution after cleanup and violates `TableScoped`.
- `routetenant-cache.cfg` restores a cached route during resync and violates `TableScoped`.
- `routetenant-sweep.cfg` skips cleanup and violates `TableScoped`.
- `routetenant-signal.cfg` omits the rebuild request and violates `MuxConverged`.
- `triggerowner-detect.cfg` ignores a replacement with the same generation and violates `Current`.
- `triggerowner-retire.cfg` retains both routes and violates `Current`.
- `triggerowner-index.cfg` leaves a stale reverse index and violates `Indexed`.
- `triggerowner-verify.cfg` trusts a stale list and violates `Current`.
- `triggerowner-guard.cfg` commits a stale read across replacement and violates `Current`.
