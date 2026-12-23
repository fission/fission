------------------------ MODULE asyncattempts ------------------------
EXTENDS Naturals
\* One message. The store sees leases, the dispatcher also sees the
\* function-specific limit. A worker can crash before or after a call.
CONSTANTS CheckLimit, ResetOnRedrive
VARIABLES limit, leases, calls, phase, redriven
vars == <<limit, leases, calls, phase, redriven>>
StoreLimit == 3
Init ==
    /\ limit \in 1..StoreLimit
    /\ leases = 0 /\ calls = 0 /\ phase = "queued" /\ redriven = FALSE
Lease ==
    /\ phase = "queued" /\ leases < StoreLimit
    /\ leases' = leases + 1 /\ phase' = "leased"
    /\ UNCHANGED <<limit, calls, redriven>>
Dispatch ==
    /\ phase = "leased"
    /\ LET allowed == ~CheckLimit \/ leases <= limit
       IN /\ phase' = IF allowed THEN "called" ELSE "dead"
          /\ calls' = IF allowed THEN calls + 1 ELSE calls
    /\ UNCHANGED <<limit, leases, redriven>>
Expire ==
    /\ phase \in {"leased","called"}
    /\ phase' = IF leases = StoreLimit THEN "dead" ELSE "queued"
    /\ UNCHANGED <<limit, leases, calls, redriven>>
Settle ==
    /\ phase = "called"
    /\ phase' \in {"acked", IF leases >= limit THEN "dead" ELSE "queued"}
    /\ UNCHANGED <<limit, leases, calls, redriven>>
Redrive ==
    /\ phase = "dead" /\ ~redriven
    /\ redriven' = TRUE /\ phase' = "queued" /\ calls' = 0
    /\ leases' = IF ResetOnRedrive THEN 0 ELSE leases
    /\ UNCHANGED limit
Next == Lease \/ Dispatch \/ Expire \/ Settle \/ Redrive
        \/ (phase \in {"acked","dead"} /\ UNCHANGED vars)
WithinLimit == phase = "called" => leases <= limit
BoundedCalls == calls <= limit
CanLease == phase = "queued" => leases < StoreLimit
======================================================================
