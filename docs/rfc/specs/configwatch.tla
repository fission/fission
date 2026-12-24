--------------------------- MODULE configwatch ---------------------------
(* A manager starts its cache before electing a leader. A single key can
   change twice across that handoff, including deletion and recreation. *)
EXTENDS Naturals
CONSTANTS ListenEarly, Drain, LeaderOnly, IgnoreInitial, WatchAdds
VARIABLES leader, present, observed, pending, queued, applied, premature
vars == <<leader, present, observed, pending, queued, applied, premature>>
Init ==
    /\ leader = FALSE /\ present = TRUE /\ observed = 0 /\ pending = ~IgnoreInitial
    /\ queued = FALSE /\ applied = 0 /\ premature = FALSE
Change ==
    /\ observed < 2 /\ observed' = observed + 1
    /\ present' = TRUE
    /\ LET notify == present \/ WatchAdds IN
        /\ pending' = (pending \/ (notify /\ ~leader /\ ListenEarly))
        /\ queued' = (queued \/ (notify /\ leader))
    /\ UNCHANGED <<leader, applied, premature>>
Delete ==
    /\ present /\ present' = FALSE /\ pending' = FALSE
    /\ UNCHANGED <<leader, observed, queued, applied, premature>>
Elect ==
    /\ ~leader /\ leader' = TRUE
    /\ queued' = (pending /\ Drain) /\ pending' = FALSE
    /\ UNCHANGED <<present, observed, applied, premature>>
Reconcile ==
    /\ queued \/ (~LeaderOnly /\ pending)
    /\ applied' = IF present THEN observed ELSE applied
    /\ premature' = (premature \/ ~leader)
    /\ queued' = FALSE
    /\ UNCHANGED <<leader, present, observed, pending>>
Next == Change \/ Delete \/ Elect \/ Reconcile
NoLostChange == present /\ leader /\ ~queued => applied = observed
SingleWriter == ~premature
NoStartupRoll == observed = 0 => ~queued
============================================================================
