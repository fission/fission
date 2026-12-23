---------------------------- MODULE specfiles ----------------------------
(* Include and exclude patterns are already expanded. The directory "cache"
   contains "child", while "cache.bak" is a sibling. *)
CONSTANTS HonorFiles, HonorDirs, RequireInput, Cleanup
VARIABLES selected, excluded, phase, entries, temp
vars == <<selected, excluded, phase, entries, temp>>
Fileset == {"file", "child", "cache.bak"}
Init ==
    /\ selected \in SUBSET Fileset
    /\ excluded \in SUBSET {"file", "cache"}
    /\ phase = "ready" /\ entries = {} /\ temp = FALSE
Pack ==
    /\ phase = "ready"
    /\ entries' = (selected
        \ (IF HonorFiles /\ "file" \in excluded THEN {"file"} ELSE {}))
        \ (IF HonorDirs /\ "cache" \in excluded THEN {"child"} ELSE {})
    /\ phase' = IF RequireInput /\ entries' = {} THEN "reject" ELSE "packed"
    /\ temp' = (phase' = "packed")
    /\ UNCHANGED <<selected, excluded>>
Finish ==
    /\ phase = "packed" /\ phase' = "done"
    /\ temp' = (temp /\ ~Cleanup)
    /\ UNCHANGED <<selected, excluded, entries>>
Next == Pack \/ Finish
Files == "file" \in excluded => "file" \notin entries
Trees == "cache" \in excluded => "child" \notin entries
Input == phase = "packed" => entries # {}
Clean == phase = "done" => ~temp
Complete == phase # "ready" =>
    \A f \in selected : (f \notin excluded /\ (f # "child" \/ "cache" \notin excluded)) => f \in entries
=============================================================================
