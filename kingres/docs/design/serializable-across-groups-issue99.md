<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# SERIALIZABLE across shard groups (issue 99): group gates with epoch validation

**Not in release 0.6.0** (see "Outcome in 0.6.0" in [ADR 0085](../adr/0085-serializable-across-shard-groups-is-kept-by-group-gates-and-an-epoch-check-in-an-opt-in-mode.md)): the test bound was not reached, and the value `enforce` does not exist in this release.

Status: design, revision 2 (2026-12-20, after an independent review), for release 0.6.0; **decided on 2026-12-22**: the owner accepted every recommendation of section 11 (ADR 0085 is Accepted). The owner decided on 2026-12-20 to design first and then build an **opt-in mode of the existing setting** `kingres_shard.serializable_across_groups`; the default stays `warn` (ADR 0064, cluster-only since 0.5.5). The test plan is [serializable-across-groups-issue99-tests.md](serializable-across-groups-issue99-tests.md); the decision record is the proposed [ADR 0085](../adr/0085-serializable-across-shard-groups-is-kept-by-group-gates-and-an-epoch-check-in-an-opt-in-mode.md). Section 14 lists the review findings and where each is resolved.

Kinds of statements: **[Fact]** (read in the repository, in the two PostgreSQL trees, or measured by the throwaway experiments of section 2.3), **[Recommendation]**, **[Needs verification]**. "PG18" is PostgreSQL 18.7, "PG19" is the tree of `kingres-19` (the experiments ran on 19rc2).

## 0. The answer in plain words

A `SERIALIZABLE` transaction that works on more than one shard group (a **cross-group transaction**, CG) takes one **gate** on every group it works on and keeps it until its branch on that group has ended. A gate is an exclusive heavyweight lock on a small table of the group's primary, so two cross-group transactions that share a group never overlap there.

