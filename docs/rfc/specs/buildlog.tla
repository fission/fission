-------------------------- MODULE buildlog --------------------------
(* Each element represents a byte. ! is a final diagnostic, # the
   truncation notice. A legacy builder can return an unlimited log.
   The manager can append another message after receiving the reply. *)
EXTENDS Naturals, Sequences
CONSTANTS LimitSender, LimitStatus, KeepTail
VARIABLES phase, legacy, stream, reply, stored
vars == <<phase, legacy, stream, reply, stored>>
Budget == 3
Limit(s) ==
    IF Len(s) <= Budget THEN s
    ELSE IF KeepTail THEN <<"#">> \o SubSeq(s, Len(s) - Budget + 2, Len(s))
         ELSE SubSeq(s, 1, Budget - 1) \o <<"#">>
Init ==
    /\ legacy \in BOOLEAN /\ phase = "write"
    /\ stream = <<>> /\ reply = <<>> /\ stored = <<>>
Write ==
    /\ phase = "write" /\ Len(stream) < 5
    /\ stream' = Append(stream, "x")
    /\ UNCHANGED <<phase, legacy, reply, stored>>
Send ==
    /\ phase = "write" /\ phase' = "receive"
    /\ stream' = Append(stream, "!")
    /\ reply' = IF legacy \/ ~LimitSender THEN stream' ELSE Limit(stream')
    /\ UNCHANGED <<legacy, stored>>
Commit ==
    /\ phase = "receive" /\ phase' = "done"
    /\ \E extra \in {<<>>, <<"m">>} :
          /\ stored' = IF LimitStatus THEN Limit(reply \o extra) ELSE reply \o extra
          /\ stream' = stream \o extra
    /\ UNCHANGED <<legacy, reply>>
Next == Write \/ Send \/ Commit
SmallReply == legacy \/ Len(reply) <= Budget
FitsStatus == Len(stored) <= Budget
Diagnostic == phase = "done" => \E i \in 1..Len(stored) : stored[i] = "!"
ShortIntact == (phase = "done" /\ Len(stream) <= Budget) => stored = stream
=====================================================================
