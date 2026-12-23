------------------------- MODULE mqshutdown -------------------------
EXTENDS Naturals
\* One session and one registration request race leadership loss.
\* Consume returns on cancellation. Close completes before Done.
CONSTANT Fault
VARIABLES request, ready, cancelled, worker, clients, returned
vars == <<request,ready,cancelled,worker,clients,returned>>
Init ==
    /\ request = "setup" /\ ready = FALSE /\ cancelled = FALSE
    /\ worker = "running" /\ clients = 2 /\ returned = FALSE
Setup ==
    /\ request = "setup" /\ ~cancelled
    /\ ready' = TRUE /\ request' = "send"
    /\ UNCHANGED <<cancelled,worker,clients,returned>>
Accept ==
    /\ request = "send" /\ worker = "running"
    /\ request' = "accepted"
    /\ UNCHANGED <<ready,cancelled,worker,clients,returned>>
Reply ==
    /\ request = "accepted" /\ worker = "running"
    /\ request' = IF cancelled THEN "rejected" ELSE "registered"
    /\ UNCHANGED <<ready,cancelled,worker,clients,returned>>
Cancel ==
    /\ ~cancelled /\ cancelled' = TRUE
    /\ UNCHANGED <<request,ready,worker,clients,returned>>
Withdraw ==
    /\ cancelled /\ request \in {"setup","send"}
    /\ ready \/ Fault # "wait"
    /\ request' = "rejected"
    /\ UNCHANGED <<ready,cancelled,worker,clients,returned>>
Close ==
    /\ cancelled /\ clients = 2
    /\ clients' = IF Fault = "producer" THEN 1 ELSE 0
    /\ UNCHANGED <<request,ready,cancelled,worker,returned>>
Stop ==
    /\ cancelled /\ worker = "running"
    /\ request # "accepted" \/ Fault = "reply"
    /\ request # "registered" \/ clients # 2
    /\ worker' = "stopped"
    /\ UNCHANGED <<request,ready,cancelled,clients,returned>>
Return ==
    /\ worker = "stopped" /\ ~returned
    /\ returned' = TRUE
    /\ UNCHANGED <<request,ready,cancelled,worker,clients>>
Next == Setup \/ Accept \/ Reply \/ Cancel \/ Withdraw \/ Close \/ Stop \/ Return \/ UNCHANGED vars
NoStrandedReply == worker = "stopped" => request # "accepted"
NoLostWakeup == (cancelled /\ clients # 2 /\ request = "setup") => ENABLED Withdraw
Released == (returned /\ request = "registered") => clients = 0
=====================================================================
