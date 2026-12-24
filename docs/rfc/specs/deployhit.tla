-------------------------- MODULE deployhit --------------------------
(* One cache entry for a function backed by a Service and a Deployment.
   The two reads are independent. Each object may be replaced or start
   terminating before its own read. Later changes are outside the check. *)
CONSTANTS CheckAddress, RequirePair, MatchUID, CheckDeletion
VARIABLES address, refs, service, deployment, phase, hit
vars == <<address, refs, service, deployment, phase, hit>>
Both == {"svc","dep"}
States == {"original","replaced","terminating","missing"}
Init == /\ address \in BOOLEAN /\ refs \in SUBSET Both
        /\ service = "unread" /\ deployment = "unread"
        /\ phase = "service" /\ hit = FALSE
ReadService ==
    /\ phase = "service" /\ service' \in States /\ phase' = "deployment"
    /\ UNCHANGED <<address, refs, deployment, hit>>
ReadDeployment ==
    /\ phase = "deployment" /\ deployment' \in States \cup {"unavailable"}
    /\ phase' = "check" /\ UNCHANGED <<address, refs, service, hit>>
Valid(s) == /\ s \notin {"missing","unavailable"}
            /\ (~MatchUID \/ s # "replaced")
            /\ (~CheckDeletion \/ s # "terminating")
Decide ==
    /\ phase = "check" /\ phase' = "done"
    /\ hit' = ((~CheckAddress \/ address) /\ (~RequirePair \/ refs = Both)
               /\ ("svc" \notin refs \/ Valid(service))
               /\ ("dep" \notin refs \/ Valid(deployment)))
    /\ UNCHANGED <<address, refs, service, deployment>>
Next == ReadService \/ ReadDeployment \/ Decide
Address == hit => address
Complete == hit => refs = Both
Identity == hit => "replaced" \notin {service,deployment}
Active == hit => "terminating" \notin {service,deployment}
Available == hit => service # "missing" /\ deployment \notin {"missing","unavailable"}
Usable == phase = "done" /\ address /\ refs = Both /\ service = "original" /\ deployment = "original" => hit
=====================================================================
