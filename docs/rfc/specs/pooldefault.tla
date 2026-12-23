-------------------------- MODULE pooldefault --------------------------
(* Two requests use the same Function. The router may admit locally
   or call the executor. Each admission owns exactly one release. *)
EXTENDS Naturals
CONSTANTS RouterDefault, ExecutorDefault, ReleaseDefault, WatchDefault
VARIABLES declared, warm, phase, local, remote, completed, refreshed
vars == <<declared, warm, phase, local, remote, completed, refreshed>>
Pool(enabled) == declared = "poolmgr" \/ enabled
Init ==
    /\ declared \in {"poolmgr", ""}
    /\ warm \in BOOLEAN
    /\ phase = "route" /\ local = 0 /\ remote = 0
    /\ completed = 0 /\ refreshed = FALSE

Route ==
    /\ phase = "route"
    /\ LET hit == warm /\ Pool(RouterDefault)
       IN /\ local' = IF hit THEN 1 ELSE 0
          /\ phase' = IF hit THEN "serve" ELSE "rpc"
    /\ UNCHANGED <<declared, warm, remote, completed, refreshed>>

RPC ==
    /\ phase = "rpc"
    /\ remote' = IF Pool(ExecutorDefault) THEN 1 ELSE 0
    /\ phase' = IF Pool(ExecutorDefault) THEN "serve" ELSE "rejected"
    /\ UNCHANGED <<declared, warm, local, completed, refreshed>>

Finish ==
    /\ phase = "serve"
    /\ local' = 0
    /\ remote' = IF Pool(ReleaseDefault) THEN 0 ELSE remote
    /\ completed' = completed + 1
    /\ phase' = IF completed = 0 THEN "route" ELSE "rotate"
    /\ warm' = TRUE
    /\ UNCHANGED <<declared, refreshed>>

Rotate ==
    /\ phase = "rotate" /\ phase' = "done"
    /\ refreshed' = Pool(WatchDefault)
    /\ UNCHANGED <<declared, warm, local, remote, completed>>

Next == Route \/ RPC \/ Finish \/ Rotate
WarmLocal == warm => phase # "rpc"
Accepted == phase # "rejected"
Balanced == local + remote = IF phase = "serve" THEN 1 ELSE 0
Rotated == phase = "done" => refreshed
========================================================================
