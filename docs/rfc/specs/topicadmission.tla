----------------------- MODULE topicadmission -----------------------
EXTENDS Naturals, FiniteSets
(* Two callers, one waiting slot, a full topic and one possible trim.
   A fresh check can race another append. This is a soft cap, not an
   atomic reservation. Each caller represents one HTTP request. *)
CONSTANT Fault
Callers == {1,2}
VARIABLES pc, retained, trimmed, writes, probes, bypass
vars == <<pc,retained,trimmed,writes,probes,bypass>>
Waiting == {i \in Callers : pc[i] = "wait"}
Active(i) == pc[i] \in {"first","wait","admit"}
Init ==
    /\ pc = [i \in Callers |-> "first"]
    /\ retained = 1 /\ trimmed = FALSE
    /\ writes = [i \in Callers |-> 0] /\ probes = writes
    /\ bypass = FALSE

Trim ==
    /\ ~trimmed /\ trimmed' = TRUE /\ retained' = retained - 1
    /\ UNCHANGED <<pc,writes,probes,bypass>>

Check(i) ==
    /\ pc[i] \in {"first","wait"}
    /\ LET skip == Fault = "blind" /\ pc[i] = "wait" /\ retained > 0
           slot == Waiting = {} \/ Fault = "unbounded"
           park == (pc[i] = "first" /\ slot) \/ Fault = "repeat"
       IN /\ pc' = [pc EXCEPT ![i] = IF retained = 0 \/ skip THEN "admit"
                                      ELSE IF park THEN "wait" ELSE "reject"]
          /\ bypass' = (bypass \/ skip)
    /\ probes' = [probes EXCEPT ![i] = @ + 1]
    /\ UNCHANGED <<retained,trimmed,writes>>

Append(i) ==
    /\ pc[i] = "admit"
    /\ retained' = retained + 1
    /\ writes' = [writes EXCEPT ![i] = @ + 1]
    /\ \E result \in {"success","lost"} :
          pc' = [pc EXCEPT ![i] = IF result = "lost" /\ Fault = "replay"
                                   THEN "admit" ELSE result]
    /\ UNCHANGED <<trimmed,probes,bypass>>

Stop(i) ==
    /\ Active(i)
    /\ pc' = [pc EXCEPT ![i] = "stopped"]
    /\ UNCHANGED <<retained,trimmed,writes,probes,bypass>>

Step(i) == Check(i) \/ Append(i) \/ Stop(i)
Next == Trim \/ (\E i \in Callers : Step(i))
Spec == Init /\ [][Next]_vars /\ (\A i \in Callers : WF_vars(Step(i)))
Bounded == Cardinality(Waiting) <= 1
OneRecheck == \A i \in Callers : probes[i] <= 2
Checked == ~bypass
SingleAppend == \A i \in Callers : writes[i] <= 1
Accepted == \A i \in Callers : pc[i] = "success" => writes[i] = 1
Terminates == <>(\A i \in Callers : ~Active(i))
===================================================================
