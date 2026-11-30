<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0054: A clone or snapshot of a database closes its source briefly, and a database with the ledger is refused

- Status: Accepted
- Date: 2026-11-30
- Source in architecture.md: "Phase 23: clone and snapshot of a database and of a table", decisions C-a, C-c, C-d, C-e, C-f, C-g, C-i, C-j, C-k, C-l, C-m and C-n; decided by the project owner on 2026-11-30
- Design: [design/clone-snapshot-phase23.md](../design/clone-snapshot-phase23.md)

## Context

Phase 23 adds the clone of a database (with its rows, or its structure only), snapshots of a database and of a single table, and going back to a snapshot. PostgreSQL copies a database by
files only when nobody is connected to the source, on every server at the same moment, so a copy is an outage of the source. A standby repeats the copy and applies nothing else while it does.
A copy carries the identity of the ledger chain of its source, and no statement can change that identity (the guard of the ledger refuses it for everybody). A table has no cheap copy in
PostgreSQL: a table snapshot is a full copy kept in the same database. The first draft of the design recommended an answer to each open question; the owner decided each on 2026-11-30. This ADR
records the decisions that change the shape of the code or the promise to a customer; the design carries the rest (settings, REST, tasks, tests).

## Decision

1. **The copy of files comes first, and the source is closed for it (C-a).** A clone with data and a snapshot of a database close the source on every server, copy the files, and open it again.
   The console shows an estimate of the closed window and asks for a confirmation that names the outage; the copy stops after a time limit (`clone.maxClosedSeconds`, 30 minutes by default) and the
   source is reopened; a clone or snapshot is refused when a standby would replay the copy for longer than a limit (`clone.maxStandbyReplaySeconds`, 60 seconds by default), because that standby
   applies nothing else meanwhile and a failover waits for it. The way that copies rows while the source stays in use is a later step and is not built.
2. **A database that has the ledger extension is refused (C-c).** A clone, a clone from a snapshot and a going back are refused for any database where `kingres_ledger` is installed, an empty ledger
   included. Taking a snapshot of such a database stays allowed. Nothing can then fork a published chain or rewind one, and no ledger code is needed for this refusal.
3. **A structure-only clone is a copy, then emptied, with a size limit (C-g).** It carries everything inside the database (functions, triggers, grants, policies, how each table is distributed),
   at the price of copying the data first and closing the source for it; a source above `clone.templateMaxBytes` (10 GiB by default, adjustable) is refused and the console offers a clone from a
   snapshot, which needs no closure of the live database.
4. **A running copy and a layout change hold each other back, and a failover is never held back (C-i).** A clone, a snapshot or a going back refuses to let a rebalance or a change of servers
   start, and these refuse to start while one runs; a failover always goes first and stops the copy within a second.
5. **A snapshot is usable only while the primaries and servers are as they were (C-k).** Going back and cloning from a snapshot compare the groups, the primaries, the nodes and the catalog term
   and are refused on a difference, with the reason shown; new or altered tables and rebalances do not stop them. An unusable snapshot is kept as a copy and is not deleted.
6. **Table snapshots are in the same release as database snapshots, for ordinary, reference and distributed tables (C-e); going back for a table reloads it under a lock (C-l); they are kept hidden
   in the user's database (C-m).** The table is emptied and refilled in one transaction; for the length of one copy nobody can read or write it; tables that a foreign key refers to, and tables
   above `tableSnapshots.maxBytes` (50 GiB), are refused. A table snapshot is a table in the schema `kingres_snapshot`, owned by the service role, hidden from the console, the export and clones; it counts in the
   size of the database and a full dump of the user's would see it (the guide says to exclude the schema). Partitioned and columnar tables follow when their checks pass.
7. **At each going back the administrator chooses how it is done (C-d).** `swap`: the snapshot takes the live name and is consumed, the old live state becomes the kept snapshot "before going
   back"; nothing is copied. `copy`: a copy of the snapshot takes the live name, the snapshot stays, the old live state becomes the kept snapshot. There is no default and no setting: the request
   must name the method, the plan shows both with their costs, and the confirmation text is that of the method chosen. `copy` costs a full copy on every server and standby, one more snapshot
   against the limits, and is refused when the count, the disk share, the free space or the standby limit forbids it. The copy is made before the closure while the live database stays open (the snapshot
   has no sessions), so the closed window of both methods is seconds; if a test shows that this disturbs the live database, the copy moves under the closure and the window becomes the length of a clone.
