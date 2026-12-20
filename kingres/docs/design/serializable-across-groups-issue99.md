<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# SERIALIZABLE across shard groups (issue 99): group gates with epoch validation

Status: design, 2026-12-20, for release 0.6.0. Nothing here is built. The owner decided on 2026-12-20 to design first and then build an **opt-in mode of the existing setting** `kingres_shard.serializable_across_groups`; the default stays `warn` (ADR 0064, cluster-only since 0.5.5). The test plan is [serializable-across-groups-issue99-tests.md](serializable-across-groups-issue99-tests.md); the decision record is the proposed [ADR 0085](../adr/0085-serializable-across-shard-groups-is-kept-by-group-gates-and-an-epoch-check-in-an-opt-in-mode.md).

Kinds of statements: **[Fact]** (read in the repository, in the two PostgreSQL trees, or measured by the throwaway experiments of section 2.3), **[Recommendation]**, **[Needs verification]**. "PG18" is PostgreSQL 18.7, "PG19" is the tree of `kingres-19` (the experiments ran on 19rc2).

## 0. The answer in plain words

A `SERIALIZABLE` transaction that works on more than one shard group (a **cross-group transaction**, CG) takes one **gate** on every group it works on, and keeps it until it ends on that group. A gate is an exclusive heavyweight lock on a small table of the group's primary, so two cross-group transactions that share a group never overlap there. The gate is taken **before the snapshot** of a branch that begins as cross-group, and **with a check** for a branch that began as single-group and found out later (the transaction cannot know at its first statement that it will reach a second group): the check is an update of a counter row, which PostgreSQL itself fails with `40001` when another gate holder committed after the snapshot. Everything else (conflicts between a cross-group transaction and the single-group transactions around it, phantoms, read-only optimisation, summarised locks) stays with the SSI of each node. The argument (section 6) is that every dependency cycle across groups contains at least two cross-group transactions, the gates put those in one real-time order on every node they share, and a path between two of them inside one node cannot run backwards against that order without a dangerous structure that the node's own SSI already forbids.

The cost is that cross-group `SERIALIZABLE` transactions that share a group run **one at a time on that group**, including their whole commit, and that the transaction that finds out late can fail and be retried. That is the price of not having a core patch (section 4 says why the cheaper ways are not correct).

## 1. The problem

[Fact] `limitations.md` and ADR 0064: PostgreSQL finds a serialization anomaly from the reads and writes that one node sees. Two `SERIALIZABLE` transactions that each read two rows on two groups and each write one of them can both commit (issue 54: wallets 1 and 5; both read `count(*) ... balance = 1000` = 2, A zeroes 1, B zeroes 5). Group 1 sees only `B -rw-> A`, group 2 only `A -rw-> B`; neither sees the cycle. Since 0.3.1 the setting only says that the work reached two groups (`warn`) or stops it (`refuse`). Issue 99 asks for the real thing: a `SERIALIZABLE` transaction that reads and writes on several groups is serializable for the **whole cluster**.

Hard constraints (owner): no PostgreSQL core patch; one extension source for PG18 and PG19; the complete row-moving scan stays as the fallback for everything; a mode that says "serializable" and lets one anomaly through is worse than today's honest guard. So the mode must be **correct**, and where it cannot be sure it must fail with `40001`, never commit.

## 2. What exists

### 2.1 In KingresDB (read in this branch, based on `kingres-19-0.5`)

1. **[Fact]** The guard (`contrib/kingres_shard/src/ser_guard.c`) notes a group at every point where the work of a user statement reaches a group: `kingres_shard_ser_note_conn(kc)` is called by `remote_scan.c`, `fragment_scan.c`, `fanout.c` and `batch_sender.c` before anything is sent, and an `ExecutorStart` hook notes the local group when the statement opened a table of the user that is not a reference table. The first group is remembered for the transaction, also across a rolled back subtransaction. `kingres_shard_control_active()` (control calls) and `IsolationIsSerializable()` switch it off. This is the place where a gate is entered.
2. **[Fact]** A remote branch is one libpq session per node (`KsConn`), started by `kingres_shard_begin_xact` (`node_conn.c`) with `BEGIN ISOLATION LEVEL <level of the origin>[ READ ONLY]; <fixed settings>; ...` in **one round trip**, and subtransactions are mirrored with `SAVEPOINT s<n>` (also in `kingres_shard_begin_xact`). A branch that is `SERIALIZABLE` there is an ordinary `SERIALIZABLE` transaction of that node.
3. **[Fact]** Commit (`node_conn.c`, header): at most one writer commits in the pre-commit callback before the local commit; two or more writers use two-phase commit: `PREPARE TRANSACTION` on every remote writer, a `kingres.dtx_log` row written by the local transaction (the decision), `COMMIT PREPARED` after the local commit, with `recovery.c` finishing in-doubt transactions. A group whose primary changes is handled by the failover code (phase 5).
4. **[Fact]** Distributed deadlock detection exists (`ha-phase5.md`, part C): the recovery worker on the map group primary collects "transaction A waits for transaction B" edges from `pg_locks` of every primary, keyed by the transaction identifiers the extension assigns to transactions that span nodes (`append_dtx_label`), and cancels the youngest of a cycle with SQLSTATE 40P01. **[Needs verification]** that it follows a wait on a relation lock (`LOCK TABLE`), which it must for the gates.
5. **[Fact]** No global order exists: no GTS, no commit sequence number, no timestamp oracle. ADR 0030 and 0032 decided atomic visibility without a global snapshot and without a core patch ([phase8-timestamp-snapshot-rejected.md](phase8-timestamp-snapshot-rejected.md) explains why no consistent cut is available to an extension). Atomic visibility (0.4.0) covers only read-only statements outside `REPEATABLE READ` and `SERIALIZABLE` and is not used here.

