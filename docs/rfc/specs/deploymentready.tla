------------------------ MODULE deploymentready ------------------------
(* A generation-2 edit supplies a deployment or removes the last archive.
   The Package previously reported a successful generation-1 build.
   A Function may have already followed the edit through the CLI. *)
CONSTANTS CheckArchive, ResetBuild, Refresh, HonorPin, IncludeCLI,
          CheckCommit, CheckStamp, KeepAvailable
VARIABLES archive, owner, phase, stamp, pkg, ready, outcome, initial
vars == <<archive,owner,phase,stamp,pkg,ready,outcome,initial>>

Init ==
    /\ archive \in BOOLEAN
    /\ owner \in IF archive THEN {"follow","cli","pin"} ELSE {"follow"}
    /\ stamp = IF owner = "cli" THEN 2 ELSE 1
    /\ initial = IF owner = "cli" THEN "available" ELSE "old"
    /\ ready = initial /\ phase = "stamp" /\ outcome = "none"
    /\ pkg = [gen |-> 1, status |-> "succeeded", request |-> "old"]

Publish ==
    /\ phase = "stamp"
    /\ stamp' = IF (archive \/ ~CheckArchive) /\ (owner # "pin" \/ ~HonorPin)
                THEN 2 ELSE stamp
    /\ phase' = "commit"
    /\ UNCHANGED <<archive,owner,pkg,ready,outcome,initial>>

Commit ==
    /\ phase = "commit"
    /\ outcome' \in {"accepted","superseded"}
    /\ IF outcome' = "accepted"
       THEN pkg' = [gen |-> IF Refresh THEN 2 ELSE pkg.gen,
                    status |-> IF ~archive /\ CheckArchive THEN "failed"
                               ELSE IF ResetBuild THEN "none" ELSE pkg.status,
                    request |-> IF ~ResetBuild THEN pkg.request ELSE IF archive THEN "none" ELSE "new"]
       ELSE UNCHANGED pkg
    /\ phase' = "notify"
    /\ UNCHANGED <<archive,owner,stamp,ready,initial>>

Retarget ==
    /\ phase = "notify" /\ stamp # 3
    /\ stamp' = 3
    /\ UNCHANGED <<archive,owner,phase,pkg,ready,outcome,initial>>

Notify ==
    /\ phase = "notify"
    /\ ready' = CASE CheckCommit /\ outcome # "accepted" -> ready
                  [] CheckStamp /\ stamp = 3 -> ready
                  [] HonorPin /\ owner = "pin" -> ready
                  [] owner = "cli" /\ ~IncludeCLI -> ready
                  [] pkg.status = "failed" -> "failed"
                  [] KeepAvailable /\ ready = "available" -> "confirmed"
                  [] OTHER -> "deployable"
    /\ phase' = "done"
    /\ UNCHANGED <<archive,owner,stamp,pkg,outcome,initial>>

Next == Publish \/ Commit \/ Retarget \/ Notify
NoEmpty == ~archive => stamp # 2 /\ (outcome = "accepted" => pkg.status = "failed")
Fresh == outcome = "accepted" => pkg.gen = 2
NoHistory == outcome = "accepted" /\ archive => pkg.status = "none" /\ pkg.request = "none"
Pinned == owner = "pin" => stamp # 2 /\ ready = initial
Committed == outcome # "accepted" => ready = initial
StillTarget == stamp = 3 => ready = initial
Reported == phase = "done" /\ outcome = "accepted" /\ stamp # 3 /\ owner # "pin"
            => IF archive THEN ready \in {"confirmed","deployable"} ELSE ready = "failed"
Serving == owner = "cli" => ready \in {"available","confirmed"}
========================================================================
