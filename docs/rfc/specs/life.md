# Executor lifecycle and request ownership

## Tenant membership under delayed callbacks

`watchreplace` models an update with unchanged generation and content.
A replacement UID must trigger the same work as a create, subject to tenant membership and package readiness.
A workflow deletion request must wake the finalizer even when the generation stays the same.
The model checks filter decisions and excludes queue delivery.

`purgemark` checks one key with two cleanup workers and one new claimant.
Each worker obtains the current mark before it reads the owners.
A write clears the mark even if the key version starts again at one.
Workers may share a mark, but a worker may delete only entries that still carry the token it obtained.
The model assumes distinct tokens for new batches and one write after the claim.
It does not protect unchanged data if a claim arrives after the ownership check.

`purgeprogress` checks the last live key with two workers.
The owners stay unchanged, both workers can purge, and writes have stopped.
One worker may stop permanently, including after marking the key.
Weak fairness requires each surviving worker to keep taking enabled steps.
`NoMiss` requires a delete of this unchanged key to succeed while it is live.
`Finish` requires eventual removal.
To reproduce the old cycle locally, set `Steal = TRUE` and omit `INVARIANT NoMiss` in a copy of the positive configuration.
Each worker then replaces the other worker’s token before that worker can delete the key.

`stateindex` models two workers and a cached Function whose keyspace changes.
The first successful snapshot publishes readiness.
A failed list permits a retry, and ordinary reconciliation waits for initialization.
The model checks that late startup work cannot replace an applied update.
It assumes that the Function watch already queues changes.

`statecleanup` follows a delayed cleanup worker across two pages of keys.
A new claimant or a replacement can appear between checks.
An incomplete store reply must lead to a retry.
`NoPrematureRelease` prevents the worker from releasing the finalizer on such a reply.
See `TestPurgeRequiresExplicitEmptyPage` for the HTTP cases.
The worker checks the namespace and the deleting UID before each page, then verifies the UID again before removing the finalizer.
The model checks authorization at each snapshot.
It does not assume atomicity between Kubernetes and the key store.
See `TestPurgeBeforeClaimantIsIndexed`, `TestLatePurgePreservesReplacement` and `TestPurgeRechecksClaimantsPerPage`.

`tenantrefresh` follows one dynamic namespace through deletion or termination with a pending finalizer.
A delayed onboarding callback and two full refreshes can overlap.
Each writer reads the same informer cache and publishes its result before the next writer reads.
An onboarding callback checks the current tenant before adding its namespace.
Once all notifications finish, the resolver must exclude the removed tenant.
The model assumes successful reads and excludes static seeds, duplicate declarations and re-enrollment.
`TestDelayedTenantCreate` also checks UID replacement.
`TestTenantRefreshOrder` checks overlapping writers and preservation of the last snapshot on error.
`TestResolverSyncPredicate` and `TestResolverSkipsTerminatingTenant` check termination without a generation change.

## Default executor selection

`pooldefault` follows two requests to a Function with an empty or explicit pool manager executor.
The first request can start cold.
The second can use the local index after the first one completes.
The model checks local admission, executor dispatch, release ownership and a configuration change.
It assumes a healthy executor, successful specialization and an enabled endpoint index.

## Configuration references unique to a snapshot

`snapshotrefs` checks a configuration change after the live Function drops a reference.
The pool manager must refresh the generation that still mounts it.
An unrelated generation or a version of a previous Function with the same name must survive.
The model allows one transient lookup failure and assumes the version index is current.
It excludes deletion of the referenced object and partial pod deletion failures.

## Deployment configuration refresh

`deployrefresh` checks the rollout marker for a Function that references a ConfigMap.
The Deployment can run in another namespace and use a custom runtime name and image.
The model permits a replacement or a spec change between list and write.
A refresh of the original revision must change only the marker on the existing runtime container.
The model abstracts the marker calculation and excludes retries after unrelated status changes.

## Deployment configuration revisions

`deploymarker` models a Secret update and the disappearance of an optional ConfigMap.
Both configurations have the same numeric sum.
The template must change once and remain stable when the controller reads the same objects in reverse order.
The model represents the digest as an ordered pair and assumes no hash collision.
It excludes API read failures and changes between individual reads.

The two deployment executors preserve `RESOURCE_VERSION_COUNT` for compatibility.
They also set `fission.io/config-revision` on the pod template from the object identities and opaque resource versions.
The first update of an older template with references can trigger a rollout to add this annotation.

