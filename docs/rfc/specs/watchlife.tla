----------------------------- MODULE watchlife -----------------------------
EXTENDS Naturals
(* A subscription owns a stream from initial open through any number of
   reconnects. A cancelled open may still return a usable stream. *)
CONSTANTS CloseLate, CloseError, Prune, CheckMember, LocalRetry
VARIABLES member, phase, cancelled, handles, crashed
vars == <<member, phase, cancelled, handles, crashed>>
Init ==
    /\ member = TRUE /\ phase = "queued" /\ cancelled = FALSE
    /\ handles = 0 /\ crashed = FALSE
Start ==
    /\ phase = "queued" /\ (member \/ ~CheckMember)
    /\ phase' = "opening"
    /\ UNCHANGED <<member, cancelled, handles, crashed>>
Withdraw ==
    /\ member /\ member' = FALSE
    /\ cancelled' = (cancelled \/ (Prune /\ phase # "queued"))
    /\ UNCHANGED <<phase, handles, crashed>>
Stop ==
    /\ phase \in {"opening","reading","retry"} /\ ~cancelled
    /\ cancelled' = TRUE
    /\ UNCHANGED <<member, phase, handles, crashed>>
Open ==
    /\ phase = "opening"
    /\ phase' = IF cancelled THEN "done" ELSE "reading"
    /\ handles' = IF cancelled /\ CloseLate THEN handles ELSE handles + 1
    /\ UNCHANGED <<member, cancelled, crashed>>
StreamError ==
    /\ phase = "reading" /\ ~cancelled
    /\ phase' = "retry"
    /\ handles' = IF CloseError THEN handles - 1 ELSE handles
    /\ UNCHANGED <<member, cancelled, crashed>>
Retry ==
    /\ phase = "retry" /\ ~cancelled
    /\ phase' = "opening"
    /\ UNCHANGED <<member, cancelled, handles, crashed>>
Outage ==
    /\ phase = "opening" /\ ~cancelled
    /\ phase' = "retry" /\ crashed' = ~LocalRetry
    /\ UNCHANGED <<member, cancelled, handles>>
Drain ==
    /\ cancelled /\ phase \in {"reading","retry"}
    /\ phase' = "done"
    /\ handles' = IF phase = "reading" THEN handles - 1 ELSE handles
    /\ UNCHANGED <<member, cancelled, crashed>>
Next == Start \/ Withdraw \/ Stop \/ Open \/ StreamError \/ Retry \/ Outage \/ Drain
Spec == Init /\ [][Next]_vars /\ WF_vars(Open) /\ WF_vars(Drain)
Owned == handles = (IF phase = "reading" THEN 1 ELSE 0)
Scoped == ~member => (phase = "queued" \/ cancelled)
Isolated == ~crashed
Quiescence == cancelled ~> (phase = "done" /\ handles = 0)
============================================================================
