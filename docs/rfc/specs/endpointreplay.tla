-------------------------- MODULE endpointreplay --------------------------
EXTENDS FiniteSets

(* A namespace informer lists two slices owned by the same function.
   The store can finish before the event handler. Replay order is arbitrary.
   After replay, each handler call is one step. Keys stand for distinct
   (namespace, function, version) tuples. An empty key set means that
   the slice lost its function labels or was deleted. *)
CONSTANTS HandlerSync, DropOld
Slices == {"s1", "s2"}
Keys == {"v1", "v2"}
VARIABLES listed, pending, owner, index

Init ==
    /\ listed = FALSE
    /\ pending = Slices
    /\ owner = [s \in Slices |-> {"v1"}]
    /\ index = [s \in Slices |-> {}]

ListDone ==
    /\ ~listed
    /\ listed' = TRUE
    /\ UNCHANGED <<pending, owner, index>>

Deliver(s) ==
    /\ s \in pending
    /\ pending' = pending \ {s}
    /\ index' = [index EXCEPT ![s] = owner[s]]
    /\ UNCHANGED <<listed, owner>>

(* An Update can change ownership without a Delete for the old key. *)
Update(s, next) ==
    /\ listed /\ pending = {}
    /\ owner' = [owner EXCEPT ![s] = next]
    /\ index' = [index EXCEPT ![s] =
          (IF DropOld THEN @ \ owner[s] ELSE @) \cup next]
    /\ UNCHANGED <<listed, pending>>

Next == ListDone
    \/ (\E s \in Slices : Deliver(s)
        \/ (\E next \in {{}, {"v1"}, {"v2"}} : Update(s, next)))

Ready == listed /\ (~HandlerSync \/ pending = {})
I1ReplayBeforeReady == Ready => pending = {}
I2SliceOwner == \A s \in Slices \ pending : index[s] = owner[s]
=============================================================================
