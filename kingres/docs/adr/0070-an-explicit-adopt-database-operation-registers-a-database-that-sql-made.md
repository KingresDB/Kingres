<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0070: An explicit adopt-database operation registers a database that SQL made

- Status: Accepted (owner decision of 2026-12-06 on the operation, and the answers of the same day to Q59-1 and Q59-2, see the note at the end)
- Date: 2026-12-06
- Source: [../design/adopt-database-issue59.md](../design/adopt-database-issue59.md); GitHub issue 59; `control-plane/internal/ops/databases.go`, `ops/approx.go`; [ADR 0058](0058-release-0-4-0-carries-phases-22-23-24-and-17.md)

## Context

The control plane keeps the settings of a database (sharding, the ledger mode, durability, the approximate aggregates) in one row of `kingres_cp.database_setting`, written by `POST /databases`. A database made by SQL `CREATE DATABASE`, which is how a migrated or restored database arrives, has no row, and the operations that read it answer 409 (issue 59); the ledger refusal comes from the extension being absent, and the way to install it, `updateDatabase`, needs the row. The ledger can already be turned on for a registered database by `PATCH /databases/{name}`; what is missing is the row. Phases 22 to 24 also read the row.

## Decision

1. An **explicit operation adopts an existing database**: `POST /databases/{name}/adopt` by `kingres_admin`, with a read-only preflight (`GET /databases/{name}/adoption`) and a list of the databases that are not managed. It is a task (`database.adopt`) with the typed name of the database as confirmation. It ships in 0.4.0 (owner decision).
2. Adoption **writes the registry row** and a record of how the database came under control (`kingres_cp.database_adoption`); it moves, copies, rewrites and drops no data. Only on request does it install `kingres_ledger` (the chain starts at that moment, with a new identity if the extension is new, or the existing chain is kept and checked), change the owner, or set the durability. It never enables sharding and never installs the analytics extensions.
3. A database that **already has the sharding extension**, a name the control plane cannot handle, a database that does not accept connections, a refused extension, a stale or shared or inconsistent ledger, or a database that exists with objects on a second group, is refused with named checks; a warning needs an explicit acknowledgement.
4. **Adoption never holds up a failover and creates no database on any server**: it is not in the set of tasks a failover excludes (the reason `database.create` is in it is that databases appear; adoption changes none), it gives way to a failover, a server change, a restore and a rebalance, and every step is idempotent; it excludes and is excluded by every other task of the same database.
5. Every adoption is audited under the operation id, also when refused. The console gets a band and a dialog, `kingres-cli` three commands.

## Consequences

- Moving a database in place becomes possible without a dump and restore; the 0.3.1 path (make it with the control plane and restore) stays documented.
- Phases 22, 23 and 24 must answer an unmanaged database with a sentence that points to adoption (an item in the integration plan's ledger of what each design relies on).
- One migration (one table), one contract revision, two exclusion codes, one task kind, two internal calls; no change of an existing table.
- There is no way back in 0.4.0 (decided 2026-12-06, Q59-2).
- **[Needs verification]** (tests V59-1 to V59-5): where a plain `CREATE DATABASE` lands in a cluster of several groups and what each server lists; that no registration other than the row is needed by the ledger rounds; a failover during every step; that every operation that reads the row works on an adopted database; what the failover does with a database that exists on some groups only (V59-1b); a hostile database (V59-6). An adopted database that has the ledger can no longer be cloned (phase 23).

## Alternatives considered

- **Adopt every database found, by itself**: changes what the control plane does to a database without anyone asking.
- **Make every operation work without a row**: two meanings for every operation and a guessed ledger mode.
- **Enable the ledger directly on an unmanaged database**: the control plane would not know the extension is there; the row is the precondition.
- **`adopt: true` on `POST /databases`**: create and adopt differ in every step.

Note, 2026-12-06 (review of the branch, **the owner is asked to confirm**): point 4 is amended. A failover and the restore of the preferred primaries are now refused while a `database.adopt` is pending or running (exclusion code `KX-I59-C`, expected `KX024`, one more placeholder), because a failover that starts between the steps leaves a step on the wrong instance; the adoption's waits for a server are bounded to three minutes so that the exclusion cannot hold a failover back for long, and the commit step reads the database again on every server before it registers. The rest of point 4 stands (the adoption creates no database, is not in the set that a failover excludes for the databases it walks, gives way to the other tasks). Also from the review: every connection of the control plane to a database that is not yet trusted carries `event_triggers = off` in its startup parameters.

Note, 2026-12-06: the owner answered Q59-1 (a database that already has the ledger is accepted, with the three checks) and Q59-2 (no way back in 0.4.0).
