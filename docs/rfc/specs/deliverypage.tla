--------------------- MODULE deliverypage ---------------------
EXTENDS Naturals
(* Four ordered events, two per cursor commit. A page can end early
   on the byte limit. One event may block on its error topic, or a
   competing consumer may win one CAS. No intentional retention loss.
   The CAS protocol itself is checked separately in eventlogsub. *)
CONSTANT Fault
VARIABLES cursor, buffered, last, raced, blocked, ordered, batch
vars == <<cursor, buffered, last, raced, blocked, ordered, batch>>
Head == 4
Min(a,b) == IF a < b THEN a ELSE b

Init ==
    /\ cursor = 0 /\ buffered = 0 /\ last = 0
    /\ raced = FALSE /\ blocked = FALSE /\ ordered = TRUE /\ batch = 0

(* A buffer is reusable only when it starts at the next sequence.
   This test runs after every commit or retry, including a CAS reload. *)
Reuse == buffered > 0 /\
    (buffered = cursor + 1 \/
     (Fault = "blocked" /\ blocked /\ ~raced) \/
     (Fault = "ahead" /\ raced /\ buffered <= cursor) \/
     (Fault = "behind" /\ raced /\ buffered > cursor + 1))

Step ==
    /\ cursor < Head
    /\ LET start == IF Reuse THEN buffered ELSE cursor + 1
       IN \E endSeq \in start..Head :
          /\ Reuse => endSeq = last
          /\ LET stop == Min(endSeq, start + (IF Fault = "large" THEN 3 ELSE 1))
             IN /\ buffered' = IF stop < endSeq THEN stop + 1 ELSE 0
                /\ last' = endSeq
                /\ ordered' = (ordered /\ start = cursor + 1)
                /\ batch' = stop - start + 1
                /\ \/ /\ cursor' = stop
                      /\ UNCHANGED <<blocked, raced>>
                   \/ /\ ~blocked /\ blocked' = TRUE
                      /\ cursor' \in (start - 1)..(stop - 1)
                      /\ UNCHANGED raced
                   \/ /\ ~raced /\ raced' = TRUE
                      /\ cursor' \in (cursor + 1)..Head
                      /\ UNCHANGED blocked

Next == Step \/ (cursor = Head /\ UNCHANGED vars)
Spec == Init /\ [][Next]_vars /\ WF_vars(Step)
InOrder == ordered
CommitBound == batch <= 2
Drains == <>(cursor = Head)
===============================================================
