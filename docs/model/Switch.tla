------------------------------- MODULE Switch -------------------------------
(***************************************************************************)
(* The database switch of Ferry: internal/cutover, the write block in      *)
(* internal/pgmove, the lease and hold in internal/store, and the gate in  *)
(* internal/proxy. TLC tries every order of the events below.              *)
(*                                                                         *)
(* Anything can be slow, and workers and proxies can stop at any moment. A *)
(* command sent to a database can take effect long after its sender gave   *)
(* up. Time is counted in ticks, and all clocks run at the same speed.     *)
(* Moving back is the same with the databases swapped, so it isn't modeled *)
(* again. Neither are ID counters.                                         *)
(***************************************************************************)
EXTENDS Naturals, Sequences, FiniteSets, TLC

CONSTANTS
  Proxies, Workers,
  Limit,      \* ticks a proxy holds requests at most
  CommitIn,   \* ticks in which the switch has to commit, less than Limit
  Attempts,   \* how often a switch may be started
  Writes,     \* how many writes users and scripts send
  Without     \* protections to leave out, to see that they are needed

VARIABLES
  hold, attempt, committed, commitLeft, txn,  \* Ferry's own database
  owner, lease, seen,
  route, state, held, timer,                  \* proxies
  pc, id, left, cmd, late,                    \* workers and their commands
  flying, sent, old, copied, mark, own,       \* writes and the two databases
  block, newBlocked

control == <<hold, attempt, committed, commitLeft, txn>>
leases  == <<owner, lease>>
proxies == <<route, state, held, timer>>
workers == <<pc, id, left, cmd, late>>
data    == <<flying, sent, old, copied, mark, own>>
blocks  == <<block, newBlocked>>
vars == <<control, leases, seen, proxies, workers, data, blocks>>

None    == "none"
Forever == Limit + 1            \* a block without an end
Lease   == Limit + 1            \* longer than any hold
Margin  == Limit - CommitIn
On(protection) == protection \notin Without
Steps == {"drain", "fence", "marker", "wait", "open", "keep", "commit"}
After == [drain |-> "fence", fence |-> "marker", marker |-> "wait", wait |-> "open",
          open |-> "keep", keep |-> "commit", unblock |-> "reblock", reblock |-> "release"]

Init ==
  /\ hold = 0 /\ attempt = 0 /\ committed = FALSE /\ commitLeft = 0 /\ txn = None
  /\ owner = None /\ lease = 0
  /\ seen  = [p \in Proxies |-> <<0, "open">>]
  /\ route = [p \in Proxies |-> "old"] /\ state = [p \in Proxies |-> "open"]
  /\ held  = [p \in Proxies |-> 0]     /\ timer = [p \in Proxies |-> 0]
  /\ pc = [w \in Workers |-> "idle"] /\ id = [w \in Workers |-> 0]
  /\ left = [w \in Workers |-> 0] /\ cmd = [w \in Workers |-> <<>>] /\ late = {}
  /\ flying = {} /\ sent = 0 /\ old = <<>> /\ copied = 0 /\ own = {}
  /\ mark = [a \in 0..Attempts |-> 0]
  /\ block = <<0, 0>>                  \* the switch it belongs to, and ticks left
  /\ newBlocked = TRUE

-----------------------------------------------------------------------------
(* Users' writes, and a forgotten script that writes to the old database.  *)

Send(p) ==
  /\ sent < Writes /\ state[p] /= "holding"
  /\ sent' = sent + 1 /\ flying' = flying \cup {<<sent + 1, p, route[p]>>}
  /\ UNCHANGED <<control, leases, seen, proxies, workers, old, copied, mark, own, blocks>>

Script ==
  /\ sent < Writes
  /\ sent' = sent + 1 /\ flying' = flying \cup {<<sent + 1, None, "old">>}
  /\ UNCHANGED <<control, leases, seen, proxies, workers, old, copied, mark, own, blocks>>

(* A database confirms a write, or refuses it because of the block.        *)
Execute(x) ==
  /\ flying' = flying \ {x}
  /\ old' = IF x[3] = "old" /\ block[2] = 0 THEN Append(old, x[1]) ELSE old
  /\ own' = IF x[3] = "new" /\ ~newBlocked THEN own \cup {x[1]} ELSE own
  /\ UNCHANGED <<control, leases, seen, proxies, workers, sent, copied, mark, blocks>>

Copy ==
  /\ ~committed /\ copied < Len(old) /\ copied' = copied + 1
  /\ UNCHANGED <<control, leases, seen, proxies, workers, flying, sent, old, mark, own, blocks>>

-----------------------------------------------------------------------------
(* Proxies.                                                                *)

Configure(p) ==
  /\ \/ hold /= 0 /\ held[p] /= hold
     \/ hold = 0 /\ (held[p] /= 0 \/ route[p] /= IF committed THEN "new" ELSE "old")
  /\ route' = [route EXCEPT ![p] = IF committed THEN "new" ELSE "old"]
  /\ held'  = [held EXCEPT ![p] = hold]
  /\ state' = [state EXCEPT ![p] = IF hold = 0 THEN "open" ELSE "holding"]
  /\ timer' = [timer EXCEPT ![p] = IF hold = 0 THEN 0 ELSE Limit]
  /\ UNCHANGED <<control, leases, seen, workers, data, blocks>>

Expire(p) ==
  /\ state[p] = "holding" /\ timer[p] = 0
  /\ state' = [state EXCEPT ![p] = "expired"]
  /\ UNCHANGED <<control, leases, seen, route, held, timer, workers, data, blocks>>

(* A new process starts from the saved settings and knows of no hold.      *)
Restart(p) ==
  /\ state[p] = "holding"
  /\ state' = [state EXCEPT ![p] = "open"] /\ held' = [held EXCEPT ![p] = 0]
  /\ timer' = [timer EXCEPT ![p] = 0]
  /\ UNCHANGED <<control, leases, seen, route, workers, data, blocks>>

Drained(p) == state[p] = "holding" /\ ~\E x \in flying : x[2] = p

Report(p) ==
  /\ seen' = [seen EXCEPT ![p] = <<held[p], IF Drained(p) THEN "drained" ELSE state[p]>>]
  /\ seen' /= seen
  /\ UNCHANGED <<control, leases, proxies, workers, data, blocks>>

-----------------------------------------------------------------------------
(* Workers. A command is on its way until it lands. Its sender may give up *)
(* before that, and then the command is late.                              *)

Do(w, c) == cmd' = [cmd EXCEPT ![w] = c]
Goto(w, step) == pc' = [pc EXCEPT ![w] = step]
Abandon(w) == IF cmd[w] = <<>> THEN late ELSE late \cup {cmd[w]}
Clear(f, w) == f' = [f EXCEPT ![w] = 0]  \* values that no longer matter only add states

TakeLease(w) ==
  /\ pc[w] /= "dead" /\ \/ owner = w /\ lease < Lease
                        \/ lease = 0 /\ owner /= w /\ pc[w] = "idle"
  /\ owner' = w /\ lease' = Lease
  /\ UNCHANGED <<control, seen, proxies, workers, data, blocks>>

Begin(w) ==
  /\ owner = w /\ lease > 0 /\ pc[w] = "idle" /\ txn = None
  /\ hold = 0 /\ ~committed /\ attempt < Attempts
  /\ attempt' = attempt + 1 /\ hold' = attempt + 1 /\ commitLeft' = CommitIn
  /\ id' = [id EXCEPT ![w] = attempt + 1] /\ left' = [left EXCEPT ![w] = CommitIn]
  /\ Goto(w, "drain")
  /\ UNCHANGED <<committed, txn, leases, seen, proxies, cmd, late, data, blocks>>

SeeDrained(w) ==
  /\ pc[w] = "drain" /\ left[w] > 0
  /\ \A p \in Proxies : seen[p] = <<id[w], "drained">>
  /\ Goto(w, "fence")
  /\ UNCHANGED <<control, leases, seen, proxies, id, left, cmd, late, data, blocks>>

(* <<what, switch, ticks>> *)
Issue(w) ==
  /\ cmd[w] = <<>>
  /\ \/ pc[w] \in {"fence", "marker", "open", "keep"} /\ left[w] > 0
     \/ pc[w] \in {"unblock", "reblock"}
  /\ Do(w, <<pc[w], id[w], left[w] + Margin>>)
  /\ UNCHANGED <<control, leases, seen, proxies, pc, id, left, late, data, blocks>>

(* What a command does to the databases, and whether it reports success.   *)
(* The new database checks the order of its commands too. Leaving that out  *)
(* here only allows more to go wrong.                                      *)
Newest(a) == ~On("order") \/ a >= block[1]
Works(c) == CASE c[1] = "keep" -> block[1] = c[2] /\ (block[2] > Margin \/ ~On("expiry"))
              [] c[1] = "fence" -> Newest(c[2])
              [] OTHER -> TRUE
Effect(c) ==
  /\ block' = CASE c[1] = "fence" /\ Newest(c[2]) -> <<c[2], c[3]>>
                [] c[1] = "keep" /\ Works(c) -> <<c[2], Forever>>
                [] c[1] = "unblock" /\ Newest(c[2]) -> <<block[1], 0>>
                [] c[1] = "rescue" /\ block[1] = c[2] -> <<block[1], 0>>
                [] OTHER -> block
  /\ newBlocked' = CASE c[1] = "open" -> FALSE [] c[1] = "reblock" -> TRUE [] OTHER -> newBlocked
  /\ mark' = IF c[1] = "marker" THEN [mark EXCEPT ![c[2]] = Len(old)] ELSE mark

Land(w) ==
  /\ cmd[w] /= <<>> /\ Effect(cmd[w]) /\ Do(w, <<>>)
  /\ Goto(w, IF Works(cmd[w]) THEN After[pc[w]] ELSE "check")
  /\ UNCHANGED <<control, leases, seen, proxies, id, left, late, flying, sent, old, copied, own>>

LandLate(c) ==
  /\ Effect(c) /\ late' = late \ {c}
  /\ UNCHANGED <<control, leases, seen, proxies, pc, id, left, cmd, flying, sent, old, copied, own>>

NeverLand(c) ==
  /\ late' = late \ {c}
  /\ UNCHANGED <<control, leases, seen, proxies, pc, id, left, cmd, data, blocks>>

SeeMarker(w) ==
  /\ pc[w] = "wait" /\ left[w] > 0 /\ (copied >= mark[id[w]] \/ ~On("marker"))
  /\ Goto(w, "open")
  /\ UNCHANGED <<control, leases, seen, proxies, id, left, cmd, late, data, blocks>>

(* The commit locks the row and checks its conditions. Later it lands, even *)
(* if the worker has stopped, or it is lost.                                *)
StartCommit(w) ==
  /\ pc[w] = "commit" /\ txn = None
  /\ owner = w /\ lease > 0 /\ hold = id[w] /\ ((left[w] > 0 /\ commitLeft > 0) \/ ~On("deadline"))
  /\ \A p \in Proxies : seen[p] = <<id[w], "drained">>
  /\ txn' = w /\ Goto(w, "answer")
  /\ UNCHANGED <<hold, attempt, committed, commitLeft, leases, seen, proxies, id, left, cmd, late, data, blocks>>

FinishCommit ==
  /\ txn /= None /\ txn' = None
  /\ \/ hold' = 0 /\ committed' = TRUE /\ commitLeft' = 0
     \/ UNCHANGED <<hold, committed, commitLeft>>
  /\ UNCHANGED <<attempt, leases, seen, proxies, workers, data, blocks>>

GiveUp(w) ==
  /\ pc[w] \in Steps \cup {"answer"}
  /\ late' = Abandon(w) /\ Do(w, <<>>) /\ Goto(w, "check") /\ Clear(left, w)
  /\ UNCHANGED <<control, leases, seen, proxies, id, data, blocks>>

(* Another worker finds a switch that somebody left.                       *)
Inherit(w) ==
  /\ owner = w /\ lease > 0 /\ pc[w] = "idle" /\ hold /= 0
  /\ id' = [id EXCEPT ![w] = hold] /\ Goto(w, "check")
  /\ UNCHANGED <<control, leases, seen, proxies, left, cmd, late, data, blocks>>

(* Reading under the row lock waits for a commit in progress.              *)
Check(w) ==
  /\ pc[w] = "check" /\ txn = None
  /\ IF committed THEN Goto(w, "idle") /\ Clear(id, w) ELSE Goto(w, "unblock") /\ UNCHANGED id
  /\ UNCHANGED <<control, leases, seen, proxies, left, cmd, late, data, blocks>>

SkipUndo(w) == \* a database can't be reached: let the requests go anyway
  /\ pc[w] \in {"unblock", "reblock"} /\ cmd[w] /= <<>>
  /\ late' = Abandon(w) /\ Do(w, <<>>) /\ Goto(w, "release")
  /\ UNCHANGED <<control, leases, seen, proxies, id, left, data, blocks>>

Release(w) ==
  /\ pc[w] = "release" /\ txn = None /\ Goto(w, "idle") /\ Clear(id, w)
  /\ hold' = IF owner = w /\ lease > 0 /\ hold = id[w] THEN 0 ELSE hold
  /\ commitLeft' = IF hold' = 0 THEN 0 ELSE commitLeft
  /\ UNCHANGED <<attempt, committed, txn, leases, seen, proxies, left, cmd, late, data, blocks>>

(* Any worker, without the lease, once the switch can't commit any more.   *)
Rescue(w) ==
  /\ pc[w] /= "dead" /\ txn = None /\ hold /= 0 /\ commitLeft = 0
  /\ block[2] > 0 /\ block[1] = hold /\ <<"rescue", hold, 0>> \notin late
  /\ late' = late \cup {<<"rescue", hold, 0>>}
  /\ UNCHANGED <<control, leases, seen, proxies, pc, id, left, cmd, data, blocks>>

(* The owner looks for what a failed undo has left.                        *)
Restore(w) ==
  /\ owner = w /\ lease > 0 /\ pc[w] = "idle" /\ hold = 0 /\ ~committed /\ txn = None
  /\ (block[2] > 0 \/ ~newBlocked) /\ On("restore")
  /\ id' = [id EXCEPT ![w] = attempt] /\ Goto(w, "unblock")
  /\ UNCHANGED <<control, leases, seen, proxies, left, cmd, late, data, blocks>>

(* The owner repeats this after the switch until it worked.                *)
TidyUp(w) ==
  /\ owner = w /\ lease > 0 /\ pc[w] = "idle" /\ committed
  /\ newBlocked \/ block[2] /= Forever
  /\ newBlocked' = FALSE /\ block' = <<block[1], Forever>>
  /\ UNCHANGED <<control, leases, seen, proxies, workers, data>>

Crash(w) ==
  /\ pc[w] /= "dead" /\ \E v \in Workers \ {w} : pc[v] /= "dead"
  /\ late' = Abandon(w) /\ Do(w, <<>>) /\ Goto(w, "dead") /\ Clear(id, w) /\ Clear(left, w)
  /\ UNCHANGED <<control, leases, seen, proxies, data, blocks>>

-----------------------------------------------------------------------------
Less(n) == IF n > 0 THEN n - 1 ELSE 0
Tick ==
  /\ commitLeft' = Less(commitLeft) /\ lease' = Less(lease)
  /\ timer' = [p \in Proxies |-> Less(timer[p])] /\ left' = [w \in Workers |-> Less(left[w])]
  /\ block' = IF block[2] = Forever THEN block ELSE <<block[1], Less(block[2])>>
  /\ <<commitLeft, lease, timer, left, block>>' /= <<commitLeft, lease, timer, left, block>>
  /\ UNCHANGED <<hold, attempt, committed, txn, owner, seen, route, state, held, pc, id, cmd, late, data, newBlocked>>

Proxy(p)  == Configure(p) \/ Expire(p) \/ Report(p)
Work(w)   == Begin(w) \/ SeeDrained(w) \/ Issue(w) \/ Land(w) \/ SeeMarker(w) \/ StartCommit(w)
             \/ Check(w) \/ Release(w) \/ Inherit(w) \/ Restore(w) \/ TidyUp(w)
Worker(w) == TakeLease(w) \/ Rescue(w) \/ Work(w)

Next ==
  \/ Tick \/ Script \/ Copy \/ FinishCommit
  \/ \E x \in flying : Execute(x)
  \/ \E c \in late : LandLate(c) \/ NeverLand(c)
  \/ \E p \in Proxies : Proxy(p) \/ Send(p) \/ Restart(p)
  \/ \E w \in Workers : Worker(w) \/ GiveUp(w) \/ SkipUndo(w) \/ Crash(w)

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* What must always be true.                                               *)

(* Once users are on the new database, it has every write that the old one *)
(* ever confirmed, and the old one confirms no more.                       *)
NothingLost == committed => copied = Len(old)

(* The new database confirms no user's write before the switch.            *)
OneInUse == own /= {} => committed
Same == Permutations(Proxies) \cup Permutations(Workers)
=============================================================================
