----------------------- MODULE readinessdelivery -----------------------
(* Two eligible Functions have the controller and CLI stamps. The third
   points at an unrelated deployment. A later Package commit can race
   acknowledgment. The two eligible references follow each new commit. *)
EXTENDS Naturals
CONSTANTS Persist, Resume, Retry, CompareVersion, CheckStamp, IncludeCLI, Dedup
VARIABLES version, pending, phase, snapshot, ready, crashed, failed, duplicate, cursor
vars == <<version,pending,phase,snapshot,ready,crashed,failed,duplicate,cursor>>

Init ==
    /\ version = 1 /\ pending = Persist /\ phase = "publish" /\ snapshot = 1
    /\ ready = [i \in 1..3 |-> 0]
    /\ crashed = FALSE /\ failed = FALSE /\ duplicate = FALSE /\ cursor = 1

Eligible == (IF IncludeCLI THEN {1,2} ELSE {1})
            \cup (IF CheckStamp THEN {} ELSE {3})
Write == cursor \in Eligible /\ (~Dedup \/ ready[cursor] # snapshot)

Publish ==
    /\ phase = "publish"
    /\ ready' = IF Write THEN [ready EXCEPT ![cursor] = snapshot] ELSE ready
    /\ duplicate' = (duplicate \/ (Write /\ ready[cursor] = snapshot))
    /\ phase' = IF cursor = 3 THEN "ack" ELSE "publish"
    /\ cursor' = IF cursor = 3 THEN 1 ELSE cursor + 1
    /\ UNCHANGED <<version,pending,snapshot,crashed,failed>>

Interrupt ==
    /\ phase \in {"publish","ack"} /\ ~crashed
    /\ crashed' = TRUE /\ phase' = "read"
    /\ UNCHANGED <<version,pending,snapshot,ready,failed,duplicate,cursor>>

FailWrite ==
    /\ phase = "publish" /\ ~failed /\ Write
    /\ failed' = TRUE /\ phase' = IF Retry THEN "read" ELSE "ack"
    /\ UNCHANGED <<version,pending,snapshot,ready,crashed,duplicate,cursor>>

Read ==
    /\ phase = "read" /\ snapshot' = version
    /\ phase' = IF pending /\ Resume THEN "publish" ELSE "idle"
    /\ cursor' = 1
    /\ UNCHANGED <<version,pending,ready,crashed,failed,duplicate>>

Supersede ==
    /\ version = 1 /\ phase = "ack"
    /\ version' = 2 /\ pending' = Persist
    /\ UNCHANGED <<phase,snapshot,ready,crashed,failed,duplicate,cursor>>

Ack ==
    /\ phase = "ack"
    /\ pending' = IF CompareVersion /\ snapshot # version THEN pending ELSE FALSE
    /\ phase' = "read"
    /\ UNCHANGED <<version,snapshot,ready,crashed,failed,duplicate,cursor>>

Work == Publish \/ Read \/ Ack
Next == Work \/ Interrupt \/ FailWrite \/ Supersede
Spec == Init /\ [][Next]_vars /\ WF_vars(Work)
Settled == <>[](phase = "idle")
Delivered == phase = "idle" => ~pending /\ ready[1] = version /\ ready[2] = version
Unrelated == ready[3] = 0
Idempotent == ~duplicate
========================================================================