8. **The kept state never expires by itself (C-j).** The state kept before a going back has no expiry from any setting; an administrator may give any snapshot an expiry by hand. The limits that
   remain are those that stop a full disk: five snapshots per database (the kept state included), 30 percent of the fullest data disk for all snapshots, and the free space that must remain after
   the worst case (`clone.freeSpacePercent`, 15 percent) for any snapshot, clone or going back by `copy`. A going back by `swap` adds nothing to the disk and is never refused for them.
9. **Both extension functions are added (C-n).** `kingres.lock_table_everywhere(regclass)` in `kingres_shard` (now 0.10) takes the table lock on every node inside the caller's transaction and is used by the
   table going back; it replaces the statement that changed nothing and was to take the lock as a side effect. `kingres.ledger_renew_chain()` in `kingres_ledger` (now 0.3) gives an empty chain a fresh
   identity for a copy. Each is a new extension version on both PostgreSQL majors from one source ([ADR 0023](0023-one-extension-source-for-several-majors.md)), with its update script, its full
   install script, its tests and its release note, made only when no other line of work has that extension open. **The ledger refusal of item 2 stays in this release**: the ledger function is shipped and
   tested, and nothing in the control plane calls it.
10. **The release (C-f).** The phase ships in the release after 0.3.0, after phase 22 which is the first item of that line; table snapshots ship in the same release as database snapshots.

## Consequences

- **A clone with data or a snapshot of a database has an outage of the source,** from seconds on a file system that shares blocks (XFS with reflink, Btrfs, OpenZFS 2.2 or later) to the time a full copy takes
  on one that does not (ext4). The guide describes which file systems share blocks and recommends none (C-b). A failover is never refused, but it can wait for a standby that is still replaying a copy, which
  the standby limit bounds; a planned switchover is refused for that time.
- **Customers who use the ledger cannot clone or go back** until a later decision lifts the refusal. Because the ledger function ships now, lifting it for a database with an empty ledger needs only the control
  plane to call it and a test of the publisher; that decision is open (design, section 28).
- **Snapshots are on the same servers and are not a backup.** A lost disk takes them with it; phase 22 gives copies that survive the servers. A snapshot cannot be used after a failover or a change of servers; only
  a backup can bring its data back into a changed cluster.
- **Kept states and snapshots without an expiry accumulate** on every server and standby until an administrator deletes them, and at the limits they block new snapshots and a going back by `copy`
  (never a going back by `swap`, a failover or the use of the database). Nothing is lost by a clock; a forgotten one costs disk for ever. The console shows each one's age and size and the totals.
- Going back for a table makes the table unreadable for the length of one copy; the size limit bounds it. A swap that does not stop readers is a later extension increment and is not built.
- A table snapshot is in the user's own database: it counts in its size and in a dump the user makes without excluding the schema.
- **Two extension versions are released in this phase**, with their upgrade paths and tests on both majors; the going back of a table needs the new `kingres_shard` in the database (409 `extension_version_required`
  otherwise). The extensions are changed one line of work at a time, so the two changes are ordered with phase 20, which also touches `kingres_shard`.
- **Needs verification by tests of the design:** the probe of the file systems and the standby's replay (T1, T2); the closure ladder and the failover walks (T3, T27, T28); the rename of two databases in one
  transaction (T12); whether a copy made while the live database works disturbs it (T30); the lock function and the ledger function with its guard (T17, T31); partitioned and columnar tables (T18).

## Alternatives considered

- **Wait for a way that copies while the source stays in use, or copy only where the copy is quick.** No outage, or only seconds; but the feature arrives later, cannot carry functions, triggers or grants,
  or is unusable on ext4. Not chosen.
- **Clone databases with the ledger by giving the copy a fresh identity now, or by a detached ledger that never publishes (C-c).** The first needs the function of item 9 and the second new code in the
  publication and verification paths; the first is built (item 9) and not used, the second not chosen.
- **A single way of going back (C-d):** always swap, or always copy. Swapping is quick and consumes the snapshot; copying keeps it at the price of a full copy. The owner chose to decide at each going back,
  at the price of two ways to test and to explain.
