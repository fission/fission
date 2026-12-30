----------------------- MODULE functionready -----------------------
(* One listed Function already has both conditions for generation 1.
   A Package publication changes its reference and advances generation.
   One competing write can conflict with either builder operation.
   A detached executor callback can arrive before or after either one. *)
EXTENDS Naturals
CONSTANTS UseResponse, RetrySpec, RetryStatus, CheckReference, CheckBuild,
          CheckUID, CheckGeneration, CheckPin, CheckDeletion
VARIABLES phase, conflict, edit, fn, cached, observed, pinned, callback, stale, touched

Init ==
    /\ phase = "spec" /\ conflict \in {"spec","status"}
    /\ edit \in {"metadata","replacement","deleting","stamp","request"}
    /\ fn = [uid |-> 1, gen |-> 1, stamp |-> 1, request |-> 1, deleting |-> FALSE]
    /\ cached = 1 /\ observed = 1 /\ pinned \in BOOLEAN
    /\ callback = "waiting" /\ stale = FALSE /\ touched = FALSE

Compete ==
    /\ phase = conflict
    /\ fn' = CASE edit = "replacement" -> [fn EXCEPT !.uid = 2]
                [] edit = "deleting" -> [fn EXCEPT !.deleting = TRUE]
                [] edit = "stamp" -> [fn EXCEPT !.stamp = 3, !.gen = @ + 1]
                [] edit = "request" -> [fn EXCEPT !.request = 2]
                [] OTHER -> fn
    /\ phase' = IF (IF phase = "spec" THEN RetrySpec ELSE RetryStatus)
                THEN IF phase = "spec" THEN "retrySpec" ELSE "retryStatus"
                ELSE "done"
    /\ UNCHANGED <<conflict,edit,cached,observed,pinned,callback,stale,touched>>

Matches(stamp) ==
    /\ (~CheckUID \/ fn.uid = 1) /\ (~CheckDeletion \/ ~fn.deleting)
    /\ (~CheckReference \/ fn.stamp = stamp)
    /\ (~CheckBuild \/ fn.request = 1)

Stamp ==
    /\ phase = "retrySpec" \/ (phase = "spec" /\ conflict # "spec")
    /\ IF Matches(1)
       THEN /\ fn' = [fn EXCEPT !.gen = @ + 1, !.stamp = 2]
            /\ cached' = IF UseResponse THEN fn'.gen ELSE cached
            /\ phase' = IF cached' = observed THEN "done" ELSE "status"
            /\ touched' = (phase = "retrySpec" /\ edit # "metadata")
       ELSE /\ phase' = "done" /\ UNCHANGED <<fn,cached,touched>>
    /\ UNCHANGED <<conflict,edit,observed,pinned,callback,stale>>

Mark ==
    /\ phase = "retryStatus" \/ (phase = "status" /\ conflict # "status")
    /\ phase' = "done"
    /\ observed' = IF Matches(2) THEN fn.gen ELSE observed
    /\ touched' = touched \/ (phase = "retryStatus" /\ edit # "metadata" /\ Matches(2))
    /\ UNCHANGED <<conflict,edit,fn,cached,pinned,callback,stale>>

Executor ==
    /\ callback = "waiting"
    /\ callback' = IF (~CheckPin \/ ~pinned) /\ (~CheckUID \/ fn.uid = 1)
                      /\ (~CheckGeneration \/ fn.gen = 1) /\ (~CheckDeletion \/ ~fn.deleting)
                   THEN "write" ELSE "skip"
    /\ stale' = (callback' = "write" /\ (pinned \/ fn.uid # 1 \/ fn.gen # 1 \/ fn.deleting))
    /\ UNCHANGED <<phase,conflict,edit,fn,cached,observed,pinned,touched>>

Next == Compete \/ Stamp \/ Mark \/ Executor
Converged == phase = "done" /\ edit = "metadata" => fn.stamp = 2 /\ observed = fn.gen
RespectChange == ~touched
OnlyServed == ~stale
=====================================================================