A branch takes the gate **before its snapshot** (a *fresh* gate) when it is begun by the extension on a second or later group, or on any group when the transaction declared itself cross-group with a first-statement hint, `SET LOCAL kingres_shard.cross_group = on` (a `SET` takes no snapshot). A branch that already has its snapshot takes the gate **late and with a check** (the first group reached; and always the origin's own group when there is no hint, because the origin takes its snapshot before any hook can run): it bumps a counter row, and PostgreSQL itself fails that bump with `40001` when another gate holder committed after the branch's snapshot. A late gate that is not free at once fails at once: waiting for it can only end in the same failure.

Every gated branch writes (the bump), so every cross-group transaction commits with two-phase commit. Everything else (conflicts between a cross-group transaction and the single-group transactions around it, phantoms, read-only optimisation, summarised locks) stays with the SSI of each node. The argument (section 6) is that every dependency cycle across groups contains at least two cross-group transactions, the gates put those in one real-time order on every node they share, and a path between two of them inside one node cannot run backwards against that order without a dangerous structure that the node's own SSI already forbids.

The cost is that cross-group `SERIALIZABLE` transactions that share a group run **one at a time on that group**, including their whole two-phase commit; that a transaction that finds out late can fail and must be retried (so an application should declare it up front); and that a transaction declared `READ ONLY` or `DEFERRABLE` cannot be cross-group in this mode (`0A000`). The guarantee is **serializability, not strict serializability** (section 9). That is the price of not having a core patch (section 4 says why the cheaper ways are not correct).

## 1. The problem

[Fact] `limitations.md` and ADR 0064: PostgreSQL finds a serialization anomaly from the reads and writes that one node sees. Two `SERIALIZABLE` transactions that each read two rows on two groups and each write one of them can both commit (issue 54: wallets 1 and 5; both read `count(*) ... balance = 1000` = 2, A zeroes 1, B zeroes 5). Group 1 sees only `B -rw-> A`, group 2 only `A -rw-> B`; neither sees the cycle. Since 0.3.1 the setting only says that the work reached two groups (`warn`) or stops it (`refuse`). Issue 99 asks for the real thing: a `SERIALIZABLE` transaction that reads and writes on several groups is serializable for the **whole cluster**.

Hard constraints (owner): no PostgreSQL core patch; one extension source for PG18 and PG19; the complete row-moving scan stays as the fallback for everything; a mode that says "serializable" and lets one anomaly through is worse than today's honest guard. So the mode must be **correct**, and where it cannot be sure it must fail with `40001` (or refuse with `0A000`), never commit.

## 2. What exists

### 2.1 In KingresDB (read in this branch, based on `kingres-19-0.5`)

1. **[Fact]** The guard (`contrib/kingres_shard/src/ser_guard.c`) notes a group where the work of a user statement reaches it: `kingres_shard_ser_note_conn(kc)` is called by `remote_scan.c`, `fragment_scan.c`, `fanout.c` and `batch_sender.c`, and an `ExecutorStart` hook notes the local group when the statement opened a table of the user that is not a reference table. The first group is remembered for the transaction. `kingres_shard_ser_note_conn` returns early for `kc->new_node`, and a local `COPY` is not noted (said in the file). The mode is read from the GUC at note time.
2. **[Fact]** A remote branch is one libpq session per **(node, user)** (`KsConn`; the connection key includes `GetUserId()`, `node_conn.c`), started by `kingres_shard_begin_xact` with `BEGIN ISOLATION LEVEL <level of the origin>[ READ ONLY]; <fixed settings>; <time zone>; <dtx label>; <term claim>` in **one round trip**; subtransactions are mirrored with `SAVEPOINT s<n>`. `READ ONLY` is sent when `XactReadOnly` is set. `kingres_shard_begin_xact` is the one place where a user's remote transaction begins; other callers of `kingres_shard_get_conn` (`copy_routed.c`, `fanout.c`, `rebuild.c`, `dist_table.c`, `utility.c`, `table_lock.c`) reach it through the same path.
3. **[Fact]** Commit (`node_conn.c`, header and `precommit()`): the number of writers decides. `local_writer` is `TransactionIdIsValid(GetTopTransactionIdIfAny())`. At most one writer commits in the pre-commit callback before the local commit (which happens before the local SSI check at commit, so a local serialization failure at commit after a one-phase remote commit leaves the remote part committed: an existing sequencing); two or more writers use two-phase commit (`PREPARE TRANSACTION` on every remote writer, a `kingres.dtx_log` row written by the local transaction as the decision, `COMMIT PREPARED` after the local commit, `recovery.c` finishing in-doubt transactions).
4. **[Fact]** Distributed deadlock detection exists (`ha-phase5.md`, part C): the recovery worker on the map group primary collects wait edges from `pg_locks` of every primary (`pg_blocking_pids`, so waits on **live** holders; a wait on a prepared holder has no pid) keyed by the transaction label the extension assigns, and cancels the youngest of a cycle with 40P01. It leaves out edges between two sessions of the same label.
5. **[Fact]** No global order exists: no GTS, no commit sequence number, no timestamp oracle (ADR 0030 and 0032; [phase8-timestamp-snapshot-rejected.md](phase8-timestamp-snapshot-rejected.md)). Atomic visibility (0.4.0) does not cover `SERIALIZABLE` and is not used here.
6. **[Fact]** User reads are not routed to standbys: the senders filter `is_primary && is_active` and the local node answers nothing when it holds no group (assumption A8).

### 2.2 In PostgreSQL

1. **[Fact]** SSI state is private to `predicate.c`; the conflict flags cannot be read by an extension. `pg_locks` shows SIREAD locks (E5).
2. **[Fact]** A `SERIALIZABLE` transaction takes its snapshot at its first query statement, not at `BEGIN`, `SET` or `LOCK TABLE` (E1, E6). For the **origin's own session** the snapshot is taken in `exec_simple_query` / Parse / Bind **before** the planner and `ExecutorStart` hooks run, so a hook at the guard's point is always late for the local group.
3. **[Fact]** A heavyweight lock taken in a transaction is kept through `PREPARE TRANSACTION` and released after `COMMIT PREPARED` has made the commit visible (E4).
4. **[Fact]** A concurrent committed update of a row after the snapshot fails the second updater with `40001` (E3, X2).
5. **[Fact]** `UPDATE` in a `READ ONLY` transaction is refused with 25006, also in `DEFERRABLE` (E7). A transaction begun read-write may switch to read-only after a write (E8).
6. **[Fact]** A plain SQL `UPDATE` of the counter leaves a SIREAD lock (page of the index, or the whole relation after a seq scan) that stays while an overlapping transaction runs (E9). A C update through a non-MVCC scan leaves none (X1).
7. **[Fact]** `predicate.c` and `twophase.c` of PG18 and PG19 differ in shared-memory registration and signatures, not in the algorithm in the hunks read; the `table_beginscan` signature differs between the majors (a `pg_compat.h` item, X0). **[Needs verification]** by a full diff review in the build.

### 2.3 Throwaway experiments (PG 18.7 and PG 19rc2, private install copies, no benchmark; same result on both unless noted)

| | Question | Result |
|---|---|---|
| E1 | A holds no gate; B holds `LOCK TABLE g IN EXCLUSIVE MODE`, changes `d`, commits after 2 s. A: `BEGIN ISOLATION LEVEL SERIALIZABLE; LOCK TABLE g ...; SELECT v FROM d` | A sees the **new** value: `LOCK TABLE` takes no snapshot. Control: `pg_advisory_xact_lock` as the first statement waits after taking the snapshot and sees the **old** value. |
| E2 | `LOCK TABLE` through a non-updatable view, role with `UPDATE` on the view only | allowed; view and base table get `ExclusiveLock`; `UPDATE` of the view or table fails. `LOCK ... EXCLUSIVE` is allowed in a `READ ONLY` transaction. |
| E3 | A snapshot, B gate + bump + commit, A gate + bump | A: `40001`. B committed before A's snapshot: A passes. |
| E4 | `LOCK TABLE` then `PREPARE TRANSACTION` | the lock stays; another session times out on it; `COMMIT PREPARED` frees it. |
| E5 | `pg_locks` with prepared and running `SERIALIZABLE` transactions | `SIReadLock` rows at page/relation granularity (the prepared one without a pid); no conflict edges, no write sets. |
| E6 | `BEGIN SERIALIZABLE; SET LOCAL ...; SET LOCAL ...; LOCK TABLE g` while another transaction changes `d` and releases the gate | the first query after the lock sees the **new** value: `SET LOCAL` takes no snapshot (so the first-statement hint and the remote `SET LOCAL` batch are safe in principle; the real batch is spike S1). |
| E7 | `UPDATE g` in `SERIALIZABLE READ ONLY`, and in `READ ONLY DEFERRABLE` | both: `ERROR: cannot execute UPDATE in a read-only transaction` (25006). This is review finding C1. |
| E8 | `BEGIN` (read write); gate; bump; `SET TRANSACTION READ ONLY` | allowed; an xid is assigned. |
| E9 | SQL `UPDATE g SET epoch = epoch + 1 WHERE gate = 0`, then `pg_locks` while a long `SERIALIZABLE` reader runs | `SIReadLock` page on `g_pkey` (index scan) or on relation `g` (seq scan); it stays after the commit while the reader runs. This is the source of the noise of finding M1. |
| X0 | A C function `xg_enter(regclass)` built against both installs | builds on both with one `#if PG_VERSION_NUM >= 190000` around `table_beginscan` (an extra `flags` argument in PG19). |
| X1 | `xg_enter` (C): `SnapshotSelf` scan, `table_tuple_satisfies_snapshot` against the transaction snapshot, `simple_table_tuple_update` | **no SIREAD lock** of `g` during or after the transaction while a long reader runs. |
| X2 | A snapshot, B gate + `xg_enter` + commit, A gate + `xg_enter` | A: `ERROR: could not serialize access: a cross-group transaction committed here after the snapshot` (40001, raised by our code). |
| X3 | the bump committed before A's snapshot | A passes. |
| X4 | `xg_enter` without holding the gate | refused (`gate not held`). |
| X5 | `xg_enter` inside `PREPARE TRANSACTION`, then `COMMIT PREPARED` | the epoch is the committed value. |

## 3. The model

### 3.1 Vertices, edges, what a node sees

Committed `SERIALIZABLE` transactions are vertices. A transaction X has one **branch** X_n on every node n it reached (assumption A7: exactly one session, hence one snapshot, per node and transaction; the origin node counts when the transaction opened a table of the user there, and the rule for reference tables is 6.8). A **single-group** transaction has one branch; a **cross-group** (CG) transaction has branches on two or more nodes. A dependency edge X -> Y exists at node n when both have a branch there and one of: `wr` (Y read a version X wrote); `ww` (Y overwrote a version X wrote, or locked a row X changed); `rw` (X read a version or a predicate range, and Y wrote a version X did not see).

With `s_n(X)` the instant the snapshot of X_n is taken and `c_n(X)` the instant its commit becomes visible on n, the **time rules** of PostgreSQL's snapshot isolation are:

- (T1) `wr` and `ww`, X -> Y: `c_n(X) < s_n(Y)` (for `ww` because a concurrent first updater makes the second fail with 40001).
- (T2) `rw`, X -> Y: `s_n(X) < c_n(Y)`, and Y is not visible to X.

Node n's SSI sees the graph `G_n` of the branches on n, with every branch of a CG transaction as a **separate vertex**. **A1 (what PostgreSQL's algorithm implements, not a theorem it states):** it aborts on every detected dangerous structure `T_in -rw-> T_pivot -rw-> T_out` in which `T_out` commits first (using commit sequence numbers and, for prepared transactions, `prepareSeqNo`, with the read-only exemption when `T_out` did not commit before `T_in`'s snapshot), so no such structure is committed on n, which implies `G_n` is acyclic. It sees nothing of an edge on another node. The global graph `G` is the union of the `G_n` with the branches of one transaction identified.

### 3.2 Two facts about `G`

**F1: a cycle that is not inside one node contains at least two cross-group vertices.** An edge exists only between branches on the same node, so a single-group vertex has all its edges on its one node. Cut a cycle at its cross-group vertices: between two consecutive ones only single-group vertices lie, each on one node, so the stretch is a path inside one `G_n`. A cycle with no cross-group vertex, or with exactly one (the stretch from it back to itself), is a cycle inside one `G_n`, excluded by A1. A simple cycle meets a vertex once, so a cycle that visits two nodes has at least two distinct cross-group vertices.

**F2: the pivot that no node sees.** Let `T_in -rw-> P -rw-> T_out` with `P` cross-group, the first edge on node 1, the second on node 2, `T_in` and `T_out` single-group. No node sees the structure. **It is not an anomaly by itself**: a dangerous structure is a necessary condition for a cycle, not a cycle. A cycle needs a way back from `T_out` (node 2) to `T_in` (node 1), which passes a cross-group vertex `Q != P`. So F2 reduces to F1.

### 3.3 The two traps, with histories

**Trap 1 (the snapshot on the first group is older than the knowledge that the transaction is cross-group).** Q starts on group 1: snapshot, reads `x` (old). P (cross-group) writes `x` on group 1 and `y` on group 2 and commits on both. Q now reads `y` on group 2 and sees P's value. At group 1 the edge is `Q -rw-> P`, at group 2 `P -wr-> Q`: each node sees one edge; the cycle is a fractured read by a `SERIALIZABLE` transaction. **A cluster-wide lock taken when Q reaches group 2 does not stop it** (P is finished, the lock is free, Q's snapshot is old): confirmed. What stops it is the late gate on group 1 finding that a gate holder committed there after Q's snapshot.

