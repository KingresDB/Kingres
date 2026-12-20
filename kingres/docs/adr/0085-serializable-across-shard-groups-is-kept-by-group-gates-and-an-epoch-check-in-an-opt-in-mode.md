<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0085: SERIALIZABLE across shard groups is kept by group gates and an epoch check, in an opt-in mode

- Status: Proposed
- Date: 2026-12-20
- Source: [../design/serializable-across-groups-issue99.md](../design/serializable-across-groups-issue99.md) (the design and its proof), [../design/serializable-across-groups-issue99-tests.md](../design/serializable-across-groups-issue99-tests.md), [0064](0064-a-serializable-transaction-on-several-shard-groups-warns-or-is-refused.md), [0031](0031-what-atomic-visibility-guarantees-and-what-it-does-not.md), issue 99, issue 54. The number is the next free one on this branch; it is taken at the merge.

## Context

PostgreSQL's SSI knows the conflicts of one node only, and its state is private to `predicate.c`, so a `SERIALIZABLE` transaction that works on two shard groups can commit a result that no serial order gives (issue 54; ADR 0064 added a warning and a refusal, not a cure). On 2026-12-20 the owner decided to design a real guarantee, to build it for release 0.6.0 as an opt-in mode of `kingres_shard.serializable_across_groups` with the default left at `warn`, and not to patch PostgreSQL's core. A cluster-wide lock is not enough by itself: the snapshot of the first group is taken before the transaction knows it will reach a second one, and a dependency cycle can hide in two cross-group transactions whose pivot has its two edges on two nodes.

## Decision

1. **A fourth value of the setting** (the name is an open question; the design proposes `enforce`): `allow`, `warn` (default) and `refuse` keep their meaning. In `enforce` a `SERIALIZABLE` transaction may work on any number of groups and is serializable for the cluster, or fails with `40001`.
2. **Group gates.** Every cross-group transaction takes an exclusive **gate** on every group it works on (`LOCK TABLE` of a small table of the group's primary) and holds it until its branch has committed (after `COMMIT PREPARED` for a prepared one) or rolled back. Single-group transactions take nothing.
3. **Fresh branch:** the gate is taken in the `BEGIN` round trip **before the first query**, so the snapshot of the branch is taken after every earlier holder has committed. **Late gate:** the branch that began as single-group takes the gate when the transaction reaches its second group and then updates a counter row (`epoch`) of that group at its old snapshot; PostgreSQL fails that update with `40001` if a gate holder committed after the snapshot. The counter is updated by every gate holder.
4. **Read-only cross-group transactions are gated too** (two of them can otherwise see two independent writes in opposite orders). A subtransaction that took a gate and is rolled back dooms the top-level transaction. In this mode a reference table read counts as the local group and a reference table write takes every gate; the cut-over of a bucket move is a cross-group transaction.
5. **Everything else is the node's own SSI**: conflicts with single-group transactions, phantoms, read-only safe snapshots. The proof (design section 6) shows that every cycle outside one node contains two cross-group transactions, that the gates order those by a common instant on every node they share, and that a path between them inside one node cannot run backwards against that order without a dangerous structure that the node's SSI forbids.
6. **Surface:** `40001` for a failed late check, a gate wait longer than `kingres_shard.xg_gate_timeout` (default 5 s) and a lost gate; the existing detector for deadlocks between holders (`40P01`); `kingres.xg_status()` and a console row per server; a new `kingres_shard` version with the gate table, a non-updatable view for `LOCK`, and `xg_enter()` / `xg_ready()`; the configuration path refuses the value until every server has the objects. No REST operation changes; an optional status object is additive; `kingres-cli` and the console are updated together with any REST change.
7. **No core patch; one source for PG18 and PG19.** The mechanism uses heavyweight locks, an ordinary table and ordinary SSI.
8. **Gate of the release.** The model with ten mutants, the randomized checker (zero cycles over the bound of the test plan, on both majors, faults and a move included) and the one-node check of PostgreSQL's strong SSI form must pass. If one fails, the part stops and goes back to the owner; 0.6.0 then ships without the value.

## Consequences

- Correct serializability across groups for transactions that all originate on servers with the mode on, under the stated assumptions (no committed transaction lost; every route to a node's data passes the guard).
- Cross-group `SERIALIZABLE` transactions that share a group run one at a time on it, for their whole life including the commit; interactive ones and hot group pairs suffer; a transaction that finds out late can fail and be retried. Single-group transactions and the other isolation levels are not touched.
- A prepared transaction in doubt blocks cross-group transactions on its groups until `recovery.c` decides.
- `limitations.md` keeps the limit for `allow`, `warn` and `refuse` and describes the new mode and its costs; ADR 0064 stays Accepted and gets a note that this ADR adds a value.
- The new extension version needs an update script; a mixed-version cluster cannot turn the mode on.

## Alternatives considered

- **A cluster-wide certifier** (collect read and write sets): needs a second SSI in the extension and a report from every single-group transaction; rejected.
- **SIREAD export from `pg_locks`**: shows locks only, no conflict edges and no writer side; rejected (experiment E5 of the design).
- **One cluster-wide lock for cross-group transactions**: not correct without the epoch check (trap 1) and serialises transactions that share no group; the chosen design is its correct and finer form.
- **Locking reads and predicate protection (2PL for cross-group transactions)**: no predicate locks exist in PostgreSQL; table locks block single-group writers; rejected.
- **A global snapshot or timestamp order**: needs a core patch (ADR 0030 and 0032); rejected.
- **Finer gates (bucket or table)**: possible later, needs the bucket set of every predicate before the read.
- **Only documentation and the guard of ADR 0064**: what exists; the owner chose to build the mode.

## Open points (owner)

The name of the value; read-only cross-group transactions; savepoint policy; the default wait; an early gate hint; the reference table rule; moves; the action when the trial fails late. They are listed with recommendations in the design, section 11.
