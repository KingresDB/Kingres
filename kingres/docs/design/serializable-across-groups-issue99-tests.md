<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# SERIALIZABLE across shard groups (issue 99): test plan

**The bound T6 was not reached for release 0.6.0**, which therefore ships without the mode ([ADR 0085](../adr/0085-serializable-across-shard-groups-is-kept-by-group-gates-and-an-epoch-check-in-an-opt-in-mode.md)). The tests of the module and the runs with `enforce` need a build that has the mode.

Status: plan, revision 2 (2026-12-20, after the independent review of the design), for release 0.6.0. Belongs to [serializable-across-groups-issue99.md](serializable-across-groups-issue99.md) (the design; section numbers below refer to it) and the proposed [ADR 0085](../adr/0085-serializable-across-shard-groups-is-kept-by-group-gates-and-an-epoch-check-in-an-opt-in-mode.md). Nothing here is built or run. Rules of the project hold: test only what changes (no full suite, no full gate), PG18 and PG19 from one source, no benchmark or chaos run until the owner allows it again (the fault cases below are code and tooling until then; running them is an owner step), no GitHub Actions.

The mode is a claim of correctness, so the tests are built to **find** anomalies, and the checker is itself tested: it must fail on the unguarded cluster and on every mutant of the mechanism.

## T0. The model (before any C)

An exhaustive explorer of a small model (2 or 3 groups, 3 or 4 transactions, 2 or 3 keys; the same kind of tool as the P8-M model of atomic visibility), with: per-node snapshot isolation with first-committer-wins, the SSI rule of A1 as a node-local abort rule on dangerous structures, gates (exclusive, held to release, kept by prepared branches), the counter row, fresh and late branches, one-phase and two-phase commit, a crash of the origin at every step, and a lost-subtransaction step. It checks that the union graph of every reachable committed history is acyclic, and that the late check is exactly what removes trap 1. **Mutants** (each must produce a counterexample, which the report lists):

1. no late check (late branch takes the gate without the counter update);
2. snapshot before the gate on a fresh branch (`SELECT` before `LOCK`);
3. a read-only cross-group transaction is not gated;
4. gate released at `PREPARE`;
5. gate released before the commit is visible (before the removal from the in-progress set);
6. a single cluster lock taken at the second group with no counter check (the naive version);
7. savepoint rollback does not doom the transaction;
8. a reference table read is not counted;
9. a move cut-over is not a cross-group transaction;
10. the model's SSI rule weakened to "T_out committed before T_pivot" only (checks that Lemma 4 really uses the strong form);
11. the counter bump is not a write (one-phase commit allowed for a cross-group transaction);
12. a second session per node (a role switch) gets its own snapshot and gate holder;
13. the mode is read at each note, not latched (a mid-transaction `SET LOCAL` leaves a later group ungated);
14. the hint takes the snapshot before the gate;
15. a late gate waits instead of failing at once (not an unsoundness: the mutant must be caught as a **liveness** difference, the model reports the always-failing wait);
16. a failed gate caught in a savepoint does not doom the transaction;
17. a declared READ ONLY branch is allowed to skip the bump.

Pass: no counterexample in the unmutated model within the bound of the explorer; all seventeen mutants fail (15 by a safety counterexample, number 15 by the liveness report).

## T1. Deterministic TAP tests (`contrib/kingres_shard/t/`, new numbers at the merge)

Three nodes, group g on node g + 1, sessions on node 1, with `enforce`. Each test also runs the same steps with `warn` to show the anomaly it prevents (the control, which must commit both).

