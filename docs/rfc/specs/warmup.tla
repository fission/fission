-------------------------- MODULE warmup --------------------------
EXTENDS Naturals, FiniteSets
CONSTANTS KeepCount, CheckEpoch, LiveList, MatchPod, MatchFunction
VARIABLES epoch, jobs, counted, label, cached, pod, staleStatus, fn
vars == <<epoch, jobs, counted, label, cached, pod, staleStatus, fn>>

\* One worker slot. Epoch 1 is disabled between two enabled intervals.
\* Jobs retain the epoch of admission and target pod A.
NoLabel == 3
Init == /\ epoch = 0 /\ jobs = {} /\ counted = {}
        /\ label = NoLabel /\ cached = FALSE /\ pod = "A"
        /\ staleStatus = FALSE /\ fn = "original"

Start == /\ epoch # 1 /\ counted = {} /\ pod = "A" /\ fn = "original"
         /\ jobs' = jobs \cup {epoch} /\ counted' = {epoch}
         /\ UNCHANGED <<epoch,label,cached,pod,staleStatus,fn>>

Finish(e) ==
    /\ e \in jobs
    /\ jobs' = jobs \ {e} /\ counted' = counted \ {e}
    /\ label' = IF (e = epoch \/ ~CheckEpoch) /\ (pod = "A" \/ ~MatchPod)
                THEN e ELSE label
    /\ UNCHANGED <<epoch,cached,pod,staleStatus,fn>>

Disable == /\ epoch = 0 /\ epoch' = 1
           /\ counted' = IF KeepCount THEN counted ELSE {}
           /\ label' = IF LiveList \/ cached THEN NoLabel ELSE label
           /\ UNCHANGED <<jobs,cached,pod,staleStatus,fn>>

Enable == /\ epoch = 1 /\ epoch' = 2
          /\ UNCHANGED <<jobs,counted,label,cached,pod,staleStatus,fn>>

Refresh == /\ cached' = (label # NoLabel)
           /\ UNCHANGED <<epoch,jobs,counted,label,pod,staleStatus,fn>>

ReplacePod == /\ pod = "A" /\ pod' = "B" /\ label' = NoLabel
              /\ UNCHANGED <<epoch,jobs,counted,cached,staleStatus,fn>>

ChangeFunction == /\ fn = "original" /\ fn' \in {"updated","replaced"}
                  /\ UNCHANGED <<epoch,jobs,counted,label,cached,pod,staleStatus>>

\* A delayed status retry still carries the original UID and generation.
Report == /\ staleStatus' = (staleStatus \/ (~MatchFunction /\ fn # "original"))
          /\ UNCHANGED <<epoch,jobs,counted,label,cached,pod,fn>>

Next == Start \/ (\E e \in jobs : Finish(e)) \/ Disable \/ Enable
        \/ Refresh \/ ReplacePod \/ ChangeFunction \/ Report
Bounded == Cardinality(jobs) <= 1
CurrentLabel == label = NoLabel \/ label = epoch
KeepReplacement == pod = "B" => label = NoLabel
CurrentStatus == ~staleStatus
===================================================================
