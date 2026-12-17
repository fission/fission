----------------------------- MODULE publisher -----------------------------
EXTENDS Naturals, Sequences, FiniteSets
(* Two sends may enter the channel in a different order from their
   increments. A count owns a unit of work, not a specific request.
   The second send can also represent a delayed retry. *)
CONSTANTS CheckWorkers, AtomicExit, Park
VARIABLES unsent, uncounted, queue, accepted, delivered, count, workers, busy, retiring
vars == <<unsent,uncounted,queue,accepted,delivered,count,workers,busy,retiring>>
Init ==
    /\ unsent = {1,2} /\ uncounted = {}
    /\ queue = <<>> /\ accepted = <<>> /\ delivered = <<>>
    /\ count = 0 /\ workers = 0 /\ busy = 0 /\ retiring = FALSE
Send(i) ==
    /\ i \in unsent /\ unsent' = unsent \ {i}
    /\ queue' = Append(queue,i) /\ accepted' = Append(accepted,i)
    /\ uncounted' = uncounted \cup {i}
    /\ UNCHANGED <<delivered,count,workers,busy,retiring>>
Count(i) ==
    /\ i \in uncounted /\ uncounted' = uncounted \ {i}
    /\ count' = count+1
    /\ workers' = IF count = 0 /\ (~CheckWorkers \/ workers = 0) THEN workers+1 ELSE workers
    /\ UNCHANGED <<unsent,queue,accepted,delivered,busy,retiring>>
Take ==
    /\ workers > busy /\ ~retiring /\ Len(queue) > 0
    /\ busy' = busy+1 /\ delivered' = Append(delivered,Head(queue))
    /\ queue' = Tail(queue)
    /\ UNCHANGED <<unsent,uncounted,accepted,count,workers,retiring>>
Finish ==
    /\ busy > 0 /\ busy' = busy-1
    /\ count' = count-1
    /\ retiring' = (count = 1 /\ ~AtomicExit)
    /\ workers' = IF count = 1 /\ AtomicExit /\ ~Park THEN workers-1 ELSE workers
    /\ UNCHANGED <<unsent,uncounted,queue,accepted,delivered>>
Exit ==
    /\ retiring /\ retiring' = FALSE /\ workers' = workers-1
    /\ UNCHANGED <<unsent,uncounted,queue,accepted,delivered,count,busy>>
Done == unsent = {} /\ uncounted = {} /\ count = 0 /\ ~retiring
Next == (\E i \in {1,2}: Send(i) \/ Count(i)) \/ Take \/ Finish \/ Exit \/ (Done /\ UNCHANGED vars)
Ordered == accepted = delivered \o queue
Serialized == workers <= 1 /\ busy <= 1
NoStranding == count > 0 => workers > 0
IdleExit == (count = 0 /\ ~retiring) => workers = 0
Accounting == count + Cardinality(uncounted) = Len(queue) + busy
============================================================================
