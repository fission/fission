------------------------ MODULE buildrequest ------------------------
(* Two requests for one UID and generation. All failure evidence except
   the request ID is identical. cycle is a ghost counter, invisible to
   the clients. The status response can pre-bind a watcher before GET. *)
EXTENDS Naturals
CONSTANTS Rotate, Preserve, Bind, CheckWatch, CheckRetry
VARIABLES cycle, id, attempt, state, expected, target, watch, retry, overwritten

Init ==
    /\ cycle = 1 /\ id = 1 /\ attempt = 0 /\ state = "pending"
    /\ target \in {0,1}
    /\ expected = IF Bind THEN target ELSE 0
    /\ watch = "waiting" /\ retry = 0 /\ overwritten = FALSE

Start ==
    /\ state \in {"pending","running"} /\ attempt < 2
    /\ attempt' = attempt + 1 /\ state' = "running"
    /\ id' = IF Preserve THEN id ELSE id + 2
    /\ UNCHANGED <<cycle,expected,target,watch,retry,overwritten>>

Finish ==
    /\ state \in {"pending","running"}
    /\ state' = "failed" /\ attempt' = 0
    /\ UNCHANGED <<cycle,id,expected,target,watch,retry,overwritten>>

Queue ==
    /\ state = "failed" /\ cycle = 1
    /\ cycle' = 2 /\ id' = IF Rotate THEN 2 ELSE id
    /\ state' = "pending"
    /\ UNCHANGED <<attempt,expected,target,watch,retry,overwritten>>

Poll ==
    /\ watch = "waiting"
    /\ target' = IF target = 0 THEN cycle ELSE target
    /\ expected' = IF expected = 0 THEN id ELSE expected
    /\ watch' = CASE CheckWatch /\ expected # 0 /\ expected # id -> "stop"
                    [] state = "failed" -> IF target' = cycle THEN "reported" ELSE "wrong"
                    [] OTHER -> watch
    /\ UNCHANGED <<cycle,id,attempt,state,retry,overwritten>>

(* A competing status write can invalidate the first decision.
   A conflict retry reads the latest failure against the first ID. *)
Observe ==
    /\ retry = 0 /\ state = "failed" /\ cycle = 1
    /\ retry' = id
    /\ UNCHANGED <<cycle,id,attempt,state,expected,target,watch,overwritten>>

Retry ==
    /\ retry \in 1..6 /\ state = "failed"
    /\ overwritten' = (cycle # 1 /\ (~CheckRetry \/ retry = id))
    /\ retry' = 7
    /\ UNCHANGED <<cycle,id,attempt,state,expected,target,watch>>

Next == Start \/ Finish \/ Queue \/ Poll \/ Observe \/ Retry
        \/ (state = "failed" /\ cycle = 2 /\ UNCHANGED <<cycle,id,attempt,state,expected,target,watch,retry,overwritten>>)
Stable == cycle = 1 => id = 1
OwnResult == watch # "wrong"
KeepFailure == ~overwritten
=====================================================================
