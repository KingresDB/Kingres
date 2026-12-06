<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0069: A default partition that is empty at run time is accepted by the partition policy

- Status: Accepted (owner decision of 2026-12-06 on the rule, and the answers of the same day to Q58-1, Q58-2 and Q58-3, see the note at the end)
- Date: 2026-12-06
- Source: [../design/empty-default-partition-issue58.md](../design/empty-default-partition-issue58.md); GitHub issues 58 and 55; `contrib/kingres_timepart/README.md` ("Default partition"); [ADR 0023](0023-one-extension-source-for-several-majors.md)

## Context

`timepart_set_policy` and `create_time_partitions` refuse a table that has a `DEFAULT` partition, because `ATTACH PARTITION` scans the default under a strong lock to prove that it holds no row of the new range, and `DETACH ... CONCURRENTLY` is refused while a default exists. Many tables carry an empty default as a safety net (issue 58). A default added after a policy is already tolerated at run time by accident: the run fails per partition with PostgreSQL's own error. Release 0.3.1 closed the gap of issue 55 in the control plane only; the SQL check, the alert and the runs started from SQL need an extension version.

## Decision

1. A table with a default partition is **accepted** by the policy and by `create_time_partitions` (ordinary tables; distributed tables keep the refusal until tested).
2. A range is **refused** when the default holds a row of it: the create phase creates the ranges before the first blocked one, refuses it with `default_partition_has_rows` (naming the default, the range and the smallest key found) and everything after it, and retention and conversion go on; the run is `partial` (decided, Q58-3: the literal reading, nothing of the run is done, was not chosen); at each create action a gate takes the locks of the attach (parent in `SHARE UPDATE EXCLUSIVE`, then the default in `ACCESS EXCLUSIVE`) and checks again, so no row can arrive between check and attach. A default that holds rows but none of the new range is refused by default (`default_partition_not_empty`), unless `kingres_timepart.default_scan_max_mb` allows its size (default 0).
3. KingresDB never moves, deletes or rewrites the rows of the default.
4. This is a **new version of `kingres_timepart`** with an upgrade script, built and tested on PostgreSQL 18 and 19 from one source (SQL only, no version tests). The release is 0.4.0 (decided 2026-12-06, Q58-2).
5. **Decided (Q58-2):** the same version also fixes `timepart_check` (the end of the unbroken run that holds now, a finding `gap_ahead`), so the alert `partitionsAheadLow` is corrected, and guards runs started from SQL against a grid that leaves a hole, with one SQL implementation checked against the Go one of 0.3.1.

## Consequences

- Tables with a default partition can have a policy; the lock window of a creation is the attach's own plus one `EXISTS` query.
- A default that fills with stray rows blocks the creation of its range until a person moves them; the error says how. The alternative of moving rows is a data-moving operation and is not offered.
- One more extension version to build, test and carry in the packages; the control plane gates its behaviour on the new functions, not on a number.
- **[Needs verification]** (tests T58-1 to T58-8): the locks that `ATTACH PARTITION` takes with a default on 18 and 19; the order that avoids a deadlock; that a writer routed elsewhere is not blocked; `DETACH CONCURRENTLY` refused with a default; that the check runs no code of the table's owner; distributed tables.

## Alternatives considered

- **Keep the refusal** and document it (the 0.3.1 answer): leaves the reporter's tables without a policy.
- **Offer an option to detach the default** (the other half of the issue's request): drops the safety net the owner of the table chose; not decided.
- **Skip the scan with a proving CHECK constraint on the default** (**[Needs verification]**, test T58-1 variant): PostgreSQL can skip the scan when the default's constraint proves no row of the new range, but the constraint would have to be maintained for every new range by a statement that itself takes the strong lock.
- **A separate version for the issue 55 leftovers**: two upgrade scripts for the same functions; the owner decided to join them.

Note, 2026-12-06: the owner answered Q58-1 (a default with rows outside the range is refused by default, allowed by `default_scan_max_mb`, default 0), Q58-2 (release 0.4.0, the issue 55 leftovers in the same version) and Q58-3 (only the blocked range and the ranges after it).
