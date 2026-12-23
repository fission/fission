------------------------- MODULE cursorretry -------------------------
EXTENDS Naturals
\* One terminal event is followed by a failed write or a lost response.
\* A peer may commit a later event before the next successful idle poll.
CONSTANT Fault
VARIABLES phase, durable, confirmed, version, peer
vars == <<phase,durable,confirmed,version,peer>>
Init ==
    /\ phase = "delivered" /\ durable = 0 /\ confirmed = 0
    /\ version = 1 /\ peer = FALSE
Interrupt(applied) ==
    /\ phase = "delivered" /\ phase' = "idle"
    /\ durable' = IF applied THEN 1 ELSE 0
    /\ version' = IF applied THEN 2 ELSE 1
    /\ confirmed' = IF Fault = "assume" THEN 1 ELSE 0
    /\ UNCHANGED peer
PeerCommit ==
    /\ phase = "idle" /\ ~peer
    /\ peer' = TRUE /\ durable' = 2 /\ version' = version + 1
    /\ UNCHANGED <<phase,confirmed>>
Poll ==
    /\ phase = "idle" /\ phase' = "polled"
    /\ LET retry == confirmed < 1 /\ Fault # "skip"
           write == retry /\ (version = 1 \/ Fault = "blind")
       IN /\ durable' = IF write THEN 1 ELSE durable
          /\ version' = IF write THEN version + 1 ELSE version
          /\ confirmed' = IF retry THEN durable' ELSE confirmed
    /\ UNCHANGED peer
Next == (\E ok \in BOOLEAN : Interrupt(ok)) \/ PeerCommit \/ Poll
        \/ (phase = "polled" /\ UNCHANGED vars)
Recovered == phase = "polled" => confirmed = durable /\ durable >= 1
SafeTrim == confirmed <= durable
Monotonic == peer => durable = 2
======================================================================
