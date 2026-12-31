# The checked model of the database switch

During the switch, users must not lose a write that was confirmed to them, whatever stops
or is slow. Tests can only try some orders of events. This model describes the switch in
[TLA+](https://lamport.azurewebsites.net/tla/tla.html), and the TLC checker tries all of them.

```bash
make model             # one attempt with two workers, and two attempts with one
make model MODEL=full  # also two attempts with two workers, which can take hours
```

It needs Java and takes about 5 minutes on ten cores. The first run downloads the checker (2.3 MB) into `bin/` and compares its checksum.

## What can go wrong in the model

- A worker or a proxy stops at any moment, or pauses for any time and then goes on.
- A command reaches a database late, after its sender gave up and did something else, or never.
- The answer to the commit is lost.
- A worker loses its lease in the middle of the switch, and another one takes over.
- Users write at any time, and so does a forgotten script that knows only the old database.

## What is checked

| Name | Meaning |
|---|---|
| `NothingLost` | Once users are on the new database, it has every write that the old one ever confirmed, and the old one confirms no more |
| `OneInUse` | The new database confirms no user's write before the switch |
| `AlwaysSettles` | When the faults stop, Ferry cleans up by itself: no request is held, and exactly one database takes writes |

The script also leaves out one protection at a time and expects the check to fail. Without
the marker, the time limits or the numbering of commands, a write gets lost. Without the
repair after a failed undo, a database stays blocked.

The standard run covers all 3.8 million states of one attempt with two workers, all 23 million
of two attempts with one worker, and all 1.8 million for `AlwaysSettles`. The largest run (two
attempts with two workers) hasn't been completed yet: it was stopped after 59 million states
without finding a problem.

## What it found

1. **A write could be lost.** The "undo" of a failed switch unblocked every block. If it
   arrived late, it opened the old database during the next switch. Commands are now
   numbered, and the databases refuse old ones (`TestLateCommandsCantTouchALaterSwitch`).
2. **The old database could stay blocked.** If it couldn't be reached for the 8 seconds of
   an undo, nobody tried again. The worker now checks this while it waits.
3. **The new database could stay open** for writes in the same case. The same check closes it.

## What it doesn't show

- It proves the design and not the Go code. `TestFaultAtEveryStepLeavesOldSideInUse` and the
  end-to-end tests that kill workers cover the code.
- It has one proxy, one write, and at most two workers and two attempts. A problem that needs
  more of them would be missed.
- It assumes that all clocks run at the same speed (not that they show the same time), and that
  PostgreSQL keeps its promises about commits and the order of replication.
- Going back after the switch is the same with the databases swapped. It isn't modeled again,
  and neither is copying the ID counters.
