-------------------------- MODULE pkgstatus --------------------------
(* One Package UID and spec generation. The CLI has just installed new
   source or a prebuilt deployment. The API response still has the previous
   build status. Timestamps can coincide across attempts. *)
EXTENDS Naturals
CONSTANTS JoinBuild, GuardResult, GuardAttempt, GuardLegacy, ClearAttempt, SetReady
VARIABLES request, original, live, phase, seen, race, written

Init ==
    /\ request \in {"pending","none"}
    /\ original \in IF request = "pending"
                    THEN {[state |-> "failed", id |-> 0, observed |-> 1, ready |-> FALSE, rv |-> 1]}
                    ELSE {[state |-> "running", id |-> i, observed |-> 1, ready |-> FALSE, rv |-> 1] : i \in {0,1}}
    /\ live = original /\ seen = original
    /\ phase = "read" /\ race = "none" /\ written = FALSE

Compete ==
    /\ race = "none" /\ phase \in {"read","commit"}
    /\ race' \in IF request = "pending" THEN {"metadata","start","failure"}
                ELSE {"metadata","restart"}
    /\ live' = [live EXCEPT !.rv = @+1,
                 !.state = IF race' = "start" THEN "running" ELSE @,
                 !.id = CASE race' = "start" -> 2
                           [] race' = "restart" /\ @ # 0 -> 2
                           [] OTHER -> @,
                 !.observed = IF race' = "failure" THEN 2 ELSE @]
    /\ UNCHANGED <<request, original, phase, seen, written>>

Read ==
    /\ phase = "read"
    /\ seen' = live
    /\ phase' = CASE JoinBuild /\ request = "pending" /\ live.state = "running" -> "joined"
                   [] GuardResult /\ live.observed # original.observed -> "stop"
                   [] GuardAttempt /\ request = "none" /\ live.id # original.id -> "stop"
                   [] GuardLegacy /\ request = "none" /\ live.id = 0 /\ live.rv # original.rv -> "stop"
                   [] OTHER -> "commit"
    /\ UNCHANGED <<request, original, live, race, written>>

Commit ==
    /\ phase = "commit"
    /\ IF seen.rv # live.rv
       THEN /\ phase' = "read" /\ UNCHANGED <<live, written>>
       ELSE /\ phase' = "done" /\ written' = TRUE
            /\ live' = [seen EXCEPT !.rv = @+1, !.state = request,
                          !.id = IF ClearAttempt THEN 0 ELSE @,
                          !.observed = 2, !.ready = (SetReady /\ request = "none")]
    /\ UNCHANGED <<request, original, seen, race>>

Next == Compete \/ Read \/ Commit
FollowRunning == race = "start" => ~written /\ phase # "stop"
KeepResult == race = "failure" => ~written
KeepAttempt == race = "restart" => ~written
NoOrphan == written => live.id = 0
ReadyMatches == written => live.ready = (request = "none")
AllowMetadata == race = "metadata" /\ original.id # 0 => phase # "stop"
=======================================================================
