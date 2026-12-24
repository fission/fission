--------------------------- MODULE prebuilt ---------------------------
(* A failed source package receives a prebuilt archive. A later edit
   can request a new source build before the old status write. *)
CONSTANTS Recover, RespectInput, CheckRevision, SetReady
VARIABLES via, phase, revision, status, ready
Init ==
    /\ via \in {"git","cli","cliEnv"}
    /\ phase = "observed" /\ revision = "prebuilt"
    /\ status = "failed" /\ ready = FALSE
Edit ==
    /\ phase = "observed" /\ revision = "prebuilt"
    /\ revision' = "source" /\ status' = "pending"
    /\ UNCHANGED <<via, phase, ready>>
Commit ==
    /\ phase = "observed" /\ phase' = "done"
    /\ IF CheckRevision /\ revision # "prebuilt"
       THEN UNCHANGED <<status,ready>>
       ELSE /\ status' = CASE ~Recover -> "failed"
                           [] Recover /\ ~RespectInput /\ via = "cliEnv" -> "pending"
                           [] OTHER -> "none"
            /\ ready' = (SetReady /\ status' = "none")
    /\ UNCHANGED <<via, revision>>
Next == Edit \/ Commit
Fetchable == phase = "done" /\ revision = "prebuilt" => status # "failed"
NoBuild == phase = "done" /\ revision = "prebuilt" => status # "pending"
Current == revision = "source" => (status = "pending" /\ ~ready)
Ready == status = "none" => ready
========================================================================
