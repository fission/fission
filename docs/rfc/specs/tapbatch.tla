---------------------------- MODULE tapbatch ----------------------------
EXTENDS Naturals, FiniteSets
\* Three arrivals, including a second update for the first address.
\* The executor can stall on every call. Timeout counts as a finished
\* attempt, never as successful delivery.
CONSTANTS Serial, Deadline, Recheck
VARIABLES count, pending, worker, calls, stuck, retiring
vars == <<count, pending, worker, calls, stuck, retiring>>
Init ==
    /\ count = 0 /\ pending = {} /\ worker = FALSE
    /\ calls = 0 /\ stuck = FALSE /\ retiring = FALSE
Tap ==
    /\ count < 3
    /\ count' = count + 1
    /\ pending' = pending \cup {IF count = 1 THEN "b" ELSE "a"}
    /\ worker' = TRUE
    /\ UNCHANGED <<calls,stuck,retiring>>
Tick ==
    /\ worker /\ pending # {} /\ ~retiring
    /\ ~Serial \/ calls = 0
    /\ pending' = {} /\ calls' = calls + 1
    /\ UNCHANGED <<count,worker,stuck,retiring>>
Timeout ==
    /\ calls > 0 /\ ~stuck
    /\ stuck' = ~Deadline
    /\ calls' = IF Deadline THEN calls - 1 ELSE calls
    /\ retiring' = (Deadline /\ pending = {} /\ calls = 1)
    /\ UNCHANGED <<count,pending,worker>>
Retire ==
    /\ retiring /\ retiring' = FALSE
    /\ worker' = (Recheck /\ pending # {})
    /\ UNCHANGED <<count,pending,calls,stuck>>
Next == Tap \/ Tick \/ Timeout \/ Retire
Spec == Init /\ [][Next]_vars /\ WF_vars(Tick) /\ WF_vars(Timeout) /\ WF_vars(Retire)
SingleFlight == calls <= 1
BoundedWait == ~stuck
HasWorker == pending # {} => worker
Quiesces == <>[](~worker /\ calls = 0 /\ pending = {})
=========================================================================