1. **Issue 54** (wallets 1 and 5 on two groups; each transaction `SELECT count(*) ... balance = 1000` over both, then zeroes one): one of the two fails with `40001`; the final state is one of the two serial results; the retry commits. Interleavings: A and B reach the second group in either order, A commits before B's second statement, both reach it before either writes.
2. **Trap 1** (late gate): Q reads group 1, then P (cross-group) commits on groups 1 and 2, then Q reads group 2: Q fails with `40001` at the second group (never commits a fractured read). Variants: P committed before Q's first snapshot (Q passes), P in doubt (prepared on group 1 by a held proxy) when Q reaches group 2 (Q waits, then fails or passes according to the outcome), Q's first group is the local group, Q's first group is remote.
3. **Trap 2** (pivot with edges on two nodes): `T_in` single-group on group 1, `P` cross-group, `T_out` single-group on group 2, plus `Q` cross-group closing the cycle, in every order the gates allow; no non-serializable result; no `40001` where the history is serializable and the structure alone is harmless (the mode must not abort `T_in -> P -> T_out` without `Q`; abort counts are asserted).
4. **Read-only transactions:** the long fork (two read-only cross-group transactions and two single-group writes on two groups): gated, no fork; a read-only single-group transaction is never gated (no lock in `pg_locks`).
5. **Phantoms:** a cross-group transaction counts rows by predicate on two groups, another inserts a matching row on each; no write skew over the predicate.
6. **Savepoints:** the second group is reached inside a savepoint that is rolled back: the next statement fails with `40001`; reached inside a savepoint that is released: fine; reached at level 1: fine.
7. **Gates:** timeout (`xg_gate_timeout`) fails with `40001` and the holder named; the gate is free after `COMMIT PREPARED` and after `ROLLBACK PREPARED`; a role without privilege cannot `UPDATE` the counter, and can `LOCK` the view; `kingres.xg_status()` shows holder, waiters and counters.
8. **Deadlock:** A holds g1 and wants g2, B the reverse: the detector cancels one with `40P01` (or the timeout fires), the other commits; no gate is left held. **[Needs verification]** S4 of the design.
9. **Rollout:** `warn` on one server and `enforce` on the others: a transaction that originates on the `warn` server is not gated (documented, asserted); `xg_ready()` false on a node without the script gives `0A000` and the apply path refuses `enforce`.
10. **Reference tables, fan-out writes, local group:** a reference table read counts as the local group; a reference table write takes every gate in group order; a fan-out write over three groups takes three.
11. **Settings:** `enforce` is cluster-only (the server level is refused), `SUSET`, survives restart (the existing 285 pattern).
12. **Completeness guard (A5):** a test that fails when a node connection for a user statement is opened without a note (a counter in the guard, asserted by every test above that runs a statement through each of the five senders).

Existing tests that must still pass because the guard changes: `284_serializable_across_groups.pl`, `285_conf_settings_survive.pl`, `037_move_transactions.pl`, and the clustertest `serializable_across_groups_test.go` (the other three values are unchanged).

## T2. The strong form of SSI on one node (checks A1)

A single-node randomized run of the checker of T3 on a plain PostgreSQL 18.7 and a plain 19: transactions with prepared two-phase commits mixed in, a **pivot detector** that reports every committed dangerous structure with `T_out` first (not exempt). It must find none. This is the one place the design stands on PostgreSQL's behaviour rather than on its own argument; a hit is reported to the owner as a blocker with the history, not worked around.

## T3. The randomized anomaly checker (Elle/Jepsen style)

A Go program (a new test-tool package next to the control-plane test tools; no dependency on Clojure Elle), in two parts:

**Workloads** (all run through the real client entry point against a cluster of 3 to 5 groups, `SERIALIZABLE`, each transaction on a random 1 to 4 keys spread over the groups, a share of single-group transactions as `T_in`/`T_out`):

- **list-append:** `append(k, v)` (an `UPDATE ... SET l = l || v`, or an `INSERT` of `(k, v, seq)` per element for the predicate variant) and `read(k)` (the whole list). Values are unique, so every read fixes the order of the appends it saw: the version order is inferred, as in Elle.
- **register:** read and write of single-value registers with unique writes (a weaker inference, kept for speed and for cases where lists would hide a pattern).
- **bank:** transfers between wallets on different groups with the invariant "sum is constant and no balance below zero", and the issue-54 pattern "balance guard over two wallets".
- **predicate:** `SELECT count(*)` or `array_agg` over a range of keys that spans groups, against inserts into the range (phantoms).
- **read-only observers:** cross-group read-only transactions over the lists (long fork detector).