## Configuration changes during leader election

`configwatch` models one election and up to two updates or replacements of one key.
The watcher ignores the initial list and records changed keys before election.
Only the leader processes the queue and reads the latest revision.
Deletion clears a pending key without recycling pods while the object is absent.
An addition after the initial list must reach the leader even if the previous object was deleted.
The model excludes changes before the initial list and reconciliation errors.

## Configuration checks during pool adoption

`configadopt` models one specialized pod and up to two changes to a referenced object.
A change can occur between loading and publishing the pod or during an executor outage.
The old generation can remain pinned when the live Function drops the reference.
Adoption must reject a stale or unverified pod and keep a verified, unchanged pod warm.

The executor records a digest of object kinds, names, UIDs and resource versions before specialization.
It publishes the digest with the address on exclusive pods.
The new executor checks the matching generation against its synchronized cache.
A legacy pod with references and no digest requires a fresh cold start.
The model assumes a consistent read at load time and at adoption.
It does not model cache lag, concurrent cleanup, or requests routed before cleanup finishes.

## Partial configuration refresh

`refreshretry` models a live Function and a separate snapshot across two configuration revisions.
Either target can fail on the first attempt.
A retry must finish failed work without recycling successful targets again.
A newer revision during backoff must reach both targets.
The model assumes one leader, stable target identities and a successful retry.
It excludes crashes, duplicate queue deliveries after completion and partial work inside one executor call.

## Configuration refresh across environments

`poolrotate` models an alias and a live generation that both reference a changed object.
The two generations run in different environments.
A pod can be replaced after the list call.
The Function UID scopes the list and each pod UID guards its deletion.
The model assumes a successful refresh trigger and covers shared references.

## Cold start ownership

`coldowner` checks a router snapshot that waits for a pod to load.
An update, deletion, replacement or version retirement can occur during that wait.
A successful load must still match the Function UID and generation at validation.
A retained version can use its own generation after the live Function changes.
The model ends at validation and excludes changes between separate API reads or after the check.

## Partial runtime image rollouts

`envroll` models two live functions with stable selectors and a shared environment.
One function overrides CPU and the other inherits the environment default.
Each pass visits both functions in either order.
A function read, a deployment write, or a concurrent scale can interrupt one update.
On retry the controller sees either the same target or a new generation that restores the original image.
The model checks the resulting images, isolation of resource settings, preservation of scale changes and absence of duplicate writes.
It assumes the retry succeeds and the executor retains its live function cache.

## Environment reference namespaces

`envscope` models a package and a function that reference the same environment.
The builder, the CLI deletion check and the newdeploy image update must agree on the namespace.
The model allows one failed list and one edit between the list and the live function read.
An image update must skip a replacement, a function pending deletion, or a function that changed executor or environment.
The deletion check covers references visible at list time.
It cannot prevent a new reference after the list.

## Cleaning up a failed claim

`claimcleanup` follows a claimed pod after failed specialization,
or an Istio target that must retire before the next claim.
A replacement can take the name before the first delete or during a retry.
Each delete must retain the UID of the observed pod.
If the UID changes, Istio must stop and list the targets again on the next request.

The model permits one transient failure or one lost response.
It treats an accepted deletion as removal and excludes termination grace and Service propagation.
`TestFailedClaimCleanup` checks cancellation and retries.
`TestIstioClaimCleanupConflict` checks that a conflict stops specialization.

## Publishing a specialized pod

`podpublish` starts after specialization, with the worker holding the original pod UID.
An exclusive claim sets the `fission.io/serve-pending` annotation.
The worker tests the UID and pending annotation before it adds the address and routing label.
Publication and drain each remove the annotation in the same operation as the label change.
A shared pod skips exclusive claims and idle drainage, so only its UID guards publication.

The model includes a transient failure and a retry after a lost response.
It excludes persistent API failures, restarts and older executors that lack these checks.
`TestPublishPod` covers a replacement and a drain between attempts.
`TestDrainPodIdentity` checks that the reaper revokes publication when it removes the label.

## Service adoption after downtime

`serviceadoption` starts with one headless Service listed by the new executor.
It checks that startup keeps a live Service, removes a confirmed orphan,
and leaves a Service unchanged if an owner lookup fails.
A concurrent update or replacement invalidates both writes.
The model treats owner identity as a single lookup.
It excludes further owner changes, retries and startup with adoption disabled.

