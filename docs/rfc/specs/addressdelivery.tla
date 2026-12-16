------------------------ MODULE addressdelivery ------------------------
EXTENDS Naturals, FiniteSets

\* One address, at most one replacement. The original pod may also
\* serve an independent request. Only local cleanup knows the pod UID.
CONSTANTS ReleaseFailed, RespectTransfer, MatchUID
VARIABLES phase, uid, owners, active
vars == <<phase,uid,owners,active>>
Init ==
    /\ phase \in {"writing","warmup"}
    /\ uid = "original"
    /\ owners \in {{"local"}, {"local","other"}}
    /\ active = Cardinality(owners)
Replace ==
    /\ uid = "original" /\ uid' = "new"
    /\ owners' = {"successor"} /\ active' = 1
    /\ UNCHANGED phase
Accepted ==
    /\ phase = "writing" /\ phase' = "sent"
    /\ owners' = IF uid = "original" THEN (owners \ {"local"}) \cup {"router"} ELSE owners
    /\ UNCHANGED <<uid,active>>
Fail ==
    /\ phase = "writing" /\ phase' = "failed"
    /\ UNCHANGED <<uid,owners,active>>
Settle ==
    /\ phase \in {"failed","warmup","sent"}
    /\ phase' = "done" /\ owners' = owners \ {"local"}
    /\ LET release == CASE phase = "failed" -> ReleaseFailed
                         [] phase = "sent" -> ~RespectTransfer
                         [] OTHER -> TRUE
       IN active' = IF release /\ (uid = "original" \/ ~MatchUID)
                    THEN active - 1 ELSE active
    /\ UNCHANGED uid
Next == Replace \/ Accepted \/ Fail \/ Settle \/ (phase = "done" /\ UNCHANGED vars)
NoLeak == active <= Cardinality(owners)
NoForeignRelease == active >= Cardinality(owners)
=========================================================================
