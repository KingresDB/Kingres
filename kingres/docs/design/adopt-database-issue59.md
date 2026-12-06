<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Adopting an existing database into the control plane (issue 59)

Status: design, written 2026-12-06 after the owner's decision of the same day (an explicit "adopt database" operation, designed and reviewed, in release 0.4.0). **Built on the branch `040-i59-adopt-db` (2026-12-06)** with the placeholders migration 0990, contract 0.91.0 and the codes `KX022` and `KX023` for `KX-I59-A` and `KX-I59-B`; the tests that need a cluster of three servers (V59-1, V59-1b, V59-4) are owed (see the work log). It is one of four designs that come from GitHub issues ([ADR 0070](../adr/0070-an-explicit-adopt-database-operation-registers-a-database-that-sql-made.md)). The migration number, the contract revision, the exclusion codes and the task kind are placeholders taken at the merge from [releases-0.3-0.4-integration.md](releases-0.3-0.4-integration.md) (sections 2.3, 4.2 and 6.3). What is marked **[Needs verification]** was not settled by reading the tree and names the test that settles it.

## 1. What the issue asks, and what the owner decided

The report (issue 59, version 0.2.3): on a database made with SQL `CREATE DATABASE` (which is how a migrated or restored database arrives), `PUT /databases/kexp/approximate-aggregates` answers 409 "This database was not created by the control plane; its settings cannot be changed here", `PUT .../tables/lg/ledger {"mode":"appendOnly"}` answers 409 "The ledger is not enabled on this database", and `PUT /databases/kexp/ledger` answers 405. The request: a way to adopt an existing database into the control plane, or to enable the ledger on an existing database.

The owner decided on 2026-12-06: **an explicit operation that adopts an existing database, designed and reviewed, in 0.4.0.** The 0.3.1 answer is the documented path (make the database with the control plane and restore the dump into it; `guide/migrate-from-postgresql.md` on the branch `031-i57-62-docs`). Adoption is for the database that already exists and that the owner does not want to restore again.

## 2. Facts of the tree (checked 2026-12-06 at `97ae5d9407`)

