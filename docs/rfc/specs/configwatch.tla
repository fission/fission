--------------------------- MODULE configwatch ---------------------------
(* A manager starts its cache before electing a leader. A single key can
   change twice across that handoff. Reconcile reads the latest revision. *)
EXTENDS Naturals
CONSTANTS ListenEarly, Drain, LeaderOnly, IgnoreInitial
VARIABLES leader, observed, pending, queued, applied, premature
vars == <<leader, observed, pending, queued, applied, premature>>
Init ==
    /\ leader = FALSE /\ observed = 0 /\ pending = ~IgnoreInitial
    /\ queued = FALSE /\ applied = 0 /\ premature = FALSE
Change ==
    /\ observed < 2 /\ observed' = observed + 1
    /\ pending' = (pending \/ (~leader /\ ListenEarly))
    /\ queued' = (queued \/ leader)
    /\ UNCHANGED <<leader, applied, premature>>
Elect ==
    /\ ~leader /\ leader' = TRUE
    /\ queued' = (pending /\ Drain) /\ pending' = FALSE
    /\ UNCHANGED <<observed, applied, premature>>
Reconcile ==
    /\ queued \/ (~LeaderOnly /\ pending)
    /\ applied' = observed
    /\ premature' = (premature \/ ~leader)
    /\ queued' = FALSE
    /\ UNCHANGED <<leader, observed, pending>>
Next == Change \/ Elect \/ Reconcile
NoLostChange == leader /\ ~queued => applied = observed
SingleWriter == ~premature
NoStartupRoll == observed = 0 => ~queued
============================================================================
