--------------------------- MODULE warmfeed ---------------------------
(* One managed pod and one cold start. A Running pod first reports a
   partial status. It may regress once after becoming ready. The worker
   reads the cache again before the resourceVersion-guarded claim.
   queued during processing represents the client-go dirty bit. *)
CONSTANT Fault
VARIABLES pod, started, queued, worker, unsafe
vars == <<pod,started,queued,worker,unsafe>>
Init ==
    /\ pod = "partial" /\ started = FALSE /\ queued = FALSE
    /\ worker = "idle" /\ unsafe = FALSE
Complete(p) == p \in {"ready","stable"}
Start ==
    /\ ~started /\ started' = TRUE
    /\ queued' = (Complete(pod) /\ Fault # "seed")
    /\ UNCHANGED <<pod,worker,unsafe>>
Ready ==
    /\ pod \in {"partial","regressed"}
    /\ pod' = IF pod = "partial" THEN "ready" ELSE "stable"
    /\ queued' = (queued \/ (started /\ Fault # "watch"
                  /\ (worker = "idle" \/ Fault # "dirty")))
    /\ UNCHANGED <<started,worker,unsafe>>
Regress ==
    /\ pod = "ready" /\ pod' = "regressed"
    /\ UNCHANGED <<started,queued,worker,unsafe>>
Take ==
    /\ queued /\ worker = "idle"
    /\ queued' = FALSE /\ worker' = "checking"
    /\ UNCHANGED <<started,pod,unsafe>>
Check ==
    /\ worker = "checking"
    /\ LET claim == Complete(pod) \/ Fault = "stale"
       IN /\ worker' = IF claim THEN "claimed" ELSE "rejecting"
          /\ unsafe' = (claim /\ ~Complete(pod))
    /\ UNCHANGED <<started,pod,queued>>
Done ==
    /\ worker = "rejecting" /\ worker' = "idle"
    /\ UNCHANGED <<started,pod,queued,unsafe>>
Next == worker # "claimed" /\ (Start \/ Ready \/ Regress \/ Take \/ Check \/ Done)
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
Reachable == started /\ Complete(pod) /\ worker \in {"idle","rejecting"} => queued
SafeClaim == ~unsafe
Delivered == <>(worker = "claimed")
=======================================================================
