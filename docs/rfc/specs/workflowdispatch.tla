--------------------- MODULE workflowdispatch ---------------------
EXTENDS Naturals
\* Sequence 1 represents a checkpoint with a scheduled task. The reader
\* already observed an empty tail. A second writer may cancel at 2 and
\* a legacy timer may follow at 3. Cleanup removes a prefix, never head.
CONSTANT Fault
VARIABLES head, first, reader, worker, stale, cursor, appended
Init == /\ head = 1 /\ first = 1
        /\ reader = "ready" /\ worker = "pending"
        /\ stale = FALSE /\ cursor = 1 /\ appended = FALSE

Cancel ==
    /\ head = 1 /\ head' = 2
    /\ UNCHANGED <<first, reader, worker, stale, cursor, appended>>

LegacyTimer ==
    /\ head = 2 /\ first = 1 /\ head' = 3
    /\ UNCHANGED <<first, reader, worker, stale, cursor, appended>>

Trim ==
    /\ head >= 2 /\ first <= head
    /\ first' \in (first + 1)..(head + 1)
    /\ UNCHANGED <<head, reader, worker, stale, cursor, appended>>

\* Authorization is a single observation. A later cancellation cannot
\* retract the decision and is outside this safety property.
Authorize ==
    /\ reader = "ready"
    /\ reader' = IF head = cursor \/ Fault = "head" THEN "authorized" ELSE "replay"
    /\ stale' = (reader' = "authorized" /\ head > 1)
    /\ UNCHANGED <<head, first, worker, cursor, appended>>

NextSeq == IF first <= 2 THEN 2 ELSE first
Empty == NextSeq > head
CanConsume(fault) == ~Empty /\ (NextSeq = 2 \/ Fault = fault)
Replay ==
    /\ reader = "replay"
    /\ reader' = IF ~CanConsume("fold") THEN "missing"
                 ELSE IF NextSeq = 2 THEN "cancelled" ELSE "ready"
    /\ cursor' = IF CanConsume("fold") THEN NextSeq ELSE cursor
    /\ UNCHANGED <<head, first, worker, stale, appended>>

\* A worker loses CAS at sequence 1. An empty page or visible
\* cancellation stops it. Only a surviving timer would permit retry.
Retry ==
    /\ worker = "pending" /\ head > 1
    /\ worker' = IF CanConsume("retry") /\ NextSeq # 2 THEN "retry" ELSE "stop"
    /\ UNCHANGED <<head, first, reader, stale, cursor, appended>>

Append ==
    /\ worker = "retry"
    /\ appended' = TRUE /\ worker' = "stop"
    /\ UNCHANGED <<head, first, reader, stale, cursor>>

Next == Cancel \/ LegacyTimer \/ Trim \/ Authorize \/ Replay \/ Retry \/ Append
W31FreshAuthorization == ~stale
W32ContiguousReplay == cursor <= 2
W33NoRetryAcrossGap == ~appended
==================================================================
