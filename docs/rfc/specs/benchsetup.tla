-------------------------- MODULE benchsetup --------------------------
(* A literal package can retain status on create or wait for the builder.
   A same-name replacement can arrive before observation or during cleanup.
   Admission here is the decision at the observed snapshot. *)
CONSTANT Fault
VARIABLES phase, status, identity, badSample, harmed
vars == <<phase,status,identity,badSample,harmed>>
Init ==
    /\ phase = "waiting" /\ status \in {"empty","ready"}
    /\ identity = "original" /\ badSample = FALSE /\ harmed = FALSE
Controller ==
    /\ phase = "waiting" /\ status = "empty"
    /\ status' \in {"ready","failed"}
    /\ UNCHANGED <<phase,identity,badSample,harmed>>
Edit ==
    /\ phase = "waiting" /\ identity = "original"
    /\ identity' \in {"changed","deleting"}
    /\ UNCHANGED <<phase,status,badSample,harmed>>
Replace ==
    /\ phase # "done" /\ identity # "other"
    /\ identity' = "other" /\ status' = "ready"
    /\ UNCHANGED <<phase,badSample,harmed>>
Observe ==
    /\ phase = "waiting"
    /\ status # "empty" \/ identity # "original" \/ Fault = "early"
    /\ LET allowed == (identity = "original" \/ Fault = "identity")
                      /\ (status = "ready" \/ Fault = "early")
       IN /\ badSample' = (allowed /\ (identity # "original" \/ status # "ready"))
          /\ phase' = IF allowed THEN "accepted" ELSE "cleanup"
    /\ UNCHANGED <<status,identity,harmed>>
Timeout ==
    /\ phase = "waiting" /\ phase' = "cleanup"
    /\ UNCHANGED <<status,identity,badSample,harmed>>
Finish ==
    /\ phase = "accepted" /\ phase' = "cleanup"
    /\ UNCHANGED <<status,identity,badSample,harmed>>
Cleanup ==
    /\ phase = "cleanup" /\ phase' = "done"
    /\ harmed' = (identity = "other" /\ Fault = "name")
    /\ UNCHANGED <<status,identity,badSample>>
Next == Controller \/ Edit \/ Replace \/ Observe \/ Timeout \/ Finish \/ Cleanup
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
ValidSample == ~badSample
KeepReplacement == ~harmed
Settles == <>(phase = "done")
=======================================================================
