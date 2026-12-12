--------------------------- MODULE poolhandoff ---------------------------
EXTENDS Naturals, FiniteSets

(* Two specializations have reserved one request each. At a limit of two
   per pod, two additional callers can queue. Model the first SetSvcValue
   holding the pool mutex. A waiter can still cancel while it holds that
   mutex. A successful unbuffered send and receive form one action. *)
CONSTANTS StrictLimit, CancelAware
Waiters == {1, 2}
Limit == 2
VARIABLES head, state, canceled, served
Init ==
    /\ head = 1
    /\ state = "pop"
    /\ canceled = {}
    /\ served = {}

Cancel(w) ==
    /\ w \notin canceled \cup served
    /\ canceled' = canceled \cup {w}
    /\ UNCHANGED <<head, state, served>>

Room == 1 + Cardinality(served) < Limit + (IF StrictLimit THEN 0 ELSE 1)
Pop ==
    /\ state = "pop" /\ head \in Waiters /\ Room
    /\ IF head \in canceled
       THEN /\ head' = head + 1 /\ state' = "pop"
       ELSE /\ head' = head /\ state' = "send"
    /\ UNCHANGED <<canceled, served>>

Handoff ==
    /\ state = "send"
    /\ head \notin canceled \/ CancelAware
    /\ served' = IF head \in canceled THEN served ELSE served \cup {head}
    /\ head' = head + 1
    /\ state' = "pop"
    /\ UNCHANGED canceled

Unlock ==
    /\ state = "pop" /\ (head \notin Waiters \/ ~Room)
    /\ state' = "done"
    /\ UNCHANGED <<head, canceled, served>>

Next == Pop \/ Handoff \/ Unlock \/ (\E w \in Waiters : Cancel(w))
P1PodCapacity == 1 + Cardinality(served) <= Limit
P2CancelableSend == state = "send" => ENABLED Handoff
P3NoLostSlot == state = "done" => (Waiters \ canceled = served \/ 1 + Cardinality(served) >= Limit)
=========================================================================