**Trap 2** is F2: refuted as an independent hazard (it needs two cross-group transactions, and the gates order those; 6.3 is what makes "order" mean something for paths through single-group transactions).

## 4. Candidates compared

| | Mechanism | Verdict |
|---|---|---|
| A | **Cluster-wide certifier** over the read and write sets of cross-group (and surrounding single-group) transactions | Rejected. A second SSI in the extension (predicate ranges, phantoms, read-only safe snapshots) on a PostgreSQL state that is private; F1/F2 show it needs the sets of **single-group** transactions too, so every `SERIALIZABLE` transaction of the cluster would report. |
| B | **SIREAD export from `pg_locks` plus write sets** | Rejected. E5: locks only, coarse, no conflict edges, nothing of the writer side, not atomic across nodes. |
| C | **One cluster-wide lock for cross-group transactions** | Insufficient alone (trap 1), needless (serialises transactions that share no group); with the epoch check it is a worse version of the chosen design (a lock service with its own failover). |
| D | **Locking reads plus predicate protection** (2PL for cross-group transactions) | Rejected. No predicate or gap locks in PostgreSQL; table-level share locks block single-group writers; a 2PL/SSI mix needs its own proof. |
| E | **A timestamp or commit-order scheme** (global snapshot, CSN) | Rejected by ADR 0030/0032 and the no-core-patch decision. |
| F | **Group gates with an epoch check** (chosen) | Section 5. Correct by section 6 under assumptions A1 to A8; heavyweight locks, one counter row per group, the ordinary SSI of every node. |
| G | Finer gates (per bucket or table) | Not now: a predicate read needs the bucket set before the read. Possible later. |

## 5. The chosen mechanism

### 5.1 Objects (extension `kingres_shard`, the next version after 0.14, a new update script)

- Table `kingres.xg_gate(gate int PRIMARY KEY, epoch bigint NOT NULL)` with the single row `(0, 0)`; no grant. One per node; a node holds one group, so this is the gate of its group; it is replicated to the standbys and survives a failover.
- View `kingres.xg_gate_lock` over it that is **not auto-updatable** (E2). `UPDATE` on it is granted to the new role **`kingres_cross_group`** only (not to `PUBLIC`): the operator grants that role to the application roles allowed to run cross-group `SERIALIZABLE` transactions. A role without it that would need a gate gets `42501` with a hint that names the role (the setting is an operator decision and so is this).
- C function `kingres.xg_enter()` (`SECURITY DEFINER`-free: it is C and does its own work), executable by `kingres_cross_group`: it refuses unless the caller holds the gate lock (`CheckRelationOidLockedByMe`, X4); it finds the counter row with a **non-MVCC** (`SnapshotSelf`) scan, so no SIREAD lock is taken (X1, finding M1); if the version found is not visible to the transaction snapshot it raises `40001` (the late check, X2); otherwise it updates `epoch + 1` (`simple_table_tuple_update`). The same C code is called directly by the local late gate.
- Shared-memory counters and a view `kingres.xg_status()` (section 9); `kingres.xg_ready()` (the objects exist).
- `kingres_shard.cross_group` (the hint, section 5.2) and `kingres_shard.xg_gate_timeout`, `kingres_shard.xg_idle_timeout` (section 5.6).

### 5.2 The gate: one choke point, one latched mode

