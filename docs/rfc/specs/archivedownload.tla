------------------------- MODULE archivedownload -------------------------
(* One GET, one client and a competing writer. The server has already
   sent headers and part of the body. A read failure must break framing
   so a client cannot publish a prefix plus a diagnostic as an archive. *)
CONSTANTS AbortStream, CheckClose, NoReplace, CheckCancel
VARIABLES phase, fault, other, result, saved
vars == <<phase, fault, other, result, saved>>
Init ==
    /\ phase = "copy"
    /\ fault \in {"none","read","close","cancel"}
    /\ other = FALSE /\ result = "absent" /\ saved = FALSE
Compete ==
    /\ phase # "done" /\ ~other
    /\ other' = TRUE /\ result' = "theirs"
    /\ UNCHANGED <<phase, fault, saved>>
Copy ==
    /\ phase = "copy"
    /\ phase' = IF fault = "read" /\ AbortStream THEN "done" ELSE "close"
    /\ UNCHANGED <<fault, other, result, saved>>
Close ==
    /\ phase = "close"
    /\ phase' = IF fault = "close" /\ CheckClose THEN "done" ELSE "publish"
    /\ UNCHANGED <<fault, other, result, saved>>
Publish ==
    /\ phase = "publish" /\ phase' = "done"
    /\ saved' = ~((other /\ NoReplace) \/ (fault = "cancel" /\ CheckCancel))
    /\ result' = IF saved' THEN "ours" ELSE result
    /\ UNCHANGED <<fault, other>>
Next == Compete \/ Copy \/ Close \/ Publish
Intact == saved => fault # "read"
Closed == saved => fault # "close"
Preserved == other => result = "theirs"
Cancelled == fault = "cancel" => ~saved
Success == phase = "done" /\ fault = "none" /\ ~other => saved
=============================================================================
