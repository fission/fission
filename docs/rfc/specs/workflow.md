# Workflow replay and cleanup

`workflowlate` models two writers that share a key and a finalizer that trims the log before listing keys.
It checks that successful cleanup and completed writes leave no key when storage calls succeed.
A failed read must preserve a live key even if the writer cannot verify the log.
The model excludes worker crashes and assumes each storage operation is atomic.
`workflowretention` uses two replicas, two runs with the same finish time and a retention count of one.
It checks that both replicas select the same survivor and that delayed cleanup preserves data for a replacement run.
The model assumes the replacement writes UID-prefixed keys and all cleanup workers understand those keys.
It does not cover mixed releases or failed storage requests.
`workflowregion` checks deterministic selection when more than one branch fails at entry.
It also checks that timers in two regions can use the same branch and state names.
`workflowspill` models two workers that write different large outputs before they compete to append a result.
It assumes different documents have different SHA-256 digests.
A losing write can consume storage until run cleanup.

`workflowwait` starts on a second visit to a Wait while the first delivery is still leased.
It checks that the new visit gets one independent timer even after sibling progress or checkpoint recovery.
Redelivery of the first message must leave the second wait intact.
The model covers queue identity and event order and omits wall-clock delays.
`workflowtimer` checks one timer armed at a known sequence and delivered at most twice.
It models a conflicting append and the subsequent history check as one step.
The Go tests also cover cleanup between pages of history.
Older queued messages have no sequence and can only check for termination across the full history.
`workflowpublish` checks a successful run that reaches completion before the first status update.
It covers small results, large results, replay of a legacy inline result and a status conflict.
Stored output is immutable during the check.
Deletion and payload encoding are outside this model.
`workflowdeadline` checks a quiet run with a three-tick deadline and a longer wait.
An early wake can trigger another check and a status write can take one tick.
The model checks requested wake times and assumes the queue serves them promptly.
It excludes clock skew and storage outages.
`workflowdispatch` starts with an empty tail after a scheduled task.
A second controller can cancel the run and trim some or all of the log.
A legacy timer can survive a partial trim that hides the cancellation.
The model checks the head at dispatch authorization, contiguous replay and guarded append retries.
It permits cancellation after authorization and does not model HTTP delivery.
`workflowstart` checks two controllers that observed an empty stream.
It treats deletion as one step and flags the first retry without progress.
Cleanup retains a head marker even if deletion wins before the first event.

`workflowadvance` checks transitions within a single event.
A Choice can loop before the controller checks the run timeout.
A branch that fails at entry can also take a Catch route without writing an event.
The engine fails the run with `Fission.PermanentError` if the same state and input repeat in that sequence.
A Catch route can change the document and make a second visit valid.
The model represents two possible documents and assumes that identical inputs lead to identical decisions.

`workflowdelivery` models two requests to one function that records an effect once per key.
It checks that different attempts have different keys and that a replay after log progress keeps its key.
It assumes atomic recording by the function.
The Go tests check the HTTP header and the Node.js integration tests check delivery through the router.

`workflowresponse` interrupts one request before or after the function sends its headers.
The model assumes a store can accept an append after context cancellation.
The controller must leave the attempt open on shutdown, route a timeout to its handler and classify a disconnect as a function error.

`workflowbackoff` checks a task with a two-attempt retry policy.
A transient error on the first attempt requires a timer.
A Catch route that returns to the task after recovery must schedule the next visit immediately.
The attempt number continues to increase across visits.

Run the corresponding Go tests with the race detector.

```sh
go test -race -run 'Test(W9|W1[0156789]|W20|W25|DecideRetryFlow|WorkflowResponseInterruption|LateWorkflowTimer|LegacyTimerAfterJoin|Cleanup)' ./pkg/workflow
```

## Expected failures