**Where.** The gate is taken in `kingres_shard_begin_xact` (the only place a user's remote transaction begins) and in one new function for the local group; the callers of 2.1 item 1 only tell the guard which group was reached. This closes the list of bypasses in finding H3: whichever path calls `kingres_shard_get_conn` and sends a user statement goes through `begin_xact`, so none can send without a gate. What is **not** a user statement is told apart as today (`control_depth`, `kingres_shard_control_active()`, background sessions that are not inside a user `SERIALIZABLE` transaction).

**Latch.** The mode is latched **per top-level transaction at the first note** (and cleared at its end). `SET LOCAL kingres_shard.serializable_across_groups` by a superuser, or a reload, later in the transaction changes nothing for it: a transaction that holds gates keeps taking gates. A transaction latched as `warn` or `allow` stays so for its whole life.

**Which groups.** The guard keeps the set of groups the transaction has reached. `kc->new_node` sessions (a node being added) are no longer exempt in `enforce`: a node whose group is unknown makes the statement fail with `0A000`. A **local** `COPY` and other utility statements that name a user relation are noted by a `ProcessUtility` hook (a whitelist of statements that do not: transaction control, `SET`, `SHOW`, `FETCH`, `CLOSE`, `PREPARE`/`EXECUTE`/`DEALLOCATE`, `DECLARE`, `LISTEN`, `NOTIFY`, `SAVEPOINT`, `DISCARD`); the build audits every other utility statement. The audit of every `kingres_shard_get_conn` user (`copy_routed.c`, `fanout.c` sites at 957/1142/1377, `rebuild.c`, `dist_table.c`, `utility.c`, `table_lock.c`) classifies each as user statement or control; test T1.12 counts begin_xact calls without a gate, not the callers' notes.

### 5.3 The hint, fresh gates and late gates

**The hint (in 0.6.0).** `SET LOCAL kingres_shard.cross_group = on` (also usable as `SET`), issued as the first statement of the transaction, declares it cross-group. A `ProcessUtility` hook handles the `SET`: it takes the **local** gate (`LockRelationOid(gate, ExclusiveLock)` with the wait bound of 5.6), then takes the transaction snapshot (`GetTransactionSnapshot()`, the one the next statement would have taken, now after the gate) and bumps. Later, every remote branch is begun with its gate in the `BEGIN` round trip (fresh), the first group included. A transaction that declares itself and then does single-group work pays the gate for nothing, and it gates the local group even if no local table is used. If the `SET` comes after a query (the snapshot exists), the local gate is late, as without the hint.

**Fresh remote gate** (the branch is begun by `kingres_shard_begin_xact` because it is the second or later group, or the hint is on). The batch is the existing one with the gate added **after** the fixed `SET LOCAL`s and **before** the first query:

```
BEGIN ISOLATION LEVEL SERIALIZABLE; <fixed settings>; <time zone>; <dtx label>; <term claim>;
SET LOCAL lock_timeout = '<xg_gate_timeout>'; SET LOCAL idle_in_transaction_session_timeout = '<xg_idle_timeout>';
LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE;     -- waits; no snapshot yet (E1, E6)
SELECT kingres.xg_enter();                              -- the first query: the snapshot is taken now; bump
```

The branch is begun **read-write** (a cross-group transaction cannot be declared `READ ONLY`, see 5.4); the extension sends no write to it except the bump. The remote **term claim** and the other `SET LOCAL`s are the existing ones; whether the term check takes a snapshot (it must not: it would break E1) is the first thing spike S1 checks, **against the real batch** (finding M5).

**Late gate** (the first group reached, and the local group without the hint). At the moment the transaction reaches its second group, before anything is sent to it, every existing branch is late-gated, in ascending group id:

```
LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE NOWAIT;
SELECT kingres.xg_enter();                              -- fails with 40001 if a gate holder committed after the snapshot
```

`NOWAIT` is the point of finding H1: when the gate is held, its holder committed (or will) after this branch's snapshot, so the bump would fail after the wait anyway (unless the holder rolls back, which a retry handles equally well). So a busy late gate fails **at once** with `40001` ("the cross-group gate of group G is busy"), and no wait is spent. For the local group the same is done in C (`ConditionalLockRelationOid` and the C bump).

**Gate order.** A statement that reaches several new groups at once (fan-out, scan) takes their gates **one after the other in ascending group id**, never in parallel, before sending anything to them. Across statements the order is the order of arrival; opposite orders between two transactions (A to B and B to A) are the normal case in a payment workload, so a deadlock between two **fresh** waits is expected; the detector (live holders only) or `xg_gate_timeout` ends it. A prepared holder has no pid and waits for nothing, so it can only delay, not close a cycle.

**Order of the bump in the hinted case.** The hint makes the **first** gate on every group fresh, which is what removes the systematic late failure (cost, 7).

### 5.4 Read-only and deferrable transactions (finding C1)

In `enforce` a cross-group transaction **cannot be declared `READ ONLY` or `DEFERRABLE`**: when its second group is reached (or at the hint) while `XactReadOnly` is set, the statement fails with `0A000` ("a READ ONLY or DEFERRABLE SERIALIZABLE transaction cannot work on more than one shard group in enforce mode; use READ WRITE, or REPEATABLE READ for reports"). Reason: a gated branch must bump the counter, which a read-only branch cannot (E7), and the local branch of a read-only user transaction would need a C-level write inside a transaction that SSI treats as read-only (it takes the read-only optimisations, which assume no writes), and `DEFERRABLE` waits for a safe snapshot and then runs outside SSI. The refusal is checked **at each gate**, so a `SET TRANSACTION READ ONLY` after the gate (allowed, E8) does not matter: the bump is done and the SSI flag was fixed at the snapshot. A read-write transaction that only reads is a **cross-group writer** for this purpose: every remote gated branch begins `READ WRITE` and the bump makes every branch a writer for the node's SSI (more aborts than a declared read-only branch would have, never fewer; the exemption of A1 then does not apply to them, and Lemma 4 is unchanged because it covers the exemption as a case, 6.3).

### 5.5 Commit and release

- **The bump counts as a write.** Every gated branch has an xid, so a cross-group transaction always has two or more writers and **always commits with two-phase commit**: `PREPARE TRANSACTION` on the remote branches (the commit-time SSI check of a branch happens at its `PREPARE`), the decision row, `COMMIT PREPARED` (finding H4). There is no one-phase path and no early release of a read-only branch: the "partial commit after a local SSI failure" sequencing of 2.1 item 3 cannot occur for a cross-group transaction (the local commit is the decision and comes after every `PREPARE`). The price is the fsyncs of two-phase commit on every cross-group transaction, also one that only read.
- A prepared branch keeps its gate until `COMMIT PREPARED` or `ROLLBACK PREPARED` (E4). Rolling back (a failure before the decision) rolls every branch back and **undoes the bump**, so an aborted transaction leaves no epoch change (the earlier "early committed bump" case no longer exists).

### 5.6 Timeouts, errors, one session per node

- **Wait bound.** `kingres_shard.xg_gate_timeout` (default 5000 ms) is set on the remote branch as `lock_timeout` and on the local wait. A wait that ends by it is raised by our code as **`40001`** (the extension catches `55P03` from the gate statement of a branch, and the local wait is a bounded `LockAcquire` loop), the transaction rolls back, and the session is **not** discarded (it is not a `node_timeout` failure: `xg_gate_timeout` must be smaller than `node_timeout`, checked when the setting is changed).
- **Idle bound.** `kingres_shard.xg_idle_timeout` (default 60000 ms, 0 = none) is the `idle_in_transaction_session_timeout` of a gated remote branch and a local check: an interactive transaction that sits idle holds the gates of every group it reached, so it is ended after this bound with `40001` ("the cross-group transaction was idle too long"). **[Needs the owner]** (question 9).
- **One session per node (A7, finding H2).** The connection key includes the user, so `SET ROLE`, a `SECURITY DEFINER` function or a role switch can open a **second session** (a second PostgreSQL transaction with its own snapshot) to a node that already holds a branch. In `enforce`, when a branch to node n already exists for the transaction under another user, the statement fails with `0A000` ("a cross-group SERIALIZABLE transaction cannot use two roles on one node"). **What this refuses:** inside one cross-group transaction, any switch of the session user (`SET ROLE`, `SET SESSION AUTHORIZATION`, a `SECURITY DEFINER` function that calls distributed tables) that makes the extension reach a node it already reached under the other role. A transaction that switches role before touching any node, or after only touching the local group, is fine. Without this refusal the second session would block on the first session's gate (a deadlock that the detector excludes by label) and the branch identity of the proof would be lost.
- **Subtransactions.** A lock taken in a subtransaction that rolls back is released, while its reads stay in SSI. The gate records the level where it was taken; if that level is rolled back, the top-level transaction is **doomed** (`40001` at the next statement). A **failed** gate (a late check that failed, a timeout) sets the doomed flag at the moment of failure, so an application that catches the error in a savepoint and goes on gets `40001` again at its next statement (finding L3). Fresh gates are taken at nest level 1 (in the `BEGIN` batch, before the mirrored savepoints).

## 6. Why it is correct (proof sketch)

### 6.1 Assumptions

- **A1** as in 3.1. **[Needs verification]** against `predicate.c` of PG18 and PG19 and by test T2. In this tree (PG19) a reading found the checks use `prepareSeqNo` for a prepared and `commitSeqNo` for a committed transaction, that every difference between the sequence order and the visibility order falls on the side of aborting more, and that the read-only exemption equals "T_out committed before T_in's snapshot" (`lastCommitBeforeSnapshot`); the **summarised** paths (`OldCommittedSxact`, `SXACT_FLAG_SUMMARY_CONFLICT_*`, the SLRU) were not traced to the end, so T2 has a variant that forces summarisation (a hard gate).
- **A2** the time rules T1 and T2.
- **A3** the gate is exclusive per node and held from the moment the branch has the lock until the branch has committed or aborted (also prepared, E4); a fresh branch takes its snapshot after the gate (E1); a late branch passes the check of 5.3 (X2).
- **A4** no committed transaction is lost (synchronous replication where it matters); a loss is an incident of the kind `kingres.dtx_incident` already records.
- **A5** completeness: every way a `SERIALIZABLE` user transaction reaches a node's data passes `kingres_shard_begin_xact` (remote) or the local note (executor, `ProcessUtility`), and the mode is latched per transaction (5.2).
- **A6** the transaction's origin runs with the mode `enforce` at its first note.
- **A7** one branch (one session, one snapshot) per node per transaction; enforced by refusal (5.6).
- **A8** no user read reaches a standby; tested.

### 6.2 Windows and the common instant

For a cross-group transaction X on node n, `W_n(X) = [s_n(X), r_n(X)]`: from the snapshot to the release of the gate (after the commit is visible, `r_n(X) >= c_n(X)`).

**Lemma 1 (windows on one node do not overlap, and the earlier one is visible to the later).** For committed cross-group X, Y with a common node n, either `c_n(X) < s_n(Y)` or `c_n(Y) < s_n(X)`.
*Proof.* The gate is exclusive (A3); say X held it first, so `r_n(X)` is before Y got the lock. If Y's branch is fresh, its snapshot is taken after the lock (E1), so `s_n(Y) > r_n(X) >= c_n(X)`. If Y's branch is late, its bump succeeded (X2): the version of the counter row that Y's snapshot sees was the latest committed one, and a snapshot that sees a gate holder's commit sees every earlier holder's commit (a later holder takes the gate after the earlier one's release). So `c_n(X) < s_n(Y)` ∎.

