------------------------------ MODULE Settles ------------------------------
(***************************************************************************)
(* Whatever went wrong during a switch, once the faults stop Ferry cleans  *)
(* up by itself: no request is held, and exactly one database takes writes.*)
(***************************************************************************)
EXTENDS Switch

VARIABLE calm
all == <<vars, calm>>

(* Without faults, databases answer, nobody stops, and a live worker renews *)
(* its lease in time.                                                      *)
Good ==
  \/ Tick /\ (lease = 1 => pc[owner] = "dead")
  \/ Copy \/ FinishCommit
  \/ \E c \in late : LandLate(c)
  \/ \E p \in Proxies : Proxy(p)
  \/ \E w \in Workers : Worker(w) \/ (left[w] = 0 /\ GiveUp(w))

Step(a) == calm /\ a /\ UNCHANGED calm

CalmSpec ==
  /\ Init /\ calm = FALSE
  /\ [][ \/ calm = FALSE /\ calm' \in BOOLEAN /\ (Next \/ UNCHANGED vars)
         \/ Step(Good) ]_all
  /\ WF_all(calm' = TRUE /\ calm = FALSE /\ UNCHANGED vars)
  /\ WF_all(Step(Tick /\ (lease = 1 => pc[owner] = "dead")))
  /\ WF_all(Step(Copy)) /\ WF_all(Step(FinishCommit)) /\ WF_all(Step(\E c \in late : LandLate(c)))
  /\ \A p \in Proxies : WF_all(Step(Configure(p))) /\ WF_all(Step(Expire(p))) /\ WF_all(Step(Report(p)))
  /\ \A w \in Workers : WF_all(Step(TakeLease(w))) /\ WF_all(Step(Work(w))) /\ WF_all(Step(left[w] = 0 /\ GiveUp(w)))

Settled ==
  /\ hold = 0 /\ \A p \in Proxies : state[p] = "open" /\ route[p] = IF committed THEN "new" ELSE "old"
  /\ IF committed THEN block[2] = Forever /\ ~newBlocked ELSE block[2] = 0 /\ newBlocked
AlwaysSettles == <>[]Settled
=============================================================================
