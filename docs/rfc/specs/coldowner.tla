---------------------------- MODULE coldowner ----------------------------
(* A request for A generation 1 waits for specialization. The fetcher may
   already see updated Package bytes. The authority is the live Function
   or the pinned FunctionVersion at the post-load validation point. *)
CONSTANTS Recheck, MatchUID, CheckVersion, PermitPinned
VARIABLES phase, live, pinned, retained, accepted
vars == <<phase, live, pinned, retained, accepted>>
Init ==
    /\ phase = "loading" /\ live = "A1"
    /\ pinned \in BOOLEAN /\ retained = TRUE /\ accepted = FALSE
Change ==
    /\ phase = "loading" /\ live = "A1" /\ live' \in {"A2","B1","gone"}
    /\ UNCHANGED <<phase, pinned, retained, accepted>>
Retire ==
    /\ phase = "loading" /\ pinned /\ retained /\ retained' = FALSE
    /\ UNCHANGED <<phase, live, pinned, accepted>>
Finish ==
    /\ phase = "loading" /\ phase' = "done"
    /\ accepted' = (~Recheck \/
          (live # "gone" /\ (~MatchUID \/ live # "B1") /\
           (~pinned \/ ~CheckVersion \/ retained) /\
           (live # "A2" \/ (pinned /\ PermitPinned))))
    /\ UNCHANGED <<live, pinned, retained>>
Next == Change \/ Retire \/ Finish
Generation == accepted /\ ~pinned => live # "A2"
Owner == accepted => live \in {"A1","A2"}
Snapshot == accepted /\ pinned => retained
Available == phase = "done" /\ live \in {"A1","A2"} /\
             (IF pinned THEN retained ELSE live = "A1") => accepted
=============================================================================
