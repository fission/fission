---------------------------- MODULE benchrun ----------------------------
EXTENDS Naturals
(* Three scenarios allow a crash while replacing the first checkpoint.
   A driver may return metrics after its child deadline expires. Parent
   cancellation is sampled before starting the next scenario. *)
CONSTANTS Atomic, CheckDeadline, CheckParent
VARIABLES phase, done, expired, accepted, saved, cancelled
vars == <<phase, done, expired, accepted, saved, cancelled>>

Init ==
    /\ phase = "ready" /\ done = 0 /\ saved = 0
    /\ expired = {} /\ accepted = {} /\ cancelled = FALSE

Cancel ==
    /\ phase = "ready" /\ ~cancelled
    /\ cancelled' = TRUE
    /\ UNCHANGED <<phase, done, expired, accepted, saved>>

Start ==
    /\ phase = "ready" /\ (~CheckParent \/ ~cancelled)
    /\ phase' = "running"
    /\ UNCHANGED <<done, expired, accepted, saved, cancelled>>

Timeout ==
    /\ phase = "running" /\ done \notin expired
    /\ expired' = expired \cup {done}
    /\ UNCHANGED <<phase, done, accepted, saved, cancelled>>

Return ==
    /\ phase = "running"
    /\ accepted' = IF CheckDeadline /\ done \in expired
                   THEN accepted ELSE accepted \cup {done}
    /\ done' = done + 1
    /\ phase' = IF done' = 3 THEN "finished" ELSE "writing"
    /\ saved' = IF Atomic \/ done' = 3 THEN saved ELSE 0
    /\ UNCHANGED <<expired, cancelled>>

Rename ==
    /\ phase = "writing"
    /\ saved' = done /\ phase' = "ready"
    /\ UNCHANGED <<done, expired, accepted, cancelled>>

Crash ==
    /\ phase \in {"running", "writing"}
    /\ phase' = "crashed"
    /\ UNCHANGED <<done, expired, accepted, saved, cancelled>>

Next == Cancel \/ Start \/ Timeout \/ Return \/ Rename \/ Crash
KeepPrevious == phase = "crashed" => saved + 1 >= done
ExcludeExpired == accepted \cap expired = {}
StopOnCancel == cancelled => phase = "ready"
Complete == phase = "finished" => done = 3 /\ accepted \cup expired = 0..2
=========================================================================
