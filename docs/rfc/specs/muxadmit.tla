--------------------------- MODULE muxadmit ---------------------------
EXTENDS Naturals
(* One trigger, two registration identities. A handler-only edit keeps
   its identity. A rebuild after rejection needs a fresh registration,
   even for the same UID, generation and path. Zero denotes absence.
   The materializer can snapshot before, between or after applications.
   We check decisions at publication, not continuous status freshness.
   triggerstatus models persistence after a decision. *)
CONSTANT Fault
VARIABLES desired, serial, pending, captured, installed, shadow, phase, bad
vars == <<desired, serial, pending, captured, installed, shadow, phase, bad>>
Live == desired # 0 /\ desired = installed
Ready == Live /\ ~shadow
Init ==
    /\ desired = 0 /\ serial = 0 /\ pending = FALSE
    /\ captured = 0 /\ installed = 0 /\ shadow = FALSE
    /\ phase = "idle" /\ bad = FALSE

Apply ==
    /\ serial < 2
    /\ serial' = serial + 1 /\ desired' = serial + 1 /\ pending' = TRUE
    /\ UNCHANGED <<captured, installed, shadow, phase, bad>>
Reject ==
    /\ desired # 0 /\ desired' = 0
    /\ UNCHANGED <<serial, pending, captured, installed, shadow, phase, bad>>
Repeat ==
    /\ desired # 0
    /\ LET allow == (Live \/ Fault = "repeat") /\ ~shadow
       IN bad' = (bad \/ (allow /\ ~Ready))
    /\ UNCHANGED <<desired, serial, pending, captured, installed, shadow, phase>>
Capture ==
    /\ phase = "idle" /\ phase' = "build" /\ captured' = desired
    /\ UNCHANGED <<desired, serial, pending, installed, shadow, bad>>
Fail ==
    /\ phase = "build" /\ phase' = "idle"
    /\ pending' = (pending /\ Fault # "fail")
    /\ UNCHANGED <<desired, serial, captured, installed, shadow, bad>>
Swap ==
    /\ phase = "build" /\ phase' = "report" /\ installed' = captured
    /\ shadow' \in BOOLEAN /\ (captured = 0 => ~shadow')
    /\ UNCHANGED <<desired, serial, pending, captured, bad>>
Report ==
    /\ phase = "report" /\ phase' = "idle"
    /\ LET matches == Live \/ (Fault = "late" /\ desired # 0)
                           \/ (Fault = "reject" /\ desired = 0)
           allow == pending /\ matches /\ (~shadow \/ Fault = "shadow")
       IN bad' = (bad \/ (allow /\ ~Ready))
    /\ pending' = (pending /\ desired # 0 /\ ~Live /\ Fault # "drop")
    /\ UNCHANGED <<desired, serial, captured, installed, shadow>>
Next == Apply \/ Reject \/ Repeat \/ Capture \/ Fail \/ Swap \/ Report
OnlyInstalled == ~bad
KeepPending == (desired # 0 /\ ~Live) => pending
=======================================================================
