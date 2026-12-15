--------------------------- MODULE poolreplay ---------------------------
(* The executor adopts a serving pod before the Function watch catches up.
   A second event can replay that Function or carry a new generation.
   Secret and ConfigMap refreshes have their own unconditional path. *)
EXTENDS Naturals
CONSTANT CompareGeneration
VARIABLES event, previous, warm, done
vars == <<event, previous, warm, done>>

Init ==
    /\ event \in {"replay", "update", "config"}
    /\ previous = 0 /\ warm = TRUE /\ done = FALSE

Observe ==
    /\ previous = 0 /\ previous' = 1
    /\ UNCHANGED <<event, warm, done>>

Reconcile ==
    /\ previous = 1 /\ ~done
    /\ LET generation == IF event = "update" THEN 2 ELSE 1
           refresh == event = "config" \/ ~CompareGeneration \/ previous # generation
       IN /\ warm' = (warm /\ ~refresh)
          /\ previous' = generation
    /\ done' = TRUE /\ UNCHANGED event

Next == Observe \/ Reconcile
ReplaySafe == event = "replay" => warm
Refresh == done /\ event # "replay" => ~warm
========================================================================
