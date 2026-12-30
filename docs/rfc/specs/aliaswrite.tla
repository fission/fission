---------------------------- MODULE aliaswrite ----------------------------
(* An alias update by digest, or a rollback to the previous version.
   Model one concurrent writer before the successful CAS or during the
   wait. The controller can observe the new generation independently.
   A status-only change bumps rv without changing the rollback target. *)
EXTENDS Naturals
CONSTANTS CheckUID, CheckOwner, CheckGeneration, CheckHistory, CheckObserved, BindWait
VARIABLES mode, phase, live, expected, rv, race, wrote, stale
Original == [uid |-> 1, owner |-> "a", gen |-> 1, previous |-> "old",
             observed |-> 1, resolved |-> "current", rv |-> 1]
Init ==
    /\ mode \in {"rollback","digest"}
    /\ phase = "write" /\ live = Original /\ expected = Original
    /\ rv = 1 /\ race = "none" /\ wrote = FALSE /\ stale = FALSE

Compete ==
    /\ phase \in {"write","wait"} /\ race = "none"
    /\ race' \in {"replacement","transfer","repoint","history","status"}
    /\ live' = [live EXCEPT !.rv = @+1,
                !.uid = IF race' = "replacement" THEN 2 ELSE @,
                !.owner = IF race' = "transfer" THEN "b" ELSE @,
                !.gen = IF race' = "repoint" THEN @+1 ELSE @,
                !.previous = IF race' = "history" THEN "other" ELSE @]
    /\ UNCHANGED <<mode, phase, expected, rv, wrote, stale>>

SameTarget ==
    /\ (~CheckUID \/ live.uid = expected.uid)
    /\ (~CheckOwner \/ live.owner = expected.owner)
    /\ (~CheckGeneration \/ live.gen = expected.gen)

Conflict ==
    /\ phase = "write" /\ live.rv # rv
    /\ phase' = IF SameTarget /\ (~CheckHistory \/ mode = "digest" \/ live.previous = expected.previous)
                THEN "write" ELSE "stop"
    /\ rv' = live.rv
    /\ UNCHANGED <<mode, live, expected, race, wrote, stale>>

Write ==
    /\ phase = "write" /\ live.rv = rv
    /\ stale' = (live.uid # 1 \/ live.owner # "a" \/ live.gen # 1 \/
                (mode = "rollback" /\ live.previous # "old"))
    /\ live' = [live EXCEPT !.gen = @+1, !.rv = @+1]
    /\ expected' = live' /\ wrote' = TRUE /\ phase' = "wait"
    /\ UNCHANGED <<mode, rv, race>>

Resolve ==
    /\ phase = "wait" /\ live.observed # live.gen
    /\ live' = [live EXCEPT !.observed = live.gen, !.rv = @+1,
                !.resolved = IF mode = "rollback" THEN "old" ELSE "byDigest"]
    /\ UNCHANGED <<mode, phase, expected, rv, race, wrote, stale>>

Confirm ==
    /\ phase = "wait" /\ (~BindWait \/ SameTarget)
    /\ (~CheckObserved \/ live.observed = live.gen)
    /\ (mode = "digest" \/ live.resolved = "old")
    /\ phase' = "done"
    /\ UNCHANGED <<mode, live, expected, rv, race, wrote, stale>>

Next == Compete \/ Conflict \/ Write \/ Resolve \/ Confirm
Authorized == ~stale
Current == phase = "done" => wrote /\ live.uid = expected.uid /\
           live.owner = expected.owner /\ live.gen = expected.gen /\ live.observed = expected.gen
StatusRetry == phase = "stop" => race # "status"
CanConfirm == phase = "wait" /\ race \in {"none","status"} /\ live.observed = live.gen => ENABLED Confirm
=========================================================================
