# Timer ownership and publisher delivery

## Timer registration lifetime

`cronowner` starts with one schedule, a pending update and one queued delivery.
The timer must remove the schedule when the resolver withdraws the tenant or the manager stops.
A late update must check membership under the same lock.
Replacement and removal cancel the registration context so queued retries cannot use the old schedule.
Cancellation cannot undo a request that the router has already received.

`TestCronOwnership` checks cancellation and preserves an unrelated registration.
The model excludes cache lag, requests in flight and tenant reactivation.
`TestTimeTriggerDynamicTenant` checks reactivation in a cluster by deleting the trigger while the tenant is inactive,
then creating its target and checking that only the replacement fires.

## Webhook publisher worker lifetime

`publisher` models two concurrent sends and a worker that stops after draining its channel.
A sender can pause between channel insertion and incrementing the counter.
The counter tracks outstanding work, while the channel preserves send order.
The last decrement releases ownership in the same step so a new send can start a worker.
`Accounting` includes sends that have entered the channel but have yet to increment the counter.
`IdleExit`, `NoStranding`, `Ordered` and `Serialized` check worker ownership and FIFO processing.
The model excludes transport failures, cancellation and queue capacity.
`TestPublisherIdleExit` and `TestPublisherConcurrentDrain` check worker lifetime and concurrent sends.
`TestPublisherFullQueueCancellation` and `TestPublisherRetryAfterIdle` cover blocked sends and delayed retries.

## Expected failures

- `cronowner-prune.cfg` retains an inactive schedule and violates `LiveOnly`.
- `cronowner-late.cfg` lets an update restore a removed schedule and violates `LiveOnly`.
- `cronowner-cancel.cfg` permits stale delivery and violates `NoOldDelivery`.
- `cronowner-stop.cfg` retains a schedule after shutdown and violates `LiveOnly`.
- `publisher-park.cfg` leaves a worker waiting on an empty channel and violates `IdleExit`.
- `publisher-split.cfg` splits decrement and release, which violates `Serialized`.
- `publisher-lost.cfg` skips the wake while the last worker exits and violates `NoStranding`.
