# RFC protocol specs (TLA+)

These models check concurrent protocols in the router, state store and workflow engine.
The specs are the design source of truth for these protocols: change the protocol → change the spec → TLC must pass before implementation follows.

| Spec | Models | For |
|------|--------|-----|
| `queue.tla` | Queue lease/settle lifecycle: visibility timeout, re-lease, epoch-guarded ack/nack | RFC-0021 `Queue`, RFC-0024 dispatcher |
| `workflowfold.tla` | CAS-append event-log fold: racing reconcilers, crash/replan, retries, cancel, terminal stability | RFC-0021 `EventLog`, RFC-0022 engine |
| `workflowbranch.tla` | Parallel-region protocol: concurrent branches over one CAS log, join discipline (unique, all-branches-ok), fail-fast, nothing-after-join | RFC-0022 phase 3 Parallel/Map |
| `eventlogsub.tla` | Topic subscription: AppendAny publishers, overlapping consumers with a version-CAS KV cursor, poison→ErrorTopic, min-cursor retention | RFC-0027 statestore MQ provider |
| `quota.tla` | Keyspace quota under concurrent writers: check-then-act vs atomic reserve+commit against a `MaxKeys` budget | RFC-0023 `statesvc` scoped KV quota (invariant S3) |
| `aliasgc.tla` | Retention-GC vs alias-create race: two-phase sweep, delete-time alias re-check | RFC-0025 versions/aliases GC (invariants V2/V3) |
| `endpointadmission.tla` | Per-pod admission across slice removal, delayed picks and reappearance | RFC-0002 router |
| `endpointreplay.tla` | Namespace readiness and slice ownership after label updates | RFC-0002 and RFC-0028 router |
| `poolhandoff.tla` | Slot assignment and cancellation during specialization | RFC-0002 executor |

## Pool handoff

Two pending specializations each reserve one of two slots on their pod.
Two callers wait for the remaining slots.
The model follows the first setter while it holds the cache lock.
P1 bounds pod occupancy.
P2 checks that a canceled receiver cannot block the sender.
P3 checks that the setter uses available capacity if a live waiter remains.
The model assumes live callers can receive and omits specialization failure and queue insertion.
Run `go test -race -run 'TestP[123]' ./pkg/executor/fscache` to check these cases in Go.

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

Run the corresponding Go regressions with `go test -race -run 'Test(A1|A2|I1|I2)' ./pkg/router/endpointcache`.

## RFC-0024 async dispatcher

The dispatcher's settle matrix maps onto `queue.tla` directly: a 2xx delivery is `Ack` and a 5xx, timeout or transport error is `Nack` (which the model dead-letters once the attempt budget is spent).
Its invariants A2/A3/A4 are the model's I1/I2/I3 — settled-exactly-once, current-lease-decides (the epoch guard), and honest dead-letter — so the dispatcher inherits them rather than re-proving them.
Permanent 4xx responses and MaxAge expiry use `Kill`, which is outside this model.

## Running TLC

Requires Java 11+ and `tla2tools.jar` from the official release (https://github.com/tlaplus/tlaplus/releases).

```sh
java -jar tla2tools.jar -config endpointadmission.cfg endpointadmission.tla
java -jar tla2tools.jar -config endpointreplay.cfg endpointreplay.tla
java -jar tla2tools.jar -deadlock -config queue.cfg queue.tla
java -jar tla2tools.jar -deadlock -config workflowfold.cfg workflowfold.tla
java -jar tla2tools.jar -deadlock -config eventlogsub.cfg eventlogsub.tla
```

`hack/run-tlc.sh` (the CI `tlc` job) runs all of the above plus the negative models.
`-deadlock` disables deadlock reporting — the models intentionally quiesce (all messages settled / run terminal) rather than loop forever.

## The negative models

```sh
java -jar tla2tools.jar -deadlock -config queue-unguarded.cfg queue.tla
java -jar tla2tools.jar -deadlock -config eventlogsub-blindwrite.cfg eventlogsub.tla
java -jar tla2tools.jar -deadlock -config quota-nonatomic.cfg quota.tla
java -jar tla2tools.jar -deadlock -config aliasgc-norecheck.cfg aliasgc.tla
```

are **expected to fail** — each documents why a guard exists:

- `poolhandoff-extra.cfg` allows one extra send and violates `P1PodCapacity`.
- `poolhandoff-block.cfg` allows cancellation to strand a sender and violates `P2CancelableSend`.
- `endpointadmission-reset.cfg` gives a returning pod a new counter while a reader holds the old one, violating `A1PodLimit`.
- `endpointreplay-store.cfg` reports readiness before handler replay, violating `I1ReplayBeforeReady`.
- `endpointreplay-stale.cfg` keeps a slice under its previous key, violating `I2SliceOwner`.
- `queue-unguarded.cfg` allows a stale settle to decide the outcome during a newer delivery, violating `NoOrphanedCurrentDelivery`.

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

The `tlc` job checks all guarded configurations and requires each negative control to fail on its named invariant.
