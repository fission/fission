# State cleanup and readiness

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

## Expected failures

- `purgeprogress-steal.cfg` replaces an outstanding mark and violates `NoMiss`.
- `purgemark-blind.cfg` deletes unconditionally and violates `KeepNewWrite`.
- `purgemark-version.cfg` trusts a reused version and violates `KeepNewWrite`.
- `purgemark-overwrite.cfg` keeps the mark on overwrite and violates `KeepNewWrite`.
- `purgemark-replace.cfg` copies the mark to a replacement and violates `KeepNewWrite`.
- `purgemark-any.cfg` accepts a later batch’s mark and violates `KeepNewWrite`.
- `stateindex-manager.cfg` publishes readiness when the manager starts and violates `ReadyHasClaim`.
- `stateindex-failed.cfg` publishes readiness after a failed list and violates `ReadyHasClaim`.
- `stateindex-early.cfg` allows a reconcile before initialization and violates `KeepNewerClaim`.
- `stateindex-parallel.cfg` allows a second snapshot to overwrite a newer claim and violates `KeepNewerClaim`.
- `statecleanup-missing.cfg` treats a missing mark as an empty page and violates `NoPrematureRelease`.
- `statecleanup-owner.cfg` ignores a replacement UID and violates `CurrentOwnerOnly`.
- `statecleanup-index.cfg` trusts an incomplete local index and violates `CurrentOwnerOnly`.
- `statecleanup-once.cfg` reuses the first page decision after ownership changes and violates `CurrentOwnerOnly`.
- `statecleanup-release.cfg` removes the replacement finalizer and violates `KeepReplacementFinalizer`.
