--------------------------- MODULE buildresult ---------------------------
(* One build of A. Each write represents a fresh read and conditional
   update. A conflicting write invalidates the read and forces a retry. *)
CONSTANTS CheckInput, CheckOwner, CheckAttempt, CheckGeneration, RetryFailure, Recheck
VARIABLES success, live, phase, seen, stale
vars == <<success, live, phase, seen, stale>>
Init ==
    /\ success \in BOOLEAN
    /\ live = "A" /\ seen = "none" /\ stale = FALSE
    /\ phase = IF success THEN "spec" ELSE "status"

Writes == {"spec", "status"}
Edit ==
    /\ live = "A" /\ phase \in Writes
    /\ live' \in {"B", "replacement", "pending", "resumed", "deployment"}
    /\ UNCHANGED <<success, phase, seen, stale>>

Read ==
    /\ phase \in Writes /\ seen = "none"
    /\ seen' = live
    /\ UNCHANGED <<success, phase, live, stale>>

Write ==
    /\ phase \in Writes /\ seen # "none"
    /\ LET valid == /\ (CheckInput => seen # "B")
                    /\ (CheckOwner => seen \notin {"replacement", "pending"})
                    /\ (CheckAttempt => seen # "resumed")
                    /\ (CheckGeneration => seen # "deployment")
           conflict == Recheck /\ seen # live
       IN /\ phase' = IF conflict THEN phase
                      ELSE IF valid THEN IF phase = "spec" THEN "status" ELSE "done"
                      ELSE IF success \/ RetryFailure THEN "retry" ELSE "done"
          /\ stale' = (stale \/ (~conflict /\ valid /\ live # "A"))
    /\ seen' = "none"
    /\ UNCHANGED <<success, live>>

Next == Edit \/ Read \/ Write
CurrentBuild == ~stale
ChangedInputRetried == (phase = "done" /\ ~stale) => live = "A"
NoSpuriousRetry == phase = "retry" => live # "A"
=============================================================================