### 2.2 In PostgreSQL

1. **[Fact]** SSI state (`SERIALIZABLEXACT`, the conflict lists, the SIREAD lock table) lives in shared memory private to `predicate.c`; an extension cannot read the conflict flags. `pg_locks` shows SIREAD locks (section 2.3, E5).
2. **[Fact]** A `SERIALIZABLE` transaction takes its snapshot at its first query statement, not at `BEGIN` and not at `LOCK TABLE` (E1).
3. **[Fact]** A heavyweight lock taken in a transaction is kept through `PREPARE TRANSACTION` and released when `COMMIT PREPARED` has made the commit visible (E4).
4. **[Fact]** An `UPDATE` in a `SERIALIZABLE` (or `REPEATABLE READ`) transaction of a row that a concurrent transaction changed and committed after the snapshot fails with `40001` "could not serialize access due to concurrent update" (E3).
5. **[Fact]** The `predicate.c` of PG18 and PG19 differ in shared-memory registration and signatures, not in the algorithm in the hunks read for this design (`git diff kingres-18 kingres-19`, `FullTransactionId` in the two-phase calls, `SlruDesc`); **[Needs verification]** by a full review of that diff in the build.

### 2.3 Throwaway experiments (PG 18.7 and PG 19rc2, one instance each, private install copy, no benchmark)

| | Question | Result |
|---|---|---|
| E1 | A holds no gate; B holds `LOCK TABLE g IN EXCLUSIVE MODE`, changes `d`, commits after 2 s. Session A: `BEGIN ISOLATION LEVEL SERIALIZABLE; LOCK TABLE g IN EXCLUSIVE MODE; SELECT v FROM d` | A sees the **new** value: `LOCK TABLE` does not take the snapshot, the snapshot of A is taken after the wait. Control: `SELECT pg_advisory_xact_lock(...)` as the first statement waits **after** taking the snapshot and sees the **old** value. |
| E2 | `LOCK TABLE` through a view that is not auto-updatable, for a role that has only `UPDATE` on the view | allowed; both the view and the base table get `ExclusiveLock`; `UPDATE` on the view fails ("not automatically updatable"), `UPDATE` on the table fails (permission denied). `LOCK ... EXCLUSIVE MODE` is also allowed in a `READ ONLY` transaction. So a plain role can take the gate lock without being able to change the counter. |
| E3 | A reads (snapshot), B takes the gate, bumps the counter row, commits, then A takes the gate and bumps | A: `40001`. When B had committed **before** A's snapshot, A passes. |
| E4 | `BEGIN; LOCK TABLE g IN EXCLUSIVE MODE; PREPARE TRANSACTION` | the lock stays (`pg_locks` shows `ExclusiveLock` of the prepared transaction); another session times out on it; after `COMMIT PREPARED` the lock is free. |
| E5 | `pg_locks` while a prepared and a running `SERIALIZABLE` transaction hold SIREAD locks | rows of `SIReadLock` at page (index) and relation granularity for both, the prepared one without a pid; **no conflict edges, no write sets**; no row after both end. (Whether the SIREAD locks of a committed transaction that overlaps a running one are listed was not checked.) |

The results are the same on both majors.

## 3. The model

### 3.1 Vertices, edges, what a node sees

Committed `SERIALIZABLE` transactions are vertices. A transaction X has a **branch** X_n on every node n it reached (the origin node counts when the transaction opened a table of the user there; see 6.8 for reference tables). A **single-group** transaction has one branch; a **cross-group** (CG) transaction has branches on two or more nodes. A dependency edge X -> Y exists at node n when both have a branch there and one of:

- `wr`: Y read a version X wrote; `ww`: Y overwrote a version X wrote (or locked a row X changed); `rw`: X read a version (or a predicate range) and Y wrote a version X did not see (Y's write is not visible to X's snapshot).

With `s_n(X)` the instant the snapshot of X_n is taken, `c_n(X)` the instant its commit becomes visible on n (the instant of its removal from the in-progress set), the **time rules** of PostgreSQL's snapshot isolation are:

- (T1) `wr` and `ww`, X -> Y: `c_n(X) < s_n(Y)` (for `ww` because a concurrent first updater makes the second fail with 40001: first committer wins).
- (T2) `rw`, X -> Y: `s_n(X) < c_n(Y)`, and Y is not visible to X.

