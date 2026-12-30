----------------------------- MODULE pkgwatch -----------------------------
(* A command knows the UID returned by its write or initial lookup.
   A pending observation attaches the watcher even for an existing build.
   The builder may complete within one timestamp tick. *)
CONSTANTS CheckUID, CheckDeletion, RememberWrite, RememberPending, RememberLookup
VARIABLES phase, queued, observed, attached, event, sameTick, result
vars == <<phase, queued, observed, attached, event, sameTick, result>>

Init ==
    /\ phase = "lookup" /\ queued \in BOOLEAN /\ attached = FALSE
    /\ observed \in IF queued THEN {FALSE} ELSE BOOLEAN
    /\ event = "none" /\ sameTick \in BOOLEAN /\ result = "none"

(* A command can see an active request while resolving an existing
   Package, before creating a Function or listing package users. *)
Lookup ==
    /\ phase = "lookup"
    /\ phase' = "watch"
    /\ attached' = (observed /\ RememberLookup)
    /\ UNCHANGED <<queued, observed, event, sameTick, result>>

ObservePending ==
    /\ phase = "watch" /\ ~attached
    /\ attached' = TRUE
    /\ UNCHANGED <<phase, queued, observed, event, sameTick, result>>

Finish ==
    /\ phase = "watch"
    /\ event' \in {"replacement", "deleting", "success", "failure"}
    /\ phase' = "done"
    /\ result' =
        IF (CheckUID /\ event' = "replacement") \/ (CheckDeletion /\ event' = "deleting")
        THEN "stop"
        ELSE IF (queued /\ (RememberWrite \/ ~sameTick)) \/ (attached /\ RememberPending)
             THEN IF event' = "failure" THEN "failed" ELSE "succeeded"
             ELSE "idle"
    /\ UNCHANGED <<queued, observed, attached, sameTick>>

Next == Lookup \/ ObservePending \/ Finish
RejectReplacement == event = "replacement" => result = "stop"
RejectDeletion == event = "deleting" => result = "stop"
ReportQueued == queued /\ event = "failure" => result = "failed"
FollowExisting == ~queued /\ attached /\ event = "failure" => result = "failed"
FollowLookup == observed /\ event = "failure" => result = "failed"
IgnoreHistory == ~queued /\ ~observed /\ ~attached /\ event \in {"failure","success"} => result = "idle"
KeepSuccess == (queued \/ observed \/ attached) /\ event = "success" => result = "succeeded"
=============================================================================
