# RFC protocol specs (TLA+)

Machine-checked models of the genuinely concurrent protocols in the RFC-0021…0027 feature set.
The specs are the design source of truth for these protocols: change the protocol → change the spec → TLC must pass before implementation follows.

| Spec | Models | For |
|------|--------|-----|
| `queue.tla` | Queue lease/settle lifecycle: visibility timeout, re-lease, epoch-guarded ack/nack/kill | RFC-0021 `Queue`, RFC-0024 dispatcher |
| `workflowfold.tla` | CAS-append event-log fold: racing reconcilers, crash/replan, retries, cancel, terminal stability | RFC-0021 `EventLog`, RFC-0022 engine |
| `workflowbranch.tla` | Parallel-region protocol: concurrent branches over one CAS log, join discipline (unique, all-branches-ok), fail-fast, nothing-after-join | RFC-0022 phase 3 Parallel/Map |
| `eventlogsub.tla` | Topic subscription: AppendAny publishers, overlapping consumers with a version-CAS KV cursor, poison→ErrorTopic, min-cursor retention | RFC-0027 statestore MQ provider |
| `quota.tla` | Keyspace quota under concurrent writers: check-then-act vs atomic reserve+commit against a `MaxKeys` budget | RFC-0023 `statesvc` scoped KV quota (invariant S3) |
| `aliasgc.tla` | Retention-GC vs alias-create race: two-phase sweep, delete-time alias re-check | RFC-0025 versions/aliases GC (invariants V2/V3) |
| `routeowner.tla` | Function replacement and pinned route ownership | RFC-0013 and RFC-0025 |
| `aliasowner.tla` | Alias resolution across Function replacement | RFC-0025 |
| `aliasrefresh.tla` | Sticky keys and replacement alias weights on both listeners | RFC-0013 and RFC-0025 |
| `funcdispatch.tla` | Function deletion, backend transitions and finalizer retries | Executor |
| `poolreplay.tla` | Repeated Function events after pod adoption | Pool manager |
| `aliasdrift.tla` | Environment changes during alias resolution | RFC-0025 |
| `poolenv.tla` | Consistent environment reads during specialization and deployment updates | Pool manager |
| `pooldeployment.tla` | Pool Deployment updates, adoption and deletion | Pool manager |
| `poolselector.tla` | Immutable selectors for plain and per-image pools | Pool manager |
| `asyncpin.tla` | Async delivery during a version route miss | Router |
| `imageadoption.tla` | Idle image Deployments after executor restart | RFC-0012 pool manager |
| `addressowner.tla` | Router address publication and concurrent resolution across Function changes | RFC-0002, RFC-0025 |
| `aliasresult.tla` | Recovering a committed promotion or rollback | CanaryConfig, RFC-0025 |
| `canarystep.tla` | Canary traffic and status decisions during concurrent updates | CanaryConfig, RFC-0025 |
| `endpointadmission.tla` | Per-pod admission across slice removal, delayed picks and reappearance | RFC-0002 router |
| `endpointreplay.tla` | Namespace readiness and slice ownership after label updates | RFC-0002 and RFC-0028 router |
| `slicehandoff.tla` | Entry lifetime across concurrent Add and Delete handlers | RFC-0002 router |
| `streamstart.tla` | Cold start deadlines for streaming requests | Router |

## RFC-0024 async dispatcher

The dispatcher's settle matrix maps onto `queue.tla` directly: a 2xx delivery is `Ack`, a permanent 4xx is `Kill`, and a 5xx / timeout / transport error is `Nack` (which the model dead-letters once the attempt budget is spent).
Its invariants A2/A3/A4 are the model's I1/I2/I3 — settled-exactly-once, current-lease-decides (the epoch guard), and honest dead-letter — so the dispatcher inherits them rather than re-proving them.
MaxAge expiry is an immediate `Kill`, which the model already covers; the age clock itself is not simulated (it is checked in the `testing/synctest` layer instead, per the simplifications below).

## Running TLC