Node n's SSI sees the graph `G_n` of the branches on n, with every branch of a CG transaction as a **separate vertex** that it cannot tell from a single-group one. It prevents (A1) every committed dangerous structure `T_in -rw-> T_pivot -rw-> T_out` in which `T_out` commits first (and is not exempted by the read-only rule), which implies that `G_n` is acyclic. It sees nothing of an edge on another node. The global graph `G` is the union of the `G_n` with the branches of one transaction identified.

### 3.2 Two facts about `G`

**F1: a cycle that is not inside one node contains at least two cross-group vertices.** An edge exists only between branches on the same node, so a vertex that is single-group has all its edges on its one node. Walk a cycle and cut it at its cross-group vertices: between two consecutive cross-group vertices only single-group vertices lie, and each of them lives on one node, so the whole stretch is a path inside one `G_n`. A cycle with no cross-group vertex, or with one (the stretch from it back to itself), is a cycle inside one `G_n` and A1 excludes it. A simple cycle meets a vertex once, so a cycle that visits two nodes has at least two distinct cross-group vertices.

**F2: the pivot that no node sees.** Let `T_in -rw-> P -rw-> T_out` with `P` cross-group, the first edge on node 1 and the second on node 2, and `T_in`, `T_out` single-group. No node's SSI sees the structure (node 1 sees `T_in -rw-> P_1` only, node 2 `P_2 -rw-> T_out` only). **This is not an anomaly by itself**: a dangerous structure is a necessary condition for a cycle, not a cycle, and `T_out` (node 2) and `T_in` (node 1) are different transactions on different nodes. A cycle needs a way back from `T_out` to `T_in`, and a path between two nodes goes through a cross-group vertex `Q`, and `Q != P` (P appears once). So F2 reduces to F1: the anomaly needs two cross-group transactions, `P` and `Q`. The task is to order those two, and everything between them is a path inside one node.

### 3.3 The two traps, with histories

**Trap 1 (the snapshot on the first group is older than the knowledge that the transaction is cross-group).** Q starts on group 1: snapshot, reads `x` (old). P (cross-group, ahead of Q) writes `x` on group 1 and `y` on group 2 and commits on both. Q now reads `y` on group 2 and sees P's new value. At group 1 the edge is `Q -rw-> P` (Q did not see P's `x`), at group 2 it is `P -wr-> Q`. Both nodes see one edge; the cycle `Q -> P -> Q` is a fractured read by a `SERIALIZABLE` transaction. **A cluster-wide lock taken when Q reaches group 2 does not stop it**: P is already finished, the lock is free, and Q's snapshot on group 1 is older than P's commit. Confirmed: a lock alone is not enough. What stops it is that Q, when it takes the gate on group 1 (late), finds that a gate holder committed on group 1 after Q's snapshot (section 5.3).

**Trap 2 (the pivot whose two edges are on two nodes)** is F2 above: refuted as an independent hazard, because it needs two cross-group transactions, and the gates order those. The lemma of 6.4 is what makes "order" mean something for paths that run through single-group transactions.

## 4. Candidates compared

| | Mechanism | Verdict |
|---|---|---|
| A | **Cluster-wide certifier** that collects the read and write sets of cross-group transactions (and of the single-group transactions around them) and finds cycles | Rejected. It must re-implement SSI (predicate reads over index ranges, phantoms, read-only safe snapshots) in the extension; PostgreSQL's own state is private. And F1/F2 show the certifier needs the sets of **single-group** transactions too (the paths between two cross-group vertices run through them), so every `SERIALIZABLE` transaction of the cluster would report, and the single-group path pays. A second SSI is the largest correctness risk of all the options. |
| B | **SIREAD export from `pg_locks` plus write sets** | Rejected. E5: `pg_locks` shows the SIREAD locks (page and relation after promotion, coarse) but no conflict edge and nothing of the **writer** side; a committed transaction's locks are kept only while it overlaps another; the view is not atomic across nodes. The edges cannot be rebuilt soundly from it, and a poll can miss a committed `T_out`. |
| C | **One cluster-wide lock for cross-group transactions** (the naive version of the trap) | Insufficient alone (trap 1) and needless: it serialises cross-group transactions that share no group. With the epoch check of section 5 it becomes correct but it is a strictly worse version of the chosen design (a distributed lock service with its own failover). |
| D | **Locking reads plus predicate protection** (strict 2PL for cross-group transactions: share locks on everything read) | Rejected. PostgreSQL has no predicate or gap locks, so phantoms are unprotected unless the whole table is share-locked (which blocks every writer of that table, single-group ones included, for the whole transaction); a mix of 2PL for cross-group and SSI for single-group needs its own proof. |
| E | **A timestamp or commit-order scheme** (global snapshot, global CSN, or SSI with a global commit order) | Rejected by the owner's earlier decisions (ADR 0030/0032, no core patch): an extension cannot draw a commit order that every snapshot respects. Atomic visibility is not a cut. |
| F | **Group gates with an epoch check** (chosen) | Section 5. Correct by the argument of section 6 under assumptions A1 to A6; uses only heavyweight locks, one counter row per group and the ordinary SSI of every node. |
| G | Finer gates (per bucket or per table) | Not now. A cross-group transaction reads by predicate; a gate per bucket needs the bucket set of every predicate before the read. Possible later without changing the proof's shape. |

