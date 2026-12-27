-------------------- MODULE servicerefusal --------------------
(* A Deployment Service can retain the same DNS name after wake-up.
   Cache identities distinguish two publications of that name.
   A concurrent request may refresh the cache before eviction. *)
CONSTANTS DropRefused, MatchPublication, RestrictScope
VARIABLES mode, entry, phase, refreshed
vars == <<mode, entry, phase, refreshed>>
Init ==
    /\ mode \in {"idleService", "timeout", "pod", "fixedService"}
    /\ entry = "old" /\ phase = "dial" /\ refreshed = FALSE
Refresh ==
    /\ ~refreshed /\ phase \in {"dial", "failed", "retry"}
    /\ refreshed' = TRUE /\ entry' = "new"
    /\ UNCHANGED <<mode, phase>>
Fail ==
    /\ phase = "dial" /\ phase' = "failed"
    /\ UNCHANGED <<mode, entry, refreshed>>
Invalidate ==
    /\ phase = "failed" /\ phase' = "retry"
    /\ entry' = IF DropRefused /\ (mode = "idleService" \/ ~RestrictScope)
                    /\ (entry = "old" \/ ~MatchPublication)
                THEN "empty" ELSE entry
    /\ UNCHANGED <<mode, refreshed>>
Resolve ==
    /\ phase = "retry"
    /\ phase' = CASE entry = "empty" -> "rpc"
                  [] entry = "new" -> "reuseNew"
                  [] OTHER -> "reuseOld"
    /\ UNCHANGED <<mode, entry, refreshed>>
Next == Refresh \/ Fail \/ Invalidate \/ Resolve
NoStaleRetry == mode = "idleService" => phase # "reuseOld"
KeepRefresh == refreshed => entry = "new"
Scope == mode # "idleService" => entry # "empty"
===============================================================
