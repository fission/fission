---------------------------- MODULE poolclaim ----------------------------
EXTENDS Integers, FiniteSets

(* Two requests can read the same warm pod before either claim reaches
   the informer. This also models one executor dequeuing a dirty key
   after Done while its cache is stale. A successful patch increments
   the API version and clears managed=true. A recreated pod at the same
   name has a distinct UID and version. Infinite-sharing pools bypass
   the claim and are outside this model. *)
CONSTANT CompareVersion
Callers == {1, 2}
VARIABLES pod, version, warm, seen, accepted, wrongPod
vars == <<pod, version, warm, seen, accepted, wrongPod>>
Init ==
    /\ pod = "A" /\ version = 1 /\ warm = TRUE
    /\ seen = [i \in Callers |-> 0]
    /\ accepted = {} /\ wrongPod = FALSE

Read(i) ==
    /\ warm /\ seen[i] = 0
    /\ seen' = [seen EXCEPT ![i] = version]
    /\ UNCHANGED <<pod, version, warm, accepted, wrongPod>>

Claim(i) ==
    /\ seen[i] > 0
    /\ (~CompareVersion \/ seen[i] = version)
    /\ accepted' = accepted \cup {i}
    /\ wrongPod' = (wrongPod \/ (pod = "B" /\ seen[i] = 1))
    /\ seen' = [seen EXCEPT ![i] = -1]
    /\ warm' = FALSE
    /\ version' = version + 1
    /\ UNCHANGED pod

Recreate ==
    /\ pod = "A" /\ warm
    /\ pod' = "B" /\ version' = version + 1
    /\ UNCHANGED <<warm, seen, accepted, wrongPod>>

Next == (\E i \in Callers : Read(i) \/ Claim(i)) \/ Recreate \/ UNCHANGED vars
C1SingleClaim == Cardinality(accepted) <= 1
C2SameIncarnation == ~wrongPod
=========================================================================
