---------------------------- MODULE archivereuse ----------------------------
(* One local file, one existing package, and one prospective consumer.
   Both namespaces can read legacy archives. A scoped object can belong
   to a different namespace. The digest is a claim in the Package. *)
CONSTANTS CheckScope, CheckOrigin, CheckDigest, CheckExists
VARIABLES scoped, managed, same, exists, phase
Init ==
    /\ scoped \in BOOLEAN /\ managed \in BOOLEAN
    /\ same \in BOOLEAN /\ exists \in BOOLEAN
    /\ phase = "lookup"
Eligible == (~CheckScope \/ ~scoped) /\ (~CheckOrigin \/ managed)
            /\ (~CheckDigest \/ same) /\ (~CheckExists \/ exists)
Next ==
    /\ phase = "lookup"
    /\ phase' = IF Eligible THEN "reuse" ELSE "upload"
    /\ UNCHANGED <<scoped, managed, same, exists>>
Shared == phase = "reuse" => ~scoped
Storage == phase = "reuse" => managed
Matching == phase = "reuse" => same
Present == phase = "reuse" => exists
Efficient == phase = "upload" => scoped \/ ~managed \/ ~same \/ ~exists
=============================================================================