**Lemma 2 (a common instant).** For a committed cross-group X there is an instant `t_X` strictly inside `(max_n s_n(X), min_n c_n(X))`: every statement is sent before the commit begins, and every branch commits after the decision (two-phase commit always), so every snapshot precedes every commit. `t_X` lies in every window of X.

**Lemma 3 (one order for all nodes).** If `c_n(X) < s_n(Y)` on a common node, then `t_X < t_Y`. So the orders the gates give on different nodes agree.

### 6.3 No backward path inside one node

**Lemma 4.** If `c_n(X) < s_n(Y)` on a common node n of two cross-group transactions, there is no path `Y -> ... -> X` in `G_n`.
*Proof.* Suppose a path `Y = X_0 -> ... -> X_m = X`, `m >= 1`, with `c_k`, `s_k` the node-n instants of `X_k`, and `c_m < s_0`. By T1 an edge that is not `rw` has `c_k < s_{k+1} <= c_{k+1}`; by T2 an `rw` edge has `s_k < c_{k+1}`. Let `j` be the index of the smallest `c_k`; `j != 0` because `c_m < s_0 <= c_0`.
1. The edge `X_{j-1} -> X_j` is `rw` (otherwise `c_{j-1} < c_j`), so `s_{j-1} < c_j`.
2. `j - 1 != 0` (otherwise `s_0 < c_j <= c_m < s_0`), so `j >= 2`.
3. The edge `X_{j-2} -> X_{j-1}` is `rw` (otherwise `c_{j-2} < s_{j-1} < c_j`).
4. So `X_{j-2} -rw-> X_{j-1} -rw-> X_j` with `c_j` smaller than both other commits: a dangerous structure whose `T_out` commits first. The read-only exemption does not apply: if `j - 2 = 0`, `c_j <= c_m < s_0`; otherwise the edge into `X_{j-2}` is `rw` (so `X_{j-2}` writes) or not (then `c_j < c_{j-3} < s_{j-2}`). (Cross-group branches are never declared read-only here, 5.4; the case analysis is for the single-group transactions on the path.)
5. A1 forbids it among the committed branches of node n ∎.

Phantoms and predicate reads need nothing extra: a predicate read is an `rw` edge to any later insert into its range, found by the node's SSI as on a single node; Lemma 4 never looks inside an edge.

### 6.4 No cycle

**Theorem.** Under A1 to A8 every committed history of the `SERIALIZABLE` transactions that the mode covers is serializable (`G` is acyclic).
*Proof.* Suppose a cycle. By F1 it is inside one `G_n` (excluded by A1) or has at least two cross-group vertices; cut it at them. Each stretch from a cross-group `X` to the next `Y` is a path in one `G_n` and `X`, `Y` share n. By Lemma 1, `c_n(X) < s_n(Y)` or `c_n(Y) < s_n(X)`; the second contradicts Lemma 4, so the first holds and by Lemma 3 `t_X < t_Y`. Around the cycle the instants strictly increase and return to the start ∎.

