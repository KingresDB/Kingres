<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0047: Tables are kept in memory by warming them, and the feature is off until an administrator switches it on

- Status: Accepted
- Date: 2026-11-29
- Source in architecture.md: "Phase 20: memory warm-up of tables from the console", decisions M1 to M5; decided by the project owner on 2026-11-29

## Context

The project owner asked how a table can be made to stay in memory so that reading it does not wait for the disk, and how the cluster can use memory for speed as a whole. PostgreSQL has no in-memory table and cannot pin a table in memory: a page in the shared buffers can be evicted whenever another page needs the buffer. What PostgreSQL offers without a change is the function `pg_prewarm` (read a relation into the shared buffers), the automatic prewarm of the same library (restore the buffers after a restart), the view `pg_buffercache` (what is in the shared buffers), and the size of the shared buffers.

In release 0.2.0 the memory quota of a server sets the shared buffers to a fixed quarter of the quota. `pg_prewarm` and `pg_buffercache` are entries of the extension registry that act on the node they run on, so an operator who wants a warm table runs them by hand on every node, and again after every restart and failover. The library `pg_prewarm` is not an allowed preload library. A distributed table is a different set of bucket partitions on every node, and the set changes when buckets move.

The owner asked for this work to be done by the cluster, from the console, and set a condition: it must not cause a problem in the use of the system, it must be manageable in the console, it must be off at first, and when it is switched on all of it must be adjustable.

## Decision

1. **Warm, not in-memory.** A table is kept in memory by warming it and keeping it warm. The data stays on disk in ordinary, logged, replicated relations. The project builds no in-memory table access method, uses no unlogged table and no tablespace on a memory file system for this, and makes no core patch for it. The documents and the console say "warm" and never "pinned" or "in-memory table", and they say that writes still reach the disk through the WAL.
2. **The console does it, on every server (M1).** A Warm-up section of the console compares the size of the chosen tables with the memory of each server, sets the memory quota so that they fit, runs `pg_prewarm` for the tables and their indexes on every server, standby instances included, and shows the result from `pg_buffercache`.
3. **Automatic prewarm (M2).** The library `pg_prewarm` becomes an allowed preload library of the extension registry, so that a server restores its buffers after a restart.
4. **Warm tables (M3).** A table is marked in the console. The mark reaches every server. A keeper warms the table and its indexes after a start, after a promotion and after the arrival of a bucket, and warms again what fell out. A budget refuses a selection that does not fit. The console shows, per table and per server, the share that is in memory.
5. **The memory architecture (M4).** A memory profile replaces the one fixed ratio; huge pages become a checked step of the setup; the WAL can be placed on a separate device.
6. **Off by default, and every part a setting (M5).** The feature is off until an administrator switches it on. While it is off the control plane does nothing for it: no job, no task, no session, no statement, no change of a setting or of the preload list. Each part has its own switch. Once it is on, every limit, interval, share and option is a setting of the console, of REST and of `kingres-cli`.
7. **It must not disturb the use of the system (M5).** The rules of the phase are requirements, each with a test: warming only reads; it takes its lock for one short chunk at a time under a lock timeout and never makes another statement wait behind it; it is limited in rate and gives way to bucket moves, rebalances, table changes, exports, imports, failovers and lagging standbys; it never restarts a server by itself (a change that needs a restart is written, and an administrator starts the restart through the tasks that exist); it never evicts anything on purpose; a failure of it is an alert and nothing else.

## Consequences

