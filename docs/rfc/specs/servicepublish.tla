------------------------ MODULE servicepublish ------------------------
EXTENDS Naturals
(* One UID and version key. Two invocations arrive inside the same
   debounce interval, separated by a generation bump. The first job
   can be delayed or complete a failed retry after the second is queued.
   Delete changes the API first, then sweeps Services under the same
   lock as the worker's final check and write. *)
CONSTANTS TrackGeneration, VerifyOwner, SerializeDelete, OwnFailure, CheckAttempt
VARIABLES live, stamp, jobs, writing, selector, swept, published
vars == <<live,stamp,jobs,writing,selector,swept,published>>
Init ==
    /\ live = 1 /\ stamp = 1 /\ jobs = {1}
    /\ writing = 0 /\ selector = 0 /\ swept = FALSE /\ published = FALSE
Upgrade ==
    /\ live = 1 /\ live' = 2
    /\ LET schedule == TrackGeneration \/ stamp = 0
       IN /\ stamp' = IF schedule THEN 2 ELSE stamp
          /\ jobs' = IF schedule THEN jobs \cup {2} ELSE jobs
    /\ UNCHANGED <<writing,selector,swept,published>>
FailOld ==
    /\ 1 \in jobs /\ jobs' = jobs \ {1}
    /\ stamp' = IF OwnFailure /\ stamp # 1 THEN stamp ELSE 0
    /\ UNCHANGED <<live,writing,selector,swept,published>>
Begin(g) ==
    /\ g \in jobs /\ writing = 0
    /\ jobs' = jobs \ {g}
    /\ writing' = IF (VerifyOwner => live # 0) /\ (CheckAttempt => stamp = g)
                  THEN g ELSE 0
    /\ UNCHANGED <<live,stamp,selector,swept,published>>
Finish ==
    /\ writing # 0 /\ selector' = writing /\ writing' = 0
    /\ published' = (published \/ writing = 2)
    /\ UNCHANGED <<live,stamp,jobs,swept>>
Delete ==
    /\ live # 0 /\ live' = 0 /\ stamp' = 0
    /\ UNCHANGED <<jobs,writing,selector,swept,published>>
Sweep ==
    /\ live = 0 /\ ~swept /\ (SerializeDelete => writing = 0)
    /\ swept' = TRUE /\ selector' = 0
    /\ UNCHANGED <<live,stamp,jobs,writing,published>>
LateRequest ==
    /\ swept /\ stamp = 0 /\ stamp' = 2 /\ jobs' = jobs \cup {2}
    /\ UNCHANGED <<live,writing,selector,swept,published>>
Next == Upgrade \/ FailOld \/ Finish \/ Delete \/ Sweep \/ LateRequest
        \/ (\E g \in 1..2 : Begin(g)) \/ (swept /\ UNCHANGED vars)
NewGenerationScheduled == live = 2 => (2 \in jobs \/ writing = 2 \/ published)
PreserveNewer == live = 2 /\ 2 \in jobs => stamp = 2
NoResurrection == swept => selector = 0
MonotoneSelector == published /\ ~swept => selector = 2
====================================================================
