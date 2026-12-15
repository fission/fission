--------------------------- MODULE streamstart ---------------------------
(* A cold pod needs three ticks. A classic invocation has two ticks.
   Each aborted request discards its partial specialization. *)
EXTENDS Naturals
CONSTANTS SplitTimeout, HonorParent, BoundClassic
VARIABLES mode, elapsed, attempts, phase
vars == <<mode, elapsed, attempts, phase>>
Init ==
    /\ mode \in {"stream", "classic", "idle", "maximum", "disconnect"}
    /\ elapsed = 0 /\ attempts = 1 /\ phase = "waiting"
ParentExpired == mode \in {"idle", "maximum", "disconnect"} /\ elapsed + 1 = 1
ClassicLimit == IF mode = "classic" THEN BoundClassic ELSE ~SplitTimeout
Expired == (HonorParent /\ ParentExpired) \/ (ClassicLimit /\ elapsed + 1 = 2)
Tick ==
    /\ phase = "waiting"
    /\ elapsed' = elapsed + 1
    /\ phase' = CASE Expired -> "aborted"
                   [] elapsed + 1 = 3 -> "ready"
                   [] OTHER -> "waiting"
    /\ UNCHANGED <<mode, attempts>>
Retry ==
    /\ mode = "stream" /\ phase = "aborted" /\ attempts < 2
    /\ attempts' = attempts + 1 /\ elapsed' = 0 /\ phase' = "waiting"
    /\ UNCHANGED mode
Next == Tick \/ Retry
StreamProgress == mode = "stream" /\ attempts = 2 => phase # "aborted"
ParentBound == mode \in {"idle", "maximum", "disconnect"} => elapsed <= 1
ClassicBound == mode = "classic" => elapsed <= 2
=============================================================================
