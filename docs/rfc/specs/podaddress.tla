-------------------------- MODULE podaddress --------------------------
(* Startup observes pod A. A replacement may reuse both name and IP.
   A ready informer snapshot is the boundary of the cache validation.
   Direct addresses use host and runtime port. Istio uses a Service. *)
CONSTANTS GuardStamp, CheckUID, ExactHost, CheckPort
VARIABLES phase, live, entry, address, istio, routed, stamped
vars == <<phase,live,entry,address,istio,routed,stamped>>
Init ==
    /\ phase = "listed" /\ live = "A" /\ entry = "none"
    /\ address \in {"exact","prefix","wrongPort"}
    /\ istio \in BOOLEAN /\ routed = FALSE /\ stamped = "none"
Replace ==
    /\ live = "A" /\ phase # "done" /\ live' = "B"
    /\ UNCHANGED <<phase,entry,address,istio,routed,stamped>>
Adopt ==
    /\ phase = "listed"
    /\ IF GuardStamp /\ live # "A"
       THEN /\ phase' = "done" /\ UNCHANGED <<entry,stamped>>
       ELSE /\ phase' = "cached" /\ entry' = live /\ stamped' = live
    /\ UNCHANGED <<live,address,istio,routed>>
Validate ==
    /\ phase = "cached" /\ phase' = "done"
    /\ routed' = ((CheckUID => live = entry) /\
                 (istio \/ ((ExactHost => address # "prefix") /\
                             (CheckPort => address # "wrongPort"))))
    /\ UNCHANGED <<live,entry,address,istio,stamped>>
Next == Replace \/ Adopt \/ Validate \/ (phase = "done" /\ UNCHANGED vars)
StampObserved == stamped # "B"
RouteObserved == routed => live = "A"
ExactAddress == routed /\ ~istio => address = "exact"
ServeValid == phase = "done" /\ live = "A" /\ (istio \/ address = "exact") => routed
========================================================================
