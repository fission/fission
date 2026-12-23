# Service cache ownership and eviction

## Cached pod addresses

`podaddress` starts with a listed pod and a cached address.
A replacement can reuse its name and IP before adoption or after the cache entry is created.
Adoption must check the listed UID.
On a cache hit the executor must check the UID again, including for Istio.
Direct routes must also match the full host and runtime port.

The model represents a ready pod at the time the informer snapshot is read.
It excludes informer lag and changes after the read.
`TestAdoptPodReplacement` checks the ownership patch.
`TestPoolAddressIdentity` checks cached addresses and pod replacement.

## Idle pod drainage

`idledrain` follows a cached pod UID through immediate deletion or a drain grace period.
A replacement can take the same name before the label patch, during the grace period,
or before a retry.
The original UID must guard every write.
The resource version can change when the executor removes the routing label.

The model allows one transient delete failure and assumes the cached reference includes a UID.
It excludes executor restarts and concurrent writes to the original pod.
`TestDrainPodIdentity` checks the patch, grace period and delete requests with a virtual clock.

## Deployment scale-down

`deploymentcache` models two generations that share one Service address.
D1 checks that removal preserves the remaining owners.
The implementation counts those owners and shares one access time across them.
D2 rejects an idle snapshot after another insertion reuses its function key.
D3 requires an address tap or a request on either generation to invalidate an older idle scan.
The model treats publication and a request as separate actions and excludes Kubernetes API calls.
Run `go test -race -run 'TestD[123]' ./pkg/executor/fscache` for the cache checks.

S1 checks the latest local access time before the executor sends a scale request.
S2 checks that the deployment UID matches the scanned reference.
S3 uses the deployment resource version from the GET to reject a conflicting update.
The model assumes Kubernetes enforces this version and checks one replacement and one concurrent writer.
Traffic after the final cache check can still overlap the remote scale operation.
Run `go test -race -run TestScaleDownStrategy_Reap ./pkg/executor/reaper/idle` for the fake-client checks.

## CPU measurements for pool pods

`cpuscope` checks two pods with the same name in different namespaces.
One replaces an older pod whose cleanup can arrive after the new pod enters the cache.
A sample from another environment must have no effect.
The accepted CPU sample must be the newest delivered measurement for that pod since it entered the cache.
The model assumes comparable timestamps and one CPU value per timestamp.
Callers without timestamps retain the original arrival order and cannot detect stale samples.
See `TestCPUAdmissionSameNameAcrossNamespaces`, `TestCPUAfterPodNameReuse` and `TestAdoptedPodCPUAdmission`.

## Expected failures

- `deploymentcache-single.cfg` overwrites a previous address owner and violates `D1AddressOwners`.
- `deploymentcache-clear.cfg` removes all owners when one generation leaves and violates `D1AddressOwners`.
- `deploymentcache-reuse.cfg` evicts a replacement with the same key and violates `D2KeepReplacement`.
- `deploymentcache-stale.cfg` trusts an old idle scan and violates `D3KeepTouched`.
- `deploymentcache-hit.cfg` refreshes only one generation on a cache hit and violates `D3KeepTouched`.
- `podaddress-stamp.cfg` adopts a replacement and violates `StampObserved`.
- `podaddress-uid.cfg` trusts a reused address and violates `RouteObserved`.
- `podaddress-host.cfg` accepts a partial IP match and violates `ExactAddress`.
- `podaddress-port.cfg` accepts the wrong runtime port and violates `ExactAddress`.
- `idledrain-patch.cfg` removes the routing label of a replacement and violates `PreserveRouting`.
- `idledrain-delete.cfg` deletes a replacement on the first attempt and violates `PreservePod`.
- `idledrain-retry.cfg` loses the UID on retry and violates `PreservePod`.
- `poolreap-cleanup.cfg` lets a delayed cleanup remove the replacement pod and violates `R2SamePod`.
- `poolreap-busy.cfg` omits the active request check and violates `R1NoBusyEviction`.
- `poolreap-reuse.cfg` omits the identity check and violates `R2SamePod`.
- `poolreap-split.cfg` allows a timestamp refresh after validation and violates `R3IdleAtEviction`.
- `poolwait-evict.cfg` drops the queue when the last pod leaves a deleted function and violates `W1HasProvider`.
- `poolwait-hot.cfg` counts CPU-limited pods as providers and violates `W1HasProvider`.
- `poolwait-stranded.cfg` leaves callers queued after a failure and violates `W1HasProvider`.
