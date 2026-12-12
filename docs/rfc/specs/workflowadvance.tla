----------------------- MODULE workflowadvance -----------------------
EXTENDS Naturals

(* One synchronous advance, between log events. A Choice reads a fixed
   document. A failing Parallel seed can Catch back to the Choice with
   a new document. A second entry may either finish or fail again.
   The seed writes the same error on every failure. No clock, I/O,
   scheduling, or log append can intervene during these transitions. *)
CONSTANTS GuardChoice, GuardCatch, IncludeDoc
VARIABLES scenario, state, doc, seen, repeated
vars == <<scenario, state, doc, seen, repeated>>
Init ==
    /\ scenario \in {"choiceLoop", "catchLoop", "recovery"}
    /\ state = "choice" /\ doc = "input"
    /\ seen = {} /\ repeated = FALSE

Key(s, d) == IF IncludeDoc THEN <<s, d>> ELSE s
Step ==
    /\ state \in {"choice", "fan"}
    /\ LET visited == \E p \in seen : Key(p[1], p[2]) = Key(state, doc)
           guarded == IF scenario = "choiceLoop" THEN GuardChoice ELSE GuardCatch
       IN IF guarded /\ visited
          THEN /\ state' = "failed" /\ UNCHANGED <<doc, seen, repeated>>
          ELSE /\ repeated' = (<<state, doc>> \in seen)
               /\ seen' = seen \cup {<<state, doc>>}
               /\ state' = CASE state = "fan" -> "choice"
                              [] scenario = "choiceLoop" -> "choice"
                              [] scenario = "recovery" /\ doc = "error" -> "done"
                              [] OTHER -> "fan"
               /\ doc' = IF state = "fan" THEN "error" ELSE doc
    /\ UNCHANGED scenario

Next == Step \/ UNCHANGED vars
W18NoRepeatedTransition == ~repeated
W19AllowChangedInput == scenario = "recovery" => state # "failed"
=====================================================================