**The history checker:** builds the dependency graph from the observed reads (`wr` from a read of a list element, `ww` from the order of appends in a list, `rw` from a read that did not include a later-appended element, `rw` for predicates from the count/aggregate), adds real-time edges only for the diagnostic report (not for the verdict: SSI is serializable, not strict), and finds cycles; it classifies them (G0, G1c, G-single, G2-item, G2 with predicate edges) and prints the minimal cycle with the transactions' ids and groups. Indeterminate transactions (a timeout or a lost connection at commit) are resolved by reading their elements afterwards; one that cannot be resolved is counted and the run reports it (a bound, below). The checker also verifies its own inference against an in-memory serial replay of a known serial schedule (checker self-test).

**Sensitivity runs (the checker must be able to fail):** (a) with `warn` the run must report G2/G-single cycles within a short bound (the issue-54 shape appears); (b) with each mutant of T0 compiled in a test build of the extension (a test-only setting flips the mutation, like the fault points of `fault.c`), the matching cycle class must appear within the bound. A mutant that survives is a defect of the checker or of the plan and is reported.

## T4. Fault cases (code and tooling now; runs are an owner step)

With the proxy of `t/KsProxy.pm` and the existing fault points (`fault.c`): kill the origin between `PREPARE` of the first and of the last participant, after the decision and before `COMMIT PREPARED`; kill a participant primary before and after `PREPARE`; failover of a group while a prepared cross-group transaction holds the gate (the gate must still hold on the new primary, **[Needs verification]** F3); a network cut between the origin and one group during the late check; a gate holder that never finishes (timeouts); recovery interval jitter; restart of every server; a standby promoted with an old counter value under asynchronous replication (outside A4: the run records that the checker reports a loss, as the `dtx_incident` machinery does, and that nothing else breaks). Each fault run is part of a T3 history: the verdict is the checker's.

## T5. Interplay

- A bucket move or a rebalance step running during a T3 history (6.7 item 4); the cut-over must be a gated cross-group transaction.
- Atomic visibility on (`enforce` and the 0.4.0 mode together: no covered statement runs inside `SERIALIZABLE`, so they must not interfere; the test checks it).
- DDL and control calls during a history (they are refused in a `SERIALIZABLE` transaction, as now).
- `ALTER DATABASE ... SET` per server (the 0.5.5 trap) cannot produce a hidden mixed mode: `xg_status()` shows it.

## T6. The bound that must pass before release (PG18 and PG19, one source)

All of the following, on **both** PostgreSQL 18.7 and 19.0, with the same sources:

1. T0 exhaustive: no counterexample; seventeen of seventeen mutants killed.
2. T1: every test passes, three times in a row; a flaky test is reported, not rerun silently.
3. T2: zero pivots on plain PostgreSQL over at least 20 seeds of 100 000 committed transactions.
4. T3 on a 3-group and a 5-group cluster, `enforce`: at least **50 seeds**, each at least **100 000 committed cross-group transactions** and **100 000 single-group**, all four workload kinds, with the fault mix of T4 enabled in at least 10 seeds and a move running in at least 10: **zero cycles of any class, zero G1 anomalies, zero violated bank invariants, and at most 0.1 % of transactions indeterminate**.
5. The sensitivity runs: `warn` shows a cycle in every seed set of 5; every mutant is caught within 5 seeds.
6. Retry behaviour recorded (not a pass criterion until the owner allows benchmarks): the rate of `40001` by cause (late check, timeout, doom, deadlock) per workload.

**If any item fails** the part stops and is reported to the owner with the history (the rule of the project for a failed gating trial); the bound is not weakened.

## T7. What a reviewer should check

`ser_guard.c` and the `node_conn.c` begin and commit path (the gate in `kingres_shard_begin_xact` after the fixed `SET LOCAL`s and before the first query; the always-two-phase rule for cross-group transactions; the latch); the C for the local gate and bump (the hint through `ProcessUtility`, the `SnapshotSelf` scan with no SIREAD lock, subtransaction doom, `table_beginscan` under `pg_compat.h`); `recovery.c` and the failover code (a prepared branch keeps its gate); the update script (the role `kingres_cross_group`, no grant on the table, `xg_enter` only under the gate lock); every `kingres_shard_get_conn` user (A5); the refusal of a second role on a node (A7); `predicate.c` of both majors for A1 including summarisation; the checker's inference (a wrong inference hides anomalies); the model's mutants (each must be a real mistake someone could make).

## Additions of revision 2 (review findings)