| # | Fact | Source |
|---|---|---|
| F1 | **The only marker of "made by the control plane" is a row in `kingres_cp.database_setting`** (`database_name`, `sharding_enabled`, `bucket_count`, `durability`, `ledger_mode` in `off`/`optIn`, `ledger_digest_interval`, `created_at`, `created_by`, and the columns of the approximate aggregates from migration 0035). The 409 of `approximate-aggregates` and the refusal of `updateDatabase` are the absence of this row (three places: `approx.go:104`, `databases.go:632`, and the ledger path, which says "not enabled" when the extension is absent: `ops/tables.go:118-124`; the row matters there because `updateDatabase`, the way to install the ledger, needs it) | `sysdb/migrations/0001_init.sql:28-37`; `ops/approx.go:98-107`; `ops/databases.go:625-636` |
| F2 | **The ledger mode is not only a creation setting.** `updateDatabase` (`PATCH /databases/{name}`, `kingres_admin`) turns the ledger on in a database that has a row and whose `ledger_mode` is `off`: it installs `kingres_ledger` in the database and sets `optIn`; it also turns sharding on (installs `kingres_shard` and registers the node), and sets durability. So what the issue needs is the row, not a new way to enable the ledger. The contract says sharding and the ledger can be turned on but never off | `ops/databases.go:643-681`; `api/openapi.yaml:1607-1620` |
| F3 | A database is made by the task `database.create`: create it on the server of the leader, install the extensions, create it on every other server (and register the server as a node when sharded), then record the settings. The create and drop tasks are in the set `databaseOps`, which a failover excludes and is excluded by (migration 0016, `KX006` and its pair) | `ops/databases.go:102-115`; `task/memstore.go:386-423`; `sysdb/migrations/0016_failover_excludes_database_changes.sql` |
| F4 | A database name must match `^[a-z_][a-z0-9_]{0,62}$` and is not `postgres`, `template0`, `template1` or `kingres_system`; every operation of the control plane that takes a database name refuses another | `ops/databases.go:38`, `:40` |
| F5 | A database is created on every server with the owner, the encoding and (libc) `LC_COLLATE` and `LC_CTYPE` of the request, from `template0`. The locale is checked on the server that handles the request (0.3.1) and by the step on the other servers. **No locale provider** (ICU or builtin) is passed: the statement has no `LOCALE_PROVIDER` | `ops/databases.go:310-330` (`createDB`); the locale check of 0.3.1 is on the branch `031-i56-locale` |
| F6 | The listing of databases is read from `pg_database` of the instance that answers: every database that is not a template, accepts connections and is not `kingres_system`; it does not look at `database_setting` | `store/pgstore/databases.go:35-57` |
| F7 | Every walk of the cluster over its databases (the failover's catalog follow-up, the registration of standbys, weights, rebalance) uses `importdb.List`: **every database that is not a template and accepts connections**, except the private databases of imports; a database with `datallowconn = false` is skipped by them (and would make a walk fail if sealed between the listing and the connection) | `internal/importdb/importdb.go:31-50`; [clone-snapshot-phase23.md](clone-snapshot-phase23.md) rule R26 |
| F8 | The ledger extension makes the chain identity **when it is created**: 32 random bytes inserted into `kingres.ledger_chain`; a restored copy, a promoted standby and a template copy have the same identity, and the extension does not make a new one for a copy. Existing rows of a table are entered as `I` entries by `kingres.ledger_enable`, which `PUT .../tables/{t}/ledger` calls. The extension creates event triggers on DDL | `contrib/kingres_ledger/kingres_ledger--0.3.sql:302-306`; `contrib/kingres_ledger/README.md:421`, `:463`, `:1360-1370`; the event triggers are in `kingres_ledger--0.3.sql` (about `:3037-3047`: one after every DDL command, one on drop, one on table rewrite) |
| F9 | Installing the extensions of a new database does more than the ledger: `installExtensions` also installs `kingres_columnar`, `kingres_timepart` and `pg_stat_statements` (`installAnalytics`), each if the package has it. The analytics operations install them on demand (`ensureExtensions`, `maintain.go:97`) | `ops/databases.go:332-390`; `ops/maintain.go:98` |
| F10 | A schema named `kingres` that an extension does not own is refused by the schema trust check before anything is read or called as a superuser (`extguard`, `requireExt`, `verifyExt`) | `ops/databases.go:343-345`; `ops/tables.go:118-124` |
| F11 | Roles are replicated by name to every server (`replicateRoles`); a database owner must exist on every server | `ops/fanout.go:383-390`; `ops/databases.go:287-290` |
| F12 | The durability of a database is not a file of the database: it is `ALTER DATABASE ... SET synchronous_commit` (`local` for async, `on` for sync, `remote_apply` for syncApply) | `ops/databases.go:43-44`, `setDurability` |
| F13 | The owner of a database is changed "as the signed-in role: PostgreSQL decides" (`asRole`), so the actor needs the right to `ALTER DATABASE ... OWNER TO` | `ops/databases.go:598-606` |
| F14 | Read-only operations are not audited; every mutating operation is, by its `operationId`, also when it is refused (`outcome` `denied` or `failure`) | `api/openapi.yaml:15859-15880` (`AuditAction`) |
| F15 | The phase designs rely on the registry row: a clone copies it (N5), a snapshot records it, an incoming transfer registers it, the restore of a database under a new name registers it; the clone refuses a database whose extension set includes `kingres_ledger` | [clone-snapshot-phase23.md](clone-snapshot-phase23.md) R4, N5, N10; [live-transfer-phase24.md](live-transfer-phase24.md) R10; [backup-restore-phase22.md](backup-restore-phase22.md) |

## 3. What adoption is, and what it is not

**Adoption writes the registry row of a database that exists, and nothing else that matters.** It does not move, copy, rewrite or lock the data of any table. It makes a database that SQL made a database of the control plane, so that the operations that read the row (approximate aggregates, the table ledger, the settings of durability, and phases 22 to 24) work on it.

What it **may** also do, each on the request of the administrator and never by default: install `kingres_ledger` (the chain starts, section 6); change the owner; set the durability. What it **never** does: enable sharding (that is `updateDatabase`, after adoption, and it moves no table either), distribute a table, install the analytics extensions (they are installed by the operation that needs them, F9), change a role or a grant, drop anything, or end a connection.

It is **not** an import (the data stays where it is), **not** a clone, and **not** reversible by the control plane in 0.4.0 (question Q59-2: there is no "release the database" operation; a row can be removed only by dropping the database through the control plane).

## 4. The preflight

**Order of the checks.** The checks that need no connection come first (`name_unsupported`, `private_database`, `already_managed`, `connections_not_allowed`). Then the checks that read the catalog of the cluster. **No function of the schema `kingres` of the database is called, and no extension is created, before `schema_kingres_foreign` and the schema trust check (`verifyExt`, F10) have passed**, and a connection to the database as the service role is opened only after `connections_not_allowed` has passed. A read of the database and of the cluster that changes nothing: `GET /databases/{name}/adoption` (section 8). It is run on the leader, which asks each server through the internal API (a new call, `database.inspect`, in the block that the other phases also append to; section 10) and returns the result below. The task runs the same checks again at its first step, under the exclusion (section 9), because the answer is a statement about a moment.

Each check has a **code**, a **severity** (`refuse`: adoption cannot go on; `warn`: it can, if the request lists the code in `acknowledge`; `info`: stated) and a text that says what to do. `adoptable` is true when no check refuses.

| Code | Severity | What it checks, and the rule |
|---|---|---|
| `name_unsupported` | refuse | The name matches F4's expression and is not a protected or a template database. A database named `Shop` or `my-db` cannot be handled by any operation of the control plane; **rename it first** (`ALTER DATABASE ... RENAME TO`, which needs no connection to it) |
| `private_database` | refuse | The name carries the prefix and marker of a private database of an import, a clone or a transfer (`importdb.IsPrivate`, which phase 23 generalises): such a database belongs to a task |
| `already_managed` | refuse (409) | The row exists |
| `connections_not_allowed` | refuse | `datallowconn` is false (F7: the walks skip it and the failover would not follow its catalog) or it is a template |
| `not_here_or_elsewhere` | refuse | Where the database exists, among the servers (below) |
| `owner_missing` | refuse | The owner role exists on every server (F11) |
| `owner_superuser` | warn | The owner is a superuser (the service role, or another): every operation of the control plane would run the owner's code as a superuser. The request may name another owner (`general.owner`, F13) |
| `locale` | info | The encoding, the libc locale and the locale provider are recorded (`detected`); adoption creates no database, so no locale has to exist elsewhere |
| `missing_on` | info | The database does not exist on some groups (it was made by SQL on one). It stays so: adoption creates no database anywhere, and this is the state of the database today. See "Where the database exists" |
| `shard_extension_present` | refuse | `kingres_shard` is installed. A database that already has a sharding catalog was made by KingresDB or restored from it, and its state (nodes, buckets, tables) cannot be taken over by writing a registry row; use the database import (adoption of such a database is not in 0.4.0) |
| `schema_kingres_foreign` | refuse | A schema `kingres` that no KingresDB extension owns (F10) |
| `extension_refused` | refuse | An extension of the refused list of phase 15 is installed (Citus, TimescaleDB, `postgres_fdw`, `dblink`, `pg_repack`, `pg_ivm`): they are refused on the cluster for reasons the registry states |
| `extension_unlisted` | warn | An installed extension is not in the registry (it is **unmanaged**: not propagated, shown red in the console, as the escape hatch of phase 15 does) |
| `ledger_present` | info | `kingres_ledger` is installed (a restore from KingresDB, a copy). Its version is read |
| `ledger_stale` | refuse | The installed `kingres_ledger` is older than the library (`needCurrentLedger`, `ledger.go:74-84`): update the extension first |
| `ledger_chain_shared` | refuse | The chain identity equals that of another database of **this** cluster (a copy kept beside its source: attestations of one are valid in the other, F8). Compared through `kingres.ledger_chain` of each ledger database. (This is not the clone check: see section 11) |
| `ledger_verify_failed` | refuse | `kingres.ledger_verify()` of the present ledger returns a row: a ledger that is already inconsistent is not taken in silently |
| `durability_custom` | warn | `synchronous_commit` of the database is set to a value other than `local`, `on` or `remote_apply` (F12); the request must name a durability, which is then applied |
| `cluster_busy` | refuse | A failover or the restore of preferred primaries is unfinished, or a task of the same database is (section 9); the cluster is `mixed` (phase 19) |
| `ledger_blocks_clone` | info | Shown when the ledger is present or requested: **a database that has the `kingres_ledger` extension cannot be cloned, cloned from a snapshot or gone back in phase 23 (decision C-c), empty ledger included** |
| `connections` | info | The number of sessions now (adoption does not end any) |
| `size` | info | The size of the database on each server |

**Where the database exists.** A database that SQL made exists on the instance where the statement ran, and on the standbys of that instance's group; **it does not exist on the other groups** (each group is an independent PostgreSQL; the listing of F6 reads one instance). The control plane makes a database on every server (F3). For adoption: the database is expected on the **primary of the map group** (group 0), where a database with sharding off keeps its data, **[Needs verification, test V59-1: where a plain `CREATE DATABASE` through the router, through a server's port and through the map group primary lands in a cluster of three groups, and what `GET /databases` shows on each server]**. **Adoption never creates a database on any server.** Where the database is missing on another group it stays missing (info `missing_on`): this is its state today, and the review of this design found no reason to change the set of databases under a failover (see section 9). Where it **exists with user objects** on a group other than the map group, `not_here_or_elsewhere` refuses: two diverging copies cannot be one database. Where it exists and is empty of user objects it is taken as it is. **[Needs verification, test V59-1b]:** what the failover's catalog follow-up (`failover/steps.go`) and `registeredEverywhere` do with a database that has no `kingres.node` rows and exists on some groups only; if they cannot cope, `missing_on` becomes a refusal and the administrator creates the empty copies first with the existing operations.

