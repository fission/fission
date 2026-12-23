# Async invocation and dead-letter recovery

## Async invocation keys

`asyncscope` explores two requests for each of four targets on a shared queue.
All requests have one caller key and stay unsettled.
`RightTarget` checks that each returned ID names a stored envelope for the requested target.
`SameID` checks that retries share that ID.
The three failing configurations each omit one target field from the key.
Each omission lets a request receive another target's ID.
The model assumes atomic enqueue and distinct encodings for distinct tuples.
The queuededup model checks the atomicity assumption separately.

## Dead-letter lookup

`dlqlookup` checks a stable queue of five records, one missing ID and a legacy scan limit of four records.
A current store filters by ID in one request.
The router checks the returned ID because a legacy store ignores the filter.
The legacy scan guarantees retrieval only within the scan limit.
See `TestDLQShowBeyondScanLimit` and the shared `DeadLetterByID` conformance test.

- The scan variant omits the ID filter and violates `Reachable`.
- The first variant trusts an unrelated result from a legacy store and violates `Exact`.

## Batched dead-letter redrive

`dlqredrive` models five selected IDs and a two-ID request limit.
Another operator can remove IDs before each response.
A failed request may have changed the queue even when the response was lost.
`Complete` checks that successful completion leaves no selected IDs in the dead set.
The model excludes new delivery failures that return a message to the dead set.
See `TestDLQCLIRedriveLargeQueue` and `TestDLQCLIRedrivePartialFailure`.

- The size variant submits the entire list and violates `Fits`.
- The count variant counts submitted IDs and violates `Accurate`.
- The continue variant sends another batch after failure and violates `NoFurtherWrites`.

## Function attempts after worker loss

`asyncattempts` checks each function limit from one through the queue limit of three.
A lease can expire before or after the function call.
The model allows one explicit redrive and excludes concurrent stale receipts, which the queue model covers.
`WithinLimit` checks the attempt number at dispatch.
`BoundedCalls` checks the total calls between redrives.
`CanLease` checks that a queued message still has a store attempt available.
See `TestFunctionAttemptLimitAfterLeaseExpiry`.

- The expiry variant ignores the function limit on dispatch and violates `BoundedCalls`.
- The redrive variant keeps the old lease count and violates `CanLease`.

## Async lease timing

`asynclease` models a six-tick lease with two ticks reserved for settlement.
A reply can arrive before or after a second worker claims the message.
Delivery honors cancellation at the deadline.
The model stops at settlement or a skipped call.
The queue model covers stale receipts.
See `TestLeaseReplyConsumesDeliveryBudget` for the memory queue and delayed replies.

- The reply variant restarts the delivery budget after the reply and violates `NoOverlap`.
- The late variant starts a call with an expired deadline and violates `HasBudget`.
- The reserve variant leaves only one tick for settlement and violates `RoomToSettle`.

## Async version pins

`asyncpin` models one queued call to v1 after the live function moves to v2.
A router can miss the v1 route while v1 still exists.
A redirect from v1 ends the current HTTP attempt.
The dispatcher can schedule a new attempt under the retry policy.
See `TestHTTPDelivererReturnsRedirectToDispatcher`.
Only a marked route miss and a direct API read that confirms deletion permit a call to v2.
A live version or a failed read keeps the pin for retry.
The model checks one retry after recovery and assumes version names are stable.
It excludes ambiguous network failures after execution.
