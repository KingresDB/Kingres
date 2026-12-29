<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0085: SERIALIZABLE across shard groups is kept by group gates and an epoch check, in an opt-in mode

- Status: Accepted (2026-12-22: the owner accepted every recommendation of section 11 of the design, revision 2, after an independent review of the design; the value of the mode is `enforce`, and `enforce` ships in 0.6.0 only if the full bound of the test plan passes on PostgreSQL 18 and 19)
- In release 0.6.0: **not included** (see "Outcome in 0.6.0")
- Date: 2026-12-20
- Source: [../design/serializable-across-groups-issue99.md](../design/serializable-across-groups-issue99.md) (the design and its proof), [../design/serializable-across-groups-issue99-tests.md](../design/serializable-across-groups-issue99-tests.md), [0064](0064-a-serializable-transaction-on-several-shard-groups-warns-or-is-refused.md), [0031](0031-what-atomic-visibility-guarantees-and-what-it-does-not.md), issue 99, issue 54. The number is the next free one on this branch; it is taken at the merge.

## Outcome in 0.6.0

The mode is not part of 0.6.0. Issue 99 is closed as not planned (owner decision of 2026-12-27): no version is named for the mode, and the issue is opened again if the work is taken up again. Decision 8 below says that the value ships only if the full bound of the test plan (T6) passes on PostgreSQL 18 and 19. It was not reached:

- As first built, almost no cross-group transaction committed under concurrency (gates taken in different orders on different nodes ended at the gate timeout), so a seed could not come near 100 000 committed cross-group transactions.
- A change of the waiting rule (not merged) raised the rate to some tens per second, but the bound still could not be run: in the mixed workload the transactions without the hint were starved, and the history of the number of transactions a seed needs did not fit in the memory of the test machine.
- The sensitivity runs were not completed (few of the mutants of T0 were run against a build of the extension).

No anomaly was seen with the mode on in the short runs. That is not evidence of correctness: the bound exists because short runs are not.

In the release the code and the objects of the mode are removed, and `allow`, `warn` and `refuse` are the code of 0.5.6. `enforce` is not a value of the setting: SQL and `ALTER SYSTEM` refuse it as PostgreSQL refuses any unknown word, and a configuration file or a stored role setting that holds it (only test builds ever knew the value) draws a warning and leaves the default, `warn`, in force (test `t/400_enforce_absent`). The checker, the model and the fault tooling stay in the repository; they are not part of packages or images.

The rest of this record, and the design, describe the mode as decided. The source files named in the notes of the build are not in the tree of 0.6.0.

## Context

PostgreSQL's SSI knows the conflicts of one node only, and its state is private to `predicate.c`, so a `SERIALIZABLE` transaction that works on two shard groups can commit a result that no serial order gives (issue 54; ADR 0064 added a warning and a refusal, not a cure). On 2026-12-20 the owner decided to design a real guarantee, to build it for release 0.6.0 as an opt-in mode of `kingres_shard.serializable_across_groups` with the default left at `warn`, and not to patch PostgreSQL's core. A cluster-wide lock is not enough by itself: the snapshot of the first group is taken before the transaction knows it will reach a second one, and a dependency cycle can hide in two cross-group transactions whose pivot has its two edges on two nodes.

## Decision