**T1 additions** (same cluster, `enforce`):

13. **Hint.** The issue 54 scenario with `SET LOCAL kingres_shard.cross_group = on` as the first statement of both transactions: no late failure; one of the two fails at the gate wait or at `PREPARE`-time SSI and the retry commits. Without the hint: the late path fails at once (`40001`, no wait of `xg_gate_timeout`) when the gate is busy; the time to fail is asserted to be well below the timeout. The hint after a query: the local gate is late.
14. **Read-only.** A `READ ONLY` or `DEFERRABLE` transaction that reaches a second group fails with `0A000` (also after `SET TRANSACTION READ ONLY` at a gate that is taken later); an undeclared read-only cross-group transaction is gated and commits with two-phase commit (the `PREPARE` is seen in the log); the long fork is prevented.
15. **Two roles.** `SET ROLE` after a branch to node n exists, then a statement that needs node n: `0A000`; before any node is reached: fine. A `SECURITY DEFINER` function that touches a distributed table of a node already used: `0A000`.
16. **Latch.** A superuser `SET LOCAL kingres_shard.serializable_across_groups = 'warn'` after the first group, then a statement on a second group: the second group is still gated; a reload from `enforce` to `warn` in the middle: the same. A transaction latched as `warn` stays `warn` after `SET LOCAL ... = 'enforce'`.
17. **Choke point.** For each of the five senders and each other `kingres_shard_get_conn` user of the audit (`copy_routed.c`, the three `fanout.c` sites, `rebuild.c`, `dist_table.c`, `utility.c`, `table_lock.c`), a statement in an `enforce` transaction on a second group does not leave `kingres_shard_begin_xact` without the gate (a counter placed in `begin_xact` and `get_conn`); local `COPY` into and out of a table, `TRUNCATE` and a utility statement that names a user relation are noted; a session to a node being added fails with `0A000`.
18. **A failed gate caught in a savepoint.** The late check fails, the application catches the error inside a savepoint and runs the next statement: it fails again with `40001`.
19. **Timeouts.** A fresh gate wait that ends by `xg_gate_timeout` raises `40001` (not `55P03`), the session is usable afterwards (not closed as lost work), and `node_timeout` is not hit; `xg_idle_timeout` ends an idle gate holder with `40001`.
20. **Gate order.** A fan-out statement over three groups takes the gates in ascending group id (asserted from the order of `LOCK` statements in the node logs); two transfers in opposite directions end with one commit and one `40001` or `40P01`, never a hang beyond `xg_gate_timeout`.
21. **Privileges.** A role without `kingres_cross_group` gets `42501` at the gate; a role with it cannot `UPDATE` the counter or call `xg_enter()` without holding the gate; the gate view is not updatable.
22. **Standby.** No user read is ever sent to a standby (a counter on every sender, asserted over the T3 workloads).
23. **Reference tables.** A write takes every gate; the cost is recorded (waits of an unrelated cross-group transaction).
24. **`xg_status()`.** Shows per server and per database the effective mode (a per-database `ALTER DATABASE ... SET` that differs is visible), in-doubt gids with age, holder, counters.

**T2 hard variant.** The one-node run is repeated with `max_pred_locks_per_transaction`, `max_pred_locks_per_relation` and `max_pred_locks_per_page` set low and many overlapping transactions, so that SIREAD locks are promoted and committed transactions are summarised (`OldCommittedSxact`, the SLRU); the pivot detector must still find none. This is a **hard gate** of the release on both majors (the reading of `predicate.c` did not trace the summarised paths to the end).

**T4 hard gate F3.** A prepared cross-group transaction on a group whose primary is then replaced by its standby: the gate (the lock of the prepared transaction) must still be held on the new primary until the transaction is resolved, and a new cross-group transaction on that group must wait or fail with `40001` and never read around it. A failing F3 stops the part and is reported to the owner. Also: the origin lost after `PREPARE` with its decision log unreachable (the in-doubt bound of the design, section 8): gates stay, waiters get `40001` after `xg_gate_timeout`, `xg_status()` names the gid.

**T6 additions.** The bound of T6 item 1 counts seventeen mutants; item 3 includes the summarisation variant of T2; F3 passes; T1 items 13 to 24 pass three times in a row on both majors.
