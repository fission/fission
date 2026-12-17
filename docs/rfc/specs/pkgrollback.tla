-------------------------- MODULE pkgrollback --------------------------
(* Two functions, one rollout, an optional rollback and at most one crash.
   A and rollback have equal content but different resource versions.
   Begin and Commit include the API server's status write precondition. *)
CONSTANTS Intent, Resume, CheckStart, CheckFinish, StableTarget
VARIABLES live, recorded, pending, refs, snapshot, target, phase,
          crashed, stale, duplicate
vars == <<live, recorded, pending, refs, snapshot, target, phase,
          crashed, stale, duplicate>>
Hash(rv) == IF rv \in {"B","B-status"} THEN "new" ELSE "old"
StatusVersion(rv) == IF rv = "B" THEN "B-status" ELSE "rollback-status"
Init ==
    /\ live = "B" /\ recorded = "old" /\ pending = "none"
    /\ refs = [i \in {1,2} |-> "A"]
    /\ phase = "read" /\ snapshot = "A" /\ target = "none"
    /\ crashed = FALSE /\ stale = FALSE /\ duplicate = FALSE
Read ==
    /\ phase = "read"
    /\ snapshot' = live
    /\ phase' = IF recorded # Hash(live) \/ (Resume /\ pending # "none")
                THEN "begin" ELSE "idle"
    /\ UNCHANGED <<live,recorded,pending,refs,target,crashed,stale,duplicate>>
Begin ==
    /\ phase = "begin"
    /\ IF CheckStart /\ snapshot # live
       THEN /\ phase' = "read" /\ UNCHANGED <<pending,target,stale>>
       ELSE /\ phase' = "first"
            /\ target' = IF pending = snapshot /\ ~StableTarget
                         THEN StatusVersion(snapshot) ELSE snapshot
            /\ pending' = IF Intent THEN snapshot ELSE "none"
            /\ stale' = (stale \/ snapshot # live)
    /\ UNCHANGED <<live,recorded,refs,snapshot,crashed,duplicate>>
Stamp ==
    /\ phase \in {"first","second"}
    /\ LET i == IF phase = "first" THEN 1 ELSE 2
       IN /\ refs' = [refs EXCEPT ![i] = target]
          /\ duplicate' = (duplicate \/ (refs[i] = snapshot /\ target # snapshot))
    /\ phase' = IF phase = "first" THEN "second" ELSE "commit"
    /\ UNCHANGED <<live,recorded,pending,snapshot,target,crashed,stale>>
Commit ==
    /\ phase = "commit" /\ phase' = "read"
    /\ IF CheckFinish /\ snapshot # live
       THEN UNCHANGED <<recorded,pending,stale>>
       ELSE /\ recorded' = Hash(snapshot) /\ pending' = "none"
            /\ stale' = (stale \/ snapshot # live)
    /\ UNCHANGED <<live,refs,snapshot,target,crashed,duplicate>>
Crash ==
    /\ ~crashed /\ phase \in {"first","second","commit"}
    /\ crashed' = TRUE /\ phase' = "read" /\ target' = "none"
    /\ UNCHANGED <<live,recorded,pending,refs,snapshot,stale,duplicate>>
Rollback ==
    /\ live = "B" /\ live' = "rollback"
    /\ phase' = IF phase = "idle" THEN "read" ELSE phase
    /\ UNCHANGED <<recorded,pending,refs,snapshot,target,crashed,stale,duplicate>>
Work == Read \/ Begin \/ Stamp \/ Commit
Next == Work \/ Crash \/ Rollback
Spec == Init /\ [][Next]_vars /\ WF_vars(Work)
Settled == <>[](phase = "idle")
Current == ~stale
Stable == ~duplicate
Recoverable == (\E i \in {1,2}: Hash(refs[i]) # recorded) => pending # "none"
Converged == phase = "idle" =>
    /\ pending = "none" /\ recorded = Hash(live)
    /\ \A i \in {1,2}: Hash(refs[i]) = recorded
=========================================================================
