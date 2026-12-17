----------------------------- MODULE uploadretry -----------------------------
(* One artifact and two storage attempts at most. The source may change
   after bytes are sent. A sibling file belongs to a separate build. *)
CONSTANTS KeepSource, HashStream, OwnStaging, CheckID
VARIABLES phase, source, sent, digest, sibling, retried, ack
vars == <<phase, source, sent, digest, sibling, retried, ack>>
Init ==
    /\ phase = "ready" /\ source = "original" /\ sent = "none"
    /\ digest = "none" /\ sibling = "other" /\ retried = FALSE /\ ack = "none"
Send ==
    /\ phase = "ready" /\ source # "missing"
    /\ phase' = "sent" /\ sent' = source
    /\ source' = IF KeepSource THEN source ELSE "missing"
    /\ sibling' = IF OwnStaging THEN sibling ELSE source
    /\ UNCHANGED <<digest, retried, ack>>
Change ==
    /\ phase = "sent" /\ source = "original" /\ source' = "modified"
    /\ UNCHANGED <<phase, sent, digest, sibling, retried, ack>>
Reply ==
    /\ phase = "sent" /\ ack' \in {"failure", "empty", "id"}
    /\ IF ack' = "id" \/ (ack' = "empty" /\ ~CheckID)
       THEN /\ phase' = "done" /\ digest' = IF HashStream THEN sent ELSE source
            /\ UNCHANGED retried
       ELSE /\ phase' = IF retried THEN "failed" ELSE "ready"
            /\ retried' = TRUE /\ UNCHANGED digest
    /\ UNCHANGED <<source, sent, sibling>>
Next == Send \/ Change \/ Reply
Retryable == phase \in {"ready","failed"} => source # "missing"
Consistent == phase = "done" => digest = sent
Isolated == sibling = "other"
Identified == phase = "done" => ack = "id"
=============================================================================
