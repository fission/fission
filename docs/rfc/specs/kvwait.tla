------------------------- MODULE kvwait -------------------------
EXTENDS Naturals
\* Key a starts at version 1 and expires at tick 1. Key b stays live.
\* A caller waits for the only connection before executing one statement.
CONSTANT Early
VARIABLES op, now, done, accepted, version, expiry, page
vars == <<op, now, done, accepted, version, expiry, page>>
Writes == {"create", "update", "overwrite"}
Init ==
    /\ op \in Writes \cup {"delete", "list"}
    /\ now = 0 /\ done = FALSE /\ accepted = FALSE
    /\ version = 1 /\ expiry = 1 /\ page = <<>>
Wait ==
    /\ ~done /\ now < 2
    /\ now' = now + 1
    /\ UNCHANGED <<op, done, accepted, version, expiry, page>>
Execute ==
    /\ ~done /\ done' = TRUE
    /\ LET sample == IF Early = op THEN 0 ELSE now
           live == sample < expiry
           allow == CASE op = "create" -> ~live
                      [] op \in {"update", "delete"} -> live
                      [] OTHER -> TRUE
       IN /\ accepted' = allow
          /\ version' = CASE ~allow \/ op = "list" -> version
                          [] op = "delete" -> 0
                          [] live -> version + 1
                          [] OTHER -> 1
          /\ expiry' = IF allow /\ op \in Writes THEN sample + 1 ELSE expiry
          /\ page' = IF op = "list" THEN (IF live THEN <<"a","b">> ELSE <<"b">>) ELSE page
    /\ UNCHANGED <<op, now>>
Next == Wait \/ Execute \/ (done /\ UNCHANGED vars)
LiveCAS == (done /\ op \in {"update","delete"}) => (accepted = (now < 1))
CreateExpired == (done /\ op = "create") => (accepted = (now >= 1))
ListLive == (done /\ op = "list") => page = (IF now < 1 THEN <<"a","b">> ELSE <<"b">>)
Restart == (done /\ op = "overwrite" /\ now >= 1) => version = 1
FullTTL == (done /\ accepted /\ op \in Writes) => expiry = now + 1
==================================================================
