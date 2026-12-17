--------------------------- MODULE poolrotate ---------------------------
(* A Function moves to another Environment. Both versions still mount
   the changed object. A same-name replacement can race the refresh. *)
CONSTANTS MatchEnvironment, MatchUID, CheckPodUID
VARIABLES phase, pods, observed
vars == <<phase, pods, observed>>
Old == {"pinned", "live"}
Init ==
    /\ pods = Old \cup {"other"}
    /\ phase = "list" /\ observed = {}

ListPods ==
    /\ phase = "list" /\ phase' = "delete"
    /\ observed' = {p \in pods : (~MatchUID \/ p \in Old)
                               /\ (~MatchEnvironment \/ p # "pinned")}
    /\ UNCHANGED pods

Replace ==
    /\ phase = "delete" /\ "live" \in pods
    /\ pods' = (pods \ {"live"}) \cup {"replacement"}
    /\ phase' = "replaced" /\ UNCHANGED observed

Recycle ==
    /\ phase \in {"delete", "replaced"} /\ phase' = IF phase = "delete" THEN "done" ELSE "doneReplaced"
    /\ LET victims == IF CheckPodUID THEN observed ELSE observed \cup {"replacement"}
       IN pods' = pods \ victims
    /\ UNCHANGED observed

Next == ListPods \/ Replace \/ Recycle
Fresh == phase \in {"done", "doneReplaced"} => pods \cap Old = {}
Isolated == "other" \in pods
Preserved == phase = "doneReplaced" => "replacement" \in pods
========================================================================
