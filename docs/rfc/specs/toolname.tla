----------------------------- MODULE toolname -----------------------------
(* Three Functions contend for one name. Smaller IDs win. All start
   queued. After convergence, owner 1 opts out or changes names.
   A waiting Function may opt out before its queued retry runs. *)
EXTENDS Naturals
CONSTANTS TrackConflict, TrackEviction, Wake, Clear, Refresh
Fns == 1..3
VARIABLES pending, active, owner, waiting, exposed, phase
vars == <<pending,active,owner,waiting,exposed,phase>>
Init ==
    /\ pending = Fns /\ active = Fns /\ owner = 0
    /\ waiting = {} /\ exposed = {} /\ phase = "initial"
Claim(i) ==
    LET eligible == i \in active \/ (~Refresh /\ i \in waiting)
        wins == eligible /\ (owner = 0 \/ i < owner)
        displaced == IF wins /\ owner # 0 THEN {owner} ELSE {}
        blocked == IF eligible /\ ~wins /\ TrackConflict THEN {i} ELSE {}
    IN /\ i \in pending /\ pending' = pending \ {i}
       /\ owner' = IF wins THEN i ELSE owner
       /\ waiting' = (waiting \ {i}) \cup blocked
                      \cup (IF TrackEviction THEN displaced ELSE {})
       /\ exposed' = IF wins THEN {i} ELSE exposed
       /\ UNCHANGED <<active,phase>>
Release ==
    /\ phase = "initial" /\ pending = {} /\ owner = 1
    /\ phase' = "released" /\ owner' = 0
    /\ active' \in {{2,3},{3}}
    /\ pending' = (IF Wake THEN waiting ELSE {}) \cup ({2,3} \ active')
    /\ exposed' = IF Clear THEN {} ELSE exposed
    /\ UNCHANGED waiting
Done == phase = "released" /\ pending = {}
Next == (\E i \in Fns : Claim(i)) \/ Release \/ (Done /\ UNCHANGED vars)
Live == owner = 0 \/ owner \in active
Status == exposed = (IF owner = 0 THEN {} ELSE {owner})
Winner == pending = {} => owner \in active /\ (\A i \in active : owner <= i)
============================================================================
