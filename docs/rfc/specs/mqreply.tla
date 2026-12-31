------------------------- MODULE mqreply -------------------------
EXTENDS Naturals
(* One successful invocation with a configured response topic.
   The first two bytes fit. A third proves overflow. A read failure
   at the boundary must not certify a complete two-byte message.
   kafkaack models claim restart and subsequent offsets separately. *)
CONSTANT Fault
VARIABLES kind, size, broken, read, phase, sent, ack, settled
vars == <<kind, size, broken, read, phase, sent, ack, settled>>
Limit == 2
Complete == ~broken /\ size <= Limit

Init ==
    /\ kind \in {"kafka","statestore"} /\ size \in 0..4
    /\ broken \in BOOLEAN /\ read = 0 /\ phase = "read"
    /\ sent = FALSE /\ ack = FALSE /\ settled = FALSE

Read ==
    /\ phase = "read"
    /\ LET budget == CASE Fault = "prefix" -> Limit
                       [] Fault = "unbounded" -> 4
                       [] OTHER -> Limit + 1
       IN IF read < size /\ read < budget
          THEN /\ read' = read + 1 /\ UNCHANGED phase
          ELSE /\ UNCHANGED read
               /\ phase' = IF read > Limit \/ (broken /\ Fault # "short")
                           THEN "settle" ELSE "send"
    /\ UNCHANGED <<kind,size,broken,sent,ack,settled>>

Publish ==
    /\ phase = "send" /\ sent' = TRUE /\ ack' \in BOOLEAN
    /\ phase' = "settle"
    /\ UNCHANGED <<kind,size,broken,read,settled>>

Finish ==
    /\ phase = "settle" /\ phase' = "done"
    /\ settled' = (kind = "statestore" \/ ack \/ Fault = "mark")
    /\ UNCHANGED <<kind,size,broken,read,sent,ack>>

Next == Read \/ Publish \/ Finish
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
Whole == sent => Complete
Bounded == read <= Limit + 1
Confirmed == kind = "kafka" /\ settled => ack
Policy == phase = "done" => (sent = Complete /\ settled = (kind = "statestore" \/ ack))
Terminates == <>(phase = "done")
=================================================================
