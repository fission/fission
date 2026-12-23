------------------------- MODULE asyncscope -------------------------
EXTENDS Naturals, FiniteSets

\* All requests use one nonempty caller key on one queue. No settlements.
\* First and retry have distinct candidate IDs. A stored ID identifies the
\* request whose envelope was actually persisted.
CONSTANT Omit
Targets == {<<"a","worker","1">>, <<"b","worker","1">>,
            <<"a","other","1">>, <<"a","worker","2">>}
Requests == Targets \X {1, 2}
Key(t) == [i \in (1..3) \ Omit |-> t[i]]
VARIABLES stored, replies
vars == <<stored, replies>>
Init == /\ stored = {}
        /\ replies = [r \in Requests |-> "pending"]
Accept(r) ==
    /\ replies[r] = "pending"
    /\ LET matches == {m \in stored : Key(m[1]) = Key(r[1])}
           id == IF matches = {} THEN r ELSE CHOOSE m \in matches : TRUE
       IN /\ stored' = stored \cup {id}
          /\ replies' = [replies EXCEPT ![r] = id]
Done == {r \in Requests : replies[r] # "pending"}
Next == (\E r \in Requests : Accept(r))
        \/ (Done = Requests /\ UNCHANGED vars)
RightTarget == \A r \in Done :
    replies[r] \in stored /\ replies[r][1] = r[1]
SameID == \A a,b \in Done : a[1] = b[1] => replies[a] = replies[b]
=====================================================================