**The extension set and the ledger.** The ledger decision is the owner's first question of the issue:

- *The database has no ledger* and the administrator wants it: adoption can install it (section 6); the mode becomes `optIn`; no table is under ledger control until `PUT .../ledger` on it.
- *The database already has `kingres_ledger`* (it came from KingresDB): adoption **keeps the chain** (it never makes a new identity) and requires `ledger.mode = optIn` in the request, because the extension cannot be removed, so `off` would be a false record. The three checks `ledger_stale`, `ledger_chain_shared` and `ledger_verify_failed` guard it. Taking a copy whose chain is shared with its source is refused because the project's clone design refuses a ledger database for the same reason ([clone-snapshot-phase23.md](clone-snapshot-phase23.md) N10 and decision C-c); question Q59-1 asks whether to accept a present ledger at all in 0.4.0 (the default of this design: accept, with the three checks).

## 5. What adoption records

One transaction on the system database, the **last step** of the task (the commit point):

1. `kingres_cp.database_setting`: `database_name`, `sharding_enabled = false`, `bucket_count = NULL`, `durability` (detected or requested), `ledger_mode`, `ledger_digest_interval` (the request or the default 3600), `created_by` = the actor (the column is `NOT NULL`; it names the person who registered the database, and the adoption row says it was adopted), the approximate-aggregate columns at their defaults (off).
2. **A new table `kingres_cp.database_adoption`** (migration `NNNN_i59_adopt`, placeholder; one table, no change of an existing table, so phase 23's statement that `database_setting` gets no new column stays true): `database_name text PRIMARY KEY REFERENCES kingres_cp.database_setting ON DELETE CASCADE`, `adopted_at timestamptz`, `adopted_by text`, `task_id bigint`, `preflight jsonb` (the checks as they were, with their codes and severities), `acknowledged text[]`, `ledger_chain_id bytea NULL` (the identity at adoption, for a ledger that was present or installed), `owner_before text`, `owner_after text`. The row is the evidence of how the database came under control; it is read by the console and the API (`Database.adoption`), and never by an operation.

A clone does not copy the row (it is a new database, made by the control plane); a snapshot and the revert of a database keep it (it is keyed by the name, and the name is stable); a cluster restore brings back the rows of the restore point with the rest of the system database. No code compares `database_setting` with `pg_database` after a restore today (the review found none), so this design does not rely on one: `listUnmanagedDatabases` is computed at read time as `pg_database` minus `database_setting`, which is right after any restore. What a registry row whose database no longer exists means after a restore to an earlier point is the same question for `database_setting` and `database_adoption`, and belongs to phase 22.

## 6. The ledger, and how the chain starts

Adoption with `ledger.mode = optIn` on a database without the ledger runs the same install as `updateDatabase` (F2) but **without** the analytics extensions of F9: a new function beside `installExtensions`, `installLedger`, runs `CREATE EXTENSION kingres_ledger` after the schema trust check, with a pinned `search_path`, **on the primary of every group where the database exists** (the registry row says `optIn`, so no group that has the database may lack the extension; the groups that do not have it are not visited by the ledger's rounds, **[Needs verification, test V59-3]**: that `listLedgerStatus`, the digests and the verification rounds visit only the groups where the database exists, and nothing else is needed besides the row and the extension). The chain begins at `CREATE EXTENSION`: its identity is made then (F8), the first block when there is something to put in it. **No existing table is put under ledger control by adoption.** The administrator does that per table (`PUT .../tables/{t}/ledger`, which enters the table's existing rows as `I` entries, F8); the ledger of a table that already has rows starts at that moment.

The consequences an administrator must be told before the install, as the info checks `ledger_adds_event_triggers` and `ledger_blocks_clone`: the extension adds event triggers (one after every DDL command, two on drop and on table rewrite, `kingres_ledger--0.3.sql`, **[Needs verification]** by reading the lines and a test) so schema changes of that database cost a few catalog queries per ledger table; `DROP EXTENSION` is expected to be refused once a table is under ledger control (**[Needs verification]**, the README says the registry protects it); and the database can **no longer be cloned or gone back** (phase 23, C-c). A database that is to be backed up first should be.

**A database that SQL made was not made empty by the control plane.** Its owner, or anyone with `CREATE` on a schema, may have prepared objects that a superuser's script or function would find on a search path (a shadowing function or operator in `public`, a pre-existing schema `kingres`). So adoption is a trust decision about a database the administrator did not create: the checks of the order above, the pinned `search_path`, and a warning `search_path_objects` (acknowledged) when `public` or another schema of the extension script's path holds functions, operators or types that no extension owns. The test V59-6 uses a hostile database (a shadowing operator in `public`, a schema `kingres` of the owner) and requires the refusal or the warning before any call.

## 7. The refusals, together

Adoption is refused (`409 adoption_refused` with the failed checks in the problem's extension member, or `422` for a missing acknowledgement) when: any check of section 4 refuses; the name in `confirm` is not the database's; a warning is not listed in `acknowledge`; the request asks for the ledger as `off` while the extension is present; the request names an owner the actor cannot assign (PostgreSQL decides, F13, and the message is PostgreSQL's); the cluster is `mixed` or busy (section 9); the system database or the map group primary cannot be reached. A refused request changes nothing.

## 8. REST, console, kingres-cli, audit

**Contract** (one revision, placeholder `0.x.0`, additive):

| Operation | Role | What |
|---|---|---|
| `GET /unmanaged-databases` (`listUnmanagedDatabases`) | `kingres_admin` | the databases that exist on the answering server and have no row, with their `adoptable` flag and the number of refusals (no checks; `GET .../adoption` has them). A top-level path, not `/databases/unmanaged`, which a database of that name would shadow |
| `GET /databases/{databaseName}/adoption` (`getDatabaseAdoption`) | `kingres_admin` | the preflight of section 4: `{ adoptable, checks[{code, severity, message, object, servers}], detected{owner, encoding, lcCollate, lcCtype, durability, ledger{present, version, chainId}, extensions[], existsOn[], willCreateOn[]} }`; for a managed database, 409 `already_managed`... with the adoption row if there is one |
| `POST /databases/{databaseName}/adopt` (`adoptDatabase`) | `kingres_admin` | the request `{ confirm, general{owner?}, ledger{mode, digestIntervalSeconds?}, replication{durability?}, acknowledge[] }`; 202 with a `Task` of kind `database.adopt` and a `Location`; the usual 400, 401, 403, 404, 405, 409, 422, 503 |
| `Database.adoption` (in `getDatabase` and `listDatabases`) | | `null` or `{ adoptedAt, adoptedBy, taskId }`; and `managed: boolean` on every database (false: has no row) |

**New problem codes:** `adoption_refused` (409, with `checks`), `already_managed` is a case of it, and the three 409 texts of F1 now say "This database is not managed by the control plane; adopt it (`POST /databases/{databaseName}/adopt`)". The codes of the existing 409s do not change (`conflict`), only their text.

**Console.** The Databases page gets a band "Databases not managed by the control plane" when `listUnmanagedDatabases` is not empty, with one row per database and an "Adopt" button for an admin. The button opens a dialog in three steps: the preflight (checks grouped by severity, refusals first, each with its text and the servers it concerns), the choices (the ledger as `off` or `optIn` with the sentence of `ledger_adds_event_triggers`, the durability, the owner), and the **typed confirmation of the name**; then the task page. A database that is unmanaged shows, on the pages that need the row, the 409's sentence with a link to the dialog.

**kingres-cli.**

| Command | Operation |
|---|---|
| `kingres-cli database unmanaged` | `listUnmanagedDatabases` |
| `kingres-cli database adopt-check DB` | `getDatabaseAdoption` (prints the checks; exit status 2 when not adoptable) |
| `kingres-cli database adopt DB [--ledger optIn] [--durability LEVEL] [--owner ROLE] [--ack CODE ...] --confirm DB [--wait]` | `adoptDatabase` (`Async`, `Confirm` with the typed name, like `database drop`) |

The tests of the CLI that keep it in step with the contract (`TestEveryOperationIsCoveredOrListed`, `TestSpecsMatchTheContract`, `TestBodiesAndQueries`, a golden file) cover them.

**Audit.** The operation `adoptDatabase` is in `AuditAction` like every mutating operation (F14), recorded also when refused. Its details: the database, `ownerBefore` and `ownerAfter`, the encoding and the locale, the ledger before and after (`absent`/`present`, the version, the chain id's first 8 hex digits, never more than the identity the ledger itself publishes), the durability before and after, the acknowledged codes, and the number of checks per severity. The task is a task of the list like the others, with the name of the actor. The reads are not audited (F14).

## 9. Exclusion, failover, and the order of tasks

**The task** `database.adopt` has the subject `database/<name>` (one unfinished task per database).

**Review of the branch (2026-12-06):** a failover is still never refused for an adoption. To make that safe the task records, at its start, a fingerprint of the instance that each server answers with (system identifier, timeline, whether it is in recovery) and compares it at every step: a failover or another move of a primary of a group that holds the database fails the task at its next step, and it is started again. The commit step reads the database again on every server before it registers, the steps fail on a server without the database instead of skipping it, a step waits for a server three minutes at most, and every connection to a database that is not trusted yet carries `event_triggers = off` in its startup parameters (an event trigger that no extension owns is a check: `event_trigger_unsafe` refuses unless its function is a superuser's, has no search_path setting and lives in pg_catalog or in the closed schema of an extension, and more than 20 triggers refuse; `event_trigger_present` is acknowledged).

**Never hold up a failover, and never change what a failover walks.** `database.adopt` is **not** in the set `databaseOps` (F3). The reason `database.create` is in that set is that a database that appears or goes between the check of a failover and its steps leaves the catalogs half moved (migration 0016). **Adoption therefore creates and drops no database on any server**: it registers a name that already exists, installs the ledger extension inside a database that exists, and writes rows of the system database. The set of databases that the failover's walk (F7) sees does not change during an adoption. What adoption does is **give way**: it is refused while a failover or the restore of preferred primaries is unfinished (`KX-I59-B`, one way), and a failover that starts during the task does not wait for it; the step that meets a changed primary fails with a retryable error and the administrator starts it again. Every step is idempotent, so a repeat is safe. **[Needs verification, test V59-4]**: a failover started during each step, on three servers, and **[V59-1b]** above for the databases that exist on some groups only. The test V59-4 gates the build of this design.

**One exclusion function and trigger of its own** (migration `NNNN_i59_adopt`, in the style of the other phases: it adds, it does not replace `task_exclusion`):

| Code (placeholder) | Refused task | While this is unfinished | Direction | Why |
|---|---|---|---|---|
| `KX-I59-A` (expected `KX022`) | `database.adopt` of a database; and every task of the set `D(db)` of the same database: `database.*`, `table.*`, `schema.*` of it, `extension.*`, `partition.maintain`, the ledger tasks, `backup.restore.table` and `.database` into it, `transfer.*` (the set phase 23 defines for row 13 of the matrix) | `database.adopt` of the same database, and any of the set | both ways | the adoption installs an extension and writes the row that those tasks read |
| `KX-I59-B` (expected `KX023`) | `database.adopt` | a failover, `replication.restorePreferredPrimaries`, `server.add`, `server.remove`, `server.leave`, a `rebalance`, `cluster.upgrade` or the state `mixed`, `wal.move` of a server that holds the database, `backup.restore.cluster` or `.instance` | one way (adoption gives way) | the set of servers and primaries must not change under its steps; **a failover, a removal of a dead server and a restore are never refused for an adoption** |

These are rows 19 and 20 of the matrix in [releases-0.3-0.4-integration.md](releases-0.3-0.4-integration.md) 4.2. The state `mixed` already refuses every kind not in phase 19's allow-list, so `database.adopt` needs no entry there; it is **not** on phase 20's `giveWayKinds` list and goes in its "known not to matter" list with the reason: it changes no setting of an instance and restarts nothing. The design needs no stored credential, so it does not use the store of [ADR 0067](../adr/0067-one-credential-store-sealed-per-server-and-bound-to-where-a-secret-may-be-sent.md); the internal call uses the existing authentication between servers.

## 10. The steps of the task

| # | Step | Does | Idempotent because |
|---|---|---|---|
| 1 | Check | the preflight again, as the leader, on every server (`database.inspect`); a changed fact fails the task with the checks | read only |
| 2 | Owner | `ALTER DATABASE OWNER TO` as the actor (F13), on each server where the database exists, only if requested | a repeat sets the same owner |
| 3 | Ledger | `installLedger` (section 6) on the primary of each group where the database exists, only if requested and absent | `CREATE EXTENSION IF NOT EXISTS` |
| 4 | Durability | `setDurability` (F12) on each server where it exists | `ALTER DATABASE SET` |
| 5 | Register | the transaction of section 5 on the system database; the audit event of the task | `ON CONFLICT DO NOTHING` plus a read that the stored values are the request's |

The existing machinery runs it: the task engine, resume after a restart of the leader, and the cancel (a cancel before step 5 leaves the owner, the extension and the durability as they were set, and nothing is registered). **No step creates or deletes a database or any data.** The internal API (`internal-api.md`, a block of calls at the end, as the other designs do) gets one call, `database.inspect` (read); the internal protocol version stays 1 unless phase 19's rule on a bump applies.

## 11. Interplay with phases 22, 23 and 24

| Phase | What adoption means for it |
|---|---|
| 22 backup and restore | A database is in a physical backup of the cluster whether it is adopted or not (the backup is of instances). Adoption adds nothing to a restore point. A restore of a **database** or a **table** under a new name registers a new database through `adoptCopy` (phase 23's step 4), **not** through adoption; the two share the checks that are about the catalog (`checkImportCatalog`), not the steps. A cluster restore to a point before an adoption removes the registry row (the system database is restored) while the database may exist on the instances: `listUnmanagedDatabases` shows it (it is computed at read time), so it can be adopted again |
| 23 clone and snapshot | **A clone, a snapshot and a revert need the row (F15) and refuse a database without it** with the sentence that points here. **An adopted database that has the ledger extension cannot be cloned, cloned from a snapshot or gone back** (decision C-c refuses every database with `kingres_ledger`, empty ledger included), which is why the preflight says so before the administrator chooses `optIn` (`ledger_blocks_clone`); one without the ledger is cloned as any other. A snapshot keeps `database_adoption`, a clone does not copy it |
| 24 live transfer | An outgoing transfer needs the registry row of the database; an unmanaged database is refused with the same sentence and is adopted first. An incoming transfer registers the database it creates with the private-name registration (phase 23's step 4); it never calls adoption |

Each of these designs states, today, that it reads the row; none says what it answers for a database without one. The integration plan's ledger of "relies on" items (section 5) gets one line: **phases 22 (database and table restore targets), 23 (clone, snapshot) and 24 (transfer) refuse an unmanaged database with `409 database_not_managed` or the `conflict` of F1 with the adoption sentence**; the smallest fix is a sentence in each design and one test in each (a database made with `CREATE DATABASE` is refused with the sentence).

## 12. Owner questions

- **Q59-1**: a database that already has `kingres_ledger` (it comes from KingresDB). The default of this design: accept, with the checks, keep the chain, require `optIn`. The alternative is to refuse it in 0.4.0 and send the administrator to the database import (the safer first release; ledger databases then cannot be adopted).
- **Q59-2**: a way back ("release the database from the control plane"). The default: none in 0.4.0. Dropping the database through the control plane removes the rows; the extensions cannot be removed once the ledger has a table.

## 13. Tests

- Unit: each check of section 4 with a catalog fixture; the request validation; the registry transaction (both rows, the repeat); the new texts of F1's three 409s.
- Integration (PostgreSQL 18 and 19, private installs; one cluster of three servers with three groups): a database made by SQL on the map group primary is adopted, with the ledger off and on; no database is created on the other groups; a database that exists with objects on a second group is refused; **V59-1b** and **V59-6** (the hostile database); `datallowconn = false`; a name with a capital letter; the shard extension present; a ledger present, stale, shared, failing its own verification; the owner a superuser and the change of owner; a locale missing on one server; the repeat of a failed task from each step; a cancel; the same adoption twice at once (the exclusion); **a failover during each step** (V59-4); an adoption refused during a failover and the failover not refused during an adoption; the listing of unmanaged databases after a cluster restore (simulated).
- After adoption: `PUT approximate-aggregates`, `PUT .../ledger` on a table with rows, `updateDatabase` turning sharding on, a policy and a conversion, a clone refusal, all work as on a created database (**V59-5**: the whole list of the operations that read the row is run against an adopted database; the list is made by searching the code for `database_setting`).
- Contract: `check-contract.mjs`, the CLI tests, the exhaustive tests of the matrix and of `giveWayKinds` for the new kind.

## 14. Alternatives considered

- **Adopt every database found, by itself** (a scan that registers what it finds). Rejected: a registry row changes what the control plane does to a database (the ledger rounds, the approximate aggregates, the clone), and the owner's rules are that nothing changes by itself.
- **Make the operations work on a database without a row** (defaults for every setting). Rejected: every operation would have two meanings, and the ledger mode would be guessed.
- **Enable the ledger on an unmanaged database directly** (the second wish of the issue). Rejected as a separate path: it would install an extension in a database the control plane does not know, so its rounds would not pick it up; the row is the precondition, so adoption is the one door.
- **A flag on `POST /databases`** (`adopt: true`). Rejected: create and adopt differ in every step (the database exists), and the audit and the exclusions differ.
- **Restore into a database made by the control plane** (the 0.3.1 path). Kept as the documented path for people who are moving a dump; adoption is for the database that is already in place.

## 15. Not done

No sharding at adoption; no distribution of tables; no un-adopt; no import of a database that has `kingres_shard`; no step that moves or deletes data or creates a database; no creation of the analytics extensions.

## Owner decisions of 2026-12-06 (Q59-1, Q59-2)

The owner answered the questions of this design on 2026-12-06, each as the design recommended. The ids are kept for traceability; where the text above says "default of this design", "proposal" or "question", the answer below is now the decision.

| Id | Decision |
|---|---|
| Q59-1 | **Decided: a database that already has `kingres_ledger` is accepted, with the three checks** (`ledger_stale`, `ledger_chain_shared`, `ledger_verify_failed`); the chain is kept and the mode must be `optIn`. |
| Q59-2 | **Decided: no way back (no operation that releases a database from the control plane) in 0.4.0.** |
