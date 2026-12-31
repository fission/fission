---------------------- MODULE topicretention ----------------------
EXTENDS Naturals
(* A full topic has two registered subscribers. One is running and
   the other may be absent, loading its cursor, or still represented
   by a same-name predecessor that consumed the whole topic.
   Durable cursor writes and reads of the retained floor are separate.
   Excludes intentional age and size eviction, as in eventlogsub. *)
CONSTANT Fault
VARIABLES phase, delivered, durable, dirty, floor, pending, failed
vars == <<phase, delivered, durable, dirty, floor, pending, failed>>
Subs == {1, 2}
Head == 2

Init ==
    /\ phase \in {"queued", "old"}
    /\ delivered = [i \in Subs |-> 0] /\ durable = delivered
    /\ dirty = {} /\ floor = 0 /\ pending = 0 /\ failed = FALSE

Start ==
    /\ phase # "ready"
    /\ phase' = IF phase = "loading" THEN "ready" ELSE "loading"
    /\ UNCHANGED <<delivered, durable, dirty, floor, pending, failed>>

Deliver(i) ==
    /\ i = 1 \/ phase = "ready"
    /\ delivered[i] < Head
    /\ delivered' = [delivered EXCEPT ![i] = @ + 1]
    /\ UNCHANGED <<phase, durable, dirty, floor, pending, failed>>

Commit(i) ==
    /\ delivered[i] > durable[i]
    /\ durable' = [durable EXCEPT ![i] = delivered[i]]
    /\ dirty' = dirty \cup {i}
    /\ UNCHANGED <<phase, delivered, floor, pending, failed>>

(* A cache read failure consumes the notification. A full sweep can
   recover the last committed tail even without another delivery. *)
ListError ==
    /\ ~failed /\ dirty # {} /\ pending = 0
    /\ failed' = TRUE /\ dirty' = {}
    /\ UNCHANGED <<phase, delivered, durable, floor, pending>>

Candidate ==
    LET c == IF Fault = "unconfirmed" THEN delivered ELSE durable
    IN CASE phase = "queued" /\ Fault = "missing" -> c[1]
         [] phase = "old" /\ Fault = "name" -> c[1]
         [] phase = "loading" /\ Fault = "loading" -> c[1]
         [] phase # "ready" -> 0
         [] Fault = "dirty" /\ dirty = {1} -> c[1]
         [] OTHER -> IF c[1] < c[2] THEN c[1] ELSE c[2]

Snapshot ==
    /\ pending = 0 /\ Candidate > floor
    /\ pending' = Candidate /\ dirty' = {}
    /\ UNCHANGED <<phase, delivered, durable, floor, failed>>

Trim ==
    /\ pending > floor /\ floor' = pending /\ pending' = 0
    /\ UNCHANGED <<phase, delivered, durable, dirty, failed>>

Next == Start \/ ListError \/ Snapshot \/ Trim \/
        (\E i \in Subs : Deliver(i) \/ Commit(i))
Spec == Init /\ [][Next]_vars /\ WF_vars(Start) /\ WF_vars(Snapshot)
        /\ WF_vars(Trim)
        /\ (\A i \in Subs : WF_vars(Deliver(i)) /\ WF_vars(Commit(i)))

SafeFloor == \A i \in Subs : floor <= durable[i]
CapacityReturns == <>(floor = Head)
==================================================================