- **Expiry of the kept state (C-j):** seven days, or thirty with larger limits, with a warning before. Safe against a full disk, but the safety net can vanish before a problem with the restored data is found. Not chosen.
- **A swap for the table going back (C-l)** that does not stop readers, or no going back for tables. The first replaces everything attached to the table, which had findings in every earlier use, and moves the
  feature to a later release; the second makes a table unrestorable without the whole database. Not chosen.
- **Table snapshots outside the user's database (C-m)** or no table snapshots in this release. PostgreSQL has no copy between databases and the project refuses the extensions that would add one. Not chosen.
- **Table snapshots later (C-e) or in a later release than the database snapshots (C-f), and no extension change (C-n).** A smaller first release; the owner chose one release and both functions.
- **The rebalance always wins, or the exclusion only while the database is closed (C-i).** Maintenance never delayed, but a clone killed after a long wait; or a shorter hold with a rule that is harder to test. Not chosen.

Note of 2026-11-30 (ADR 0058): the release of this phase (C-f) is release 0.4.0, after phase 22 and before phase 24 and phase 17 ([ADR 0058](0058-release-0-4-0-carries-phases-22-23-24-and-17.md)). The words "the release after 0.3.0" above mean 0.4.0; no decision of this record changes.

Note of 2026-11-30 (review of the design): **the copy made before the closure in item 7 is not a decision of the owner.** The owner chose "let the administrator choose per going back" after the question described `copy` as a
copy that closes the database for as long as a clone. The words of item 7 "the copy is made before the closure while the live database stays open ... so the closed window of both methods is seconds" were a
proposal of the design and are withdrawn from this record's decision: **`copy` is made under the closure, as the owner was told**, and the closed window of `copy` is the copy time of the slowest instance. The variant
that copies before the closure is described in the design (13.1) with its costs on the open live database (two checkpoints that flush every dirty buffer, up to 30 minutes of disk traffic, commits stalled under
`remote_apply` or by a standby that is full, stale reads on replicas) and is built only if the owner decides so (question R-P23-1). The rest of item 7 stands.

Note of 2026-11-30 (review of the design), consequences made explicit: (a) the two limits of item 1 act together: where the primary does not share blocks a standby replays at about the same speed, so with standbys a
database whose copy takes more than about a minute is refused at the plan, and the 30 minutes of the closure matter only without standbys or where blocks are shared; (b) a snapshot or kept state is a database
that does not accept connections, so `pg_upgrade` stops while one exists and every base backup carries them; (c) item 9: the ledger function passes the guard by the guard's C counter and not by a setting, writes the
old identity into `ledger_removed` so that `ledger_verify` reports the renewal for ever, and is executable by nobody until the owner decides whether a database with an empty ledger may be cloned; the lock function registers its
sessions as writes so that a lost session aborts the transaction instead of losing the lock.

Note of 2026-11-30 (cross-phase review): the extension versions named in item 9 ("now 0.10", "now 0.3") are the versions in the tree today; phase 8 also plans a version of each extension, so the new versions are placeholders (`kingres_shard <next>`, `kingres_ledger <next>`) taken at the merge, and this phase relies on phase 8 gating its mode on the presence of its own objects and not on a version number. The exclusion codes of the design are the placeholders `KX-P23-A` to `KX-P23-C`.

Note of 2026-11-30 (second round of owner decisions): (1) **R-P23-1: a third method at each going back.** The administrator now chooses among `swap`, `copy` (under the closure, as in item 7 after the note above) and `copyOpen`, which copies the snapshot while the live database is open and then closes it for seconds. The owner chose it against the recommendation of the design. Its costs fall on the open database while the copy runs (two checkpoints that flush every dirty buffer, up to 30 minutes of disk traffic, commits that can be slower, stale replicas, standbys that apply nothing else while they copy) and are printed in the plan and in the confirmation; **it is refused when any database on the servers uses `syncApply`**. The consistency argument is unchanged: the copy is of the snapshot, which was cut under a closure. (2) **R-P23-2: item 9 is narrowed.** `kingres.ledger_renew_chain` is not built in this phase; it ships in the release that calls it, with the decision whether a database with an empty ledger may be cloned. The ledger refusal of item 2 stays, and this phase needs no new version of `kingres_ledger`. (3) **R-INT-1:** the extension version for `kingres.lock_table_everywhere` is the next after what is merged, 0.11 of `kingres_shard` (the tree has 0.10); phase 8 takes the next version at its own merge and gates on its own objects, not on a version number.