1. **A fourth value of the setting** (the name is an open question; the design proposes `enforce`): `allow`, `warn` (default) and `refuse` keep their meaning. In `enforce` a `SERIALIZABLE` transaction may work on any number of groups and is **serializable** (not strictly serializable) for the cluster, or fails with `40001` / `0A000`.
2. **Group gates.** Every cross-group transaction takes an exclusive **gate** on every group it works on (`LOCK TABLE` of a small table of the group's primary) and holds it until its branch has committed (after `COMMIT PREPARED` for a prepared one) or rolled back. Single-group transactions take nothing. The gate is taken at one choke point (`kingres_shard_begin_xact` for remote branches, one function for the local group); the mode is latched per top-level transaction at its first note.
3. **Fresh and late gates.** A branch whose gate is taken **before its first query** has its snapshot after every earlier holder committed: a branch begun by the extension on a second or later group, and any branch of a transaction that began with the hint `SET LOCAL kingres_shard.cross_group = on` (a `SET` takes no snapshot; the hint is part of the mode in 0.6.0). A branch that already has its snapshot (the first group reached; always the origin's own group without the hint) takes the gate **late**: `NOWAIT`, then a bump of a counter row (`epoch`) by a C function that finds the row through a non-MVCC scan (no SIREAD lock) and raises `40001` if its version is not visible to the transaction snapshot, i.e. if a gate holder committed after the snapshot. A busy late gate fails at once.
4. **Every gated branch writes (the bump), so every cross-group transaction commits with two-phase commit.** A transaction declared `READ ONLY` or `DEFERRABLE` cannot be cross-group (`0A000`); an undeclared read-only one is gated like a writer (two overlapping cross-group readers can otherwise see a long fork). A transaction that would need a second session to a node it already reached under another role is refused (`0A000`): the proof needs one branch, one snapshot, per node. A subtransaction that took a gate, or a gate that failed, and was rolled back dooms the top-level transaction. In this mode a reference table read counts as the local group and a reference table write takes every gate; the cut-over of a bucket move is a cross-group transaction.
5. **Everything else is the node's own SSI**: conflicts with single-group transactions, phantoms, read-only safe snapshots. The proof (design section 6) shows that every cycle outside one node contains two cross-group transactions, that the gates order those by a common instant on every node they share, and that a path between them inside one node cannot run backwards against that order without a dangerous structure that the node's SSI forbids. It rests on A1, **what PostgreSQL's SSI algorithm implements** (it aborts every detected dangerous structure whose `T_out` commits first), not on a theorem PostgreSQL states, and on eight stated assumptions (A1 to A8: no lost committed transaction, completeness of the gate points, one branch per node, no read on a standby, and others).
6. **Surface:** `40001` for a failed late check, a busy late gate, a fresh gate wait longer than `kingres_shard.xg_gate_timeout` (default 5 s, below `node_timeout`, the session kept), an idle gate holder (`xg_idle_timeout`, default 60 s) and a lost gate; the existing detector for deadlocks between live holders (`40P01`); `42501` for a role that lacks the new role `kingres_cross_group`, which the operator grants to the roles allowed to run cross-group transactions; `kingres.xg_status()` (effective mode per server and database, in-doubt gids, holders, counters) and a console row per server; a new `kingres_shard` version with the gate table, a non-updatable view for `LOCK`, the C function `xg_enter()` and `xg_ready()`; the configuration path refuses the value until every server has the objects. No REST operation changes; an optional status object is additive; `kingres-cli` and the console are updated together with any REST change.
7. **No core patch; one source for PG18 and PG19** (one `#if` in `pg_compat.h` for `table_beginscan`).
8. **Gate of the release.** The model with seventeen mutants, the randomized checker (zero cycles over the bound of the test plan on both majors, faults and a move included), the one-node check of PostgreSQL's strong SSI form **including the summarisation variant**, and the failover test (the lock of a prepared cross-group transaction on the promoted standby) must pass. If one fails, the part stops and goes back to the owner; 0.6.0 then ships without the value.

## Consequences

- Serializability across groups for transactions that all originate on servers with the mode on, under the stated assumptions. Not strict serializability: a later reader on another group may not yet see a cross-group writer's part there.
- Cross-group `SERIALIZABLE` transactions that share a group run one at a time on it, for their whole life including two-phase commit: tens to low hundreds per group per second, an estimate to be measured. Interactive ones, hot group pairs and reference table writes suffer; a transaction without the hint can fail systematically under contention on its origin group. Single-group transactions and the other isolation levels are not touched.
- A prepared transaction in doubt blocks cross-group transactions on its groups until `recovery.c` decides (the recovery interval when the decision log is reachable; without bound when it is not). This is a documented availability cost.
- `limitations.md` keeps the limit for `allow`, `warn` and `refuse` and describes the new mode, its refusals and its costs; ADR 0064 stays Accepted and gets a note that this ADR adds a value.
- The new extension version needs an update script; a mixed-version cluster cannot turn the mode on.

## Alternatives considered

- **A cluster-wide certifier** (collect read and write sets): a second SSI in the extension and a report from every single-group transaction; rejected.
- **SIREAD export from `pg_locks`**: locks only, no conflict edges, no writer side; rejected (experiment E5).
- **One cluster-wide lock for cross-group transactions**: not correct without the epoch check (trap 1) and serialises transactions that share no group; the chosen design is its correct and finer form.
- **Locking reads and predicate protection (2PL for cross-group transactions)**: no predicate locks exist in PostgreSQL; table locks block single-group writers; rejected.
- **A global snapshot or timestamp order**: needs a core patch (ADR 0030 and 0032); rejected.
- **Finer gates (bucket or table)**: possible later.
- **Read-only branches with a read-based check and no bump**: not sound (a late gater needs to see the reader's window); rejected in favour of refusing declared read-only transactions.
- **One session per node shared by all roles**: a large change of the connection cache; refused instead (`0A000`) in 0.6.0.
- **Only documentation and the guard of ADR 0064**: what exists; the owner chose to build the mode.

## Open points (owner)

The name of the value; read-only handling; savepoint policy; the default wait and idle bounds; the hint; the reference table rule; moves; who may use it; two roles on one node; the action when the trial fails late. They are listed with recommendations in the design, section 11.

## Notes of the build (made for 0.6.0, not part of it)

Built in `kingres_shard` 0.15 (`src/xgate.c`, `src/ser_guard.c`, `src/node_conn.c`, `src/fragment_scan.c`, `src/bucket_move.c`, `kingres_shard--0.14--0.15.sql`). Where the build differs from the design:

- **No index on `kingres.xg_gate`.** The design gave the table a primary key. The epoch row is updated by every cross-group transaction; an index would be maintained on each non-HOT update, and X1 of the design already finds the row by a non-MVCC scan, so the table has one row, fillfactor 50 and no index.
- **The mode is latched for the top-level transaction at the first look** (`latched_mode` in `ser_guard.c`), for `warn` and `refuse` too: a `SET LOCAL` of the setting in the middle of a transaction changes nothing for it.
- **The catalog is loaded with the catalog snapshot** (`kingres_shard_catalog_quiet`): `GetLatestSnapshot()` in a `SERIALIZABLE` transaction without a snapshot takes the transaction snapshot, which made a fresh gate stale (spike S2).
- **A statement begins every session of the statement, and gates it, before anything is sent** (`fragment_scan.c`): a late gate on a branch that already has a request in flight would read its answer.
- **The origin-side idle bound ends the session** with `FATAL` 25P03 (`idle_in_transaction_session_timeout`, lowered to `kingres_shard.xg_idle_timeout` while the transaction holds a gate) instead of `40001`: PostgreSQL has no other way to end an idle transaction from outside the statement. The remote branches have the same bound as a `SET LOCAL` and end by `25P03` too; the gate is then free.
- **`kingres_shard.xg_gate_timeout` is clamped at use** to `node_timeout` minus 0.5 s, instead of refused by a check hook (the hook failed at start-up when `node_timeout` was set lower than the default in the same file).
- **The hint with the session value:** `SET LOCAL kingres_shard.cross_group = on` is the first statement; when the session value is on (`SET kingres_shard.cross_group = on`), the gate is taken at `BEGIN`.
- **Moves:** the cut-over of a bucket move takes the gates of its two groups, lower group first, before any table lock, without queueing and within the lock budget of the attempt (`part_gate` in `bucket_move.c`), and counts itself in their epochs, so a cross-group transaction whose snapshot is older than the cut-over fails with 40001 on the group (test `t/402_xg_move`). Only when the session that runs the move has `enforce`. `internal_check_node_versions()` therefore asks for 0.15.
- **The role** `kingres_cross_group` is created `NOLOGIN` by the update; `kingres.xg_status()` is `SECURITY DEFINER` (it reads the gate table that nobody else may read) and granted to `pg_monitor`.
- **Spike results** are in the design, section 15. Tests: `t/400` to `t/404` (the tests of the module); the randomized checker, the model and the full bound T6 are the work of the other agent and decide whether the mode ships.

### After the independent review (2026-12-22)

- **The invariant (C1, M5).** A cross-group transaction has no ungated branch: `check_doom()` (called at every statement start, at every branch begin, in the pre-commit of the node sessions and in the `PRE_COMMIT` and `PRE_PREPARE` callbacks of the backend itself) dooms a transaction that is cross-group and has a branch that is not gated, and any error between the moment a transaction becomes cross-group and the moment every branch is gated dooms it. A role or an object that is missing on the origin, caught in a savepoint, can therefore no longer leave a fractured read that commits; a doomed transaction without any session to another node does not commit either (`t/408`).
- **Moves (M1).** The cut-over takes the gates whatever the mode of the session that runs the move: the mode is per database and per role, and the gates exist on every node of 0.15 (a free gate costs one lock and one bump).
- **Idle bounds (M2).** No idle timer is set on the remote sessions (it ended a branch while the origin ran a long statement). The origin lowers its own `idle_in_transaction_session_timeout` to `xg_idle_timeout` while it holds a gate and ends the session; the remote sessions go with it. A gated branch whose session is lost reaches the client as `40001` (`t/409`).
- **Configuration path (H1).** The control plane refuses `enforce` at cluster or database level until every server reports `kingres.xg_ready()` in the databases the value reaches, and names the servers and databases (`pgconfig/xg.go`). There is no role level in the path.
- **Prepared holder and failover (F3).** A prepared gate holder keeps the gate through a failover of its group's primary: the standby holds the prepared transaction's locks after promotion, and a cross-group transaction waits for it there (`t/410`); a bump behind a prepared holder cannot reach the row, so no internal error exists on that path (`t/407`).
- **Cost of the gate table (M3):** no index and one dead version per commit until pruning; documented in the operator guide.

### Round 2 (lows of the review, each with its answer)

- **L1** (the "two roles" message for the same role after a session was reopened): kept; the refusal is conservative and safe, and the hint says what to do.
- **L2:** the targets of a fan-out statement, including a reference table write, are sorted by group id (`fanout.c`), the order of every other gate path.
- **L3:** `kingres.xg_status()` reads the epoch through `kingres.internal_xg_epoch()`, a C function with the non-MVCC scan of the bump, so a monitor in a `SERIALIZABLE` transaction takes no SIREAD lock on the gate table.
- **L4, L7, L8, L10:** accepted as reviewed.
- **L5:** the `RESET lock_timeout` at the end of the fresh batch returns to the setting of the node: the origin forwards no `lock_timeout` to the sessions of a user transaction (the calls no longer set one), so nothing is lost.
- **L6:** the late check always runs, so a snapshot taken at parse time (extended protocol) before the hint cannot let a stale snapshot through; the fresh gate then only waits where it could have failed at once.
- **L11:** the statement hook returns in a parallel worker (the leader holds the gates).
- **L12:** the sessions of a control call are used only by that call, and every control call that takes part in a user transaction is refused in `SERIALIZABLE`; no unregistered session of a user statement can exist, and the invariant of `check_doom()` covers a registered one.
- **Tests:** `t/411_xg_cancel` (cancel and statement timeout during a gate wait, remote idle bound as 40001, origin idle bound as 25P03, no read to a standby).

### Round 2, second review (R2-1 to R2-6)

- **R2-1:** the configuration path fails closed: when the sharded databases cannot be listed, `enforce` is refused with "try again" and not stored unchecked (`xgTargetDatabases`, test `TestXgTargetDatabasesFailsClosed`).
- **R2-2:** a gated branch that is lost before `COMMIT` reaches the client as `40001`, both in the `PREPARE` step (`prepare_one`: a send failure or a lost session) and in a gate batch (`kingres_shard_xg_gate_failed` maps a connection error to `40001`). Both happen before the local commit, so nothing is committed; after the local commit the code only warns and never raises. Tests: `t/408` sections 7 and 8.
- **R2-3:** a branch that was gated and begins again on a new session dooms the transaction at once (`40001`); it never takes a new snapshot behind its gate. Test: `t/408` section 9 (the error is first reported by the lost session; the second check is the new path, which cannot be reached by a test without the session loss being found first, so it is a guard).
- **R2-4:** the cut-over takes the first gate by polling while it holds nothing, then tries the second gate once; when it is not free the attempt gives up and the gate of the first is released by the abort, instead of polling for the second with the first held (`part_gate_pair`). The move backs off and tries again.
- **R2-5:** the cancel cases B1 and B2 (remote and local gate waits) are in `t/408`; the crash restart in place (F1) and the restartpoint, restart, immediate stop and promotion (F2) are in `t/410`.
- **R2-6:** documented: the configuration check covers only the databases the control plane has sharding on, a value set in SQL with `ALTER DATABASE ... SET` bypasses it (`xg_modes()` shows what is set), and which errors a client retries.
