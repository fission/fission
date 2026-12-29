----------------------------- MODULE pkgwatch -----------------------------
(* A command knows the UID returned by its write or initial lookup.
   A pending observation attaches the watcher even for an existing build.
   The builder may complete within one timestamp tick. *)
CONSTANTS CheckUID, CheckDeletion, RememberWrite, RememberPending
VARIABLES phase, queued, attached, event, sameTick, result
vars == <<phase, queued, attached, event, sameTick, result>>

Init ==
    /\ phase = "watch" /\ queued \in BOOLEAN /\ attached = FALSE
    /\ event = "none" /\ sameTick \in BOOLEAN /\ result = "none"

ObservePending ==
    /\ phase = "watch" /\ ~attached
    /\ attached' = TRUE
    /\ UNCHANGED <<phase, queued, event, sameTick, result>>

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
    /\ UNCHANGED <<queued, attached, sameTick>>

Next == ObservePending \/ Finish
RejectReplacement == event = "replacement" => result = "stop"
RejectDeletion == event = "deleting" => result = "stop"
ReportQueued == queued /\ event = "failure" => result = "failed"
FollowExisting == ~queued /\ attached /\ event = "failure" => result = "failed"
IgnoreHistory == ~queued /\ ~attached /\ event \in {"failure","success"} => result = "idle"
KeepSuccess == (queued \/ attached) /\ event = "success" => result = "succeeded"
=============================================================================