- "Warm" is a strong tendency and not a guarantee. Under memory pressure PostgreSQL evicts pages of a warm table; the keeper brings them back and the console shows the measured share, not the intention. A warm table below its target is an alert.
- Memory given to warm tables is taken from everything else. The budget bounds it, and a larger share for the shared buffers has a price (a page is usually also in the cache of the operating system), so the ratios of the profiles are fixed only after measurements.
- Three parts need a restart of every server when they are switched on or changed: the preload of `pg_prewarm`, a changed quota or profile, and a WAL directory. The console names the restart and the administrator starts it; this is the one visible cost of the feature.
- The approved list of phase 15 changes in one point: `pg_prewarm` was approved on 2026-11-28 as a tool that acts on one node, without its library; it now also has a preload library. Its registry entry generates a header of `kingres_shard`, so this part is a change of that extension's source.
- The default values of a new cluster and of an upgraded cluster stay what they are in 0.2.0 (the profile `balanced` is today's ratio), so nothing changes for a cluster that does not use the feature.
- `huge_pages` stays refused on the Configuration page (a value the host cannot honour stops the server from starting). The reservation in the operating system needs root and is made by an operator; the upgrade helper of ADR 0036 is not widened for it.
- Every REST or operator change of the phase is also made in `kingres-cli`.

## Alternatives considered

- **Unlogged tables.** Refused by `kingres_shard` as distributed and reference tables, absent in `kingres_columnar`, not replicated to a standby, emptied after a crash, and not movable with a bucket. They trade away failover and rebalancing, which the product is built on.
- **A tablespace on a memory file system.** The PostgreSQL documentation warns that losing a tablespace risks the whole cluster; tablespaces are also refused for distributed tables.
- **An in-memory table access method**, own or third party. It would have to solve WAL, crash recovery, replication, failover and bucket moves again, or it needs core patches, which ADR 0001 and ADR 0032 exclude.
- **A guide page only**, leaving the work to the operator. This is today's state; it does not survive a restart, a failover or a bucket move without the operator, and the owner asked for the cluster to do it.
- **On by default.** Refused by the owner's condition: a cluster that did not ask for the feature must behave as before.

## Note of 2026-11-29: the true wording of four rules

Points 6 and 7 of the decision use words that the design of the phase showed not to hold literally: point 6 says that while the feature is off the
control plane does "no statement" and "no change of a setting"; point 7 says that a change that needs a restart "is written", and that warming "never makes
another statement wait behind it" and "never evicts anything on purpose". The rules of the phase in architecture.md now say what is true; the decision
itself stands, and so do the owner's later decisions M10 to M18 recorded there and in ADR 0049 and ADR 0051 (which supersedes ADR 0050).

- **Rule 1, off means nothing.** While the feature is off the control plane runs no statement for it on any instance and changes no setting and no
  preload list; it does read its own switch from the system database (at the start of a leader term and when a request of the feature asks), and a few
  things of the release change whatever the switch says, each listed in the design with a test: the empty tables of the migration, the installation
  options of a server, the start check of an instance that has a separate WAL directory, the worker-slot warning of a preload change, a best-effort step at
  the end of the table operations of the console, and the packaging of the WAL root of M14 (a directory below `/var/lib/kingres`, a fixed `tmpfiles.d`
  rule for its owner and a mount dependency of the unit, which give the service no new access). A switch stops starting and reading; it never stops
  finishing an operation that was started.
- **Rule 3, nothing restarts by itself.** A change that needs a restart is not "written" into the configuration of a running instance: it is staged, no
  instance reads it and none is reloaded, and only a restart that an administrator starts takes it up; any other start uses the values in force, and a
  staged change can be reverted.
- **Rule 5, a bounded wait.** PostgreSQL cannot read a relation into the shared buffers without a relation lock. A statement that needs an exclusive lock
  on a table that is being warmed waits, on each node, for at most one chunk (the ceiling of a chunk, one second by default, plus a write to storage that is
  in flight), and the statements queued behind it wait with it for that time; the warm-up's own lock request never queues longer than its lock timeout. On a
  standby the same wait delays replay. The automatic prewarm of PostgreSQL is not chunked.
- **Rule 7, no eviction by a call.** No call of the feature evicts a page; but reading into a full pool displaces other pages by PostgreSQL's ordinary
  replacement, which no call can prevent, and warming a page again makes it harder to evict. The budget bounds how much of the pool the warm set may take,
  not which pages are displaced; the automatic prewarm is not bounded by it.

The mechanism, the conditions of each bound and their tests are in [design/memory-warmup-phase20.md](../design/memory-warmup-phase20.md), section 3.

## Note of 2026-11-30: the stop of the automatic prewarm (M25)

On 2026-11-30 the owner decided, against the recommendation of a documented manual stop, that the console gets a button that stops the automatic
prewarm of an instance while it loads (M25). The automatic prewarm stays PostgreSQL's own worker, outside the budget and the rules of the keeper, as
point 3 and rule 7 above say; the button only ends a load that is running, and the load runs again at the next start of the instance.

A review of PostgreSQL's source the same day showed that the process that drives the load is not reachable by SQL: only an operating-system signal from
`kingresd` to that one process stops it, and a stop that ends only the per-database worker would report "stopped" while the load goes on. Two questions
went back to the owner: how the button stops that process, and whether it may run while the feature is off, which point 6 of the decision (nothing for
the feature while it is off) does not allow. Until the owner answers, the button is not built, `kingresd` sends no signal, the console shows the state of
the load with the guide's manual stop, and the action, once built, is behind the switch like every other action of the feature; point 6 is unchanged.
The design ([design/memory-warmup-phase20.md](../design/memory-warmup-phase20.md), section 14) has the mechanism and its costs.

## Note of 2026-11-30 (second round): the owner's answers on the stop and on noticing a loss

The owner answered the questions of the note above the same day, as recommended:

- **The stop of the automatic prewarm is made by a signal from `kingresd` (M30).** Only while a worker of the load exists, `kingresd` finds the
  autoprewarm leader among the children of the instance's postmaster by its process title and owner, requires exactly one candidate, pins it with a
  process handle, checks again, sends it `SIGTERM` through the handle, and then ends the per-database worker by SQL. `kingresd` and the instances run
  as the same operating-system user in every packaging, so no new privilege is needed; a signal to a wrong process would end that process, which the
  checks are there to prevent.
- **The stop works only while the feature is on (M31).** Point 6 of the decision keeps no exception: while the feature or its automatic-prewarm part is
  off, the button is not offered and the guide's manual stop is the way.
- **A loss is noticed between two exact readings by a trigger only (M32).** The block-read counters of PostgreSQL's statistics bring the next exact
  reading of the buffers forward when the disk reads of a warm table rise; the console never shows a figure estimated from them, so the consequence
  above ("the console shows the measured share") holds unchanged.

The design ([design/memory-warmup-phase20.md](../design/memory-warmup-phase20.md), sections 12 and 14) has the mechanisms and their costs.
