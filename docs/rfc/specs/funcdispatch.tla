------------------------ MODULE funcdispatch ------------------------
(* One Function key. A was reconciled. A cache miss can hide a live
   Function. A switch to backend B and deletion may share one event.
   UID 2 replaces UID 1 while finalizer removal is being retried. *)
CONSTANTS ConfirmMissing, KeepOnError, RetirePrevious, CheckUID, CheckDeletion
VARIABLES phase, exists, remembered, workloadA, uid, held
vars == <<phase, exists, remembered, workloadA, uid, held>>
Init ==
    /\ phase \in {"miss", "deleting", "drain"}
    /\ exists \in BOOLEAN /\ (phase # "miss" => exists)
    /\ remembered = TRUE /\ workloadA = TRUE
    /\ uid = 1 /\ held = (phase # "miss")
Verify ==
    /\ phase = "miss"
    /\ phase' = IF ConfirmMissing /\ exists THEN "wait" ELSE "cleanup"
    /\ UNCHANGED <<exists, remembered, workloadA, uid, held>>
Fail ==
    /\ phase = "cleanup" /\ remembered
    /\ remembered' = KeepOnError /\ phase' = "miss"
    /\ UNCHANGED <<exists, workloadA, uid, held>>
Cleanup ==
    /\ phase = "cleanup" /\ remembered
    /\ remembered' = FALSE /\ workloadA' = FALSE /\ phase' = "done"
    /\ UNCHANGED <<exists, uid, held>>
DeleteB ==
    /\ phase = "deleting"
    /\ workloadA' = ~RetirePrevious /\ phase' = "release"
    /\ UNCHANGED <<exists, remembered, uid, held>>
Replace ==
    /\ phase = "release" /\ uid = 1
    /\ uid' = 2 /\ UNCHANGED <<phase, exists, remembered, workloadA, held>>
Release ==
    /\ phase = "release" /\ phase' = "done"
    /\ held' = (CheckUID /\ uid # 1) /\ remembered' = FALSE
    /\ UNCHANGED <<exists, workloadA, uid>>
BeginDelete ==
    /\ phase = "drain" /\ phase' = "racing"
    /\ UNCHANGED <<exists, remembered, workloadA, uid, held>>
Drain ==
    /\ phase \in {"drain","racing"}
    /\ phase' = IF phase = "drain" THEN "wait" ELSE "deferred"
    /\ held' = (CheckDeletion /\ phase = "racing")
    /\ UNCHANGED <<exists, remembered, workloadA, uid>>
Next == BeginDelete \/ Drain \/ Verify \/ Fail \/ Cleanup \/ DeleteB \/ Replace \/ Release
        \/ (phase \in {"wait","done","deferred"} /\ UNCHANGED vars)
DrainSafe == phase = "deferred" => held
LivePreserved == phase = "cleanup" => ~exists
RetryPossible == ~exists /\ workloadA => remembered
ReleasedClean == phase = "done" => ~workloadA
ReplacementProtected == uid = 2 => held
====================================================================
