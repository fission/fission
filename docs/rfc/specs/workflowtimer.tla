-------------------------- MODULE workflowtimer --------------------------
EXTENDS Naturals

(* A timer is armed at seq 1 of a live run. Its lease can expire once.
   The first terminal event closes the stream to ordinary writers.
   Deletion can also start while the run is active. Trim removes payloads
   but preserves head, so it cannot by itself invalidate an outstanding CAS.
   A conflicting append checks the tail for a terminal, a prior delivery
   or a missing payload. Unrelated progress is collapsed into the retry. *)
CONSTANTS UseArmSeq, FenceDeletion
VARIABLES head, terminal, trimmed, fired, deliveries, expected
vars == <<head, terminal, trimmed, fired, deliveries, expected>>

Init ==
    /\ head = 1 /\ terminal = 0 /\ trimmed = 0
    /\ fired = 0 /\ deliveries = 0 /\ expected = 0

Close ==
    /\ terminal = 0 /\ trimmed = 0
    /\ head' = head + 1 /\ terminal' = head'
    /\ UNCHANGED <<trimmed, fired, deliveries, expected>>

Trim ==
    /\ trimmed = 0 /\ (~FenceDeletion \/ terminal # 0)
    /\ trimmed' = head
    /\ UNCHANGED <<head, terminal, fired, deliveries, expected>>

Lease ==
    /\ deliveries < 2 /\ expected = 0
    /\ expected' = IF UseArmSeq THEN 1 ELSE head
    /\ UNCHANGED <<head, terminal, trimmed, fired, deliveries>>

Deliver ==
    /\ expected # 0
    /\ LET accept == expected = head \/
                       (terminal = 0 /\ trimmed = 0 /\ fired = 0)
       IN /\ head' = IF accept THEN head + 1 ELSE head
          /\ fired' = IF accept THEN fired + 1 ELSE fired
    /\ deliveries' = deliveries + 1 /\ expected' = 0
    /\ UNCHANGED <<terminal, trimmed>>

Next == Close \/ Trim \/ Lease \/ Deliver \/ UNCHANGED vars
W12Closed == terminal = 0 \/ head = terminal
W13Reclaimed == trimmed = 0 \/ head = trimmed
W14OneDelivery == fired <= 1
=========================================================================
