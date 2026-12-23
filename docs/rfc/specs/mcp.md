# MCP tool reconciliation

## Tenant removal and queued MCP updates

`tooltenant` starts with an advertised tool and a pending Function event.
It interleaves a membership change and cleanup with the worker's read and publication.
After all work finishes, the removed tenant's tool must be absent even without a Function delete event.
The model starts at the resolver update and assumes one replica with successful event delivery.
It excludes API failures, multiple tenant changes and re-onboarding.
`TestTenantOnboardPredicate` checks that status and finalizer updates cannot restore membership.
`TestToolTenantWithdrawal` checks queued requests and transfer to another tenant.
`TestMCPDynamicTenant` stages a new tool between disable and re-enable on a dynamic cluster.

## Releasing a contested MCP tool name

`toolname` explores all reconciliation orders of three Functions competing for one name.
The first owner releases the name after the initial queue drains.
Another contender can withdraw before its retry.
Both rejected and evicted Functions must receive another chance when the name becomes free.
The worker must read the current Function before registration.
After the queue drains, the smallest eligible key must own the name.
The model tracks positive exposure for this name only.
It assumes successful status writes and one replica, and excludes API failures and transient SDK publication delays.
`TestToolNameHandoff` covers deletion, rename and opt-out.
`TestMCPToolNameHandoff` checks the advertised description and both Functions' conditions on a cluster.

## MCP status conflicts

`toolstatus` models publication after a name handoff.
A second contender can displace the winner before its status write succeeds.
Each Function can encounter one write conflict.
Once the queue drains, only the current winner may report exposure.
The model assumes one registry and eventual processing of queued work.
`TestToolStatusConflict` injects a conflict and retries with and without a change of ownership.

## MCP reconciliation order

`toolqueue` splits each update into a target read, a registry write, and SDK publication.
One Function event and one alias repoint can arrive in either order before the first read,
or the repoint can arrive during or after the Function update.
Once both events finish, the registry must contain the final target and the SDK must agree.
The model assumes successful reads and writes on one replica.
It permits transient differences during publication and excludes retries and shutdown.
`TestAliasRepointDuringFunctionRead` pauses a version read and repoints the alias to a snapshot without a tool.

## MCP tool aliases

`toolalias` starts with a tool from a resolved alias.
One reconciliation follows a possible Function replacement, alias change, or target change.
A missing target permits reuse of the snapshot only for the same Function UID and alias.
Otherwise the live Tool configuration supplies the fallback.
A known target from another Function or a snapshot without Tool settings requires withdrawal.
The model treats reconciliation as atomic and excludes API failures and tool name conflicts.
`TestAliasToolOwnership` checks registry and condition updates.
`TestAliasToolWithdrawalAndRecovery` checks the SDK tool list over HTTP.

## Expected failures

- `tooltenant-finalizer.cfg` restores membership on a late finalizer update and violates `Membership`.
- `tooltenant-sweep.cfg` omits cleanup and violates `Withdrawn`.
- `tooltenant-order.cfg` allows an in-flight publication after cleanup and violates `Withdrawn`.
- `tooltenant-check.cfg` processes a pending request without checking membership and violates `Withdrawn`.
- `toolstatus-drop.cfg` drops a conflicted write and violates `Converged`.
- `toolstatus-stale.cfg` retries a stale exposure decision and violates `Converged`.
- `toolname-conflict.cfg` forgets a rejected contender and violates `Winner`.
- `toolname-eviction.cfg` forgets an evicted contender and violates `Winner`.
- `toolname-wake.cfg` omits the retry on release and violates `Winner`.
- `toolname-clear.cfg` retains the former owner's positive status and violates `Status`.
- `toolname-refresh.cfg` advertises a contender after withdrawal and violates `Live`.
- `toolqueue-parallel.cfg` lets an older read overwrite the final target and violates `Current`.
- `toolqueue-sdk.cfg` publishes updates out of order and violates `Consistent`.
- `toolqueue-drop.cfg` discards an event during reconciliation and violates `Current`.
- `toolalias-owner.cfg` accepts another Function's version and violates `OwnedSnapshot`.
- `toolalias-tool.cfg` reads absent Tool settings and violates `SafeProjection`.
- `toolalias-uid.cfg` reuses a deleted Function's entry and violates `SameFunction`.
- `toolalias-alias.cfg` reuses another alias's entry and violates `SameAlias`.
- `toolalias-withdraw.cfg` leaves an incompatible tool visible and violates `HideInvalid`.
