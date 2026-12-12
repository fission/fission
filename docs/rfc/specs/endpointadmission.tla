------------------------- MODULE endpointadmission -------------------------
EXTENDS Naturals, FiniteSets

(* One router, one FnKey, one pod UID. A duplicate release is a stutter
   (sync.Once). A reader can load an immutable endpoint snapshot before
   removal and execute its CompareAndSwap after the pod returns.
   Counter identities are numbered by creation, not by slice or address.
   Retain = TRUE models reuse while a snapshot or release holds a reference.
   Unreferenced counters are interchangeable with fresh zero counters. *)
CONSTANTS Readers, Limit, Retain
VARIABLES visible, current, phase, ref, load

Counters == 1..2
Init ==
    /\ visible = TRUE
    /\ current = 1
    /\ phase = [r \in Readers |-> "idle"]
    /\ ref = [r \in Readers |-> 1]
    /\ load = [c \in Counters |-> 0]

Snapshot(r) ==
    /\ visible
    /\ phase[r] = "idle"
    /\ phase' = [phase EXCEPT ![r] = "picked"]
    /\ ref' = [ref EXCEPT ![r] = current]
    /\ UNCHANGED <<visible, current, load>>

(* A failed CAS can retry against the same snapshot or abandon the pick.
   Only a successful CAS increments the count. *)
Admit(r) ==
    /\ phase[r] = "picked"
    /\ load[ref[r]] < Limit
    /\ phase' = [phase EXCEPT ![r] = "active"]
    /\ load' = [load EXCEPT ![ref[r]] = @ + 1]
    /\ UNCHANGED <<visible, current, ref>>

Finish(r) ==
    /\ phase[r] # "idle"
    /\ phase' = [phase EXCEPT ![r] = "idle"]
    /\ load' = IF phase[r] = "active"
                THEN [load EXCEPT ![ref[r]] = @ - 1]
                ELSE load
    /\ UNCHANGED <<visible, current, ref>>

(* Bound the unguarded run to one counter replacement. Further membership
   changes in the guarded run revisit the same finite state space. *)
Remove ==
    /\ visible /\ current = 1
    /\ visible' = FALSE
    /\ UNCHANGED <<current, phase, ref, load>>

Rejoin ==
    /\ ~visible
    /\ visible' = TRUE
    /\ current' = IF Retain THEN current ELSE current + 1
    /\ UNCHANGED <<phase, ref, load>>

Next == Remove \/ Rejoin \/ (\E r \in Readers : Snapshot(r) \/ Admit(r) \/ Finish(r))

Active == {r \in Readers : phase[r] = "active"}
A1PodLimit == Cardinality(Active) <= Limit
A2Balanced == \A c \in Counters :
    load[c] = Cardinality({r \in Active : ref[r] = c})
=============================================================================