## 5. The chosen mechanism

### 5.1 Objects (extension `kingres_shard`, the next version after 0.14, new update script)

- Table `kingres.xg_gate(gate int PRIMARY KEY, epoch bigint NOT NULL)`: one row (`gate = 0`) on every node; a node holds one group, so the gate of a group is the table of its primary. The table is replicated to the standbys like any table and survives a failover.
- View `kingres.xg_gate_lock` over it that is **not auto-updatable** (E2), `GRANT UPDATE` on the view only, to `PUBLIC`; the table has no grant. A plain role takes the gate with `LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE` and cannot change the counter.
- Function `kingres.xg_enter()` (`SECURITY DEFINER`, fixed `search_path`, executable by `PUBLIC`): `UPDATE kingres.xg_gate SET epoch = epoch + 1 WHERE gate = 0 RETURNING epoch`. It is the check of 5.3 and the bump of 5.2.
- Shared-memory counters and a view `kingres.xg_status()` for observability (section 9). `kingres.xg_ready()` says whether the objects exist (a mixed-version cluster, section 8).

### 5.2 A branch that begins as cross-group (the fresh branch)

When the second group is reached, **before anything is sent to it**, the branch to it is begun with the gate in the same round trip as today's `BEGIN` (`kingres_shard_begin_xact`):

```
BEGIN ISOLATION LEVEL SERIALIZABLE[ READ ONLY]; <fixed settings>;
LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE;      -- waits for the gate; no snapshot yet (E1)
SELECT kingres.xg_enter();                               -- the first query: the snapshot is taken now, after the gate
```

The lock wait ends only after every earlier holder has committed on that node, so the snapshot taken by `xg_enter()` sees all of them (E1). The gate is held until the branch ends: rolled back, committed (one phase), or prepared and then committed or rolled back (E4). The bump (`xg_enter`) is a write to the branch, but it is **not counted as a writer** by the commit path (it must not turn a read-only branch into a two-phase participant; section 5.4).

### 5.3 A branch that began as single-group (the late gate)

The first group's branch already has its snapshot. At the moment the second group is reached, before anything is sent to it, the first group's branch is **gated late** and **checked**:

```
LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE;      -- waits
SELECT kingres.xg_enter();                               -- UPDATE of the counter row at the old snapshot
```

If any cross-group transaction took the gate on that node and committed after this branch's snapshot, its bump is a newer version of the counter row than the snapshot sees, and the `UPDATE` fails with `40001` (E3). If none did, the update succeeds and the branch is now a gate holder like the fresh ones. This is what the epoch counter is for: **it turns "did a cross-group transaction commit on this group since my snapshot" into a first-committer-wins check that PostgreSQL makes for us, atomically with taking the lock.**