`TestAdoptFunctionServices` checks owner identity across namespaces and preserves a pinned generation.
`TestPoolWarmSurvival` checks a live Service and a missing version across an executor rollout.

## Executor startup and orphan cleanup

`adoptpass` models two independent executor types with adoption enabled.
Each has a live object and an orphan with the previous instance ID.
A failed list or update leaves both objects with that ID.
`KeepLive` checks that the sweep preserves the live object.
`NoLateCleanup` prevents a new sweep after cancellation.
`NoLateReady` checks that shutdown clears readiness even if cache sync finishes late.
`Independent` requires a successful type to reach cleanup under fair scheduling while leadership lasts.
The model treats cancellation and cleanup admission as atomic events.
It excludes API requests already in flight, individual delete failures and subsequent restarts.
See `TestIncompleteAdoption`, `TestPoolAdoptionCompleteness` and `TestExecutorStartupCancellation`.

- `adoptpass-partial.cfg` sweeps after incomplete adoption and violates `KeepLive`.
- `adoptpass-cancel.cfg` starts cleanup after cancellation and violates `NoLateCleanup`.
- `adoptpass-sync.cfg` leaves readiness set after shutdown and violates `NoLateReady`.

## Provisioner leadership handoff

`warmhandoff` models one outgoing executor, a timer and a warmup worker.
The timer can fire before shutdown and reach its callback after shutdown.
`NoLateEntry` prevents that callback from starting work.
A callback already reading a Function must verify its schedule again under the function lock.
`NoRevival` checks that a retired schedule cannot start another worker.

`NoLateWrite` checks that a cancelled worker discards its result.
`Drained` requires admitted callbacks and workers to finish before the old provisioner returns.
The successor represents a process starting after a graceful shutdown.
The model assumes cooperative cancellation and excludes lease expiry during a network partition and writes already submitted to Kubernetes.
`TestProvisionerLeaderHandoff` runs two provisioners against shared fake clients.
`TestProvisionerJoinsFiredCallback` delays an API response across cancellation.

## Provisioner workers during a schedule change

`warmup` follows a single worker slot across two enabled intervals.
A job admitted in the first interval can still be running when the second interval starts.
It keeps its slot until completion, but disabling provisioning revokes its permission to label a pod.
The worker and cleanup serialize their writes under the same function lock.
The cleanup action reads the live label because the informer can lag a successful write.

`Bounded` limits running jobs, and `CurrentLabel` rejects a label from a previous interval.
`KeepReplacement` checks that a late write cannot label a replacement pod.
`CurrentStatus` checks status retries against changes in function UID or generation.
The model assumes successful API operations and a single provisioner.
It does not model clock skew, multiple replicas or the interval between separate Kubernetes resource writes.
`TestProvisionerWarmupLifecycle` and `TestProvisionerStaleStatus` cover the worker and status paths.
`TestProvisionerCleanupRetry` also injects a failed pod patch and repeats reconciliation.

## Deployment cache hits

`deployhit` checks a cached address with Service and Deployment references.
A hit needs both original objects, an address and an available deployment.
Each object must still have its recorded UID and be free of a deletion timestamp when read.
The model checks the two observations separately.
A later change can still invalidate the address.

## Function and version deletion

`objectteardown` examines a single object at a name shared with a matching object of another kind.
The worker must check the identity labels for each kind, including when a list fails and the worker reads a known name.
The model assumes that the controller sets the identity labels and that a Function supplies its own version label.
The worker can encounter one concurrent replacement, ownership change or deletion.
The model checks the UID and resource version independently to expose a missing precondition.
It assumes that the initial function or version selector is current.
It does not model a second publication of the same version name before selection.

## Deployment scale-up

`scalestart` models a cold start that requests a minimum replica count and a function update that preserves the count.
One concurrent status write, scale change, deletion or replacement can race the operation.
A scale retry reads the same deployment again and stops when the count already meets the minimum.
A lost or terminating deployment must leave the create path without triggering cleanup by name.
The model treats a successful readiness observation as immediate and checks its identity.
It does not model controller latency or repeated conflicts.

## Expected failures

