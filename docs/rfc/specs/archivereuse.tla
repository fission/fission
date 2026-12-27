---------------------------- MODULE archivereuse ----------------------------
(* One local file, one existing package, and one prospective consumer.
   Both namespaces can read legacy archives. A scoped object can belong
   to a different namespace. The digest is a claim in the Package. *)
CONSTANTS CheckScope, CheckOrigin, CheckDigest, CheckExists, PublishService, CheckRoute
VARIABLES scoped, managed, same, exists, phase, backend, candidate, published
Init ==
    /\ scoped \in BOOLEAN /\ managed \in BOOLEAN
    /\ same \in BOOLEAN /\ exists \in BOOLEAN
    /\ backend \in {"local","s3"}
    /\ candidate \in {"service","directBucket"}
    /\ published = "none"
    /\ phase = "lookup"
Eligible == (~CheckScope \/ ~scoped) /\ (~CheckOrigin \/ managed)
            /\ (~CheckDigest \/ same) /\ (~CheckExists \/ exists)
            /\ (~CheckRoute \/ candidate = "service")
Next ==
    /\ phase = "lookup"
    /\ phase' = IF Eligible THEN "reuse" ELSE "upload"
    /\ published' = IF Eligible THEN candidate
                    ELSE IF PublishService \/ backend = "local" THEN "service"
                    ELSE "directBucket"
    /\ UNCHANGED <<scoped, managed, same, exists, backend, candidate>>
(* A bucket name alone cannot distinguish AWS from a compatible endpoint.
   Even an existing shared key must be reachable through StorageSvc. *)
Portable == phase # "lookup" => published = "service"
Shared == phase = "reuse" => ~scoped
Storage == phase = "reuse" => managed
Matching == phase = "reuse" => same
Present == phase = "reuse" => exists
Efficient == phase = "upload" => scoped \/ ~managed \/ ~same \/ ~exists \/ candidate # "service"
=============================================================================
