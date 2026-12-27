---------------------- MODULE podshutdown ----------------------
EXTENDS Naturals
(* Kubelet starts the pod deadline before running preStop. Runtime
   and fetcher hooks share that deadline and can finish in either
   order. Model generated hooks only. No scheduler or signal latency. *)
CONSTANTS ReserveTime, RuntimeFinal, FetcherFinal
VARIABLES original, grace, hooks, signalled
vars == <<original, grace, hooks, signalled>>
Containers == {"runtime","fetcher"}
Budgets == {0,1,2,3,6,19,20,21,90,360}
Reserve(g) == IF g <= 1 THEN g ELSE IF g < 20 THEN g \div 2 ELSE 10
Sleep(g) == IF ReserveTime THEN g - Reserve(g) ELSE g
Init ==
    /\ original \in Budgets /\ grace \in Budgets
    /\ hooks = [c \in Containers |-> 0]
    /\ signalled = {}
Build ==
    /\ signalled = {}
    /\ hooks' = [c \in Containers |->
          Sleep(IF (IF c = "runtime" THEN RuntimeFinal ELSE FetcherFinal)
                THEN grace ELSE original)]
    /\ signalled' = {"started"}
    /\ UNCHANGED <<original,grace>>
Signal(c) ==
    /\ "started" \in signalled /\ c \notin signalled
    /\ signalled' = signalled \cup {c}
    /\ UNCHANGED <<original, grace, hooks>>
Next == Build \/ (\E c \in Containers : Signal(c))
ShutdownRoom == \A c \in Containers \cap signalled :
    hooks[c] + Reserve(grace) <= grace
RuntimeBudget == "runtime" \in signalled => hooks["runtime"] = Sleep(grace)
FetcherBudget == "fetcher" \in signalled => hooks["fetcher"] = Sleep(grace)
================================================================
