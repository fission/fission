--------------------------- MODULE deploymarker ---------------------------
(* A Secret rotates and an optional ConfigMap disappears. The old and new
   numeric sums can coincide. A second refresh can enumerate keys in reverse. *)
EXTENDS Naturals
CONSTANTS IncludeDigest, StableOrder, StampOnCreate, StampOnRefresh
VARIABLES phase, secret, config, marker, rolls
vars == <<phase, secret, config, marker, rolls>>
Sum(s,c) == s + c
Digest(s,c,reverse) ==
    IF reverse /\ ~StableOrder THEN <<c,s>> ELSE <<s,c>>
Template(s,c,reverse,stamp) ==
    << Sum(s,c), IF IncludeDigest /\ stamp THEN Digest(s,c,reverse) ELSE <<>> >>
Init ==
    /\ phase = "create" /\ secret = 1 /\ config = 2 /\ rolls = 0
    /\ marker = Template(secret,config,FALSE,StampOnCreate)
Change ==
    /\ phase = "create" /\ phase' = "changed"
    /\ secret' = 3 /\ config' = 0
    /\ UNCHANGED <<marker,rolls>>
Refresh ==
    /\ phase \in {"create","changed","refreshed"}
    /\ LET next == Template(secret,config,phase = "refreshed",StampOnRefresh)
       IN /\ marker' = next
          /\ rolls' = IF next = marker THEN rolls ELSE rolls + 1
    /\ phase' = IF phase = "refreshed" THEN "done" ELSE "refreshed"
    /\ UNCHANGED <<secret,config>>
Next == Change \/ Refresh
RollOnChange == phase = "refreshed" /\ secret = 3 => rolls = 1
NoFalseRoll == secret = 1 => rolls = 0
StableReplay == phase = "done" /\ secret = 3 => rolls = 1
=============================================================================
