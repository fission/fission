---------------------------- MODULE poolenv ----------------------------
(* A single pool moves from environment A to B. A specialization reads
   its labels before selecting a pod, builds a load request, then records
   the environment on the cached service. Publication follows a successful
   Deployment update. A failed update leaves A current. Each read is
   atomic here. The Go race detector checks the synchronization separately.
   A template-only annotation must never modify either environment. *)
CONSTANTS Snapshot, Clone
VARIABLES current, dirty, update, labels, load, cached
vars == <<current, dirty, update, labels, load, cached>>

Init ==
    /\ current = "A" /\ dirty = {} /\ update = "start"
    /\ labels = "none" /\ load = "none" /\ cached = "none"

Build ==
    /\ update = "start"
    /\ update' = "built"
    /\ dirty' = IF Clone THEN dirty ELSE dirty \cup {"B"}
    /\ UNCHANGED <<current, labels, load, cached>>

Finish(success) ==
    /\ update = "built"
    /\ update' = IF success THEN "published" ELSE "failed"
    /\ current' = IF success THEN "B" ELSE current
    /\ UNCHANGED <<dirty, labels, load, cached>>

Select ==
    /\ labels = "none"
    /\ labels' = current
    /\ UNCHANGED <<current, dirty, update, load, cached>>

Read == IF Snapshot THEN labels ELSE current

Specialize ==
    /\ labels # "none" /\ load = "none"
    /\ load' = Read
    /\ UNCHANGED <<current, dirty, update, labels, cached>>

Cache ==
    /\ load # "none" /\ cached = "none"
    /\ cached' = Read
    /\ UNCHANGED <<current, dirty, update, labels, load>>

Next == Build \/ Finish(TRUE) \/ Finish(FALSE) \/ Select \/ Specialize \/ Cache \/ UNCHANGED vars

E1OneEnvironment == /\ load \in {"none", labels}
                    /\ cached \in {"none", labels}
E2NoTemplateWrites == dirty = {}
=========================================================================