Requires Java 11+ and `tla2tools.jar` from the official release (https://github.com/tlaplus/tlaplus/releases).

```sh
java -jar tla2tools.jar -deadlock -config queue.cfg queue.tla
java -jar tla2tools.jar -deadlock -config workflowfold.cfg workflowfold.tla
java -jar tla2tools.jar -deadlock -config eventlogsub.cfg eventlogsub.tla
```

`hack/run-tlc.sh` (the CI `tlc` job) runs all of the above plus the negative models.
`-deadlock` disables deadlock reporting — the models intentionally quiesce (all messages settled / run terminal) rather than loop forever.

For offline checks, run `./hack/run-tlc.sh --jar /path/to/tla2tools.jar`.
The script checks the local copy against the same SHA-256 digest as the download.
For each `.tla` file it runs the `.cfg` file with the same base name.
For each model with negative controls, add a matching `.checks` file.
Each line names a configuration without its extension and the invariant that must fail.
For example, `endpointadmission.checks` contains `endpointadmission-reset:A1PodLimit`.
Keep the model name before the first hyphen.
The runner reads the control files before starting TLC and uses a separate state directory for each configuration.
The script fails if a configuration has no result in the new trace directory.
You can combine `--jar` with `--specular` and `--trace-dir`.

### Inspect counterexamples with Specular

Run `./hack/run-tlc.sh` from the repository root for the same checks as CI.
To see which actions break an invariant, add `--specular` with the path to a trusted [Specular checkout](https://github.com/specular-org/Specular).
This option runs the checkout's Python trace reader locally.
It does not start the agent pipeline.
Use Python 3.10 or later.
The following example pins the revision used for these checks.

```sh
work=$(mktemp -d)
git clone --quiet --no-checkout https://github.com/specular-org/Specular.git "$work/Specular"
git -C "$work/Specular" checkout --quiet --detach 49a48a6ad1a7c727588fb9e71548cb6d60dcc7b0
./hack/run-tlc.sh --specular "$work/Specular" --trace-dir "$work/traces"
```

The optional `--trace-dir` path must be new.
It keeps one TLC log per configuration, even when a check fails.
Omit it to remove the logs when the script exits.

To investigate a new interleaving, model the competing operations and state which inputs are bounded.
Keep a configuration that removes just the proposed guard.
Check that TLC reports the intended invariant and reproduce the action sequence in Go.
Run both configurations and the regression test after changing the implementation.
A passing model covers only the behavior represented in its state space.

## The negative models

```sh
java -jar tla2tools.jar -deadlock -config queue-unguarded.cfg queue.tla
java -jar tla2tools.jar -deadlock -config eventlogsub-blindwrite.cfg eventlogsub.tla
java -jar tla2tools.jar -deadlock -config quota-nonatomic.cfg quota.tla
java -jar tla2tools.jar -deadlock -config aliasgc-norecheck.cfg aliasgc.tla
```

are **expected to fail** — each documents why a guard exists:

- `queue-unguarded.cfg` checks the queue with `EpochGuard = FALSE` (settles keyed by message id alone, no lease-epoch check) and TLC produces the counterexample trace — a slow dispatcher's stale Kill dead-letters a message whose newer delivery already succeeded (`NoSuccessfulDeadLetter` violated).
  This is the documented reason the Postgres driver's settle statements must be guarded on the epoch column (`... WHERE id = $1 AND epoch = $2`), not the id alone.
- `eventlogsub-blindwrite.cfg` checks the topic subscription with `CasGuard = FALSE` (cursor commits as blind last-writer-wins Sets) and TLC finds the leadership-overlap trace — a consumer holding an older cursor view commits its smaller progress over a newer commit and regresses the cursor (`CursorMonotonic` violated).
  This is the documented reason RFC-0027's cursor writes must be KV version-CAS (`SetOptions.IfVersion`), not blind `Set`s.
- `quota-nonatomic.cfg` checks the keyspace quota with `AtomicQuota = FALSE` (the budget check and the counter increment are separate steps) and TLC finds the check-then-act trace — two writers both observe `count < MaxKeys`, both pass the check, and both commit past the budget (`QuotaNeverExceeded` violated).
  This is the documented reason RFC-0023's `statesvc` must enforce `MaxKeys` / the namespace byte budget with an atomic counter operation (a KV CAS or a counted transaction), not a plain read-check-then-write.
- `aliasgc-norecheck.cfg` checks the alias/GC race with `RecheckGuard = FALSE` (retention GC deletes on the snapshot its sweep took) and TLC finds the interleaving where an alias-create commits between GC's scan and its delete, stranding the alias on a deleted version (`NoDanglingAlias` violated).
  This is the documented reason RFC-0025's retention GC must re-check alias references inside the delete step (or gate delete on an alias-held finalizer/ownerRef), not act on the start-of-sweep snapshot.

## Scope and honesty

- The specs check **safety** on small bounds (1–2 messages, 2 dispatchers/reconcilers, 2 steps, 2 attempts, short clocks); protocol bugs of this shape almost always show up at tiny sizes.
- Liveness (every message eventually settles, every run eventually terminates) is deliberately left to the deterministic-simulation and `testing/synctest` layers described in each RFC's "Invariants & verification" section — bounded-clock TLC liveness adds noise for little insight here.
- The models simplify: single queue, linear workflows (no parallel/map), no MaxAge expiry, integer backoff of one tick; `eventlogsub` collapses a poison event's retry loop into its terminal ErrorTopic handling, models one subscription (per-subscription cursors are independent; min-cursor across subscriptions only tightens the trim bound), and leaves the age/size retention backstop out of the green model (it is documented loss by design).
- Read-page shape is not modeled: `eventlogsub` delivers per event, so a consumer's `Read` batch size — and the byte-bounded page of the optional `statestore.BoundedEventLog` (`ReadBounded`, used by the `statesvc` eventlog read route) — is a batching detail.
  The contract that keeps this honest is functional, not concurrent, and lives in the driver conformance suite: every non-empty page carries at least one event, and consumers stop on an empty page, never on a short one, so paging by `Seq` always makes progress and skips nothing.
- Per-request byte limits (`MaxValueBytes` and its admission ceiling, the eventlog append payload budget, the read page budget) are per-write or per-request checks with no shared counter, so `quota.tla` does not model them; only the `MaxKeys` counter race is a concurrency claim.
  Extend the model first when implementing the features that break these simplifications (e.g. parallel branches in RFC-0022 phase 2).

## CI

The `tlc` job runs all models with the pinned TLC release.
CI checks the expected invariant for each negative control.
Specular is optional and runs locally.

## Route ownership after Function replacement

`routeowner` starts with live and pinned routes.
The Function disappears or a replacement takes its name at the same generation.
An event or a resync must refresh both live handlers and remove the old version and alias routes.
A suffix already registered for the new UID must survive the old owner's cleanup.

The model assumes a settled informer snapshot for each pass.
It excludes concurrent writes during the pass and the time before the mux swap.
`TestRouteFunctionRecreation` covers deletion, combined events and resync.
`TestReplaceSameGenerationHandlers` checks handler swaps.
`TestOwnedFunctionKeepsNewSuffix` checks the ordering of route registration and cleanup.

- `routeowner-public.cfg` keeps the old trigger handler and violates `PublicCurrent`.
- `routeowner-internal.cfg` keeps the old internal handler and violates `InternalCurrent`.
- `routeowner-pin.cfg` projects an old snapshot onto the replacement and violates `DropPin`.
- `routeowner-suffix.cfg` leaves an old internal route and violates `DropSuffix`.
- `routeowner-fresh.cfg` removes a replacement's route and violates `KeepFresh`.

## Version ownership during alias resolution

`aliasowner` starts with a name or digest pin to version 9 of Function A.
Function B reuses the name and has version 1 with the same digest.
The model also checks deletion without replacement.
A positive resolution must belong to the live Function.
A digest pin must find B's version even when A's sequence number is higher.
A failed lookup retains the previous version name with a false condition.
The model assumes a successful reconciliation after each delivered event.
It excludes secondary traffic weights and garbage collection.
`TestAliasResolutionAfterFunctionReplacement` covers both pin types.
`TestAliasOwnerAppears` checks the Function watch mapping.
`TestRouteFunctionRecreation` checks a retained snapshot on a cluster.

- `aliasowner-name.cfg` accepts a stale name pin and violates `Owned`.
- `aliasowner-digest.cfg` selects a higher sequence from the old Function and violates `Owned`.
- `aliasowner-watch.cfg` misses the owner change and violates `Owned`.

## Refreshing alias handlers

`aliasrefresh` keeps both version snapshots fixed.
It varies the live Function's sticky key and the UID of an alias whose replacement changes the traffic split.
Both listeners must use the current settings after event processing or a full resync.
The model assumes successful cache reads and one settled change.
It excludes overlapping reconciles, hash collisions, and request scheduling.
`TestAliasHandlerRefresh` exercises both update paths.
`TestAliasStickyStability` switches the live query parameter on a cluster with two keys that select different versions.

- `aliasrefresh-cascade.cfg` omits the internal alias update on a Function event and violates `StickyCurrent`.
- `aliasrefresh-sticky.cfg` ignores the live generation and violates `StickyCurrent`.
- `aliasrefresh-internal.cfg` ignores alias replacement on the internal listener and violates `SplitCurrent`.
- `aliasrefresh-public.cfg` ignores alias replacement on the public listener and violates `PublicCurrent`.

## Function deletion

The `funcdispatch` model follows one Function key after a successful reconcile.
A cache miss requires API confirmation before cleanup.
Failed cleanup must leave enough information to retry.
If an executor switch and deletion arrive together, both owners must finish cleanup before finalizer release.
A retry must preserve a replacement UID's finalizer.
If deletion starts while an operator disables finalizers, the pending deletion still requires cleanup.
The model checks decisions within one executor lifetime.
It treats backend success as complete cleanup and excludes individual Kubernetes writes and eventual retry scheduling.
See `TestFunctionCacheMiss`, `TestFunctionCleanupRetry`, `TestFunctionDeleteAfterSwitch`,
`TestFunctionFinalizerReplacement` and `TestFunctionFinalizerDrain`.

- `funcdispatch-miss.cfg` accepts a cache miss as proof of deletion and violates `LivePreserved`.
- `funcdispatch-retry.cfg` forgets a failed cleanup target and violates `RetryPossible`.
- `funcdispatch-switch.cfg` skips the previous backend and violates `ReleasedClean`.
- `funcdispatch-uid.cfg` removes a replacement's finalizer and violates `ReplacementProtected`.
- `funcdispatch-drain.cfg` ignores a concurrent deletion and violates `DrainSafe`.

## Pool manager replay

`poolreplay` starts with one adopted pod of the current generation.
It checks that a repeat observation keeps the pod warm.
A generation change or a separate configuration refresh must recycle the pod.
The model excludes alias retention and assumes a stable Function UID.

- `poolreplay-blind.cfg` refreshes on every repeat observation and violates `ReplaySafe`.

## Alias resolution and environment changes

`aliasdrift` checks both orders of an environment update and the first resolved target reaching the alias cache.
A name pin permits the environment watch to enqueue immediately from the spec.
A digest pin requires another reconciliation when the resolved name becomes visible.
Once both events arrive and the queue drains, the alias must report the changed generation.
The model separately checks that an outdated status patch cannot overwrite a concurrent target edit.
It assumes a visible version snapshot, successful cache reads and delivery of both events.
It excludes permanent watch failures and changes to multiple environments.

- `aliasdrift-name.cfg` ignores the named target until resolution reaches the cache and violates `NameMapped`.
- `aliasdrift-target.cfg` drops a digest resolution event and violates `Converged`.
- `aliasdrift-patch.cfg` accepts a stale status patch and violates `CurrentWrite`.

## Pool Environment snapshots

`poolenv` checks that a specialization uses one Environment revision from pod selection through cache publication.
An update can publish a new revision for the next request.
Building a pod template must leave the shared Environment annotations intact.
The model covers one update and one specialization.
It assumes callers do not mutate a published Environment.

- `poolenv-reload.cfg` reads a different environment after pod selection and violates `E1OneEnvironment`.
- `poolenv-alias.cfg` writes template annotations into the shared environment and violates `E2NoTemplateWrites`.

## Pool Deployment changes

`pooldeployment` checks one writer and one competing change to a Deployment.
A status change may have advanced the resource version since pool creation.
The pool manager reads the current Deployment, checks its identity and sends its resource version with the update.
A failed write leaves the previous environment active.
Deletion checks the UID because a replacement can reuse the name.
The model assumes atomic Kubernetes requests.
The fake-client tests also check finalizers and the environment and image labels on startup adoption.
Run `go test -race -run TestPoolDeployment ./pkg/executor/executortype/poolmgr`.

- `pooldeployment-adopt.cfg` accepts a replacement before the write and violates `P1KeepReplacement`.
- `pooldeployment-delete.cfg` deletes by name alone and violates `P1KeepReplacement`.
- `pooldeployment-blind.cfg` overwrites a concurrent update and violates `P2NoLostWrite`.
- `pooldeployment-cached.cfg` reuses a stale resource version and violates `P3CurrentRead`.
- `pooldeployment-error.cfg` publishes an unsuccessful update and violates `P4PublishOnSuccess`.

## Pool selectors

The `poolselector` model checks one Environment with a plain pool and two possible image hashes.
It checks that label edits preserve the selector and that the pod template still matches it.
New plain pools exclude image pods even when the Environment has a reserved hash label.
Legacy Deployments keep their original selectors until recreation.
This pins any user labels in those selectors on warm pods and leaves legacy plain selectors broad.
The model excludes controller timing and assumes valid initial pool identity.
See `TestPoolSelector`, `TestLegacyPoolSelector`, and the Kubernetes test `TestEnvPoolsizeUpdate`.

- `poolselector-mutable.cfg` includes editable labels in a new selector and violates `Immutable`.
- `poolselector-overlap.cfg` lets a new plain pool select image pods and violates `Isolated`.
- `poolselector-legacy.cfg` replaces a legacy selector during an update and violates `Immutable`.
- `poolselector-hash.cfg` copies an Environment image hash into a plain pod and violates `Routing`.

## Async version pins

`asyncpin` models one queued call to v1 after the live function moves to v2.
A router can miss the v1 route while v1 still exists.
Only a marked route miss and a direct API read that confirms deletion permit a call to v2.
A live version or a failed read keeps the pin for retry.
The model checks one retry after recovery and assumes version names are stable.
It excludes ambiguous network failures after execution.

- `asyncpin-miss.cfg` treats a route miss as deletion and violates `Pinned`.
- `asyncpin-error.cfg` falls back after a failed read and violates `Pinned`.
- `asyncpin-marker.cfg` retries a function-generated 404 on v2 and violates `SingleCall`.

## Idle image pools after restart

The `imageadoption` model starts after an executor adopts one OCI Deployment
or fails to delete an idle one.
A failed deletion closes the old queue and leaves the Deployment eligible for a later scan.
The first request can attach it to a live pool before or after registration for cleanup.
The pool manager serializes attachment and idle scans.
A concurrent writer can still replace the Deployment or change its owner during a scan.
The model checks ownership and the outcome of a completed scan with at most one transient failure.
It assumes a successful pod list and excludes API outages, missed ticks and pod cache lag.
See `TestImageDeploymentAdoption`, `TestImagePoolDeleteRetry` and `TestPoolDeploymentTerminating`.

- `imageadoption-orphan.cfg` discards an idle Deployment after a failed delete and violates `ReclaimIdle`.
- `imageadoption-lost.cfg` omits registration after restart and violates `ReclaimIdle`.
- `imageadoption-attached.cfg` ignores the first request and violates `KeepAttached`.
- `imageadoption-blind.cfg` deletes after replacement or ownership change and violates `KeepForeign`.
- `imageadoption-drop.cfg` abandons cleanup after one failure and violates `ReclaimIdle`.

## Router address ownership

`addressowner` models one namespace and name with two UIDs, two generations and a pinned version.
A handler can hold generation one while a fresh read selects generation two.
A pinned caller can arrive while the live lookup is in progress.
A delayed invalidation can follow a replacement.
The address must be stored under the identity actually sent to the executor.
A replacement cannot reuse the previous address or lose its entry to the previous owner.
A pinned follower must find its own result after successful publication.
The model assumes successful RPCs and excludes cache expiry, pool admission and network errors.
`TestAddressOwnerReplacement`, `TestAddressOwnerPinnedFlight` and `TestAddressOwnerRefresh` cover these cases in Go.

- `addressowner-reuse.cfg` omits UID and violates `NoReuse`.
- `addressowner-evict.cfg` lets a late invalidation erase the replacement and violates `PreserveNew`.
- `addressowner-join.cfg` combines live and pinned lookups and violates `PinnedResult`.
- `addressowner-stale.cfg` refreshes after selecting the cache key and violates `PublishedUnderTarget`.

## Streaming cold starts

`streamstart` models a three-tick cold start and a two-tick classic function timeout.
Canceling specialization discards its progress, so a second attempt with the same deadline also fails.
A streaming request can wait for the pod while the stream watchdog and caller still bound the wait.
Idle expiry, maximum duration and disconnect each occur at tick one in separate scenarios.
The model stops at address resolution and assumes the executor can finish within its own specialization limit.

- `streamstart-splittimeout.cfg` applies the classic timeout to both streaming attempts and violates `StreamProgress`.
- `streamstart-honorparent.cfg` ignores stream cancellation and violates `ParentBound`.
- `streamstart-boundclassic.cfg` drops the classic deadline and violates `ClassicBound`.

## Router endpoint cache

`endpointadmission` separates snapshot selection from the atomic counter increment.
Three readers compete for one slot on one pod in one router replica.
A1 limits active requests and A2 checks the balance of each counter.
A reference held by a snapshot or release must survive deletion of the last slice.
The model treats unused counters as zero and omits garbage collection, executor fallback and cross-replica traffic.

`endpointreplay` permits the store to finish its initial list before either of two Add callbacks completes.
I1 requires delivery of both before readiness.
I2 checks ownership after each completed callback, including updates that remove the function labels.
The model assumes serial delivery and omits reads during an update.

`slicehandoff` checks two namespace handlers that share one function key.
H1 requires a published slice to remain reachable when the previous slice leaves.
The model separates the empty-entry check from the final deletion under the shard lock.
The Go test also covers namespace removal.

Run the corresponding Go regressions with `go test -race -run 'Test(A1|A2|I1|I2|H1)' ./pkg/router/endpointcache`.

- `slicehandoff-detached.cfg` unlocks the shard before locking the entry and violates `H1PublishedSliceReachable`.
- `endpointadmission-reset.cfg` gives a returning pod a new counter while a reader holds the old one, violating `A1PodLimit`.
- `endpointreplay-store.cfg` reports readiness before handler replay, violating `I1ReplayBeforeReady`.
- `endpointreplay-stale.cfg` keeps a slice under its previous key, violating `I2SliceOwner`.

## Recovering an alias decision

`aliasresult` separates the terminal alias update, the history observation and the rollout status patch.
The alias carries a `fission.io/canary-result` annotation identifying the rollout, trigger and resulting alias by UID and generation.
After a restart the controller can recover the decision from the matching terminal alias without shifting traffic again.
A new rollout cannot reuse that decision.
An observer waits for the status patch separately from history.

The model covers one restart and assumes the annotation survives.
It excludes competing rollouts, deliberate annotation edits and weighted HTTPTriggers without aliases.
`Isolated` concerns recovery of the previous decision only.
A new rollout can proceed independently.

## Canary rollout decisions

`canarystep` starts after a metrics query.
A writer can replace the target, edit its spec, start deletion, mark an alias as managed, abort a rollout, or update unrelated metadata.
It can do so before the controller reads the target again or between that read and the write.
A revision conflict returns the controller to the read step.
`CurrentDecision` prevents writes to a changed target.
`Progress` requires a write when only unrelated metadata changed.

The model bounds interference to one write and assumes the API is available.
It checks each target separately.
A rollout, its trigger and its alias cannot be updated in one Kubernetes transaction.
The controller rechecks the dependencies before the target write, but a dependency can still change after that check.
The model excludes process crashes between traffic and status writes.
`TestCanaryChangedTrigger`, `TestCanaryChangedAlias`, `TestCanaryLateStatus` and `TestCanaryStatusConflict` exercise the Go implementation.

- `aliasresult-record.cfg` loses the terminal decision and violates `Recovered`.
- `aliasresult-fence.cfg` reuses another rollout's decision and violates `Isolated`.
- `aliasresult-waitforstatus.cfg` reads pending after alias convergence and violates `Visible`.
- `canarystep-reuse.cfg` accepts a replacement UID and violates `CurrentDecision`.
- `canarystep-edit.cfg` accepts a new generation and violates `CurrentDecision`.
- `canarystep-policy.cfg` ignores a change in eligibility and violates `CurrentDecision`.
- `canarystep-blind.cfg` omits the revision check at commit and violates `CurrentDecision`.
