---------------------------- MODULE routetenant ----------------------------
(* The active tenant also owns a route. The other tenant can be removed
   while an old update is resolving or a mux snapshot is being built.
   The cache retains both objects even after membership changes. *)
CONSTANTS GuardPublish, Sweep, Signal, FilterCache
VARIABLES member, table, mux, snapshot, dirty, resolving, swept, listed
vars == <<member,table,mux,snapshot,dirty,resolving,swept,listed>>
Both == {"active","departing"}
Init ==
    /\ member = Both /\ table = Both /\ mux = Both
    /\ snapshot = {} /\ dirty = TRUE /\ resolving = TRUE
    /\ swept = FALSE /\ listed = FALSE
Remove ==
    /\ member = Both /\ member' = {"active"}
    /\ UNCHANGED <<table,mux,snapshot,dirty,resolving,swept,listed>>
Prune ==
    /\ member # Both /\ ~swept /\ swept' = TRUE
    /\ table' = IF Sweep THEN table \cap member ELSE table
    /\ dirty' = (dirty \/ (Signal /\ table # table'))
    /\ UNCHANGED <<member,mux,snapshot,resolving,listed>>
Publish ==
    /\ resolving /\ resolving' = FALSE
    /\ table' = IF GuardPublish THEN table \cup member ELSE Both
    /\ dirty' = (dirty \/ table # table')
    /\ UNCHANGED <<member,mux,snapshot,swept,listed>>
Resync ==
    /\ swept /\ ~listed /\ listed' = TRUE
    /\ table' = IF FilterCache THEN table \cup member ELSE Both
    /\ dirty' = (dirty \/ table # table')
    /\ UNCHANGED <<member,mux,snapshot,resolving,swept>>
Build ==
    /\ dirty /\ snapshot = {} /\ snapshot' = table /\ dirty' = FALSE
    /\ UNCHANGED <<member,table,mux,resolving,swept,listed>>
Swap ==
    /\ snapshot # {} /\ mux' = snapshot /\ snapshot' = {}
    /\ UNCHANGED <<member,table,dirty,resolving,swept,listed>>
Done == listed /\ ~resolving /\ ~dirty /\ snapshot = {}
Next == Remove \/ Prune \/ Publish \/ Resync \/ Build \/ Swap \/ (Done /\ UNCHANGED vars)
TableScoped == swept => table = member
MuxConverged == Done => mux = member
ActivePreserved == "active" \in (table \cap mux)
============================================================================
