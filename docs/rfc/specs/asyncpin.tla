--------------------------- MODULE asyncpin ---------------------------
(* An enqueue pins v1. The live Function now serves v2. A router replica
   may lack the v1 route even while v1 exists. One retry is modeled. *)
EXTENDS Naturals, Sequences
CONSTANTS FollowRedirect, VerifyGone, FailClosed, CheckMarker
VARIABLES version, route, readOK, phase, attempts, called
vars == <<version, route, readOK, phase, attempts, called>>
Init ==
    /\ version \in {"live", "deleted"}
    /\ route \in {"miss", "function404", "redirect", "ok"}
    /\ readOK \in BOOLEAN
    /\ phase = "post" /\ attempts = 0 /\ called = <<>>

Post ==
    /\ phase = "post"
    /\ called' = IF route = "miss" THEN called ELSE Append(called, "v1")
    /\ phase' = IF route = "miss" \/ (~CheckMarker /\ route = "function404")
                THEN "check"
                ELSE IF route = "redirect" /\ FollowRedirect THEN "follow" ELSE "done"
    /\ attempts' = attempts + 1
    /\ UNCHANGED <<version, route, readOK>>

\* A redirect is a function response. Following it would make a
\* second call before the dispatcher classifies this attempt.
Follow ==
    /\ phase = "follow"
    /\ called' = Append(called, "other")
    /\ phase' = "done"
    /\ UNCHANGED <<version, route, readOK, attempts>>

Check ==
    /\ phase = "check"
    /\ LET fallback == ~VerifyGone \/ (readOK /\ version = "deleted") \/ (~readOK /\ ~FailClosed)
       IN /\ called' = IF fallback THEN Append(called, "v2") ELSE called
          /\ phase' = IF fallback THEN "done" ELSE "retry"
    /\ UNCHANGED <<version, route, readOK, attempts>>

Recover ==
    /\ phase = "retry" /\ attempts = 1
    /\ readOK' = TRUE
    /\ route' = IF version = "live" THEN "ok" ELSE "miss"
    /\ phase' = "post"
    /\ UNCHANGED <<version, called, attempts>>

Next == Post \/ Follow \/ Check \/ Recover
Pinned == (called = <<"v2">>) => (version = "deleted" /\ readOK)
SingleCall == Len(called) <= 1
Recovered == attempts = 2 /\ phase \in {"done", "retry"} => Len(called) = 1
=======================================================================