- `adoptpass-partial.cfg` sweeps after incomplete adoption and violates `KeepLive`.
- `adoptpass-cancel.cfg` starts cleanup after cancellation and violates `NoLateCleanup`.
- `adoptpass-sync.cfg` leaves readiness set after shutdown and violates `NoLateReady`.
- `deployhit-checkaddress.cfg` returns a hit with no address and violates `Address`.
- `deployhit-requirepair.cfg` accepts an incomplete pair of object references and violates `Complete`.
- `deployhit-matchuid.cfg` accepts a replacement with the same name and violates `Identity`.
- `deployhit-checkdeletion.cfg` accepts an object pending deletion and violates `Active`.
- `objectteardown-kind.cfg` uses a Service match to select a different kind and violates `SelectedKind`.
- `objectteardown-fallback.cfg` trusts a cached name without checking labels and violates `SelectedKind`.
- `objectteardown-labels.cfg` lets custom metadata replace identity labels and violates `SelectedKind`.
- `objectteardown-uid.cfg` removes the UID check and violates `SameObject`.
- `objectteardown-version.cfg` ignores an ownership change on the same object and violates `SameOwner`.
- `scalestart-scaleversion.cfg` scales from a stale deployment read and violates `PreserveScale`.
- `scalestart-specversion.cfg` writes a stale replica count with a function update and violates `PreserveScale`.
- `scalestart-checkminimum.cfg` ignores a higher replica count after a conflict and violates `PreserveScale`.
- `scalestart-checkowner.cfg` retries against a replacement deployment and violates `Owned`.
- `scalestart-checkready.cfg` accepts a replacement during the availability wait and violates `ReadyOwner`.
- `scalestart-safeexit.cfg` allows cleanup by name after the deployment disappears and violates `NoCleanup`.
- `idlescale-touch.cfg` ignores a tap during the deployment read and violates `S1StillIdle`.
- `idlescale-replace.cfg` accepts an unrelated deployment under the same name and violates `S2SameDeployment`.
- `idlescale-blind.cfg` overwrites an intervening change and violates `S3NoLostUpdate`.
- `poollifecycle-zero.cfg` creates a disabled pool and violates `NoDisabledPool`.
- `poollifecycle-stale.cfg` keeps an old Environment cached and violates `CurrentCache`.
- `poollifecycle-early.cfg` skips an existing image pool and violates `OnlyCurrentImage`.
- `poollifecycle-late.cfg` admits an outdated request and violates `NoStaleRequest`.
- `envdispatch-error.cfg` treats an API error as deletion and violates `ConfirmedDelete`.
- `envdispatch-miss.cfg` overwrites the previous image during verification and violates `NoLostImage`.
- `envdispatch-replace.cfg` forgets to retire the previous UID and violates `NoOrphan`.
- `envdispatch-failure.cfg` saves an unsuccessful update and violates `LastSuccess`.
- `poolownership-queue.cfg` trusts a stale queue entry and violates `ClaimOwnPool`.
- `poolownership-env.cfg` ignores the Environment UID and violates `ReapUnused`.
- `poolownership-image.cfg` ignores the image hash and violates `ReapUnused`.
- `poolownership-error.cfg` treats a failed list as empty and violates `KeepUncertain`.
- `poolclaim-double.cfg` lets two readers claim one warm pod and violates `C1SingleClaim`.
- `poolclaim-stale.cfg` lets a stale patch claim a replacement pod and violates `C2SameIncarnation`.
- `readyqueue-blocking.cfg` waits for a pod after cancellation and violates `Q1Cancelable`.
- `readyqueue-cancel.cfg` loses the signal when its owner cancels and violates `Q2Reachable`.
- `readyqueue-batch.cfg` leaves the second queued key unreachable and violates `Q2Reachable`.
- `readyqueue-extra.cfg` signals every insertion while another consumer owns the signal and violates `Q3Exclusive`.
- `watchreplace-run.cfg` misses a replacement WorkflowRun and violates `ObserveCreation`.
- `watchreplace-build.cfg` misses a replacement Package with unchanged content and violates `ObserveCreation`.
- `watchreplace-publish.cfg` misses a ready replacement and violates `ObserveCreation`.
- `watchreplace-version.cfg` skips a replacement FunctionVersion and violates `ObserveCreation`.
- `watchreplace-finalizer.cfg` ignores deletion without a generation change and violates `ObserveDeletion`.
- `watchreplace-tenant.cfg` admits updates outside the tenant set and violates `Scoped`.
- `watchreplace-all.cfg` admits routine status writes and violates `Quiet`.
- `pooldefault-routerdefault.cfg` bypasses a warm endpoint and violates `WarmLocal`.
- `pooldefault-executordefault.cfg` rejects a valid cold start and violates `Accepted`.
- `pooldefault-releasedefault.cfg` leaks an executor slot and violates `Balanced`.
- `pooldefault-watchdefault.cfg` skips configuration refresh and violates `Rotated`.
- `snapshotrefs-lookup.cfg` skips snapshot lookup and violates `Updated`.
- `snapshotrefs-verifyowner.cfg` accepts a previous owner and violates `Owner`.
- `snapshotrefs-filtergeneration.cfg` recycles unrelated generations and violates `Scoped`.
- `deployrefresh-useownerns.cfg` reads the workload namespace and violates `Updated`.
- `deployrefresh-usemain.cfg` adds a container for the environment name and violates `Topology`.
- `deployrefresh-keepimage.cfg` resets the selected image and violates `Runtime`.
- `deployrefresh-checkidentity.cfg` updates a replacement and violates `Scoped`.
- `deployrefresh-checkrevision.cfg` overwrites a concurrent change and violates `ConcurrentEdit`.
- `deploymarker-includedigest.cfg` misses a change with an equal sum and violates `RollOnChange`.
- `deploymarker-stableorder.cfg` changes the marker on replay and violates `NoFalseRoll`.
- `deploymarker-stamponcreate.cfg` omits the initial marker and violates `NoFalseRoll`.
- `deploymarker-stamponrefresh.cfg` drops the marker during refresh and violates `NoFalseRoll`.
- `configwatch-listenearly.cfg` misses an update before election and violates `NoLostChange`.
- `configwatch-drain.cfg` drops pending keys at election and violates `NoLostChange`.
- `configwatch-leaderonly.cfg` lets a standby refresh pods and violates `SingleWriter`.
- `configwatch-watchadds.cfg` drops a replacement after deletion and violates `NoLostChange`.
- `configwatch-ignoreinitial.cfg` queues the initial list and violates `NoStartupRoll`.
- `configadopt-capturebefore.cfg` records a later revision during publication and violates `Fresh`.
- `configadopt-comparerevision.cfg` adopts a stale pod and violates `Fresh`.
- `configadopt-selectsnapshot.cfg` checks the wrong generation and violates `KeepWarm`.
- `configadopt-rejectunknown.cfg` trusts a missing stamp and violates `Verified`.
- `refreshretry-retryfailure.cfg` drops failed work and violates `Fresh`.
- `refreshretry-remembersuccess.cfg` repeats a successful refresh and violates `Once`.
- `refreshretry-checkrevision.cfg` skips a newer revision and violates `Fresh`.
- `poolrotate-matchenvironment.cfg` leaves a pinned pod on the old configuration and violates `Fresh`.
- `poolrotate-matchuid.cfg` recycles a different Function with the same name and violates `Isolated`.
- `poolrotate-checkpoduid.cfg` deletes a replacement pod and violates `Preserved`.
- `coldowner-recheck.cfg` accepts a stale load and violates `Generation`.
- `coldowner-matchuid.cfg` accepts a replacement Function and violates `Owner`.
- `coldowner-checkversion.cfg` accepts a retired version and violates `Snapshot`.
- `coldowner-permitpinned.cfg` rejects a retained snapshot and violates `Available`.
- `envroll-retry.cfg` acknowledges a failed function read or deployment write and violates `Converged`.
- `envroll-checkgeneration.cfg` skips a rollback to the last successful image and violates `Converged`.
- `envroll-skipcurrent.cfg` rewrites a deployment already on the target image and violates `NoRepeat`.
- `envroll-protectscale.cfg` overwrites a concurrent scale operation and violates `ScaleSafe`.
- `envroll-copydefaults.cfg` applies a function override to shared defaults and violates `Isolated`.
- `envscope-resolvebuild.cfg` looks up the environment with an empty namespace and violates `BuildScope`.
- `envscope-resolvedelete.cfg` allows deletion despite a local reference and violates `InUse`.
- `envscope-resolvewatch.cfg` skips a local function during an image update and violates `Coverage`.
- `envscope-checklive.cfg` updates a function that changed after the list and violates `Current`.
- `envscope-retrylist.cfg` treats a failed list as a successful update and violates `Coverage`.
- `claimcleanup-uid.cfg` deletes a replacement and violates `KeepReplacement`.
- `claimcleanup-retry.cfg` loses the UID on a retry and violates `KeepReplacement`.
- `claimcleanup-transient.cfg` abandons a failed delete and violates `RetireClaim`.
- `claimcleanup-conflict.cfg` claims after a conflict and violates `NoAmbiguousClaim`.
- `podpublish-uid.cfg` writes to a new pod with the same name and violates `LeaveReplacement`.
- `podpublish-pending.cfg` skips the pending check and violates `StayDrained`.
- `podpublish-clear.cfg` leaves publication pending after drain and violates `StayDrained`.
- `podpublish-retry.cfg` omits the UID on retry and violates `LeaveReplacement`.
- `serviceadoption-blind.cfg` adopts an orphan and violates `RetireOrphan`.
- `serviceadoption-sweep.cfg` deletes after a failed lookup and violates `PreserveUnknown`.
- `serviceadoption-delete.cfg` deletes a newer revision and violates `ProtectNewer`.
- `serviceadoption-stamp.cfg` adopts a newer revision and violates `ProtectNewer`.
- `servicepublish-debounce.cfg` suppresses the new generation and violates `NewGenerationScheduled`.
- `servicepublish-stale.cfg` trusts a late request after cleanup and violates `NoResurrection`.
- `servicepublish-overlap.cfg` lets cleanup finish during a write and violates `NoResurrection`.
- `servicepublish-failure.cfg` drops the newer claim on failure and violates `PreserveNewer`.
- `servicepublish-late.cfg` runs an obsolete job after a newer write and violates `MonotoneSelector`.
- `poolplacement-tenant.cfg` searches the default workload namespace for a tenant pod and violates `PodFound`.
- `poolplacement-reference.cfg` uses an omitted reference namespace and violates `ServicePlaced`.
- `poolplacement-owner.cfg` ignores a new Function UID before the read and violates `KeepReplacement`.
- `poolplacement-race.cfg` deletes a Service that changed after the read and violates `KeepReplacement`.
- `warmhandoff-gate.cfg` admits a queued callback after shutdown and violates `NoLateEntry`.
- `warmhandoff-retired.cfg` accepts a retired schedule after a delayed read and violates `NoRevival`.
- `warmhandoff-cancel.cfg` publishes a late result and violates `NoLateWrite`.
- `warmhandoff-join.cfg` returns while work is active and violates `Drained`.
- `warmup-count.cfg` forgets an occupied slot during disable and violates `Bounded`.
- `warmup-epoch.cfg` permits an old worker to restore a label and violates `CurrentLabel`.
- `warmup-cache.cfg` misses a recent label during cleanup and violates `CurrentLabel`.
- `warmup-pod.cfg` labels a replacement pod and violates `KeepReplacement`.
- `warmup-status.cfg` reports readiness for another function revision and violates `CurrentStatus`.
- `podcleanup-stale.cfg` skips eviction when the informer no longer sees the pod and violates `RetireRoute`.
- `podcleanup-queue.cfg` reads the target UID from the informer after reuse and violates `KeepTarget`.
- `podcleanup-cache.cfg` evicts a replacement service and violates `KeepService`.
- `podcleanup-delete.cfg` deletes by name and violates `KeepPod`.
- `podcleanup-drop.cfg` drops a transient failure and violates `FinishCleanup`.
- `pooladopt-deployment.cfg` publishes into the deployment cache and violates `D1ClaimedPodsReachable`.
- `pooladopt-early.cfg` stamps an unresolved pod and violates `D1ClaimedPodsReachable`.
- `pooladopt-reset.cfg` clears a concurrent request and violates `D2NoFalseIdle`.
- `pooladopt-charge.cfg` counts adoption as a request and violates `D3NoPhantomRequest`.
- `leaderreserve-leak.cfg` skips cleanup after leadership loss and violates `L1NoLeak`.
- `leaderreserve-foreign.cfg` decrements without ownership and violates `L2NoForeignRelease`.
- `poolhandoff-extra.cfg` allows one extra send and violates `P1PodCapacity`.
- `poolhandoff-block.cfg` allows cancellation to strand a sender and violates `P2CancelableSend`.
