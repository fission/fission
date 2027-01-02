-------------------------- MODULE routewake --------------------------
(* One stable trigger references a function created once. The cache
   becomes visible before its one create notification reaches the
   router. No resync or timer can repair a missed notification. *)
CONSTANT Fault
VARIABLES phase, visible, delivered, indexed, serving
vars == <<phase, visible, delivered, indexed, serving>>
Init == /\ phase = "read"
        /\ visible = FALSE /\ delivered = FALSE
        /\ indexed = FALSE /\ serving = FALSE

Read == /\ phase = "read"
        /\ phase' = IF visible THEN "done" ELSE "index"
        /\ serving' = visible
        /\ UNCHANGED <<visible, delivered, indexed>>
Index == /\ phase = "index"
         /\ indexed' = (Fault # "noindex")
         /\ phase' = IF Fault = "once" THEN "done" ELSE "check"
         /\ UNCHANGED <<visible, delivered, serving>>
Check == /\ phase = "check"
         /\ phase' = "done"
         /\ serving' = visible
         /\ UNCHANGED <<visible, delivered, indexed>>
Create == /\ ~visible
          /\ visible' = TRUE
          /\ UNCHANGED <<phase, delivered, indexed, serving>>
Notify == /\ visible /\ ~delivered
          /\ delivered' = TRUE
          /\ serving' = (serving \/ indexed)
          /\ UNCHANGED <<phase, visible, indexed>>
Next == Read \/ Index \/ Check \/ Create \/ Notify
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
NoLostEvent == phase = "done" /\ delivered => serving
NoEarlyRoute == serving => visible
Admitted == <>serving
=====================================================================
