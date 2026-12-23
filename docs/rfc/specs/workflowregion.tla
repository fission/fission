------------------------ MODULE workflowregion ------------------------
EXTENDS Naturals

(* Two readers replay one Parallel entry. Both branches fail at entry,
   before the event log can order the failures. Catch exposes the chosen
   branch in the document. Separately, a sibling's queued backoff can
   outlive a region that failed during dispatch. A successor region may
   reuse the same branch index, task name and attempt. The queue keeps
   the first body for a pending key. Model two region instances. *)
CONSTANTS Ordered, Scoped
VARIABLES readers, region, timers, armed
vars == <<readers, region, timers, armed>>
Unset == 2
Init ==
    /\ readers = [r \in 1..2 |-> Unset]
    /\ region = 1 /\ timers = {} /\ armed = FALSE

Replay(r) ==
    /\ readers[r] = Unset
    /\ \E branch \in (IF Ordered THEN {0} ELSE {0, 1}) :
        readers' = [readers EXCEPT ![r] = branch]
    /\ UNCHANGED <<region, timers, armed>>

Arm ==
    /\ timers' = IF Scoped \/ timers = {} THEN timers \cup {region} ELSE timers
    /\ armed' = TRUE
    /\ UNCHANGED <<readers, region>>

Catch ==
    /\ region = 1
    /\ region' = 2 /\ armed' = FALSE
    /\ UNCHANGED <<readers, timers>>

Deliver(t) ==
    /\ t \in timers
    /\ timers' = timers \ {t}
    /\ armed' = (armed /\ t # region)
    /\ UNCHANGED <<readers, region>>

Next == (\E r \in 1..2 : Replay(r)) \/ Arm \/ Catch \/ (\E t \in 1..2 : Deliver(t))
W9SameFailure == Unset \in {readers[1], readers[2]} \/ readers[1] = readers[2]
W10OwnTimer == armed => region \in timers
=========================================================================
