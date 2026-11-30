<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0048: The mark of a warm table is a policy in the system database of the control plane

- Status: Accepted
- Date: 2026-11-29
- Source in architecture.md: "Phase 20: memory warm-up of tables from the console", decision M7 (task 11); decided by the project owner on 2026-11-29

## Context

Phase 20 lets an administrator mark a table as warm: the cluster then keeps the table and its indexes in the shared buffers of every server that holds a part of it (ADR 0047). The mark, with its options (indexes, TOAST, the newest N partitions, priority, target, standbys), has to be stored somewhere that every server can reach, and the work of warming is done by `kingresd` on each server, not by the database.

Two places were possible: the system database of the control plane (`kingres_cp`), where the control plane keeps its own state, or a catalog table of the extension `kingres_shard`, which exists on every node and follows the life of a distributed table.

## Decision

The mark of a warm table is a policy row in the system database of the control plane, added by a migration of that database. It names the database, the schema and the table. `kingres_shard` gets no catalog table, no function and no other SQL object for it.

The keeper resolves a policy on each instance at every pass: it looks up the table by name and computes the relations that belong to it on that instance at that moment (the bucket partitions the node owns, their leaves, their indexes).

## Consequences

- Phase 20 adds no SQL object and no new version of `kingres_shard` for warm tables. The rule of one line of work at a time on that extension then applies only to the regenerated registry header of the automatic prewarm.
- A table that is renamed or dropped by SQL is noticed by the next pass of the keeper and not at once. Until then the policy points at a name that does not exist; the keeper does nothing for it and shows the policy as "table missing". A different table that later takes the same name must not be adopted silently; how the policy recognises the table it was made for is settled in the design of the phase.
- A change made in the console (a rename, a drop, a table change through the control plane) can update or remove the policy in the same operation; only changes made by SQL behind the control plane wait for the next pass.
- The policies are part of the system database, so they are in its backup and follow a failover of the map group with it. They are not part of a dump of a user database, and an imported or restored database has no warm tables until an administrator marks them.
- With the feature off the control plane reads no policy and starts no pass (ADR 0047).

## Alternatives considered

- **A catalog table of `kingres_shard`.** It would follow renames and drops at once and would travel with the database. It needs a new version of the extension on every node, propagation of the catalog to every node, an update script, and tests on both majors, for a feature whose work is done entirely by the control plane. Not chosen.
- **A storage parameter or a comment on the table.** PostgreSQL refuses a storage parameter it does not know, and a comment is not a place for settings. Not chosen.
