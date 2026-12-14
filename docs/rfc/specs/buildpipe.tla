-------------------------- MODULE buildpipe --------------------------
(* Each pipe holds one chunk. The child writes two stderr chunks before
   its final stdout chunk. Both descriptors stay open until exit.
   A merged pipe preserves write order. An old scanner may abandon a
   long line in the second chunk. Cancellation stops the child. *)
EXTENDS Naturals, Sequences
CONSTANTS Merge, DrainLong, StopChild, WaitChild
VARIABLES written, queue, drained, exited, cancelled, reaped, returned
vars == <<written, queue, drained, exited, cancelled, reaped, returned>>
Script == <<"err", "longErr", "out">>
Init ==
    /\ written = 0 /\ queue = <<>> /\ drained = 0
    /\ exited = FALSE /\ cancelled = FALSE
    /\ reaped = FALSE /\ returned = FALSE

Write ==
    /\ ~exited /\ written < Len(Script) /\ queue = <<>>
    /\ written' = written + 1
    /\ queue' = Append(queue, Script[written + 1])
    /\ UNCHANGED <<drained, exited, cancelled, reaped, returned>>

Drain ==
    /\ queue # <<>> /\ (Merge \/ exited \/ Head(queue) = "out")
    /\ queue' = Tail(queue)
    /\ drained' = drained + 1
    /\ returned' = (~DrainLong /\ Head(queue) = "longErr")
    /\ UNCHANGED <<written, exited, cancelled, reaped>>

Exit ==
    /\ ~exited /\ written = Len(Script)
    /\ exited' = TRUE
    /\ UNCHANGED <<written, queue, drained, cancelled, reaped, returned>>

Cancel ==
    /\ ~exited /\ ~cancelled
    /\ cancelled' = TRUE /\ exited' = StopChild
    /\ UNCHANGED <<written, queue, drained, reaped, returned>>

Finish ==
    /\ exited /\ queue = <<>>
    /\ reaped' = WaitChild /\ returned' = TRUE
    /\ UNCHANGED <<written, queue, drained, exited, cancelled>>

Work == Write \/ Drain \/ Exit \/ Finish
Next == ~returned /\ (Work \/ Cancel)
CanFinish == returned \/ ENABLED Work
Stopped == cancelled => exited
Joined == returned => (reaped /\ exited /\ drained = written)
=====================================================================
