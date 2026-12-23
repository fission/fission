# Retry staged resources on tenant onboarding

`tenantreplay` starts with one staged resource whose original event arrived before onboarding.
A single tenant key enters the resource controller queue.
List errors must leave that key eligible for retry.
Each attempt looks up the current tenant and checks membership again after listing.
`NoLoss` checks delivery for a tenant that stays active.
`NoStale` checks removal before retry and during a list.
`Progress` requires the work to finish under fair scheduling and eventual API recovery.
The model ends at queue insertion and excludes later resource processing and re-enrollment.
`TestTenantReplayListError` runs a controller-runtime worker through a transient list failure.
`TestTenantReplayRemovalBeforeRetry` and `TestTenantRemovalDuringList` cover the two removal windows.
- `tenantreplay-drop.cfg` consumes the only notification on error and violates `NoLoss`.
- `tenantreplay-lookup.cfg` retries a removed tenant without checking the cache and violates `NoStale`.
- `tenantreplay-list.cfg` enqueues resources after removal during the list and violates `NoStale`.
