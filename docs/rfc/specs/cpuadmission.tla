----------------------- MODULE cpuadmission -----------------------
EXTENDS Naturals
(* One pod, request limit one. Clock ticks represent normal polls.
   The metrics source can repeat its last high reading indefinitely.
   An absent CPU limit gives no threshold against which to compare. *)
CONSTANTS RespectUnlimited, Expire, IgnoreDuplicate
VARIABLES limited, now, measured, deadline, occupied
vars == <<limited, now, measured, deadline, occupied>>

Init ==
    /\ limited \in BOOLEAN
    /\ now = 0 /\ measured = 0 /\ deadline = 0
    /\ occupied = FALSE

Tick ==
    /\ now < 6 /\ now' = now + 1
    /\ UNCHANGED <<limited, measured, deadline, occupied>>

BusySample ==
    /\ now > measured
    /\ measured' = now /\ deadline' = now + 3
    /\ UNCHANGED <<limited, now, occupied>>

RepeatSample ==
    /\ measured > 0
    /\ deadline' = IF IgnoreDuplicate THEN deadline ELSE now + 3
    /\ UNCHANGED <<limited, now, measured, occupied>>

Throttle ==
    /\ limited \/ ~RespectUnlimited
    /\ measured > 0
    /\ ~Expire \/ now < deadline

CanUse == ~occupied /\ ~Throttle
Acquire ==
    /\ CanUse /\ occupied' = TRUE
    /\ UNCHANGED <<limited, now, measured, deadline>>
Release ==
    /\ occupied /\ occupied' = FALSE
    /\ UNCHANGED <<limited, now, measured, deadline>>

Next == Tick \/ BusySample \/ RepeatSample \/ Acquire \/ Release
Unlimited == ~limited /\ ~occupied => CanUse
Recovery == limited /\ ~occupied /\ now >= measured + 3 => CanUse
Fresh == limited /\ measured > 0 /\ now < measured + 3 => ~CanUse
Capacity == occupied => ~CanUse
===================================================================
