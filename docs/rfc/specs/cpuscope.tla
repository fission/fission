-------------------------- MODULE cpuscope --------------------------
EXTENDS Naturals

\* Pods A and B share a name in separate namespaces. A replaces Old.
\* A and B enter the cache at time 2. Time 1 belongs to an earlier pod.
CONSTANTS Namespaced, CompareOwner, CheckBirth, CheckTime, CheckEnv
Pods == {"A","B"}
VARIABLES index, retired, accepted, expected
vars == <<index, retired, accepted, expected>>

Init ==
    /\ index = IF Namespaced THEN [p \in Pods |-> p]
               ELSE [p \in Pods |-> "B"]
    /\ retired = FALSE
    /\ accepted = [p \in Pods |-> 0]
    /\ expected = accepted

\* A delayed delete for Old must not erase A's binding.
Retire ==
    /\ ~retired /\ retired' = TRUE
    /\ index' = IF CompareOwner THEN index ELSE [index EXCEPT !["A"] = "none"]
    /\ UNCHANGED <<accepted, expected>>

\* Compare the receiver with the latest valid delivered sample per pod.
\* Both pods share an environment. A separate collector can list them too.
Sample(p,t,envMatches) ==
    LET dst == index[p]
        apply == IF dst = "none" THEN FALSE
                 ELSE /\ (envMatches \/ ~CheckEnv)
                      /\ (t >= 2 \/ ~CheckBirth)
                      /\ (t > accepted[dst] \/ ~CheckTime)
    IN /\ accepted' = IF apply THEN [accepted EXCEPT ![dst] = t]
                      ELSE accepted
       /\ expected' = IF envMatches /\ t >= 2 /\ t > expected[p]
                      THEN [expected EXCEPT ![p] = t] ELSE expected
       /\ UNCHANGED <<index, retired>>

Next == Retire \/ \E p \in Pods, t \in 1..3, valid \in BOOLEAN : Sample(p,t,valid)
LatestCPU == accepted = expected
=====================================================================