### 6.5 The special cases

- **Read-only cross-group transactions.** The *declared* ones are refused (5.4). The undeclared ones (read-write, only reading) are gated and bump like writers, which is needed: two overlapping cross-group readers can otherwise see two independent single-group writes in opposite orders (`RO1 -rw-> W1 -wr-> RO2 -rw-> W2 -wr-> RO1`, the long fork), and a late gater needs to see a reader's window to be checked against it. A read-only transaction on one group is single-group and not gated. The long-fork argument is the theorem itself: both readers are cross-group vertices with gated, ordered windows.
- **First statement and the origin.** A transaction that carries the hint is gated fresh on every group including the origin's. Without the hint the origin's own group is **late** (2.2 item 2); a transaction whose first statement is cross-group but has no hint is still late on the origin group and on the first remote group it reached before the second one (fail fast if busy). The earlier statement that such a transaction cannot fail was wrong.
- **Prepared transactions and in-doubt resolution.** A prepared branch keeps its gate; `recovery.c` decides, then the release follows the visible commit. No window is cut short.
- **Failover and node loss.** The counter and the gate are ordinary replicated data; the locks of a prepared transaction are restored at promotion. This is a **hard gate** of the release (fault test F3: a prepared cross-group transaction's gate holds on the promoted standby). A branch on a lost primary is a lost connection; the transaction aborts.
- **Retries.** An aborted attempt has no edges and no bump.
- **Mixed isolation levels.** `REPEATABLE READ` and `READ COMMITTED` are not covered (SSI tracks `SERIALIZABLE` only).

### 6.6 Single-group transactions are never gated

They pay nothing: no lock, no counter, no round trip. Lemma 4 is what lets them stay out.

### 6.7 Weakest points

1. **A1 in the strong form, with prepared and summarised transactions.** The proof needs "no committed dangerous structure with `T_out` first" in the order of commit **visibility**; PostgreSQL decides with sequence numbers and `prepareSeqNo`. A reading found every difference on the conservative side, but the summarisation paths are not proven; T2 (one node, with `max_pred_locks_*` set small to force summarisation) is a hard gate.
2. **Completeness (A5, A7)**: an unguarded second group or a second session is an unguarded anomaly. The choke point (5.2), the refusal of a second role (5.6), the local `COPY`/utility notes and test T1.12 reduce it; a new route in a later release is a bug of this mode.
3. **The counter row** is updated by every gate holder and by no one else; only C code can (`kingres_cross_group` can call `xg_enter()` only while holding the gate).
4. **Row-moving operations.** The cut-over of a bucket move (and a rebalance step, a table operation that moves rows) must be a cross-group transaction of this mode. Not built; **a blocker** of the release (question 7).
5. **The retry and the gate-holder hazards** are cost, not correctness (section 7, 8).

### 6.8 Reference tables

ADR 0064 does not count reference tables. For correctness a read of a reference table counts as the local group of the node that serves it, and a **write** to a reference table (it goes to every node) takes every gate, in ascending group order. `warn` and `refuse` keep ADR 0064's rule. **Cost (finding M6):** one `SERIALIZABLE` transaction that inserts into a reference table (a lookup-table edit) serialises with every cross-group transaction on every group for its whole duration, and itself needs a gate on every group; the guide says so, and the recommendation is to edit reference tables at another isolation level or in a quiet period.

## 7. What it costs

[Recommendation; no benchmark was run (Phase 17 rule). Bounds from the mechanism, not measurements.]

- **Single-group `SERIALIZABLE` transactions:** nothing.
- **A cross-group transaction that carries the hint:** a gate wait plus, per group, one `LOCK`, one counter update (about one WAL record) in the existing `BEGIN` round trip, and **two-phase commit for every cross-group transaction** (`PREPARE`, the decision row, `COMMIT PREPARED`, with the synchronous standby waits of each): several fsyncs where a one-phase commit of a read-only branch had none.
- **A cross-group transaction without the hint:** the origin's own group and the first group reached are late: one extra round trip for the remote late gate, a `40001` if a cross-group transaction committed there since the snapshot or the gate is busy (**no wait**: it fails at once). When the origin is also a shard group primary (the normal topology) this applies to every cross-group transaction without the hint, in proportion to the cross-group commit rate on the origin's group and to the time between its first snapshot and its second group. **So the hint is part of the mode**: an application that runs cross-group transactions in `enforce` should begin them with `SET LOCAL kingres_shard.cross_group = on`; without it the late failure rate is systematic under contention.
- **Throughput bound:** two cross-group transactions that share a group run one after the other there, for the whole time from the gate to the end of the commit, including `PREPARE`, `COMMIT PREPARED` and synchronous standby waits. Per group that is 1 / (mean hold time): **tens to low hundreds** of cross-group transactions per second per group on real hardware, not thousands. Pairs of groups that share no group run in parallel. **[Needs verification]** by a measured run after the owner allows benchmarks.
- **Workloads that suffer:** one hot group pair, interactive cross-group transactions (they hold gates during think time; `xg_idle_timeout` ends them), long cross-group reports at `SERIALIZABLE` (declared read-only is refused; run reports at `REPEATABLE READ`), ORMs that reach the second group inside a savepoint that may fail, fan-out writes (every gate in turn), reference table writes (every gate).
- **Expected deadlocks:** transfers in opposite directions between two groups take their gates in opposite orders; with the hint the first gate is taken at the hint (the local group) and the second at arrival, so `A->B` and `B->A` collide on the local group first and queue instead of deadlocking when the origin differs; when both orders arise on different origins a deadlock ends by the detector or `xg_gate_timeout`. The rate is workload-dependent; recorded in the retry statistics (T6).
- **A failed attempt's cost:** a late-check failure is cheap (no wait, no write); a gate timeout costs `xg_gate_timeout`.

## 8. Failure handling

| Event | Behaviour |
|---|---|
| Fresh gate wait longer than `xg_gate_timeout` | `40001` ("waited N ms for the cross-group gate of group G"), the transaction rolls back, the session is kept. |
| Late gate busy | `40001` at once. |
| Late check fails | `40001`; retry (begin with the hint). |
| Deadlock between gate holders | detector (live holders) cancels the youngest with `40P01`; `xg_gate_timeout` is the net. **[Needs verification]** (S4) that the detector follows `LOCK TABLE` waits. |
| **Origin crashes after `PREPARE`** (in doubt) | the gates stay with the prepared branches until `recovery.c` decides. **Bound:** the recovery interval (`kingres_shard.recovery_interval`, 30 s by default) when the decision log (`kingres.dtx_log` on the origin's group, and the map group) is reachable; **unbounded** when the decision cannot be made (origin gone and its log unreachable) until an operator resolves the prepared transaction. Every cross-group transaction that needs that group then ends with `40001` after `xg_gate_timeout` (a retry storm is possible; the application backs off). `kingres.xg_status()` names each in-doubt gid per group and its age, and an alert is raised when one is older than twice the interval (**[Recommendation]**). This is a documented availability cost of the mode. |
| Origin crashes before `PREPARE` | remote sessions end, their transactions abort, gates are released. |
| Group failover | in-flight branches on the old primary abort; the new primary has the counter and the prepared transactions' locks (**hard gate F3**). |
| Mixed versions | a node without the update script: `kingres.xg_ready()` false; a transaction that needs its gate fails with `0A000`; the configuration path refuses `enforce` until every server reports `xg_ready()`. |
| Mixed settings during a rollout, or a per-database value | a transaction that originates on a server that is not in `enforce` is not gated (A6). `kingres.xg_status()` shows the **effective value per server and per database** (`pg_db_role_setting` included), so a hidden mixed mode is visible (finding L4); the guarantee starts when every server shows `enforce`. |
| Mode lowered while gated transactions run | latched per transaction (5.2): running ones keep gating; new ones do not. |
| A role without `kingres_cross_group` | `42501` at the gate with the role named. |
| Control calls, DDL propagation | not gated; bucket-move cut-over: see 6.7 item 4. |

## 9. The user surface

- **Setting:** `kingres_shard.serializable_across_groups` gains a fourth value, **`enforce`** (proposed name, question 1); `allow`, `warn` (default), `refuse` unchanged; still `PGC_SUSET` and cluster-only. New settings `kingres_shard.xg_gate_timeout` (ms, default 5000, smaller than `node_timeout`), `kingres_shard.xg_idle_timeout` (ms, default 60000), both `PGC_SUSET`, cluster-only. New session variable `kingres_shard.cross_group` (`PGC_USERSET`, only meaningful in `enforce`).
- **In `enforce`:** no warning; a cross-group transaction may reach any number of groups.
- **Errors:** `40001` (retryable): "could not serialize access: a cross-group transaction committed on group G after this transaction took its snapshot there" (hint: begin the transaction with `SET LOCAL kingres_shard.cross_group = on`); "the cross-group gate of group G is busy"; "waited N ms for the cross-group gate of group G"; "a cross-group gate was lost with a rolled back savepoint"; "the cross-group transaction was idle too long". `0A000`: a `READ ONLY` or `DEFERRABLE` cross-group transaction; two roles on one node; a node being added; a node without gate objects. `42501`: the role lacks `kingres_cross_group`.
- **What is and is not promised (guide text, plain).** The mode gives **serializability, not strict serializability**: a reader on group 1 may start after a cross-group writer's commit began and still not see its part on group 2 yet (it is ordered before the writer in the serial order). Only `SERIALIZABLE` transactions that all originate on servers with the mode on are covered; `REPEATABLE READ` and `READ COMMITTED` are not; committed transactions are assumed not to be lost (A4); user reads are never served by a standby (A8). Cross-group transactions that share a group run one at a time there.
- **Observability:** `kingres.xg_status()` (per node: effective mode per database, epoch, the gate holder's label and age, in-doubt gids with age, waiters, counters of gates taken, late gates, check failures, busy failures, timeouts, doomed, refusals by cause, longest wait); a row per server on the console's database page; the same counters in the metrics the control plane already collects (**[Needs verification]** which exporter carries `kingres_shard` counters).
- **REST, console, kingres-cli:** the value list is read from PostgreSQL, so the Configuration page, `POST /config/changes` and `kingres-cli config apply --set cluster:kingres_shard.serializable_across_groups=enforce` accept the value without a new operation (**[Needs verification]** the enum list of the setting editor). Granting `kingres_cross_group` to a role is SQL (`GRANT`), documented in the operator guide. Additive REST only if the status is exposed (an optional `crossGroupGate` object); then the contract revision is taken at the merge and the console and kingres-cli (command, tests, docs) change with it. Documentation: `limitations.md` (the item is rewritten, not removed), the operator guide section 9 with a short section "design cross-group transactions to begin with the hint", the extension README, the CHANGELOG, ADR 0064 gets a note.

## 10. PG18 and PG19 compatibility points

- `LOCK TABLE` before the snapshot, the lock kept through `PREPARE`, the `40001`, `SET LOCAL` without a snapshot, the read-only refusals: the same on 18.7 and 19rc2 (E1 to E8).
- C pieces: `LockRelationOid`, `ConditionalLockRelationOid`, `CheckRelationOidLockedByMe`, `table_tuple_satisfies_snapshot`, `simple_table_tuple_update`, the xact and subxact callbacks, the `ProcessUtility` and `ExecutorStart` hooks. **`table_beginscan` has an extra `flags` argument in PG19** (X0): one `#if` in `pg_compat.h`. `FullTransactionId` in the two-phase calls does not touch these pieces.
- `predicate.c` and `twophase.c` differ between the trees; the algorithm is what A1 is about; a full read of the diffs is a build step.
- One source, no `#if` outside `pg_compat.h`; the release bound runs on both.

## 11. Open questions for the owner

Short multiple choice, with a recommendation (changed by the review: 2, 5, 9, 10 are new or changed).

1. **Name of the new value.** (a) `enforce` (recommended); (b) `serialize`; (c) `global`.
2. **Read-only cross-group transactions.** (a) Declared `READ ONLY`/`DEFERRABLE` ones are refused with `0A000`; undeclared read-only ones are gated like writers (recommended; the only correct, cheap-to-build option); (b) refuse every cross-group transaction that has not carried the hint; (c) exempt them and document the long fork (not "serializable across groups").
3. **Savepoints.** (a) Doom the transaction when the savepoint that took a gate (or a failed gate) is rolled back (recommended); (b) refuse to reach a second group inside any savepoint.
4. **Gate wait default.** (a) 5 s (recommended); (b) 30 s; (c) none.
5. **The first-statement hint.** (a) In 0.6.0, part of the mode (recommended; without it the origin group is always late and fails systematically under contention); (b) not in 0.6.0 (then the mode is usable only for low cross-group rates). Sub-question: the hint is `SET LOCAL kingres_shard.cross_group = on` (recommended) or a function call `SELECT kingres.begin_cross_group()` (takes a snapshot, so it cannot be fresh: not recommended).
6. **Reference tables.** (a) A read counts as the local group, a write takes every gate (recommended, 6.8, expensive); (b) keep ADR 0064's rule and exclude reference tables from the guarantee (weaker).
7. **Moves.** (a) The cut-over of a bucket move is a cross-group transaction of the mode (recommended, a blocker for soundness); (b) leave moves out and document that `SERIALIZABLE` is not guaranteed during a move.
8. **If the trial finds an anomaly late.** (a) `enforce` ships only when the full bound passes, otherwise 0.6.0 ships without it (recommended); (b) ship it hidden as experimental.
9. **Idle bound for gate holders.** (a) 60 s default, ends an idle cross-group transaction (recommended); (b) 0 (none; an idle transaction blocks the group indefinitely); (c) 10 s.
10. **Who may use it.** (a) the role `kingres_cross_group` must be granted (recommended; the operator chooses); (b) every role may (the gate lock is then open to `PUBLIC` and any role can hold it idle).
11. **Two roles on one node.** (a) Refuse (`0A000`, recommended, 5.6); (b) support it by sharing one session per node (a large change to the connection cache; not in 0.6.0).

## 12. Effort for 0.6.0 (one agent, working days; estimate)

| Step | Days |
|---|---|
| Spike: the real `begin_xact` batch with the gate (S1, finding M5), the local gate and bump from `ProcessUtility`/hook in C (S2), subtransaction doom (S3), the detector over `LOCK TABLE` (S4), the one-session refusal (S5), the reading of `predicate.c` for A1 on both majors incl. summarisation | 6 |
| SQL objects, role, update script, `xg_ready`, the apply-path check | 2 |
| Gate module: choke point in `begin_xact`, latch, group set, hint, fresh and late gates, ascending order, timeouts and error mapping, counters, `xg_status` | 8 |
| Always-two-phase commit path for cross-group transactions; local and remote release; doom | 3 |
| `ProcessUtility` notes (local `COPY` and others), audit of every `get_conn` user, `new_node` | 3 |
| Reference tables, fan-out writes, bucket-move cut-over | 3 |
| Model checker (exhaustive small model with the mutants) | 3 |
| Elle-style checker and its workloads | 5 |
| TAP tests, fault runs including F3, both majors | 5 |
| Console, kingres-cli, REST (if exposed), docs, ADR status, CHANGELOG | 3 |
| Review fixes | 4 |
| **Total** | **about 45** |

About 4 weeks of calendar time with two agents (one on the module, one on the model and the checker). The checker and the model are the gate (question 8).

## 13. What does not change

The complete scan stays the fallback; `warn` stays the default; no core patch; the guard of ADR 0064 is the hook the mode uses; atomic visibility is independent; `refuse` stays for operators who want no cross-group `SERIALIZABLE` work at all.

## 14. The review and where each finding is resolved

| Finding | Resolution |
|---|---|
| C1 read-only branches cannot bump | 5.4: declared `READ ONLY`/`DEFERRABLE` cross-group transactions are refused (`0A000`); undeclared ones begin remote branches read-write; long fork re-checked in 6.5; E7, E8. |
| H1 the origin is never fresh; waiting for a late gate is useless | 2.2 item 2, 5.3: the hint is in the mode, the late gate is `NOWAIT`; 6.5 corrected; costs in 7. E6. |
| H2 more than one session per node | A7, 5.6: refused with `0A000`; says what it refuses. |
| H3 completeness | 5.2: one choke point, a per-transaction latch, `ProcessUtility` notes, `new_node`, the audit; T1.12 counts begin_xact. |
| H4 the bump is a write | 5.5: the rule is removed; always two-phase commit; early-commit case gone. |
| H5 in-doubt gates | 8: the bound, the status view, an alert; F3 a hard gate (6.5, tests). |
| M1 SIREAD noise of the counter | 5.1: the C update through a non-MVCC scan takes no SIREAD lock (X1); E9 shows the SQL path does. |
| M2 permissions | 5.1: the role `kingres_cross_group`, `xg_enter` only while holding the gate, the idle bound. |
| M3 gate order, prepared holders | 5.3: ascending order for several groups; opposite orders are an expected cost; a prepared holder cannot close a cycle. |
| M4 timeout mapping | 5.6: `40001`, session kept, `xg_gate_timeout` below `node_timeout`. |
| M5 the real BEGIN batch | 5.3 and spike S1 (E6 shows `SET LOCAL` is safe in principle; the term check is the open point). |
| M6 reference table writes | 6.8: the cost is stated; question 6. |
| L1 serializability, not strict | 0 and 9. |
| L2 no read to a standby | A8, 2.1 item 6, test. |
| L3 a failed late check caught in a savepoint | 5.6: the doomed flag is set at the failure. |
| L4 a hidden mixed mode | 8 and `xg_status()` per database. |
| A1 wording; T2 summarisation | 3.1, 6.1, 6.7; T2 variant is a hard gate. |

**Still open, and why:** the real `begin_xact` batch (S1), the detector over `LOCK TABLE` (S4), F3 and T2 are verification items that need the extension code or a cluster; the bucket-move cut-over (6.7 item 4) is design-only; the owner's questions 1 to 11 are not decided.

## 15. Spike results (the build of 0.6.0, PostgreSQL 18.7 and 19.0)

- **S1, a fresh gate on the real `BEGIN` batch of a remote branch: works.** The gate (`LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; SELECT kingres.xg_enter()`) appended to the batch of the branch takes the snapshot after the lock; a transaction that waited at the gate sees what the holder committed (`t/400`).
- **S2, the hint on the local group: works after one finding.** Loading the catalog with `GetLatestSnapshot()` took the `SERIALIZABLE` snapshot before the gate; the catalog is now loaded with the catalog snapshot while a transaction is being gated. The late check also needs the active snapshot, not `GetTransactionSnapshot()`, for a statement in `READ COMMITTED` (a move).
- **S3, subtransactions: works as designed.** A savepoint rolled back at or below the level that reached a gate dooms the transaction: `40001` to every later statement, only `ROLLBACK` allowed (`t/401`).
- **S4, opposite gate orders across nodes: the bound ends it.** Two transactions that take the gates of two groups in opposite orders wait for each other on two nodes; no node sees the cycle. `kingres_shard.xg_gate_timeout` ends the wait with `40001` for at least one of them, no gate stays held, and the next cross-group transaction runs (`t/403`, two rounds). The deadlock detector over `LOCK TABLE` was not needed.
- **S5, two roles to one node: refused with `0A000`** as designed (`t/401`).

A statement that reaches every group (a reference table write, a scan, a fan-out write) takes the gates in ascending group order (`t/404`; the local gate, by the hint, first). `ungated_begins` stays 0 for the statements tested.
