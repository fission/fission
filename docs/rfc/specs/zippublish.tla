--------------------------- MODULE zippublish ---------------------------
(* One source, a similarly named file, and one prior destination.
   Close of the ZIP stream and close of the file can fail separately. *)
CONSTANTS Literal, Stage, CheckZip, CheckFile, CheckCancel
VARIABLES phase, chosen, dest, fault, temp
Init ==
    /\ phase = "start" /\ chosen = "none" /\ temp = FALSE
    /\ dest = "old"
    /\ fault \in {"none","read","zip","file","cancel","rename"}
Prepare ==
    /\ phase = "start" /\ phase' = "writing"
    /\ chosen' = IF Literal THEN "source" ELSE "sibling"
    /\ dest' = IF Stage THEN dest ELSE "partial"
    /\ temp' = Stage /\ UNCHANGED fault
Finish ==
    /\ phase = "writing"
    /\ phase' = IF fault = "read" \/ (CheckZip /\ fault = "zip")
                    \/ (CheckFile /\ fault = "file") THEN "failed" ELSE "ready"
    /\ temp' = (temp /\ phase' = "ready")
    /\ UNCHANGED <<chosen, dest, fault>>
Publish ==
    /\ phase = "ready"
    /\ phase' = IF fault = "rename" \/ (CheckCancel /\ fault = "cancel")
                THEN "failed" ELSE "success"
    /\ dest' = IF phase' = "success" THEN chosen ELSE dest
    /\ temp' = FALSE /\ UNCHANGED <<chosen, fault>>
Next == Prepare \/ Finish \/ Publish
Exact == phase = "success" => dest = "source"
Preserved == phase # "success" => dest = "old"
Finalized == phase = "success" => fault # "zip"
Closed == phase = "success" => fault # "file"
Active == phase = "success" => fault # "cancel"
Cleanup == phase \in {"success","failed"} => ~temp
Outcome == (phase = "failed" => fault # "none") /\
           (phase = "success" => fault \notin {"read","rename"})
=========================================================================
