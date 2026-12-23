------------------------- MODULE queuededup -------------------------
EXTENDS Naturals, FiniteSets
\* Two enqueues share a queue and key. Each writer supplies a distinct
\* candidate ID. A consumer may settle a committed ID at any time.
CONSTANTS Serialize, FreshRead
Writers == {1,2}
VARIABLES pc, snapshot, active, committed, result
vars == <<pc,snapshot,active,committed,result>>
Init ==
    /\ pc = [w \in Writers |-> "new"]
    /\ snapshot = [w \in Writers |-> {}]
    /\ active = {} /\ committed = {}
    /\ result = [w \in Writers |-> 0]
Begin(w) ==
    /\ pc[w] = "new"
    /\ pc' = [pc EXCEPT ![w] = "waiting"]
    /\ snapshot' = [snapshot EXCEPT ![w] = active]
    /\ UNCHANGED <<active,committed,result>>
Lookup(w) ==
    /\ pc[w] = "waiting"
    /\ ~Serialize \/ ~(\E v \in Writers : pc[v] = "inserting")
    /\ LET visible == IF FreshRead THEN active ELSE snapshot[w]
       IN /\ pc' = [pc EXCEPT ![w] = IF visible = {} THEN "inserting" ELSE "done"]
          /\ result' = [result EXCEPT ![w] = IF visible = {} THEN 0 ELSE CHOOSE id \in visible : TRUE]
    /\ UNCHANGED <<snapshot,active,committed>>
Finish(w,ok) ==
    /\ pc[w] = "inserting"
    /\ pc' = [pc EXCEPT ![w] = IF ok THEN "done" ELSE "aborted"]
    /\ active' = IF ok THEN active \cup {w} ELSE active
    /\ committed' = IF ok THEN committed \cup {w} ELSE committed
    /\ result' = [result EXCEPT ![w] = IF ok THEN w ELSE 0]
    /\ UNCHANGED snapshot
Settle(id) ==
    /\ id \in active /\ active' = active \ {id}
    /\ UNCHANGED <<pc,snapshot,committed,result>>
Next == (\E w \in Writers : Begin(w) \/ Lookup(w) \/ (\E ok \in BOOLEAN : Finish(w,ok)))
        \/ (\E id \in active : Settle(id))
        \/ ((\A w \in Writers : pc[w] \in {"done","aborted"}) /\ UNCHANGED vars)
OneActive == Cardinality(active) <= 1
DurableID == \A w \in Writers : pc[w] = "done" => result[w] \in committed
=====================================================================