- `workflowfold-cas.cfg` lets two reconcilers append the same schedule and violates `NoDupSched`.
- `workflowfold-overlap.cfg` schedules a retry without a prior failure and violates `RetryAfterFail`.
- `workflowfold-zero.cfg` reports an outcome for attempt zero and violates `ResultHasSched`.
- `workflowbranch-early.cfg` joins when only one branch succeeded and violates `JoinAfterAllBranches`.
- `workflowlate-skip.cfg` omits the post-write check and violates `W29Reclaimed`.
- `workflowlate-order.cfg` lists keys before trimming the log and violates `W29Reclaimed`.
- `workflowlate-error.cfg` treats a read error as an empty stream and violates `W30KeepLive`.
- `workflowretention-tie.cfg` lets replicas disagree on tied runs and violates `W27SameSurvivor`.
- `workflowretention-direct.cfg` deletes data from a stale listing and violates `W28PreserveReplacement`.
- `workflowretention-scope.cfg` deletes the entire name-based scope and violates `W28PreserveReplacement`.
- `workflowbackoff-always.cfg` delays a task after a caught permanent error and violates `W25NoBackoffAfterCatch`.
- `workflowbackoff-unbounded.cfg` delays a task after retry exhaustion and violates `W25NoBackoffAfterCatch`.
- `workflowbackoff-never.cfg` schedules a retry before its timer fires and violates `W26RetryWaits`.
- `workflowresponse-stop.cfg` records a failed attempt on shutdown and violates `W22ShutdownReplay`.
- `workflowresponse-deadline.cfg` bypasses the timeout handler and violates `W23CatchTimeout`.
- `workflowdelivery-legacy.cfg` omits state and region and violates `W20DistinctAttempts`.
- `workflowdelivery-region.cfg` omits the region instance and violates `W20DistinctAttempts`.
- `workflowdelivery-head.cfg` includes the current log position and violates `W21StableRedelivery`.
- `workflowadvance-choice.cfg` allows the same Choice to repeat and violates `W18NoRepeatedTransition`.
- `workflowadvance-catch.cfg` allows an entry failure to loop through Catch and violates `W18NoRepeatedTransition`.
- `workflowadvance-state.cfg` rejects a valid second visit with new input and violates `W19AllowChangedInput`.
- `workflowpublish-early.cfg` records a reference before writing the output and violates `W40ReadableEvent`.
- `workflowpublish-legacy.cfg` drops a large inline result from a legacy event and violates `W41AccessibleOutput`.
- `workflowpublish-split.cfg` saves the phase before the acceptance condition and violates `W42AtomicAcceptance`.
- `workflowpublish-start.cfg` omits the start time for immediate success and violates `W43Started`.
- `workflowdeadline-resync.cfg` always waits for resync and violates `W37BoundedWake`.
- `workflowdeadline-retry.cfg` ignores the deadline on a failed status write and violates `W37BoundedWake`.
- `workflowdeadline-strict.cfg` permits work at the exact deadline and violates `W38ExpireOnTime`.
- `workflowdeadline-zero.cfg` requests a zero delay after a slow status write and violates `W39NoLostWake`.
- `workflowdispatch-head.cfg` skips the head check and violates `W31FreshAuthorization`.
- `workflowdispatch-fold.cfg` accepts a gap during replay and violates `W32ContiguousReplay`.
- `workflowdispatch-retry.cfg` retries past a hidden cancellation and violates `W33NoRetryAcrossGap`.
- `workflowstart-stale.cfg` applies an old lookup failure to a started run and violates `W15OneDecision`.
- `workflowstart-open.cfg` leaves an empty stream open after deletion and violates `W16NoRestart`.
- `workflowstart-spin.cfg` retries a conflicting append without reading the missing events and violates `W17NoSpin`.
- `workflowwait-reuse.cfg` shares a key across visits and violates `W34IndependentWait`.
- `workflowwait-restore.cfg` trusts an old checkpoint without a wait sequence and violates `W34IndependentWait`.
- `workflowwait-head.cfg` includes unrelated sibling progress in the key and violates `W35StableWait`.
- `workflowwait-legacy.cfg` skips duplicate detection for old messages and violates `W36NoEarlyWake`.
- `workflowtimer-fresh.cfg` reads the head at delivery and violates `W12Closed` after cancellation.
- `workflowtimer-unfenced.cfg` trims an active stream without advancing its head and violates `W13Reclaimed`.
- `workflowtimer-duplicate.cfg` reuses the current head on redelivery and violates `W14OneDelivery`.
- `workflowspill-attempt.cfg` lets a duplicate overwrite the accepted output and violates `W11ReplayWinningBytes`.
- `workflowregion-unordered.cfg` lets replays select different failures at branch entry and violates `W9SameFailure`.
- `workflowregion-shared.cfg` lets a closed region suppress a new retry timer and violates `W10OwnTimer`.
