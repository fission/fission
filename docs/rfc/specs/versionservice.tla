------------------------- MODULE versionservice -------------------------
(* One retired version key A and an unrelated Service in the same workload
   namespace. A new version B may take the key. An in-flight publish has
   already read A from the API. Cleanup starts from a cached NotFound. *)
CONSTANTS CleanService, WaitForWriter, ConfirmMissing, ScopeSelector, ForgetAttempt
VARIABLES version, service, unrelated, writing, phase, stamp
vars == <<version,service,unrelated,writing,phase,stamp>>
Init ==
    /\ version = "A" /\ service \in {"none","A"} /\ unrelated = TRUE
    /\ writing = (service = "none") /\ stamp = TRUE /\ phase = "live"
Retire ==
    /\ phase = "live" /\ phase' = "missing" /\ version' = "none"
    /\ UNCHANGED <<service,unrelated,writing,stamp>>
Finish ==
    /\ writing /\ writing' = FALSE /\ service' = "A"
    /\ UNCHANGED <<version,unrelated,phase,stamp>>
Recreate ==
    /\ version = "none" /\ ~writing /\ phase # "sweeping"
    /\ version' = "B" /\ service' = "B" /\ stamp' = TRUE
    /\ UNCHANGED <<unrelated,writing,phase>>
Check ==
    /\ phase = "missing" /\ (WaitForWriter => ~writing)
    /\ phase' = IF ConfirmMissing /\ version # "none" THEN "done" ELSE "sweeping"
    /\ UNCHANGED <<version,service,unrelated,writing,stamp>>
Sweep ==
    /\ phase = "sweeping" /\ phase' = "done"
    /\ service' = IF CleanService THEN "none" ELSE service
    /\ unrelated' = ScopeSelector /\ stamp' = ~ForgetAttempt
    /\ UNCHANGED <<version,writing>>
Next == Retire \/ Finish \/ Recreate \/ Check \/ Sweep \/ (phase = "done" /\ UNCHANGED vars)
NoLeak == phase = "done" /\ version = "none" => service = "none"
KeepReplacement == version = "B" => service = "B"
KeepOther == unrelated
AllowRepublish == phase = "done" /\ version = "none" => ~stamp
========================================================================