For the **local group** (the user's own transaction) the same is done in C inside the transaction: `LockRelationOid(gate_table, ExclusiveLock)` (no SQL, no privilege question) and a counter update with the transaction's snapshot. **[Needs verification]** (spike S2): doing it from the `ExecutorStart` hook (SPI or `table_tuple_update` with the snapshot crosscheck); the hook runs after the snapshot, which is what the late path expects.

A third or later group is a fresh branch (5.2); the groups already held stay held. The gates are taken in the order the groups are reached; a cycle of waits is a distributed deadlock (section 8).

### 5.4 Commit and release

- The commit path is unchanged except that the counter update does not count as a write when it decides between one-phase and two-phase commit (a cross-group transaction that wrote on one node commits as today; one that wrote on two or more uses 2PC). A read-only branch commits **in its own pre-commit step** and releases its gate then; this is correct because the argument needs only a common instant inside every branch's window (6.2), not a common decision instant.
- A prepared branch keeps its gate until `COMMIT PREPARED` or `ROLLBACK PREPARED` (E4). A transaction that is in doubt after an origin crash holds its gates until `recovery.c` decides, so cross-group transactions on those groups wait. This is correctness, not a defect: releasing early would let a later snapshot miss a commit.
- Rolling back releases the gate and undoes the bump.

### 5.5 Subtransactions

A lock taken in a subtransaction that is rolled back is released (PostgreSQL), but the reads that subtransaction made stay in the SIREAD tables of the parent. So a gate acquired inside a savepoint that is then rolled back would leave the transaction cross-group without the gate. **Rule:** the gate (local and remote) records the subtransaction level where it was acquired; if that level is rolled back (the `ROLLBACK TO SAVEPOINT` the extension mirrors to the remote branch, or the local sub-abort callback), the top-level transaction is **doomed**: its next statement fails with `40001` ("a cross-group gate was lost with a rolled back savepoint"). Not a hard refusal of savepoints; an ORM's nested `atomic` blocks work unless the one that reached the second group fails. Gates of a fresh branch are taken at level 1 (in the `BEGIN` round trip, before the mirrored savepoints).

## 6. Why it is correct (proof sketch)

### 6.1 Assumptions

- **A1** The SSI of each node ensures that no committed dangerous structure `T_in -rw-> T_pivot -rw-> T_out` with `T_out` committing first exists on that node, except where the read-only rule exempts it (a read-only `T_in` whose snapshot precedes the commit of `T_out` is safe; not exempt when `T_out` committed before `T_in`'s snapshot). This is the form of Cahill's theorem and the Ports-Grittner algorithm. **[Needs verification]** that `predicate.c` of PG18 and PG19 upholds this strong form, with prepared transactions treated through `prepareSeqNo` (`predicate.c`, the code around "SxactIsPrepared"), by reading it and by a one-node test of the randomized checker (test plan T2).
- **A2** The time rules T1 and T2 of 3.1 (snapshot isolation of PostgreSQL).
- **A3** The gate is exclusive per node and held from the moment the branch has the lock until the branch has committed or aborted (also in the prepared state, E4), and a late or fresh branch passes the check of 5.2 or 5.3.
- **A4** No committed transaction is lost (synchronous replication of the groups that matter, or no failover with loss); a loss is an incident of the kind `kingres.dtx_incident` already records, and the guarantee says so.
- **A5** **Completeness:** every way a `SERIALIZABLE` user transaction reaches a node's data goes through the hook points of 2.1(1) (and the rules of 6.8). A new route is a bug of this mode.
- **A6** The origin of the transaction runs with the mode on. A transaction that originates on a server where the setting is not `enforce` is not gated (section 8, rollout).

### 6.2 Windows and the common instant

For a cross-group transaction X on node n, its **window** is `W_n(X) = [s_n(X), r_n(X)]`: from the snapshot to the release of the gate (after the commit is visible, so `r_n(X) >= c_n(X)`).

**Lemma 1 (windows on one node do not overlap, and the earlier one is visible to the later).** For committed cross-group X, Y with a common node n, either `c_n(X) < s_n(Y)` or `c_n(Y) < s_n(X)`.
*Proof.* The gate is exclusive (A3): one of them, say X, held it first, and `r_n(X) < ` the instant Y got the lock. Y then ran `xg_enter()`. If Y's branch is fresh, its snapshot is taken after the lock (E1), so `s_n(Y) > r_n(X) >= c_n(X)`. If Y's branch is late, `xg_enter()` succeeded, so the version of the counter row that Y's snapshot sees is the latest committed one; the latest version was written by a gate holder that committed after X's bump or is X's own, and a snapshot that sees a later gate holder's commit sees X's earlier commit (the later holder took the gate after X's release). So `c_n(X) < s_n(Y)` ∎.

**Lemma 2 (a common instant).** For a committed cross-group X there is an instant `t_X` strictly inside `(max_n s_n(X), min_n c_n(X))`: every statement of X is sent before its commit begins, so every snapshot precedes every commit. Then `t_X` lies in every window of X.

**Lemma 3 (one order for all nodes).** If `c_n(X) < s_n(Y)` on a common node n, then `t_X < t_Y`. (`t_X < min c <= c_n(X) < s_n(Y) <= max s < t_Y`.) So the orders the gates give on different nodes agree: they are the order of the instants `t`. This is what a decision instant would give; none is needed.

### 6.3 No backward path inside one node

**Lemma 4.** If `c_n(X) < s_n(Y)` on a common node n of two cross-group transactions, there is no path `Y -> ... -> X` in `G_n`.
*Proof.* Suppose a path `Y = X_0 -> X_1 -> ... -> X_m = X`, `m >= 1`, and write `c_k`, `s_k` for the node-n instants of `X_k`. Given `c_m < s_0`. By T1 an edge that is not `rw` has `c_k < s_{k+1} <= c_{k+1}`; by T2 an `rw` edge has `s_k < c_{k+1}`. Let `j` be the index of the smallest `c_k`. Because `c_m < s_0 <= c_0`, `j != 0`.
1. The edge `X_{j-1} -> X_j` is `rw`: if it were `wr` or `ww` then `c_{j-1} < s_j <= c_j`, against minimality. So `s_{j-1} < c_j`.
2. `j - 1 != 0`: otherwise `s_0 < c_j <= c_m < s_0`. So `j >= 2`.
3. The edge `X_{j-2} -> X_{j-1}` is `rw`: if not, `c_{j-2} < s_{j-1} < c_j`, against minimality.
4. So `X_{j-2} -rw-> X_{j-1} -rw-> X_j` with `c_j < c_{j-1}` and `c_j < c_{j-2}`: a dangerous structure whose `T_out` commits first. Not exempt by the read-only rule: if `j - 2 = 0`, `c_j <= c_m < s_0`; otherwise the edge into `X_{j-2}` is `rw` (then `X_{j-2}` writes, so it is not read-only) or not `rw` (then `c_j < c_{j-3} < s_{j-2}`).
5. A1 forbids this structure among the committed branches of node n ∎.

The argument uses `rw` and the time rules only; **phantoms and predicate reads need nothing extra**: a predicate read is an `rw` edge to any later insert into its range, found by the node's SSI as in any single-node history, and Lemma 4 never looks inside an edge.

### 6.4 No cycle

**Theorem.** Under A1 to A6 every committed history of the cluster is serializable (`G` is acyclic) for the `SERIALIZABLE` transactions the mode covers.
*Proof.* Suppose a cycle `C` in `G`. By F1, either it lies in one `G_n` (excluded by A1) or it has at least two cross-group vertices; cut it at them. Each stretch from a cross-group `X` to the next `Y` is a path in one `G_n` (3.2), so `X` and `Y` share the node n. By Lemma 1 either `c_n(X) < s_n(Y)` or `c_n(Y) < s_n(X)`; the second contradicts Lemma 4 (a path `X -> ... -> Y` with `Y` entirely before `X`), so the first holds and by Lemma 3 `t_X < t_Y`. Around the cycle the instants `t` strictly increase and return to the start ∎.

### 6.5 The special cases

- **Read-only cross-group transactions.** They are gated and bump the counter like writers. They have to be: two read-only cross-group transactions with overlapping windows can see two independent single-group writes in opposite orders (`RO1 -rw-> W1 -wr-> RO2 -rw-> W2 -wr-> RO1`, the long fork). A read-only transaction that reads one group is single-group and is not gated.
- **Prepared transactions and in-doubt resolution.** A prepared branch keeps its gate (E4); `recovery.c` decides, then the release follows the visible commit. No window is cut short. A transaction whose decision is "abort" has no edges.
- **Failover and node loss.** The gate and the counter are ordinary replicated data; a prepared transaction's locks are restored at promotion ([Needs verification] by the fault test F3). A branch on a lost primary is a connection loss, the transaction aborts; windows of uncommitted branches do not matter. A committed cross-group transaction lost with an asynchronously replicated group is outside A4.
- **Retries.** An aborted attempt has no edges, its bump is undone, a failed late check leaves nothing. A retry takes new snapshots; starting the retry with the cross-group statement first avoids the late check (section 7).
- **Subtransactions.** Section 5.5. **Cursors, prepared statements, functions:** nothing special; the hook points see the work when it is sent.
- **A transaction that is cross-group only through a distributed scan or a fan-out write** is cross-group at its first statement: the gates are fresh and no check can fail.
- **Mixed isolation levels.** `REPEATABLE READ` and `READ COMMITTED` are not covered, as in PostgreSQL itself (SSI tracks only `SERIALIZABLE` transactions).

### 6.6 Single-group transactions are never gated

They pay nothing: no lock, no counter, no round trip. Lemma 4 is what lets them stay out: any chain through them that could undo the gates' order contains a dangerous structure on one node.

### 6.7 Weakest points of the argument

1. **A1 in its strong form** (Lemma 4's step 5), with prepared transactions: the proof needs "no committed dangerous structure with `T_out` first", relative to the order of commit **visibility**, while PostgreSQL's algorithm uses commit sequence numbers and, for prepared transactions, `prepareSeqNo`. The two orders differ in a window around the commit. The reading of `predicate.c` and the one-node randomized test (T2) must show that every difference falls on the side of aborting more.
2. **Completeness (A5):** the proof covers what the hooks cover. A path that reaches data without going through `kingres_shard_ser_note_conn` or the executor hook (a new fragment type, a function, an extension's own session, a bucket move) is an unguarded second group. The test plan has a check that fails when a node connection is opened for a user statement without a note.
3. **The late check relies on the single counter row** being updated by **every** gate holder and by no one else (a manual `UPDATE` by a superuser breaks it; the table is not granted).
4. **Row-moving operations.** A bucket move changes which group holds a bucket. A `SERIALIZABLE` transaction that read a bucket on its old group and writes on its new one is cross-group by the rules above, but the move's own transaction is not. **Rule for the build:** the cut-over step of a move (and a rebalance step, a table operation that moves rows) is a cross-group transaction of this mode (it takes the gates of the source and target groups); the clustertest and Elle test with a move running are in the plan. Until built and tested this is a hole of the design.

### 6.8 Reference tables and the local group (differs from `warn`/`refuse`)

ADR 0064 does not count reference tables, because every node sees the same writes. For **correctness** that is not enough: a transaction that reads a reference table on its origin node and distributed rows on another has a real branch on both. In `enforce`: a **read** of a reference table counts as the local group of the node that serves it (as any local table does); a **write** to a reference table (it goes to every node) takes every gate, in group order; `warn` and `refuse` keep ADR 0064's rule unchanged. **[Recommendation]**; an optimisation that serves a reference read from a group the transaction already holds is possible later.

## 7. What it costs

[Recommendation, from the design; no benchmark was run (Phase 17 rule). The numbers below are bounds from the mechanism, not measurements.]

- **Single-group `SERIALIZABLE` transactions:** nothing.
- **A cross-group transaction that starts with a cross-group statement:** one `LOCK` and one counter `UPDATE` per group, in the existing `BEGIN` round trip: no extra round trip, about one extra WAL record and, for a branch that was read-only, one commit fsync (it now writes the counter). Waiting for the gate is the real cost.
- **A cross-group transaction that began single-group:** one extra round trip on the first group (the late gate), and a chance of `40001` from the check that grows with the time between its first snapshot and the second group and with the rate of cross-group commits on the first group. The retry is cheap if it starts at the cross-group statement; an application that cannot reorder pays in retries. A hint to take the gates at the first statement is possible ([open question](#11-open-questions-for-the-owner) 5).
- **Throughput bound:** two cross-group transactions that share a group run one after the other there, for the **whole** time from the first access to the end of the commit (including two-phase commit, synchronous standby waits and the client's think time in an interactive transaction). Per group, cross-group transactions per second <= 1 / (mean hold time). With a hold time of a few milliseconds that is hundreds per second per group; an interactive transaction that thinks for a second holds the gate for that second. Pairs of groups that share no group run in parallel, so the cluster total grows with the number of disjoint group pairs. **[Needs verification]** by a measured run after the owner allows benchmarks.
- **Workloads that suffer:** one hot group pair (all transfers through one "bank" group), interactive cross-group transactions with think time, long cross-group reports at `SERIALIZABLE` (they are gated like writers, 6.5; run reports at `REPEATABLE READ`, which the mode does not touch), ORMs that reach the second group inside a savepoint that may fail, many-group fan-out writes (every gate in turn), reference table writes (all gates).
- **Workloads that do not:** single-group transactions, `READ COMMITTED` and `REPEATABLE READ`, cross-group transactions on disjoint group pairs, short cross-group transactions at moderate rates.
- **Latency of a wait:** bounded by `kingres_shard.xg_gate_timeout` (5 s default, **[Recommendation]**), after which the wait fails with `40001`.

## 8. Failure handling

| Event | Behaviour |
|---|---|
| Gate wait longer than `xg_gate_timeout` | `40001` ("waited N ms for the cross-group gate of group G, held by transaction ..."), the transaction rolls back. |
| Late check fails (a cross-group transaction committed on the group since the snapshot) | `40001`; retry. |
| Distributed deadlock between gate holders (A holds g1 waits g2, B the reverse) | The existing detector (2.1 item 4) cancels the youngest with `40P01`; `xg_gate_timeout` is the net below it. **[Needs verification]** that the detector sees `LOCK TABLE` waits. |
| Origin crashes after `PREPARE` | The gates stay with the prepared branches until `recovery.c` decides (up to its interval, 30 s by default); cross-group transactions on those groups wait or time out. |
| Origin crashes before `PREPARE` | The remote sessions end, their transactions abort, the gates are released with them. |
| Group failover | In-flight branches on the old primary abort (connection lost). The new primary has the counter and the prepared transactions' locks. |
| Mixed versions | A node without the update script has no gate objects: `kingres.xg_ready()` is false, and a transaction that would need the gate on it fails with `0A000`. The configuration path refuses the value `enforce` until every server reports `xg_ready()` (build work, the check is added to the apply request). |
| Mixed settings during a rollout | Transactions that originate on a server that still runs `warn` are not gated (A6). The guarantee starts when every server has the value; `kingres.xg_status()` and the console show it per server. |
| The setting lowered to `warn` or `allow` while gated transactions run | Running transactions finish as gated; new ones are not. The guarantee is off for the time the servers differ. |
| A gate-lost doom (5.5), a subtransaction rolled back | `40001` at the next statement. |
| Control calls, DDL propagation, bucket moves | Not gated, except the cut-over of a move (6.7 item 4, build work). |

## 9. The user surface

- **Setting:** `kingres_shard.serializable_across_groups` gains a fourth value, **`enforce`** (proposed name, [open question 1](#11-open-questions-for-the-owner)); `allow`, `warn` (default) and `refuse` are unchanged. Still `PGC_SUSET` and cluster-only (cluster and database levels). New setting `kingres_shard.xg_gate_timeout` (milliseconds, `PGC_SUSET`, cluster-only, default 5000, `0` = wait without bound).
- **In `enforce`:** no warning. A cross-group transaction is allowed to reach any number of groups.
- **Errors (SQLSTATE `40001` `serialization_failure`, all retryable):**
  - `could not serialize access: a cross-group transaction committed on group G after this transaction took its snapshot there` / detail: `this transaction reached a second shard group (group G2 after group G); the check keeps SERIALIZABLE correct across groups` / hint: `retry the transaction; to avoid the check, begin it with the statement that reaches several groups`.
  - `could not serialize access: waited N ms for the cross-group gate of group G` (detail: the holder's transaction label when known).
  - `could not serialize access: a cross-group gate was lost with a rolled back savepoint`.
  - `0A000` `feature_not_supported`: `a node of the cluster has no cross-group gate (update kingres_shard on group G)`.
- **Observability:** `kingres.xg_status()` (per node: effective mode, epoch, the gate holder's transaction label and age, the number of waiters, counters of gates taken, late gates, check failures, timeouts, doomed transactions, longest wait) and a row per server in the console's database page ("cross-group gate"); the same counters in the metrics the control plane already collects (**[Needs verification]** which exporter carries `kingres_shard` counters today).
- **REST, console, kingres-cli:** the value list of a setting is read from PostgreSQL (`pg_settings`), so the Configuration page, `POST /config/changes` and `kingres-cli config apply --set cluster:kingres_shard.serializable_across_groups=enforce` accept the new value without a new operation or schema (**[Needs verification]**: the enum list in the console's setting editor; the policy `pgconfig` keeps the cluster-only row). Additive changes only if the status is exposed through REST: one optional `crossGroupGate` object on the database/server status, contract revision taken at the merge, console and kingres-cli (`kingres-cli db status` or `config show`, tests, docs) updated together. Documentation: `limitations.md` (the item is rewritten, not removed), the operator guide (section 9), the extension README, the CHANGELOG, ADR 0064 gets a note that 0085 adds a value.
- **Documentation of limits, said plainly:** serializability across groups holds for `SERIALIZABLE` transactions that all originate on servers where the mode is on, under A4 (no loss of committed transactions); cross-group `SERIALIZABLE` transactions that share a group run one at a time; reference table writes take every gate; `REPEATABLE READ` and `READ COMMITTED` are not covered.

## 10. PG18 and PG19 compatibility points

- `LOCK TABLE` before the snapshot, the retained lock through `PREPARE`, the `40001` of a concurrent update: the same on 18.7 and 19rc2 (E1 to E4). Recheck on 19.0 final.
- The C pieces: `LockRelationOid`, `RegisterSubXactCallback`, `RegisterXactCallback`, the `ExecutorStart` hook (already used by `ser_guard.c`), SPI or `table_tuple_update` for the local counter update; none differs between the majors except what `pg_compat.h` already covers. `GetTransactionSnapshot()` for the crosscheck snapshot is the same.
- `predicate.c` and `twophase.c` changed between the trees (shared-memory registration, `FullTransactionId` in the two-phase calls). The algorithm is the one A1 is about; a full read of the two diffs is a build step (A1 verification).
- One source, no `#if` outside `pg_compat.h`; the test plan's bound runs on both.

## 11. Open questions for the owner

Short multiple choice, with a recommendation.

1. **Name of the new value.** (a) `enforce` (recommended); (b) `serialize`; (c) `global`. `serialize` reads like the isolation level; `enforce` says what the guard now does.
2. **Read-only cross-group `SERIALIZABLE` transactions.** (a) Gated like writers, correct, they also serialise on the group (recommended); (b) exempt them and document the long-fork anomaly (the mode would then not be "serializable across groups"); (c) refuse them in `enforce` and say "use `REPEATABLE READ` for reports".
3. **Savepoints.** (a) Doom the transaction only when the savepoint that took a gate is rolled back (recommended); (b) refuse to reach a second group inside any savepoint.
4. **Gate wait default.** (a) 5 s (recommended); (b) 30 s; (c) no limit.
5. **Early gate hint** so that an application that knows its transaction is cross-group avoids the late check (`SET LOCAL kingres_shard.cross_group = on` as the first statement). (a) Not in 0.6.0, add if the retry rate of the test trial calls for it (recommended); (b) build it in 0.6.0.
6. **Reference tables** in `enforce`: (a) a read counts as the local group, a write takes every gate (recommended, 6.8); (b) keep ADR 0064's rule and say that the guarantee excludes reference tables (weaker, simpler).
7. **Moves.** (a) The cut-over of a bucket move is a cross-group transaction of the mode (recommended, needed for soundness, 6.7); (b) leave moves out and document that `SERIALIZABLE` is not guaranteed during a move.
8. **If the trial finds an anomaly late** (the model, the checker or the fault runs): (a) `enforce` ships only when the full bound passes, otherwise 0.6.0 ships without it and the setting keeps three values (recommended, as for the earlier gated phases); (b) ship it hidden as experimental.

## 12. Effort for 0.6.0 (one agent, working days; estimate)

| Step | Days |
|---|---|
| Spike: local late gate in C from the hook (S2), `LOCK` before snapshot over the node session (S1), subtransaction doom (S3), deadlock detector over `LOCK TABLE` (S4), the A1 reading of `predicate.c` on both majors | 4 |
| SQL objects, update script, `xg_ready`, the apply-path check | 2 |
| Gate module (fresh branch in `begin_xact`, late gate, release, counters, `xg_status`) and the not-a-writer rule in the commit path | 6 |
| Reference tables, fan-out writes, bucket-move cut-over | 3 |
| Model checker (exhaustive small model of gates, epochs, snapshots, 2PC, faults) | 3 |
| Elle-style checker and its workloads (test plan T2 to T5) | 5 |
| TAP tests (issue 54 and others), fault runs, both majors | 4 |
| Console, kingres-cli, REST (if the status is exposed), docs, ADR status, CHANGELOG | 2 |
| Review fixes | 3 |
| **Total** | **about 32** |

About 3 weeks of calendar time with two agents (one on the module, one on the model and the checker). The checker and the model are the gate: no gate, no 0.6.0 for this mode (question 8).

## 13. What does not change

The complete scan stays the fallback; `warn` stays the default; no core patch; the guard of ADR 0064 is the hook the mode uses; atomic visibility is independent. Nothing here removes `refuse`: an operator who wants no cross-group `SERIALIZABLE` work at all keeps it.
