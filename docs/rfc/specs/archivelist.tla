---------------------------- MODULE archivelist ----------------------------
(* The walker reads a directory, then looks up each entry. The first file
   may disappear before or after its lookup. A second file is stable. *)
CONSTANTS SkipMissingEntry, PreserveRootError, ReportFailure
VARIABLES phase, present, root, denied, result, status
vars == <<phase, present, root, denied, result, status>>
Init ==
    /\ phase = "list" /\ present = TRUE /\ result = {} /\ status = "pending"
    /\ root \in BOOLEAN /\ denied \in BOOLEAN
Remove ==
    /\ phase \in {"stat","next"} /\ present /\ present' = FALSE
    /\ UNCHANGED <<phase, root, denied, result, status>>
List ==
    /\ phase = "list"
    /\ phase' = IF root THEN "stat" ELSE IF PreserveRootError THEN "failed" ELSE "success"
    /\ UNCHANGED <<present, root, denied, result, status>>
Stat ==
    /\ phase = "stat"
    /\ phase' = IF present \/ SkipMissingEntry THEN "next" ELSE "failed"
    /\ result' = IF present THEN {"transient"} ELSE {}
    /\ UNCHANGED <<present, root, denied, status>>
NextFile ==
    /\ phase = "next" /\ phase' = IF denied THEN "failed" ELSE "success"
    /\ result' = IF denied THEN result ELSE result \cup {"stable"}
    /\ UNCHANGED <<present, root, denied, status>>
Respond ==
    /\ phase \in {"failed","success"} /\ phase' = "done"
    /\ status' = IF phase = "success" THEN "json" ELSE IF ReportFailure THEN "error" ELSE "empty200"
    /\ UNCHANGED <<present, root, denied, result>>
Next == List \/ Remove \/ Stat \/ NextFile \/ Respond
ValidResponse == status # "empty200"
KeepStable == phase = "done" /\ root /\ ~denied => status = "json" /\ "stable" \in result
SurfaceFailure == phase = "done" /\ (~root \/ denied) => status = "error"
=============================================================================
