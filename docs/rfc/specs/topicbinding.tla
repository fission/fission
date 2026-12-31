------------------------ MODULE topicbinding ------------------------
EXTENDS Integers
(* One trigger, one retry, one publisher waiting for BindingReady.
   A separate event can arrive during a failed create. Sequence numbers
   start at one, so position zero is a valid saved cursor. *)
CONSTANT Fault
VARIABLES phase, head, saved, first, bound, event, delivered
vars == <<phase, head, saved, first, bound, event, delivered>>

Init ==
    /\ phase = "init" /\ head = 0 /\ saved = -1 /\ first = -1
    /\ bound = (Fault = "early") /\ event = 0 /\ delivered = FALSE

Fail ==
    /\ phase = "init" /\ phase' = "retry"
    /\ saved' \in {-1, head} /\ first' = saved'
    /\ bound' = (bound \/ Fault = "ignore")
    /\ UNCHANGED <<head, event, delivered>>

ConcurrentPublish ==
    /\ phase = "retry" /\ head < 2
    /\ head' = head + 1
    /\ UNCHANGED <<phase, saved, first, bound, event, delivered>>

Initialize ==
    /\ phase # "running" /\ phase' = "running"
    /\ saved' = IF saved = -1 \/ Fault = "reset" THEN head ELSE saved
    /\ first' = IF first = -1 THEN saved' ELSE first
    /\ bound' = TRUE
    /\ UNCHANGED <<head, event, delivered>>

Publish ==
    /\ bound /\ event = 0 /\ head' = head + 1 /\ event' = head'
    /\ UNCHANGED <<phase, saved, first, bound, delivered>>

Consume ==
    /\ phase = "running" /\ event > saved /\ ~delivered
    /\ delivered' = TRUE
    /\ UNCHANGED <<phase, head, saved, first, bound, event>>

Next == Fail \/ ConcurrentPublish \/ Initialize \/ Publish \/ Consume
Spec == Init /\ [][Next]_vars /\ WF_vars(Initialize) /\ WF_vars(Publish) /\ WF_vars(Consume)
FirstPublishVisible == phase = "running" /\ event > 0 => saved < event
Resume == saved = first
Acknowledged == bound => phase = "running" /\ saved >= 0
EventuallyDelivered == <>delivered
====================================================================
