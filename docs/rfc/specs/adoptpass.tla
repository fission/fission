------------------------- MODULE adoptpass -------------------------
\* Each executor type has one live object and one orphan left by the
\* previous instance. Both initially carry the old instance ID.
CONSTANTS RequireComplete, RequireLeader, RevokeReady
Types == {"pool", "deploy"}
VARIABLES active, result, swept, deleted, synced, late
vars == <<active,result,swept,deleted,synced,late>>
Init ==
    /\ active = TRUE /\ result = [t \in Types |-> "pending"]
    /\ swept = {} /\ deleted = {} /\ synced = FALSE /\ late = FALSE
Adopt(t, outcome) ==
    /\ result[t] = "pending"
    /\ result' = [result EXCEPT ![t] = outcome]
    /\ UNCHANGED <<active,swept,deleted,synced,late>>
Sweep(t) ==
    /\ t \notin swept /\ result[t] # "pending"
    /\ (active \/ ~RequireLeader)
    /\ (result[t] = "stamped" \/ ~RequireComplete)
    /\ swept' = swept \cup {t}
    /\ deleted' = IF result[t] = "stamped" THEN deleted ELSE deleted \cup {t}
    /\ late' = (late \/ ~active)
    /\ UNCHANGED <<active,result,synced>>
\* The startup wait can time out while adoption is still running.
Sync ==
    /\ ~synced /\ (active \/ ~RevokeReady)
    /\ synced' = TRUE
    /\ UNCHANGED <<active,result,swept,deleted,late>>
Stop ==
    /\ active /\ active' = FALSE
    /\ synced' = IF RevokeReady THEN FALSE ELSE synced
    /\ UNCHANGED <<result,swept,deleted,late>>
Work == \E t \in Types :
    Sweep(t) \/ (\E outcome \in {"stamped","list failed","write failed"} : Adopt(t,outcome))
Next == Work \/ Sync \/ Stop \/ UNCHANGED vars
Spec == Init /\ [][Next]_vars /\ WF_vars(Work)
KeepLive == deleted = {}
NoLateCleanup == ~late
NoLateReady == synced => active
Independent == \A t \in Types : (result[t] = "stamped") ~> (t \in swept \/ ~active)
=====================================================================
