------------------------ MODULE pkgcommand ------------------------
(* A CLI update first saves a spec, then requests a build against the
   returned generation. A rebuild starts with a failed package. A
   function reference update is an independent, single-resource write. *)
EXTENDS Naturals
CONSTANTS Owner, Generation, Failed, Reference, Conditional
VARIABLES op, target, live, read, result
vars == <<op, target, live, read, result>>
Init ==
    /\ op \in {"spec", "rebuild", "function"}
    /\ live = [uid |-> 1, gen |-> 1, failed |-> TRUE, ref |-> "old", rv |-> 1]
    /\ target = live /\ read = live /\ result = "open"

Change ==
    /\ result = "open" /\ live.rv <= 2
    /\ \E next \in {live, [live EXCEPT !.uid = 2], [live EXCEPT !.gen = @ + 1],
                      [live EXCEPT !.failed = FALSE], [live EXCEPT !.ref = "other"]} :
          live' = [next EXCEPT !.rv = @ + 1]
    /\ UNCHANGED <<op, target, read, result>>

Eligible(x, owner, gen, failed, ref) ==
    /\ (owner => x.uid = target.uid)
    /\ (gen /\ op # "function" => x.gen = target.gen)
    /\ (failed /\ op = "rebuild" => x.failed)
    /\ (ref /\ op = "function" => x.ref = target.ref)

Retry ==
    /\ result = "open" /\ Conditional /\ read.rv # live.rv
    /\ read' = live
    /\ UNCHANGED <<op, target, live, result>>

Commit ==
    /\ result = "open" /\ (~Conditional \/ read.rv = live.rv)
    /\ LET allow == Eligible(read, Owner, Generation, Failed, Reference)
           valid == Eligible(live, TRUE, TRUE, TRUE, TRUE)
           save == allow /\ valid /\ op = "spec"
           saved == [live EXCEPT !.gen = @ + 1, !.rv = @ + 1]
       IN /\ result' = IF allow # valid THEN "wrong"
                       ELSE IF save THEN "open"
                       ELSE IF allow THEN "applied" ELSE "stopped"
          /\ op' = IF save THEN "status" ELSE op
          /\ live' = IF save THEN saved ELSE live
          /\ target' = IF save THEN saved ELSE target
          /\ read' = IF save THEN saved ELSE read

Next == Change \/ Retry \/ Commit
CurrentTarget == result # "wrong"
===================================================================
