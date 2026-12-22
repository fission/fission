-------------------------- MODULE aliasresult --------------------------
(* A terminal alias update and a CanaryConfig status patch are distinct
   writes. The controller may restart between them. The alias resolver
   can update history independently of the status patch. *)
CONSTANTS Record, Fence, WaitForStatus
VARIABLES decision, phase, current, history, status, receipt, observed
vars == <<decision, phase, current, history, status, receipt, observed>>
Init ==
    /\ decision \in {"promote", "rollback"}
    /\ phase = "commit" /\ current = TRUE /\ history = FALSE
    /\ status = "pending" /\ receipt = FALSE /\ observed = "none"
Commit ==
    /\ phase = "commit" /\ phase' = "patch"
    /\ receipt' = Record
    /\ UNCHANGED <<decision, current, history, status, observed>>
History ==
    /\ phase # "commit" /\ ~history /\ history' = TRUE
    /\ UNCHANGED <<decision, phase, current, status, receipt, observed>>
Restart ==
    /\ phase = "patch" /\ phase' = "recover"
    /\ current' \in BOOLEAN
    /\ UNCHANGED <<decision, history, status, receipt, observed>>
Patch ==
    /\ phase \in {"patch","recover"} /\ phase' = "done"
    /\ status' = IF ~current /\ Fence THEN "pending"
                 ELSE IF phase = "patch" \/ receipt THEN decision
                 ELSE IF decision = "promote" THEN "rollback" ELSE "shift"
    /\ UNCHANGED <<decision, current, history, receipt, observed>>
Read ==
    /\ current /\ history /\ observed = "none"
    /\ ~WaitForStatus \/ status # "pending"
    /\ observed' = status
    /\ UNCHANGED <<decision, phase, current, history, status, receipt>>
Next == Commit \/ History \/ Restart \/ Patch \/ Read
Recovered == phase = "done" /\ current => status = decision
Isolated == ~current => status = "pending"
Visible == observed # "pending"
========================================================================
