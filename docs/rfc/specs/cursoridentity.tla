------------------------- MODULE cursoridentity -------------------------
EXTENDS Naturals, FiniteSets
\* Two identities share a trigger name. Each has a constant stream head.
CONSTANT Fault
IDs == {1,2}
Head(i) == IF i = 1 THEN 2 ELSE 3
VARIABLES legacy, owner, claimed, adopted, pos
vars == <<legacy,owner,claimed,adopted,pos>>
Init ==
    /\ legacy \in {1,4} /\ owner = 0
    /\ claimed = {} /\ adopted = {} /\ pos = [i \in IDs |-> 0]
Claim(i) ==
    /\ i \notin claimed
    /\ owner' = IF owner = 0 THEN i ELSE owner
    /\ claimed' = claimed \cup {i}
    /\ UNCHANGED <<legacy,adopted,pos>>
Seed(i) ==
    /\ i \in claimed /\ pos[i] = 0
    /\ LET inherit == owner = i \/ Fault = "reuse"
           start == IF inherit /\ (legacy <= Head(i) \/ Fault = "ahead")
                    THEN legacy ELSE Head(i)
       IN /\ adopted' = IF inherit THEN adopted \cup {i} ELSE adopted
          /\ pos' = IF Fault = "shared" THEN [j \in IDs |-> start]
                    ELSE [pos EXCEPT ![i] = start]
    /\ UNCHANGED <<owner,legacy,claimed>>
Next == (\E i \in IDs : Claim(i) \/ Seed(i))
        \/ ((\A i \in IDs : pos[i] > 0) /\ UNCHANGED vars)
OneOwner == Cardinality(adopted) <= 1
NoSkip == \A i \in IDs : pos[i] <= Head(i)
Independent == \A i \in IDs : (pos[i] > 0 /\ i \notin adopted) => pos[i] = Head(i)
Backlog == \A i \in adopted : legacy <= Head(i) => pos[i] = legacy
=======================================================================
