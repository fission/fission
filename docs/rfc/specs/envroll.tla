-------------------------- MODULE envroll --------------------------
(* Two live functions share one environment. Function one overrides CPU.
   A single read or write can fail, or a concurrent scale can invalidate
   the write. The environment may roll back before the retry. *)
CONSTANTS Retry, CheckGeneration, SkipCurrent, ProtectScale, CopyDefaults
VARIABLES target, images, defaults, cpu, todo, phase, trouble, lost, duplicate
vars == <<target, images, defaults, cpu, todo, phase, trouble, lost, duplicate>>
Fns == {"one","two"}
Init ==
    /\ target = "B" /\ images = [f \in Fns |-> "A"]
    /\ defaults = 100 /\ cpu = [f \in Fns |-> IF f = "one" THEN 500 ELSE 100]
    /\ todo = Fns /\ phase = "visit" /\ trouble = "none"
    /\ lost = FALSE /\ duplicate = FALSE
Visit(f, outcome) ==
    /\ phase = "visit" /\ f \in todo
    /\ outcome = "ok" \/ trouble = "none"
    /\ LET needed == images[f] # target
           write == (needed \/ ~SkipCurrent) /\ (outcome = "ok" \/ (outcome = "scale" /\ ~ProtectScale))
           value == IF f = "one" THEN 500 ELSE defaults
       IN /\ images' = IF write THEN [images EXCEPT ![f] = target] ELSE images
          /\ cpu' = IF write THEN [cpu EXCEPT ![f] = value] ELSE cpu
          /\ defaults' = IF CopyDefaults \/ outcome = "read" THEN defaults ELSE value
          /\ duplicate' = (duplicate \/ (write /\ ~needed))
          /\ lost' = (lost \/ (write /\ outcome = "scale"))
    /\ trouble' = IF outcome = "ok" THEN trouble ELSE outcome
    /\ todo' = todo \ {f}
    /\ UNCHANGED <<phase, target>>
Finish ==
    /\ phase = "visit" /\ todo = {}
    /\ phase' = IF Retry /\ trouble \in {"read","write","scale"} THEN "retry" ELSE "done"
    /\ UNCHANGED <<target, images, defaults, cpu, todo, trouble, lost, duplicate>>
Again ==
    /\ phase = "retry" /\ target' \in {"A","B"}
    /\ phase' = IF target' # "A" \/ CheckGeneration THEN "visit" ELSE "done"
    /\ trouble' = "spent" /\ todo' = Fns
    /\ UNCHANGED <<images, defaults, cpu, lost, duplicate>>
Next == (\E f \in Fns, result \in {"ok","read","write","scale"} : Visit(f,result))
        \/ Finish \/ Again
Converged == phase = "done" => \A f \in Fns : images[f] = target
Isolated == defaults = 100 /\ cpu["two"] = 100
NoRepeat == ~duplicate
ScaleSafe == ~lost
====================================================================
