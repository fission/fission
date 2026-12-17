-------------------------- MODULE specpaths --------------------------
(* Two spellings of the same glob and a sibling with the same prefix.
   A project move leaves the old tree and a glob lookalike accessible. *)
CONSTANTS CheckParent, Relative, Reuse, LiteralRoot
VARIABLES phase, input, pattern, declarations, result
Init ==
    /\ phase = "save" /\ input \in {"local","absolute","sibling"}
    /\ pattern = "none" /\ declarations = {} /\ result = "none"
Save ==
    /\ phase = "save"
    /\ phase' = IF CheckParent /\ input = "sibling" THEN "rejected" ELSE "repeat"
    /\ pattern' = IF Relative /\ input = "absolute" THEN "local" ELSE input
    /\ declarations' = IF phase' = "rejected" THEN {} ELSE {"first"}
    /\ UNCHANGED <<input,result>>
Repeat ==
    /\ phase = "repeat" /\ phase' = "moved"
    /\ declarations' = IF Reuse /\ pattern = "local" THEN declarations
                        ELSE declarations \cup {"second"}
    /\ UNCHANGED <<input,pattern,result>>
Apply ==
    /\ phase = "moved" /\ phase' = "done"
    /\ result' = CASE pattern = "absolute" -> "old"
                   [] pattern = "sibling" -> "sibling"
                   [] OTHER -> IF LiteralRoot THEN "moved" ELSE "lookalike"
    /\ UNCHANGED <<input,pattern,declarations>>
Next == Save \/ Repeat \/ Apply
Boundary == phase # "save" => (phase = "rejected") = (input = "sibling")
Portable == phase = "repeat" => pattern = "local"
Unique == phase = "moved" => declarations = {"first"}
Correct == phase = "done" => result = "moved"
=======================================================================
