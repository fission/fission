----------------------------- MODULE toolqueue -----------------------------
(* Function work starts with target 1. An alias event switches to 2.
   Either worker can pause after reading or after updating the registry.
   A queued event remains pending until the current worker finishes. *)
CONSTANTS OneWorker, KeepPending
VARIABLES target, pc, read, registry, sdk
vars == <<target, pc, read, registry, sdk>>
Workers == {"function", "alias"}
Init ==
    /\ target = 1 /\ registry = 0 /\ sdk = 0
    /\ pc = [w \in Workers |-> IF w = "function" THEN "pending" ELSE "idle"]
    /\ read = [w \in Workers |-> 0]
Repoint ==
    /\ target = 1 /\ target' = 2
    /\ pc' = [pc EXCEPT !["alias"] =
         IF KeepPending \/ pc["function"] = "done" THEN "pending" ELSE "done"]
    /\ UNCHANGED <<read,registry,sdk>>
Start(w) ==
    /\ pc[w] = "pending"
    /\ OneWorker => \A v \in Workers : pc[v] \notin {"write","publish"}
    /\ read' = [read EXCEPT ![w] = target]
    /\ pc' = [pc EXCEPT ![w] = "write"]
    /\ UNCHANGED <<target,registry,sdk>>
Write(w) ==
    /\ pc[w] = "write" /\ registry' = read[w]
    /\ pc' = [pc EXCEPT ![w] = "publish"]
    /\ UNCHANGED <<target,read,sdk>>
Publish(w) ==
    /\ pc[w] = "publish" /\ sdk' = read[w]
    /\ pc' = [pc EXCEPT ![w] = "done"]
    /\ UNCHANGED <<target,read,registry>>
Done == \A w \in Workers : pc[w] = "done"
Next == Repoint \/ (\E w \in Workers : Start(w) \/ Write(w) \/ Publish(w))
                \/ (Done /\ UNCHANGED vars)
Current == Done => registry = target
Consistent == Done => sdk = registry
============================================================================
