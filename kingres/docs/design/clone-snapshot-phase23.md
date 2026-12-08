<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Clone and snapshot of a database and of a table: design of phase 23

Status: first draft written 2026-11-29 at `13f1769255` (kingres-18) and revised the same day after an independent review (three blockers on the failover walks, the catalog check of a renamed database and the kept copy of a table reload; eleven major and eight minor findings; section 29 lists what changed and what was narrowed); nothing of it is built. **On 2026-11-30 the owner decided every open question of section 28 (the section "Owner decisions of 2026-11-30" below; [ADR 0054](../adr/0054-a-clone-or-snapshot-of-a-database-closes-its-source-briefly-and-a-database-with-the-ledger-is-refused.md)) and this document was changed to agree with them.** This document is the first task of phase 23
([architecture.md](../architecture.md), section "Phase 23: clone and snapshot of a database and of a table"), the design and the REST contract before any
code ([ADR 0016](../adr/0016-go-backend-react-frontend-openapi-first.md)). The roadmap text of phase 23 is the requirement; this document implements it and
settles what it left open, and the owner's decisions C-a to C-n of 2026-11-30, recorded below and in section 28. What is marked **[Needs verification]**
was not settled by reading and names the test that settles it (the tests are numbered T1 to T32 in section 26). The facts about this repository were read on
2026-11-29 at the commit above; the facts about PostgreSQL were read in the source of this tree (18.7, `src/`, `doc/`) and, where marked, in the variant of 19
(`git show origin/kingres-19:<path>`); the facts about file systems and kernels are general knowledge, none was run, and each is marked.

In the text the contract revision is written `0.x.0 (taken at merge)`, the migration `NNNN_p23_clone_snapshot`, ADRs taken later `NN`, the exclusion codes `KX-P23-A` to `KX-P23-C`: none is final, and all are taken from the single allocation table of the integration plan
at the merge; the extension version is taken in merge order (`kingres_shard` 0.11, section 23) (section 27, "Taking turns with other phases"). The last contract revision in this tree is 0.35.0 (`kingres/api/openapi.yaml:4`) and the last
migration is 0046 (`kingres/control-plane/internal/sysdb/migrations/0046_preload_task_exclusion.sql`); phases 19 and 20 are designed for the same release
and take numbers before this phase can.

## Sources read

| Source | What it gave |
|---|---|
| `kingres/docs/architecture.md` (the section of phase 23 as it will be added), `guide/limitations.md`, `guide/operator-guide.md` | The requirement, the facts that shape the phase, C-a to C-f; what an operator does by hand today |
| `src/backend/commands/dbcommands.c` (`createdb`, `CreateDatabaseUsingWalLog`, `CreateDatabaseUsingFileCopy`, `createdb_failure_callback`, `dbase_redo`, `RenameDatabase`, `dropdb`), `src/backend/storage/ipc/procarray.c` (`CountOtherDBBackends`), `src/backend/utils/init/postinit.c`, `src/backend/storage/file/copydir.c`, `src/backend/utils/misc/guc_tables.c`, `src/backend/postmaster/autovacuum.c`, `src/include/replication/slot.h`, `doc/src/sgml/ref/create_database.sgml`, `doc/src/sgml/config.sgml`; the same files of 19 by `git show origin/kingres-19:...` | What each strategy does, what "no other session" means and how long it waits, the locks, the WAL, what a standby does, what a copy does not copy, what a rename needs, what the autovacuum does to a closed database, what a slot ties to a database |
| `kingres/control-plane/internal/ops/databases.go`, `fanout.go`, `internal/membership/fanout.go`, `add.go`, `internal/cluster/globals.go`, `roles.go`, `internal/importdb/` | How a database is created on every server and registered, which databases a server lists, which instance a step reaches |
| `internal/ops/dbimport.go`, `dbimport_steps.go`, `dbimport_service.go`, `dbimport_guard.go`, `docs/design/data-export-import.md` | The private database, its marker, the closed door, the rename and its return, the rollback of prepared transactions, the trust check of a table, what an export carries and refuses, the grammar of the import |
| `internal/task/task.go`, `internal/sysdb/migrations/` (0001, 0007, 0016, 0031, 0035, 0036, 0041, 0045, 0046), `cmd/kingresd/diskfree_linux.go`, `internal/internalapi/internalapi.go` | Steps, subjects, `Committed`, `Mark`, `Cancellable`, `SubmitHeld`; the exclusion triggers and their asymmetry; where free space is known; the table of internal calls |
| `contrib/kingres_shard/README.md` (catalog and node-local tables, security notes and the forward token, restoring a node from a dump, the table lifecycle, the online variants, DDL and `TRUNCATE` on distributed and reference tables, bucket moves, the catalog term, `create_restore_point` and its barrier), `kingres_shard--0.10.sql` (`cluster_secret`, `rotate_secret`, `internal_restore_barrier`), `src/ha.c`, `src/recovery.c` | What lives in a copy, what is node-local, how the barrier works and who owns it, how the tables are swapped, what is propagated |
| `contrib/kingres_ledger/README.md`, `kingres_ledger--0.3.sql`, `src/worker.c`, `docs/design/ledger-phase7.md` (4.2, 9.4), `internal/ledgerpub/store.go`, migration 0031 | The chain identity, the guard, the lack of a way to switch a ledger off, how a log is keyed, what a restore means to the publication |
| `docs/design/memory-warmup-phase20.md` at `13f1769255` (section 5, "How a policy recognises the table it was made for") | The identity that a warm policy keeps of its table and what a clone or a restore does to it |
| `kingres/api/openapi.yaml` 0.35.0, `kingres/api/README.md`, `kingres/control-plane/internal/cli/commands.go`, `kingres/web/src/pages/` | The conventions of the contract, the task kinds and subjects, the audit enum, how a command and a page are added |
| `kingres/control-plane/internal/ops/dbimport_catalog.go`, `cmd/kingresd/failover.go`, `internal/failover/steps.go`, `switchover.go`, `cmd/kingresd/ha_standby.go`, `internal/store/pgstore/databases.go`, `contrib/kingres_ledger/src/guard.c`, `capture.c` (added by the review) | The catalog check and revert of the import, the walks that skip a database that does not accept connections, the planned switchover's wait for a standby, the listings, why the chain identity cannot be changed by SQL |

## Owner decisions of 2026-11-30

The owner answered every open question of this phase on 2026-11-30 and, after a review of the design, three more the same day (the second table). The reasons and the costs are in [ADR 0054](../adr/0054-a-clone-or-snapshot-of-a-database-closes-its-source-briefly-and-a-database-with-the-ledger-is-refused.md);
the table says where each decision applies. The design below builds these decisions; there is no **[Recommendation]** left in it. The ids C-a to C-n are the owner's ids (there is no C-h); the second-round ids are R-P23-1, R-P23-2 and R-INT-1.

| Id | Decision | Where it applies |
|---|---|---|
| **C-a** | A clone with data and a snapshot of a database copy the files first: the source is closed for the copy, with a confirmation, a time limit (`clone.maxClosedSeconds`, 30 minutes) and a standby limit (`clone.maxStandbyReplaySeconds`, 60 seconds). The row-copy way is a later step. | 1, 6, 8, 8.5, 10 |
| **C-b** | The guide describes which file systems share blocks and recommends none; the console shows what each server has; no install-time check. | 16.5 |
| **C-c** | A clone, a clone from a snapshot and a going back are refused for any database that has the ledger extension, an empty ledger included. Taking a snapshot stays allowed. | 7.4, 13.2 |
| **C-d** | **The administrator chooses at each going back**: `swap` (swap names, keep the old state, the chosen snapshot is consumed) or `copy` (copy the snapshot into place under the closure, the snapshot stays) or, since the second round, `copyOpen` (see R-P23-1 below). No default and no setting chooses for them. | 13 (all), 17, 20, 21, 26 |
| **C-e** | Table snapshots ship in the same release as database snapshots, for ordinary, reference and distributed tables; partitioned and columnar tables follow when T18 passes. | 14, 27 |
| **C-f** | Release 0.4.0, after phase 22 (the first item of 0.4.0); phase 24 follows, and phase 17 is last ([ADR 0058](../adr/0058-release-0-4-0-carries-phases-22-23-24-and-17.md)). | 27 |
| **C-g** | A structure-only clone is a copy, then emptied, with a size limit (`clone.templateMaxBytes`, 10 GiB); above it the console offers a clone from a snapshot. | 6, 11 |
| **C-i** | A running clone, snapshot or going back and a rebalance or a change of servers hold each other back; a failover is never held back and stops the copy. | 5.4 |
| **C-j** | **The kept state never expires by itself.** No default expiry for a `beforeGoBack` snapshot. The limits that remain: the count per database, the share of the disk, the free space after the worst case. | 6, 12.4, 13, 22 |
| **C-k** | A snapshot is refused for going back and for cloning when the primaries, the servers or the catalog term changed; the bucket map does not stop it. | 8.3, 13.2 |
| **C-l** | Going back for a table reloads it under a lock, in the first release, with a size limit (50 GiB); tables that a foreign key refers to are refused. | 15 |
| **C-m** | Table snapshots are kept in the user's database, in the hidden schema `kingres_snapshot`. | 14.2 |
| **C-n** | Both functions were to be added to the extensions; **since the second round only `kingres.lock_table_everywhere` in `kingres_shard` is built in this phase** (R-P23-2: `kingres.ledger_renew_chain` moves to the release that calls it). The ledger refusal of C-c stays. | 7.4, 15.3, 23, 26, 27 |

**Second round (2026-11-30, after a review of the design and a cross-phase review).**

| Id | Decision | Where it applies |
|---|---|---|
| **R-P23-1** | **A third method at each going back: `copyOpen`, copy the snapshot while the database is open, then a short closure.** It was not the recommendation (the recommendation was to keep the two methods). The costs on the open database are stated in the plan and in the confirmation (two flushing checkpoints, up to 30 minutes of disk traffic, commits that can be slower, stale replicas, standbys that apply nothing else while they copy), and the method is **refused when any database on the servers uses `syncApply`**. The consistency argument is unchanged: the copy is of the snapshot, which was cut under a closure. | 13.1, 13.2, 13.3, 13.5, 17, 20, 21, 25, 26 (T32) |
| **R-P23-2** | **`kingres.ledger_renew_chain` is not in this phase.** It ships in the release that calls it, with the decision L-1 (clone of a database with an empty ledger); its design stays in 7.4. This phase needs **no new version of `kingres_ledger`**. | 7.4, 23, 27, 28 |
| **R-INT-1** | **Phase 8 gives the numbers up.** Extension versions are taken in merge order: this phase takes the next version of `kingres_shard` after what is merged, 0.11 (the tree has 0.10); phase 8 takes the next at its own merge and gates on its own objects, not on a version number. | 23, 27 |

## Contents

1. Scope, decisions, what the phase does not do
2. Facts checked
3. How a clone is made: the shape of the whole
4. The rules: mechanism and test
5. Data model (system database)
6. Settings
7. What a copy carries, and what each part of it becomes
8. The quiet state of a database: close, check, copy, open
9. The closure record and its recovery
10. Clone with data
11. Clone as a template (structure only)
12. Snapshots of a database
13. Going back to a snapshot of a database
14. Snapshots of a table
15. Going back to a snapshot of a table
16. Space, strategy and the file system probe
17. REST contract draft
18. Internal API
19. Tasks
20. Console
21. kingres-cli
22. Alerts, metrics, audit, roles
23. Upgrade and mixed versions (23.1 in a container)
24. Relation to phases 20, 22 and 24 (24.1 the code they reuse, by name)
25. Failure modes
26. Tests
27. Build order and taking turns
28. Open points
29. Differences from the roadmap text
30. Choices taken at the implementation

## 1. Scope, decisions, what the phase does not do

**Scope.** Three parts, one phase: (1) the clone of a database, as a template (structure) or with its data, from the console and `kingres-cli`; (2) the
snapshot of a database, kept on the same servers, and going back to it; (3) the snapshot of one table, ordinary, reference or distributed, and going back.
Everything is off until an administrator switches it on and each part has its own switch (rule 1, section 6).

**Decisions implemented.** The decisions C-a to C-n of the owner (2026-11-30, the table above) are built as decided. Three differ from what this design had recommended and
were changed in it: C-d (the administrator chooses at each going back, sections 13, 17, 20, 21), C-j (no automatic expiry of the kept state, sections 6, 12.4, 22) and C-n (both extension
functions are added, sections 7.4, 15.3, 23).

**What the phase does not do.**

- **It is not a backup.** A snapshot lives on the disks of the servers that hold the database; a lost disk or server takes the snapshot with it. Copies that
  survive the servers are phase 22. A snapshot of a database that is too large to copy is a restore point of phase 22 (roadmap text).
- **No copy of a live database while it is written to.** PostgreSQL copies a database only when nobody else is connected to the source (fact P2), so every
  clone with data and every snapshot of a database **closes the source** for the length of the copy, on every shard group at once (section 8). There is no
  online variant in this phase; the logical way (a copy while the source stays in use) is sketched in section 10.5 as the later step C-a names, and it
  inherits the refusals of the import (fact R22).
- **No core patch** ([ADR 0001](../adr/0001-thin-fork-with-extensions.md)), no new privilege of the control plane, no capability, no root helper, no
  extension that duplicates a job of KingresDB, no change of a running instance by a reload (rule 12).
- **No point-in-time copy.** A snapshot is the state at the moment the source was closed and no other. PostgreSQL has no global snapshot and neither has
  KingresDB ([phase8-atomic-visibility.md](phase8-atomic-visibility.md) gives atomic visibility, not a global snapshot).
- **No automatic snapshots** on a schedule or before an upgrade: every snapshot is taken by an administrator's request. (A schedule is a later increment; the
  record has a `kind` column that has room for it.)
- **No clone of a shard group, of a server, or of the system database `kingres_system`.** The names `postgres`, `template0`, `template1` and `kingres_system`
  are refused as source and as target (`protectedDB`, `databases.go:39`).
- **No clone and no going back for a database that has the ledger extension installed**, an empty ledger included (section 7.4), by decision C-c, and C-n does not change that in this release (section 7.4). This narrows what the owner asked.
- **No cheap copy of a table.** PostgreSQL shares blocks only for a whole database (and only on a file system that can); a table snapshot is a full copy
  (fact P5, roadmap text).

## 2. Facts checked

### 2.1 PostgreSQL (18.7 in this tree; the variant of 19 read with `git show origin/kingres-19:<path>`)

| # | Fact | Where it was read |
|---|---|---|
| P1 | `CREATE DATABASE ... STRATEGY` takes `wal_log` (the default) or `file_copy`; any other value is an error. The documentation says `WAL_LOG` is the most efficient for a small template and `FILE_COPY` writes one small WAL record per tablespace but forces a checkpoint before and after. 19 has the same two values. | `src/backend/commands/dbcommands.c:741` (default), `:1029-1043` (parse); `doc/src/sgml/ref/create_database.sgml:124-145`; 19: `dbcommands.c:1045-1053` |
| P2 | **Both strategies** need the source to have no other backend and no prepared transaction: `createdb` calls `CountOtherDBBackends(src_dboid, ...)` before it chooses the strategy and raises "source database is being accessed by other users" (SQLSTATE 55006). The call counts every process of the database, background workers included, and counts a prepared transaction as a process with `pid == 0` (it sets `npreparedxacts`). It **waits up to 5 seconds** (50 tries, 100 ms apart), sending SIGTERM to autovacuum workers it finds, and then gives up. | `dbcommands.c:1396-1412`; `src/backend/storage/ipc/procarray.c:3732-3819` (`:3763` the tries, `:3787-3790` the prepared count, `:3811-3812` SIGTERM); 19: `dbcommands.c:1416` |
| P3 | `createdb` takes `ShareLock` on the source database object (so that two copies from one template can run together), held to the end of the statement; a **new connection** to the source takes `RowExclusiveLock` on the same object in `InitPostgres`, which conflicts, so while a copy runs a client that connects to the source **waits** at the lock (it is not refused); only after the lock does it meet the `datallowconn` check. | `dbcommands.c:985-995`; `src/backend/utils/init/postinit.c:1046-1058` (the comment there says the order avoids a deadlock with `CountOtherDBBackends`), `:361` (`datallowconn` refuses everybody, superusers too, except a background worker that asked to override), `:1130` (the backend is in the process array) before `:1188` (`CheckMyDatabase`) |
| P4 | `FILE_COPY` makes an immediate, forced checkpoint **before** the copy (flushing every dirty buffer of the instance, `CHECKPOINT_FLUSH_ALL`) and another **after** it, copies the directory of each tablespace with `copydir`, and writes one WAL record per tablespace (`XLOG_DBASE_CREATE_FILE_COPY`). `WAL_LOG` reads every block of every relation of the source through the shared buffers with a bulk-read ring and writes every copied block to the WAL, takes no checkpoint, and forgets the copy's buffers and sync requests if it fails. | `dbcommands.c:551-640` (first checkpoint `:573`, record `:621-633`), `:672-678` (second checkpoint), `:148-540` (`CreateDatabaseUsingWalLog`: `:282-283` the ring, `:524-536` the record), `:1636-1660` (failure callback) |
| P5 | `file_copy_method` is `PGC_USERSET` (a session may set it), default `copy`; the value `clone` exists only in a build whose platform has `copyfile(COPYFILE_CLONE_FORCE)` (macOS) or `copy_file_range` (Linux, FreeBSD). It affects `CREATE DATABASE ... STRATEGY=FILE_COPY` and `ALTER DATABASE ... SET TABLESPACE` and **nothing else**; `WAL_LOG` never calls `copydir`. On Linux `clone_file` loops over `copy_file_range(src, dst, 1 MiB)` and **does not check** that the file system shared the blocks: where it cannot, the kernel does an ordinary copy inside the kernel and the call still succeeds (general knowledge, F1). 19 has the same. | `guc_tables.c:496-500` (the enum entry under `#if`), `:5299-5305`; `src/backend/storage/file/copydir.c:34`, `:86-89`, `:238-294`; `doc/src/sgml/config.sgml:2388-2416`; 19: `copydir.c:272`, `guc_parameters.dat:1094-1099` |
| P6 | A **standby** replays `XLOG_DBASE_CREATE_FILE_COPY` by removing the target directory if it exists, flushing the buffers of the source, and calling `copydir` **with the standby's own `file_copy_method`** (the setting of the primary's session is not carried). The startup process does the whole copy before it replays anything after the record: replication lag grows by the copy time, and with `synchronous_commit = remote_apply` every commit that waits for replay waits too. A `WAL_LOG` copy reaches the standby as block records instead (full WAL volume, replayed at the speed of the WAL). | `dbcommands.c:3310-3388` (`:3375` the `copydir`) |
| P7 | What `CREATE DATABASE` does **not** copy: the ACL of the database (`datacl` is set NULL on purpose), the comment of the database, the per-database and per-role settings (`pg_db_role_setting`, keyed by database oid, removed by `dropdb` with `DropSetting`), the connection limit (the statement's own, default -1), the owner (the statement's). It copies `datfrozenxid`, `datminmxid` and `datcollversion` of the source and the role dependencies (`copyTemplateDependencies`). A source that is not `datistemplate` may be copied only by a superuser or its owner. A copy of any database but `template0` needs the **same encoding, collation and ctype**. | `dbcommands.c:1017-1026`, `:1181-1215`, `:1466-1486` (`datacl` NULL `:1481-1486`), `:1507`, `:1806` |
| P8 | `ALTER DATABASE ... RENAME` takes `ACCESS EXCLUSIVE` on the database object, needs ownership and `CREATEDB`, refuses the current database, and needs **no other backend and no prepared transaction** (the same `CountOtherDBBackends`). | `dbcommands.c:1902-1976` |
| P9 | A regular backend of a non-superuser is refused when the database has `datconnlimit >= 0` and the count is over it; a **superuser and a background worker are not counted against the limit**. So `CONNECTION LIMIT 0` closes a database to every ordinary role at once, atomically, and leaves it open to superusers and workers; `ALLOW_CONNECTIONS false` closes it to everybody but a worker that asks to override. | `postinit.c:386-400`, `:361`; `procarray.c:3633-3658` (`CountDBConnections` counts regular backends of the database, the connecting one included, not prepared transactions) |
| P10 | The autovacuum connects to a database **ignoring `datallowconn`** and, for a database that does not accept connections (or is a template), uses freeze ages of zero (it freezes every tuple it can). So a closed database is vacuumed for wraparound and its files change (hint bits, freezing) although nobody uses it. | `src/backend/postmaster/autovacuum.c:1565-1580`, `:1930-1950` |
| P11 | A logical replication slot belongs to **one database** (`ReplicationSlotPersistentData.database`); `DROP DATABASE` refuses a database with an **active** slot (SQLSTATE 55006). A slot, a subscription and the progress of a publication are not part of the files that are copied. | `src/include/replication/slot.h:73-76`; `dbcommands.c:1749-1757` |
| P12 | A prepared transaction can be committed or rolled back only from a session of **its own database** and holds its locks and the database in use until then. | P2 (it is counted as a process); `internal/ops/dbimport_guard.go:143-146` (the project's own note) |
| P13 | `CREATE DATABASE` cannot run in a transaction block; a failed copy removes the directories it made (`remove_dbtablespaces`) but a crash between the copy and the commit leaves a directory that is not in `pg_database`. | `dbcommands.c:1536-1570`, `:1636-1665` |

### 2.2 File systems and kernels (general knowledge, **[Needs verification]** by T1 to T3 on the supported platforms)

- **F1.** `copy_file_range` can share extents (a reflink) on XFS created with `reflink=1` (the default of current `mkfs.xfs`), on Btrfs, and on OpenZFS from 2.2
  with block cloning enabled (some 2.2 releases had it switched off by default after a bug); it falls back to a copy inside the kernel on ext4, which has no
  reflink. On NFS version 4.2 the copy can be done by the server (a server-side copy that is fast but not necessarily shared blocks). The `ioctl(FICLONE)` call
  succeeds only where the extents can really be shared and fails with `EOPNOTSUPP`, `EINVAL` or `EXDEV` where they cannot: it is the test that the probe of
  section 16 uses.
- **F2.** After a reflink copy a block is shared until one side writes to it; the writer then gets a new block (copy on write). Free space on the file system
  does not drop at the copy and drops as the two databases diverge, and `df` cannot tell how much of the used space is shared. Where the copy is cheap in time
  and space at the start, **the space check must still assume the worst case**, because a source that is rewritten (a `VACUUM FULL`, a heavy update, the
  autovacuum of the closed copy: P10) unshares everything.
- **F3.** The standby is on another server and has its own file system: the primary may share blocks and the standby may not (it replays by P6 with its own
  setting). The design treats each instance on its own file system.

### 2.3 This repository

| # | Fact | Where it was read |
|---|---|---|
| R1 | `database.create` has the steps "Create the database", "Install the extensions", one step per other server, "Record the settings". `createDB` runs `CREATE DATABASE <name> OWNER <owner> TEMPLATE template0 ENCODING ... CONNECTION LIMIT ...`: always from `template0`, no strategy, no `file_copy_method`; it is not an error when the database exists. | `kingres/control-plane/internal/ops/databases.go:86-99`, `:294-313` |
| R2 | The steps for the other servers are made from the list of **other active servers at the time of the request** (`Servers` of the task input, `o.others` at prepare). Each step calls `Fanout.Apply(server, "database.create", params)` and, for a sharded database, `Fanout.Register`. On the other server `ApplyLocal` creates the database and installs the extensions **except** `kingres_shard`, which the leader installs through `kingres.add_node` in `Register`. `installExtensions` on the leader installs `kingres_shard`, calls `kingres.init_cluster(host, port)` when the catalog has no node, then the ledger and the analytics extensions. | `databases.go:52-54`, `:193`, `:316-346`, `:663-675`; `fanout.go:90-104`, `:191-200`; `internal/membership/fanout.go:43-45`; `membership/add.go:715-748` |
| R3 | A server that joins later registers every sharded database (`stepAddRegister`) and receives `POST /globals/apply`, which creates the databases that `CollectGlobals` lists. `CollectGlobals` lists only `NOT datistemplate AND datallowconn` databases, with their extensions and the database-level settings (`pg_db_role_setting` with `setrole = 0`). `importdb.ListSQL` uses the same filter. A database with `datallowconn = false` is therefore **not listed, not replicated to a new server, and not shown** by any code that uses these two lists. | `membership/add.go:752-785`; `internal/cluster/globals.go:101-142`; `internal/importdb/` (`ListSQL`) |
| R4 | The registry of a database is one row of `kingres_cp.database_setting` (`database_name`, `sharding_enabled`, `bucket_count`, `durability`, `ledger_mode`, `ledger_digest_interval`, `created_at`, `created_by`, and since 0035 `approx_enabled`, `approx_count_distinct`, `approx_error_rate`). The durability is **not** in the files of the database: it is `ALTER DATABASE ... SET synchronous_commit` (a `pg_db_role_setting` row, P7). | `databases.go:378-406`, `:444-450`; `sysdb/migrations/0001_init.sql:28-37`, `0035_approx_aggregates.sql` |
| R5 | A setting only ever goes on: `UpdateDatabase` refuses to turn sharding off (409 `immutable_field`) and the ledger off, and `bucketCount`, encoding and locale are fixed at creation. | `databases.go:549-551`, `:560-566`; `kingres/api/openapi.yaml` (`createDatabase` description) |
| R6 | `dropDB` runs `DROP DATABASE IF EXISTS ... WITH (FORCE)` and tries again up to six times on 55006 (a session that connects between the end of the sessions and the drop); the final step of `database.drop` deletes the settings row, and the first step ends the publication of the ledger (the `chain-retired` events). | `databases.go:100-112`, `:485-526` |
| R7 | The per-server steps reach **one instance**: `ServiceConn(ctx, "postgres")` goes to `ConnectID()`, the map group primary when this server runs it, else the first writable instance. A server that runs two primaries after a failover is not covered by `database.create` today (the step never names the second one). A standby gets the database through physical replication of the primary's `CREATE DATABASE`. | `internal/cluster/roles.go:280-287`; `ops/databases.go:294-299` |
| R8 | The import builds, with the service role, a database under a private name (`kingres_import_<task id>_<nonce>`, a marker comment `kingres-import:<...>`, owned by the service role, `REVOKE ALL ... FROM PUBLIC` right after the creation) and, at the end, renames it on every server: a rename first rolls back the prepared transactions of the database and ends its sessions in a loop (40 tries) until `ALTER DATABASE ... RENAME` works; a database at the final name that carries the task's marker and is owned by the service role is the task's own earlier rename (a repeated step succeeds); the importing role becomes the owner and PUBLIC gets `CONNECT` only in a last step, after the commit point. `withdrawLocal` revokes `CONNECT` from PUBLIC, the owner and every other role, ends sessions until two rounds find none, and rolls back prepared transactions. | `ops/dbimport_steps.go:172-210`; `dbimport_service.go:813-880`, `:923-960`; `dbimport_guard.go:82-170` |
| R9 | The task engine: `Step` has `Irreversible`, `Interruptible`, `NonIdempotent`, `Recover`; `Definition` has `Dynamic`, `OnFail` (runs after failed or canceled, not after an interruption), `Cancellable`, `Committed` (a task that passed its point of no return, recorded in `Task.Mark`, is **paused instead of failed or cancelled**, with a note, and an operator may resume it; the `OnFail` hook does not run for it) and `CanceledNote`. `Submit`, `RunNow`, `Cancel`, `Resume`, `SubmitHeld` exist; one unfinished task per `(subject type, subject id)` is enforced by a unique index. | `internal/task/task.go:366-420`, `:613`, `:638`, `:693`, `:777`, `:1382`; `sysdb/migrations/0001_init.sql:22-26`; `ops/databases.go:147-177` (`StartTask`) |
| R10 | The exclusions of tasks are triggers on `kingres_cp.task` under one advisory lock (`kingres_cp.lock_operations`), each a function of its own and each checking only a task that becomes active. Migration 0016: a failover is refused while `database.create`, `database.drop` or `table.distribute` is unfinished and the reverse. Migration 0045: `database.import` excludes a rebalance, `server.add`, `server.remove`, `server.leave` and is excluded by them, **and does not exclude a failover**. Migration 0046 states the principle: "a failover is never refused for a preload task ... they are what keeps the cluster available". | `sysdb/migrations/0016_*.sql`, `0041_*.sql`, `0045_import_exclusion.sql`, `0046_preload_task_exclusion.sql` |
| R11 | `api/README.md` says each task kind has exactly one subject type, that `database.export` and `database.import` allow one unfinished database task per database (and refuse a table task of the database while they run, and the reverse), that a conflicting second request is 409 `operation_in_progress`, and that `AuditEvent.action` is the closed enum `AuditAction` of operation ids. | `kingres/api/README.md:130-180`, `:222-230` |
| R12 | Free space is known only for the server that asks: `diskFreeOf` answers `known = false` for every other server, and the check of the import (`o.DiskFree`) is **skipped** for a server whose space is unknown. There is no internal call that reports the free space or the file system of another server. | `cmd/kingresd/diskfree_linux.go`; `ops/ops.go:117`; `ops/dbimport.go:573-580`; `ops/tablelife.go:160-161` |
| R13 | `kingres.create_restore_point(name)`: raises a barrier on every primary (a transaction about to prepare its remote writers waits), waits until the distributed transactions between their first `PREPARE TRANSACTION` and the end of their second phase are zero on every node, makes the restore points, lowers the barrier. The barrier is raised by `kingres.internal_restore_barrier('on', ttl_ms)` (superuser, returns a generation and the number in flight), read by `'state'` and lowered by `'off'` with the generation; it **belongs to the backend that raised it** and falls when that backend ends or aborts, and expires by itself after `2 x node_timeout + 10` s. "Transactions whose second phase failed or was deferred are over for the barrier; their prepared transactions are in the restored state." | `contrib/kingres_shard/README.md:3807-3849`; `kingres_shard--0.10.sql:3477-3490`, `:4836-4930`; `src/ha.c:876-925`, `:845-865` |
| R14 | The catalog (`node`, `colocation`, `dist_table`, `bucket_map`, `map_version`, `dist_partition`, `dist_schema`, `sharding_settings`) is authoritative on the map group primary and **a copy of it is in every node's copy of the database**; the node-local tables (`dtx_log`, `dtx_applied`, `pending_node`, `cluster_secret`, `bucket_move`, `bucket_split`, `move_marker`, `table_operation*`, `table_old_copy`, `add_node_progress`, `local_node`) are in the database too and never synchronised. `kingres.node` holds `host`, `port`, `group_id`, `role`; the catalog term in `map_version` is raised by every `promote_node`, a node refuses a catalog push of an older term (`KS002`), and a node that holds a catalog for a group whose primary has changed since is wrong about who the primary is. | `contrib/kingres_shard/README.md:65-85`, `:597-605`, `:3459-3480`; `kingres_shard--0.10.sql:103-117`, `:168-172`, `:998-1006` |
| R15 | The cluster secret is a row of `kingres.cluster_secret` **inside the database** (so a physical copy carries it). The token of a node-to-node session is `HMAC-SHA-256(secret, "kingres-forward-v2" NUL role NUL database NUL target node id)` computed from `get_database_name(MyDatabaseId)` at connection time: "a copy of the database made under another name (`CREATE DATABASE ... TEMPLATE`) cannot make tokens for the original. A copy under the same name has the secret, and is ended by the rotation." `kingres.rotate_secret()` (map group primary, superuser) replaces the secret on every active primary of the database in one two-phase transaction and refuses while a distributed transaction with a valid tag is prepared. | `README.md:1205-1216`, `:3406`; `src/forward_auth.c:152`, `:237`; `src/node_conn.c:621`, `:2447`; `kingres_shard--0.10.sql:1098-1107` |
| R16 | Utility statements on a distributed or reference table are propagated to every node in one two-phase transaction from the map group primary: `ALTER TABLE` (listed forms), `CREATE INDEX`, `DROP TABLE`, **`TRUNCATE`** (a single table), `GRANT`, `COMMENT`; `LOCK`, `VACUUM`, `ANALYZE` are local; triggers, rules, policies on a distributed table are refused and so is a trigger on a reference table; a write while `session_replication_role` is not `origin` is refused when it must reach several nodes; a foreign key from an ordinary table to a distributed table is refused. An `INSERT ... SELECT` whose target and source are colocated is shipped whole to every group. | `README.md:1300-1348`, `:1438`, `:1960-2020` |
| R17 | The online table operations swap by **moving the old table to the schema `kingres` as `kingres_old_<oid>`** and giving the shadow its name, and must carry by hand everything that depends on the table object: sequences, owner, privileges, comments, foreign keys (added `NOT VALID`), dependent views (a blocker `dependent_object` for undistribute), storage parameters; the old copy stays `table_cleanup_delay` (ten minutes by default) and the operation needs up to three times the table's size at its peak. A bucket move moves the colocated tables of a group together. | `README.md:628-760`, `:942-1032`, `:756-802` |
| R18 | The ledger: one chain per shard group, in the database; `kingres.ledger_chain` has one row whose `chain_id` (32 random bytes) is written **when the extension is created**; a template copy "has the same chain identity ... The extension does not build a new identity for a clone"; the ledger tables are protected from every write that does not come from the extension's own code (a superuser may write with `kingres_ledger.allow_manual_write`, the recovery procedure's tool); `TRUNCATE` of a ledger table is refused; there is **no function that turns a ledger off or converts a ledger table back**; `DROP EXTENSION` is refused by the guard. | `contrib/kingres_ledger/README.md:1363-1371`, `:1631-1635`, `:1020-1060`; `kingres_ledger--0.1.sql:89-95`, `:344-347`; `guide/limitations.md:62-66` |
| R19 | The publication of the ledger keys a chain log by its origin `<prefix>/c/<chain_id>/e<epoch>`; `CreateLog` "returns the one that exists with this origin (a repeated step); a row for the same chain or database that is open under another origin is `ErrConflict`"; one open chain log per chain (`ledger_log_open_chain`). A restored database that holds less than what was published is **refused** (the publisher signs nothing and raises the critical alert `ledgerSignerUnavailable`) until `acknowledgeLedgerDivergence` starts a new epoch. "A physical clone of a database shares `chain_id` until the two diverge." | `internal/ledgerpub/store.go:118-122`; `sysdb/migrations/0031_ledger_publication.sql`; `docs/design/ledger-phase7.md:488-505`, `:1596-1670` |
| R20 | The extensions' background workers skip a database that does not accept connections: the launcher of `kingres_shard` (recovery, deadlock detector, resumption of moves and operations) and the launcher of `kingres_ledger` both test `!db->datallowconn \|\| db->datistemplate`, and their workers connect with flags 0 (no override). | `contrib/kingres_shard/src/recovery.c:1336`, `:1431`, `:1585`; `contrib/kingres_ledger/src/worker.c:542`, `:725`, `:953` |
| R21 | The policies of time partitioning (phase 12) live **in the user database** (`kingres_timepart`); the control plane keeps only `kingres_cp.partition_run_task` (`database_name`, `run_id`, `task_id`). The import carries a policy with `enabled = false`. Phase 20's warm policy is a row of the control plane that names the table by database, schema and name and keeps `bound_database_oid` and `bound_table_oid`; a policy whose table now has another oid is `tableChanged` and is left only by an administrator. | `sysdb/migrations/0036_partition_run_task.sql`; `docs/design/data-export-import.md:1010-1016` (step 12); `docs/design/memory-warmup-phase20.md` section 5 |
| R22 | What phase 14 offers: an export has **no structure-only mode** (the archive always has data), runs only with `dataTransfer.enabled` (off by default) over TLS, refuses a database that uses event triggers, rules, policies, publications, subscriptions, extended statistics, collations, unlogged tables or large objects (without an acknowledgement), and the import accepts only the statements `pg_dump` writes by a grammar that **refuses `CREATE FUNCTION`, `CREATE TRIGGER`, `GRANT`, `CREATE POLICY`, `CREATE RULE`, `DO`**, run as the importing role, never as the service role. | `docs/design/data-export-import.md:705-726`, `:965-1016`; `guide/limitations.md:53` |
| R23 | The other database settings of the control plane: `kingres_cp.config_value` rows with `level = 'database'` (the parameters set per database); `database_setting` (R4); the rows keyed by `database_name` of the ledger (`ledger_log`, `ledger_digest_view`, anchors, bundles, client keys), of the rebalance and of the transfer. | `sysdb/migrations/0007_config.sql:7-12`, `0003`, `0008`, `0031`-`0034`, `0042` |
| R24 | The internal API is a closed table of calls with a policy each; `POST /apply` (leader only) runs a closed set of operation kinds with structured parameters on one server, and `POST /exec` (leader only) runs one read-only statement. A call that is not in the table does not exist. | `internal/internalapi/internalapi.go:75-200`; `ops/fanout.go:51-165` |
| R25 | The contract: a long operation answers 202 with a `Task`; each task kind has one subject type; audit actions are operation ids of a closed enum; a role is checked by `x-required-role`; the CLI describes a command by `{Name, Op, Args, Flags, Async, Confirm}` and a test (`coverage_test.go`) checks that every operation has a command or is listed as without one. | `api/openapi.yaml:1502-1572`; `internal/cli/commands.go:77-88`; `internal/cli/coverage.go` |
| R26 | **The failover and the standby registration follow the catalog of every database that accepts connections, and only those.** `importdb.ListSQL` is `NOT datistemplate AND datallowconn`; `catalogDatabasesOf` takes its names from `importdb.List`, opens each as the service role and **returns an error for any failure but 3D000**; `targets` and `catalogFollows` of the failover promote the group in the catalog of every listed database only, `registeredEverywhere` refuses the next failover (409 `cluster_inconsistent`) when a standby is not registered in a listed database, and a `targets` error after the point of no return ends in `targetsPause` (`failoverBlocked`, critical). The standby registrar uses the same list. A live database with `datallowconn = false` would therefore be **skipped** by these walks (its catalog stale afterwards) or, when sealed between the listing and the connection, would make the walk fail. The design never seals a live database (section 8). | `internal/importdb/importdb.go:33-50`; `cmd/kingresd/failover.go:1255-1297`; `internal/failover/steps.go:1353-1385`, `:1408-1480`, `:1913-1940`; `cmd/kingresd/ha_standby.go:69` |
| R27 | **The import already guards the catalog of a database that is renamed into the client's name.** `checkImportCatalog` compares the private database's `kingres.node` rows (by host and port: its node ids are its own) with the system database's copy, refuses while a failover or a planned switchover is unfinished (`failoverUnfinishedSQL`), and is **run again after every server has the final name** (`recheckImportCatalog`), where a difference or an unfinished failover **reverts the renames** and fails the task, retryable; the stated reason is that "the database that is renamed is the database of the client from then on, and nothing follows its catalog afterwards but the next failover, which then expects the old primary". The import does not exclude a failover. | `internal/ops/dbimport_catalog.go:20-25`, `:130-132`, `:137-150`, `:189-252`, `:298-318`; tests `dbimport_catalog_test.go` |
| R28 | The guard of the ledger refuses **`UPDATE` and `TRUNCATE` of the ledger tables for everybody**, `kingres_ledger.allow_manual_write` included (it allows `INSERT`, and `DELETE` only on `ledger_tx` and `ledger_digest`); the one `UPDATE` the capture trigger lets through is the signature policy of `ledger_table`. The row of `kingres.ledger_chain` therefore cannot be changed, so a copy cannot be given a new chain identity by SQL. | `contrib/kingres_ledger/README.md:2008-2015`; `src/guard.c:559-572`; `src/capture.c:709-770`; `kingres_ledger--0.1.sql:343-348` |
| R29 | A planned switchover is refused when the standby cannot replay the old primary's mark within `MarkWait` (10 s, `CodeStandbyBehind`); a failover waits for the standby to apply what it received. A standby that is replaying a `FILE_COPY` record applies nothing else until the copy is done (P6). | `internal/failover/switchover.go:319-333`; `src/backend/commands/dbcommands.c:3310-3388` |
| R30 | The listings that the console and the checks use all filter `datallowconn` (the store's `listDatabases`, `CollectGlobals`, the monitor, the extension preload, the partition backend, the config time check, the catalog reader). With no live database sealed this filter keeps listing the closed source, which is what the console needs; a snapshot (`datallowconn = false`) stays out of every list. | `internal/store/pgstore/databases.go:46`, `catalog.go:205`; `internal/cluster/globals.go:115`; `internal/monitor/runner_checks.go:46`; `internal/ops/ext_preload.go:1116`, `partition_backend.go:30`; `internal/pgconfig/time.go:219` |
| R31 | A remote session is flagged as lost for the transaction only when it wrote as a user or the isolation uses a transaction snapshot; a session that carries only a lock at `READ COMMITTED` can be closed and replaced without the transaction knowing. | `contrib/kingres_shard/src/node_conn.c:1174-1186`, `:2622-2633`, `:3549-3560` |
| R32 | The extension's blocking calls take node locks with short waits and a refusal on long holders, never queueing on one node while holding another (the reason is in the README's "Waiting" paragraph). | `contrib/kingres_shard/src/bucket_move.c:1342-1356`, `:1520`, `:1643`; `README.md` "Waiting" |
| R33 | `pg_upgrade` refuses an installation that has a non-`template0` database that does not accept connections. | `src/bin/pg_upgrade/check.c:1150-1210` |

## 3. How a clone is made: the shape of the whole

A database of a cluster is **one database per shard group** (R14): the map group primary holds the catalog and the rows of its buckets, every other primary
holds a copy of the catalog and the rows of its buckets, and every standby of each group holds a physical copy of its primary. A clone is a copy **on every
primary at the same moment**, made so that the copies belong together. The shape the design chose, and why:

1. **Close the source to clients on every group** (section 8): `CONNECTION LIMIT 0`, sessions ended, in-doubt transactions resolved, no prepared transaction and no
   other session left. **The source is never marked as not accepting connections** (R26): the failover and the registration of standbys must still be able to open it.
2. **Copy on every group in parallel** with `CREATE DATABASE <private name> TEMPLATE <source> ... STRATEGY ...` (P1, P5), in the connection of the service
   role to the `postgres` database, with the new database closed to clients from its first instant (`CONNECTION LIMIT 0` and a marker comment: P9, R8). The standbys
   copy by replaying the primary's record (P6).
3. **Open the source again** on every group as soon as every copy exists (or as soon as any copy failed and the others were removed).
4. **Make the copy new** (section 7): a new secret, the registry row, the policies off, no leftovers of the source's table snapshots, and **the check of its
   catalog against the system database's** (R27).
5. **Give it its name and open it**: the private name becomes the final name on every group by a rename (R8); the catalog is checked **again** after the last rename
   and the renames are reverted on a difference or an unfinished failover (R27); only then, after the point of no return, PUBLIC and the owner may connect.

This is a cousin of `database.import` and reuses its machinery on purpose (a private name, a marker, a closed door, a rename that can be repeated, the catalog check
and its revert, a point of no return in `Task.Mark`), because that machinery has been through reviews and faults. It differs where the source of the data differs: the
import's data comes from a file written by someone else (so it runs as the importing role under a grammar), a clone's comes from a database the administrator already
has (so the copy is a statement of PostgreSQL on files, and **no SQL text of the source is ever run as the service role**: section 7.5).

**A failover is never held up by a clone, and it goes first.** The clone does not exclude a failover (R10, migration 0046). While the copy runs, a failover's follow-up
of the source's catalog opens a new connection, which queues on the database lock until the copy ends (P3), so the task **watches for a failover or a switchover
every second** (the system database's task table, `failoverUnfinishedSQL`) and, on seeing one, cancels the copy (`pg_cancel_backend`; PostgreSQL removes the half copy, P13),
reopens the source and ends as failed with `layout_changed`. The delay a failover can suffer from the clone is therefore **one second plus the rollback of the half copy**
(seconds), not the length of the copy; it is bounded and tested (T7, T27). The one delay that no task can remove is a standby that is replaying a copy (R29,
section 8.5), which the plan bounds.

**Why not a barrier (as `create_restore_point` has) instead of closing the source?** The barrier stops the second phase of distributed transactions from
being half done at an instant; it does not make the source quiet, and PostgreSQL will not copy a database that has a session (P2). The only way to copy files
is to have no session, and when no session exists anywhere no distributed transaction can be in flight: closing the source to clients on every group **before any
copy starts** gives the atomic cut that the barrier gives, at the price of the outage. The barrier has a place in section 14, where a table is copied while its
database stays open.

**What the closure costs.** The source database is unavailable to every client, on every server, for: the time to close it (seconds), plus the time of the
**slowest** group's copy, plus the time to open it. Where the file system shares blocks (F1) a copy is a metadata operation: seconds. Where it does not, a
copy of S bytes takes S divided by the disk's write speed on each group, in parallel across groups (every group copies its own share), and `FILE_COPY` takes
two immediate checkpoints on every instance that copies (P4), which also slows the other databases of that instance. The plan screen says the estimate before
the administrator confirms (section 16); the setting `clone.maxClosedSeconds` stops a copy that takes longer (section 8.4).

## 4. The rules: mechanism and test

Each rule is a property that the feature must keep, how it is kept, and the test that fails if it is not (section 26). The first six are the owner's standing
conditions applied to this feature; the others come from the facts.

| # | Rule | Mechanism | Test |
|---|---|---|---|
| 1 | **Off means off.** Clone, database snapshots and table snapshots have a switch each (section 6), all off in a new and in an upgraded cluster. With a part off there is no task of it, no session, no statement, no closure and no scheduler job; every operation that would start one answers 403 `clone_snapshot_disabled`. Reading what exists, deleting a snapshot, reopening a closed database and the settings are **always** allowed (a snapshot must be deletable to free its space, a closed database must be openable). | The switch is read from `kingres_cp.cluster_setting` (key `cloneSnapshot`) **in the same transaction that submits the task** and again at the first step; an unreadable value refuses to start and closes nothing (the phase 20 lesson: nothing is cached in memory, a new manager leader acts on the stored value). No timer, no keeper loop exists in this phase except the expiry job of section 12.4, which reads the setting at every tick. | T19, T20 |
| 2 | **No closure without a record, and no record without a way out; a database is never left closed.** A source is closed only after a row of `kingres_cp.db_closure` names the task, the groups and the exact state to restore (connection limit, comment); **the closure is also stamped in PostgreSQL**: the database's comment is set to `kingres-closure:<task id>:<nonce>:<original connection limit>` for the length of the closure (a catalog row, replicated with its group, so it survives the loss of the system database's last rows), and the original comment is kept in the record. The way out is in `OnFail`, in `Cancel`, in a resumed task, in the startup scan of the leader (which also lists databases that carry a stamp and **have no row**, raises `databaseClosedStale` and offers the reopen) and in the manual `reopenDatabase` (section 9). The record is committed with `synchronous_commit = on` before the first change. | The record and the stamp are written first (a step of its own); the reopening step is idempotent; every path above calls the same function. | T6, T7, T29 |
| 3 | **A copy is made only from a source that is quiet on every group at once.** No group copies before every group has refused clients, has no session of any role (workers included) and no prepared transaction of the database, read again immediately before the statement; a prepared transaction is **never rolled back** (unlike the import, R8: its transaction may be half of a committed distributed one) but resolved by calling `kingres.recover_prepared_transactions()` **through the instance of every group** (it resolves the transactions that node originated, and any node can be an origin), and when it cannot be resolved in `clone.quietSeconds` the task stops and reopens (`in_doubt_transactions`). | Section 8: the ladder of the closure, the read of `pg_stat_activity` and `pg_prepared_xacts` per group, the retry of the copy statement when PostgreSQL still finds a backend (55006). PostgreSQL itself refuses the copy if a session remains (P2), which is the last line. | T3, T4, T5 |
| 4 | **One result on every group, or none.** The copy is made under a private name that only this task uses, with a marker; the name is registered and made final only after every group has its copy and the checks passed; a failure removes the private copy on every group (a copy that exists only on some groups is a failure of the task, never a result). A database is dropped by the task only if its name, its marker and its owner (the service role) all match. | Section 10; the marker as in `importdb.IsPrivate` (R8), generalised to the prefixes `kingres_clone_` and `kingres_snap_`; `OnFail` per server. | T6 |
| 5 | **A clone never shares an identity with its source.** It gets a new cluster secret (R15), no snapshot of a table, no warm policy, no run history, partition policies that are off (R21), no logical slot or subscription, and its ledger is dealt with as section 7.4 says (C-c). The target name must be new on every server. | The steps "Make the copy new" (section 7). | T8, T9, T15 |
| 6 | **The layout stands still while a copy exists half-made, and a failover goes first.** A clone or a going back is refused, not delayed, at the start and checked again before the copy and before the rename, while a bucket move or split, a rebalance, a table operation (`kingres.table_operations`), a schema move, an import, `server.add`, `server.remove`, `server.leave`, a **failover or a planned switchover** or another task on the database or its tables is unfinished (the second line is a read of the catalog of every group). The exclusion is by triggers on the task table in **both directions** for the layout tasks (like R10, migration 0045), and **never** against a failover, a restart of an instance or a configuration restart: those win. During the closure and the copy the task **watches the task table every second for a failover or a switchover** and, on seeing one, cancels the copy, reopens the source and fails (`layout_changed`): a failover is delayed by at most that second and the rollback of the half copy (section 3), and the source's catalog is followed by the failover as that of any open database (R26: the source is never sealed). | Migration `00NN` (section 5.4), the fingerprint (section 8.3), the one-second watch, the order of checks of the first step. | T10, T7, T27 |
| 7 | **Space is checked on every instance before anything is closed**, per server, for the instances that server runs (a standby copies too: P6), with a reserve; and the numbers are the worst case whatever the file system shares (F2). | Section 16: the internal call `POST /storage/report` (R12 is why it is new). | T1, T24 |
| 8 | **A snapshot is nobody's.** It is a database with `datallowconn = false`, owned by the service role, with a marker comment, under a name `kingres_snap_<id>_<nonce>`; no role can connect (P9), no worker starts in it (R20), it is not in any list (R3), and the control plane itself never connects to it: it is renamed, copied from and dropped through the `postgres` database. | Section 12. | T11 |
| 9 | **Going back replaces the live database under a closure, and loses nothing that the administrator did not confirm.** The administrator chooses at each going back (C-d): `swap`, where the live database and the snapshot trade names in one transaction per group, or `copy`, where a copy of the snapshot, made under the same closure, takes the live name and the snapshot stays, or `copyOpen`, the same copy made before the closure while the database is open (refused when any database uses `syncApply`). In all three the live state becomes a snapshot of kind `beforeGoBack`, so going back can itself be undone and nothing is lost until an administrator deletes that snapshot (it never expires by itself, C-j); **the catalog of the database that takes the name is checked against the system database's after the rename and before the database is opened, and the rename is reverted on a difference or an unfinished failover** (R27); the point of no return is the opening, recorded in `Task.Mark`. Refused when the topology (groups, primaries, nodes, catalog term), the settings or the extension versions differ from the snapshot's, when a logical slot ties the database, when the ledger extension is installed, or while a layout task is unfinished. | Section 13; `Committed`/`Mark` of the engine (R9); `checkImportCatalog` and `recheckImportCatalog` made generic (R27). | T12, T13, T28, T30 |
| 10 | **The properties of a database follow its name, the data follows the copy.** Owner, ACL, comment, connection limit, per-database and per-role settings (durability among them) are carried from the database that held the name to the one that takes it, because `CREATE DATABASE` does not copy them (P7). | Section 13.3. | T12 |
| 11 | **A table snapshot never changes the table's structure; a going back is one distributed transaction that takes the table's lock first, so that the kept copy is exact.** The data is reloaded under a lock; any error rolls back everything, on every group (the table is as it was). A table whose structure differs from the snapshot's, that holds code of a role that is not a superuser, that is a ledger table, that a foreign key references, or whose partitions no longer cover the rows is refused before a lock is taken. | Section 15; `TRUNCATE` and the colocated `INSERT ... SELECT` are propagated by the extension (R16); the first statement of the transaction takes `ACCESS EXCLUSIVE` on every node (15.3); the trust check of the import (`lockTrusted`, R8). | T17 |
| 12 | **The control plane gets no new privilege and runs no SQL it did not write.** Every statement is schema-qualified and typed with identifiers from `sqlx`; sessions in a user database are opened as the import does, through the schema trust check (`internal/extguard`); the `/apply` kinds are structured parameters, never SQL or paths; nothing of the source's own SQL (a dump, a definition) is run as the service role (section 7.5). No root helper, no capability: the probe of section 16 uses files below the instance's own data directory, which the service user owns. | Code review rule; the contract test of the internal API (R24). | T21 |
| 13 | **Every operation is audited and role-checked.** The operation ids are in the closed `AuditAction` enum; the roles are in section 22. | R25. | T21 |
| 14 | **Mixed versions are refused, not guessed.** A server that does not report the version that knows the new `/apply` kinds makes the plan answer 409 `servers_mixed_versions` naming it; no closure is made. | Section 23. | T26 |
| 15 | **Nothing restarts, fails over, reloads or reconfigures a running instance.** The strategy and `file_copy_method` are set in the **session** of the statement (P5: `PGC_USERSET`); the effective setting of each standby is read and shown, and never changed (16.2 and 16.3). | Section 16. | T1, T2 |
| 16 | **A database is opened only when its catalog names the primaries the system database names.** The check of the import (R27) is run on the private clone before the rename, again after the last rename, and for a going back after the swap; a difference or an unfinished failover reverts the names and fails the task, retryable. | `checkImportCatalog`/`recheckImportCatalog` generalised over the database and the revert. | T9, T28 |

## 5. Data model (system database)

One migration of `kingres_cp`, written `NNNN_p23_clone_snapshot.sql` (the number is taken at the merge). The switches and limits are **not** columns: they are one JSON document in the existing
table `kingres_cp.cluster_setting` under the key `cloneSnapshot`, validated in Go against the ranges of section 6 (the way phase 20 stores its own).

### 5.1 The snapshot of a database

```sql
-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp NNNN: snapshots of databases and of tables, the closure record, the clone history (phase 23).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.

CREATE TABLE kingres_cp.db_snapshot (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    database_name  text        NOT NULL,                 -- the database it is a snapshot of, by the name it had when it was taken
    label          text        NOT NULL DEFAULT '' CHECK (char_length(label) <= 80),
    kind           text        NOT NULL CHECK (kind IN ('manual', 'beforeGoBack')),
    state          text        NOT NULL CHECK (state IN ('creating', 'ready', 'failed', 'deleting', 'incomplete')),
    physical_name  text        NOT NULL UNIQUE,          -- kingres_snap_<id>_<nonce>: the database on every group
    marker         text        NOT NULL,                 -- the comment on the database: kingres-snapshot:<id>:<nonce>
    taken_at       timestamptz,
    taken_by       text        NOT NULL,
    task_id        bigint,
    expires_at     timestamptz,
    note           text        NOT NULL DEFAULT '' CHECK (char_length(note) <= 500),
    -- what the database looked like when it was closed (section 13.2: a going back is refused when the live state differs)
    topology       jsonb       NOT NULL DEFAULT '{}',    -- the stored fingerprint (8.3): groups, primaries, nodes (host, port, role), catalog term; NOT the map version
    settings       jsonb       NOT NULL DEFAULT '{}',    -- the database_setting row, the extensions with their versions, the bucket count
    sizes          jsonb       NOT NULL DEFAULT '{}',    -- bytes per group and per instance, as read at the copy
    closed_ms      integer,                              -- how long the source was closed for this snapshot
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX db_snapshot_database ON kingres_cp.db_snapshot (database_name, id DESC);
```

`state = 'incomplete'` is a snapshot whose copy exists on some groups and not on others after a failure that the cleanup could not finish (a server was down):
it is listed, cannot be gone back to, and can only be deleted (the delete task removes what exists).

### 5.2 The snapshot of a table

```sql
CREATE TABLE kingres_cp.table_snapshot (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    database_name  text        NOT NULL,
    schema_name    text        NOT NULL,
    table_name     text        NOT NULL,
    label          text        NOT NULL DEFAULT '' CHECK (char_length(label) <= 80),
    state          text        NOT NULL CHECK (state IN ('creating', 'ready', 'failed', 'deleting', 'sourceMissing', 'sourceChanged')),
    table_class    text        NOT NULL CHECK (table_class IN ('ordinary', 'reference', 'distributed')),
    snapshot_table text        NOT NULL,                 -- kingres_snapshot.t<id>_<nonce> in the same database
    rows_total     bigint,
    bytes_total    bigint,
    signature      text        NOT NULL,                 -- md5 of the ordered columns (name, type, generated, identity, collation) of the table at the snapshot
    bound_table_oid oid        NOT NULL,                 -- pg_class.oid of the table at the snapshot, read on the map group primary (as phase 20's bound_table_oid)
    colocation_id  integer,                              -- of the table at the snapshot (distributed)
    bucket_count   integer,
    taken_at       timestamptz,
    taken_by       text        NOT NULL,
    task_id        bigint,
    expires_at     timestamptz,
    note           text        NOT NULL DEFAULT '' CHECK (char_length(note) <= 500),
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX table_snapshot_table ON kingres_cp.table_snapshot (database_name, schema_name, table_name, id DESC);
```

### 5.3 The closure and the history

```sql
-- The record that a database was closed by a task and what to put back (rule 2). One row per database that is closed; a row per group holds the original state
-- (the ACL is never changed by a closure, so it is not recorded).
CREATE TABLE kingres_cp.db_closure (
    database_name  text        PRIMARY KEY,
    task_id        bigint      NOT NULL,
    reason         text        NOT NULL CHECK (reason IN ('clone', 'snapshot', 'goBack')),
    closed_at      timestamptz NOT NULL DEFAULT now(),
    deadline_at    timestamptz NOT NULL,                 -- clone.maxClosedSeconds after the closure started
    stage          text        NOT NULL CHECK (stage IN ('door', 'quiet', 'copying', 'copied', 'opening'))
);
CREATE TABLE kingres_cp.db_closure_group (
    database_name  text        NOT NULL REFERENCES kingres_cp.db_closure (database_name) ON DELETE CASCADE,
    group_id       integer     NOT NULL,
    instance_id    integer     NOT NULL,
    orig_connlimit integer     NOT NULL,
    orig_allowconn boolean     NOT NULL,
    orig_comment   text,                                 -- the database's own comment, replaced by the closure stamp (rule 2)
    state          text        NOT NULL CHECK (state IN ('open', 'door', 'quiet', 'copying')),
    PRIMARY KEY (database_name, group_id)
);

-- The history of clones: what was cloned from what, how, and how long the source was closed (for the console, the audit and the figures of section 16).
CREATE TABLE kingres_cp.db_clone (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source_name    text        NOT NULL,
    source_snapshot bigint,                              -- when the clone was made from a snapshot
    target_name    text        NOT NULL,
    mode           text        NOT NULL CHECK (mode IN ('data', 'structure')),
    strategy       jsonb       NOT NULL DEFAULT '{}',    -- per group: walLog, fileCopy, fileCopyClone
    closed_ms      integer,
    state          text        NOT NULL CHECK (state IN ('running', 'done', 'failed', 'canceled')),
    detail         text        NOT NULL DEFAULT '',
    task_id        bigint,
    created_by     text        NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    finished_at    timestamptz
);
CREATE INDEX db_clone_target ON kingres_cp.db_clone (target_name);
```

### 5.4 The exclusions

This phase adds **rows to the one shared exclusion matrix** of the integration plan and does not replace a shared trigger function in place. It writes a function and a trigger of its own, like
migrations 0041 and 0045 (R10), under `kingres_cp.lock_operations()`, checking only a task that becomes active. The codes are placeholders taken at the merge: `KX-P23-A`, `KX-P23-B`, `KX-P23-C`;
**`task.IsExclusionCode` is a closed switch of `KX001` to `KX009` (`internal/task/task.go:170-176`) and a code missing from it is an HTTP 500 in a failover resume**, so the three codes are added to it (or, as
the integration plan proposes, the switch is made to accept the class `KX` and digits once for every phase). The kinds are those of section 19. Two sets:

- `S`, the layout tasks and the tasks that stop or change instances or take a cluster-wide state: `rebalance`, `server.add`, `server.remove`, `server.leave`, `schema.distribute`, `schema.move`, `schema.undistribute`,
  `bucket.split`, `table.distribute`, `table.undistribute`, `table.alter`, `table.partition`, `database.import`, **`cluster.upgrade` (phase 19), `wal.move` (phase 20) and the cluster-wide kinds of phase 22 (`backup.run`,
  the scratch restore of a verification, `backup.restore.cluster` and `backup.restore.instance`: the names are phase 22's)**. A base backup that runs while a database is copied by files carries a copy that is
  being made, and a closure or a clone that runs while an upgrade restarts primaries or a WAL move stops an instance would lose its sessions; neither is a thing to try.
  **Two limits of the refusals of `S`, so that they hold up nothing a failover needs.** (a) `server.remove` and `server.leave` of a server that is **down** (the removal of a dead server after its failover, which phase 19 allows in its state `mixed`, phase 24 does not refuse and the operator of phase 21 performs) are in no row
  of this section: the closure does not depend on a server that has no instance running. (b) A task of this phase that is **paused** refuses a task of `S` only **while its closure row exists** (the database is closed or its reopen is not done, section 9); a paused task whose database is open holds nothing. `wal.move` stays in `S` for the whole cluster, and is refused both ways, because a database is on every group and a move of any server stops an instance that a clone copies; **phase 20 states the row on its side** (its exclusion table).
- `D(db)`, the tasks that **act in database `db` or in a table of it**, found by `subject_id` (`database/<db>`, `table/<db>/...`) or by the input field of the next paragraph: every `database.*` kind
  (`create`, `update`, `drop`, `approximateAggregates`, `export`, `import` by its final name, `clone` by its source, the snapshot kinds, `reopen`), every `table.*` kind of a table of `db` (`setStorage`,
  `export`, `import`, the snapshot kinds), `extension.*` of `db`, `partition.maintain` of a table of `db`, the ledger tasks of `db` (`ledger.verify`, `ledger.bundle.create`, `ledger.epoch.start`,
  `ledger.upgrade`), **`backup.restore.table` and `backup.restore.database` (phase 22: they load into a live database through the import path) and every `transfer.*` kind (phase 24: subject
  `transfer/<db>`, a walsender or an apply session in the database that the closure would end)**. The closure ends sessions (phases A and C) and a rename needs none, so a task that holds a session in the
  database would be killed by it; the plan refuses instead. A transfer's slot would keep WAL for the length of a closure (`clone.maxClosedSeconds`), which is a second reason.

**The input field.** Every task kind of this phase carries `database` (the database it acts in) in its task input, and `source` (a clone: the database that is copied; `database` is the new name),
`snapshot` (the id of a snapshot it uses or deletes), `schema` and `table` where they apply. One function, `kingres_cp.task_databases(task)`, returns the databases a task acts in from `subject_id`
and from `input->>'database'` and `input->>'source'`, and every exclusion of this section reads that function and nothing else. `task_one_active_per_subject` relates `database/<db>`, `transfer/<db>`
and `table/<db>/...` to nothing, so this function is the only thing that does. **This design relies on phases 22 and 24 naming the same field `database` in the input of `backup.restore.*` and `transfer.*`**
(the integrator checks both sides).

**The rows added to the matrix** (a refusal applies when the task named in the second column is pending, running or paused, to a task that becomes active):

| A task of this kind | is refused while | Code | Both directions |
|---|---|---|---|
| `database.clone`, `database.snapshot.create`, `database.snapshot.revert`, `database.reopen`, `table.snapshot.revert`, `table.snapshot.create` of a distributed or reference table | a task of `S` | `KX-P23-A` | yes, a task of `S` is refused with `KX-P23-B` |
| the same kinds, and `table.snapshot.create` of an ordinary table | another task of `D(db)` for **its** database (`source` for a clone, the subject for the others) | `KX-P23-C` | yes: a task of `D(db)` is refused while a closing task of that database is unfinished (`table.snapshot.create` of an ordinary table closes nothing and is refused only by a closing task of its database) |
| `database.snapshot.delete`, `table.snapshot.delete` | a `database.snapshot.revert`, a `database.clone` from that snapshot (`input->>'snapshot'`) or a `table.snapshot.revert` of that snapshot | `KX-P23-C` | yes |
| a failover, a planned switchover, an instance restart, a configuration restart | **never refused because of these tasks** | | |

`KX-P23-A` maps to the problem `source_busy`, `KX-P23-B` to the same problem on the other direction's request, `KX-P23-C` to `database_task_running` (17.3). A failover is not held up (R10's principle,
migration 0046); rule 6 and section 3 say what the clone does when a failover happens, and the plan refuses to start while one is unfinished (a read of the task table in the same transaction as the
submit, under the same lock). The delete of a snapshot started by an administrator is the only task of this phase that a disk emergency may start while a task of `S` runs (12.4); the expiry job gives way.

**[Needs verification]** T10: the name of the column that holds the task input and the way the existing triggers read it (migration 0045 reads no input; the new
trigger reads `kingres_cp.task.input`), that the kinds listed in `D(db)` are the whole of what runs in a database in this tree (a `grep` of the definitions at the
implementation, with a test that fails when a new kind is added without a decision), and that `task_one_active_per_subject` plus the trigger leave a clone's source usable for
reads of the console that do not start a task.

## 6. Settings

Stored as the JSON document `cloneSnapshot` of `kingres_cp.cluster_setting`; changed by `PUT /settings/clone-snapshot` (role `kingres_admin`, audited) and read by
`GET` (role `kingres_readonly`); validated in Go against these ranges; a change applies to the **next** task (a running task keeps the values it read at its
start, recorded in its input). No setting restarts or reloads anything; none is a PostgreSQL parameter.

| Name | Type | Range | Default | Level | Meaning |
|---|---|---|---|---|---|
| `clone.enabled` | bool | | `false` | cluster | Switch of part 1 (rule 1). |
| `databaseSnapshots.enabled` | bool | | `false` | cluster | Switch of part 2. |
| `tableSnapshots.enabled` | bool | | `false` | cluster | Switch of part 3. |
| `clone.strategy` | enum | `auto`, `fileCopy`, `walLog` | `auto` | cluster | `auto`: per instance, section 16.2. |
| `clone.fileCopyMethod` | enum | `auto`, `clone`, `copy` | `auto` | cluster | The `file_copy_method` set in the session of the copy; `auto` is `clone` where the probe says blocks are shared (16.2). Forcing `clone` where they cannot be shared is the kernel's silent fallback to a copy (P5). |
| `clone.walLogBelowBytes` | int64 | 0 to 1 TiB | 2 GiB **provisional until T24** | cluster | With `auto`, an instance whose copy would not share blocks uses `WAL_LOG` when its share of the database is below this, else `FILE_COPY` (P4). |
| `clone.requireSharedBlocks` | bool | | `false` | cluster | When true the plan refuses a clone, and a database snapshot, that would copy rather than share on some instance. |
| `clone.maxClosedSeconds` | int | 30 to 86400 | 1800 | cluster | The longest the source may stay closed (and, for the open copy of a going back by `copyOpen`, which keeps the source open, the longest that copy may run, 13.1); the copy is cancelled (`pg_cancel_backend` of the statement; PostgreSQL removes the half copy, P13) and the source is reopened (section 8.4). |
| `clone.quietSeconds` | int | 5 to 600 | 60 | cluster | How long the closure waits for in-doubt transactions to be resolved and for the last sessions and workers to go. |
| `clone.freeSpacePercent` | int | 5 to 50 | 15 | cluster | The free space, in percent of the data disk, that must remain on every server after the worst-case copy (rule 7). |
| `clone.maxStandbyReplaySeconds` | int | 5 to 3600 | 60 | cluster | The longest a standby may be estimated to replay a copy (R29, 8.5); a plan above it is refused (409 `standby_replay_too_long`). |
| `clone.templateMaxBytes` | int64 | 0 to 100 TiB | 10 GiB | cluster | The largest source that a structure-only clone accepts, because it copies the data first (section 11). 0 refuses every structure-only clone. |
| `databaseSnapshots.maxPerDatabase` | int | 1 to 50 | 5 | cluster | Snapshots of one database, the `beforeGoBack` ones included (C-j: they never expire, so they count until deleted); a new one, and a going back by `copy`, is refused (409 `snapshot_limit`) when it would exceed it. A going back by `swap` never changes the count and is never refused for it. |
| `databaseSnapshots.maxBytesPercent` | int | 5 to 80 | 30 | cluster | The share of the data disk of the **fullest** server that all snapshots of all databases may hold, worst case, the `beforeGoBack` ones included. A new snapshot and a going back by `copy` are refused above it (409 `snapshot_limit`); a going back by `swap` adds nothing and is not refused for it. |
| `databaseSnapshots.expireAfterDays` | int | 0 to 3650 | 0 (never) | cluster, and per snapshot at creation | Expiry of a **manual** snapshot, only when an administrator sets it (in this setting or on the request). A `beforeGoBack` snapshot never gets an expiry from any setting (C-j); an administrator may set one on it by hand with `PATCH`. |
| `tableSnapshots.maxPerTable` | int | 1 to 20 | 3 | cluster | |
| `tableSnapshots.maxBytes` | int64 | 1 MiB to 100 TiB | 50 GiB | cluster | The largest table that may be snapshotted or reloaded (bytes of the table and its indexes as read at the plan). |
| `tableSnapshots.lockWaitSeconds` | int | 1 to 600 | 30 | cluster | The longest a table snapshot or a going back keeps retrying for its locks before giving up with `lock_busy` (rule 11: nothing is half done). Each attempt waits only a moment (15.3); nothing queues while holding a lock on another node. |
| `tableSnapshots.maxLockHoldSeconds` | int | 5 to 7200 | 600 | cluster | The longest a going back holds the table locked, from the lock to the commit, kept by the task; over it the transaction is cancelled and rolled back. |
| `tableSnapshots.maxCopySeconds` | int | 30 to 86400 | 3600 | cluster | The longest the `REPEATABLE READ` session of a table snapshot may stay open (it holds back the vacuum horizon of the database, 14.3); over it the snapshot is cancelled and removed. |

Every default is provisional until the measurements of section 26 (T1, T2, T24) say otherwise; the console shows each with its range and says that it applies to
the next operation.

## 7. What a copy carries, and what each part of it becomes

A copy made by `CREATE DATABASE ... TEMPLATE` is the files of the database, nothing else (P7). The list below is complete for what the project keeps, and says for
each item what a **clone** gets and what **going back** does. "Made new" means a step of the task makes it again; "left out" means the clone does not have it.

### 7.1 Inside the copy (it is in the files, so it is carried as it was)

| Item | A clone has | Why |
|---|---|---|
| Tables, rows, indexes, sequences with their state, views, functions, triggers, rules, policies, event triggers, types, comments, grants inside the database, default privileges, large objects, extension objects | the same as the source at the moment of the closure | files |
| The catalog of `kingres_shard` (`node`, `colocation`, `dist_table`, `bucket_map`, `map_version`, `dist_partition`, `dist_schema`, `sharding_settings`) and the node-local tables (R14) | the same, **checked** at the step "Check the copies": every group's copy of the catalog equals the one the source had at the closure (section 8.3) | each group's copy is from its own source: `local_node` is right by construction; the nodes are named by host and port, which are the same servers |
| `kingres.cluster_secret` | **made new** (7.3) | R15 |
| Orphan tables of finished bucket moves (`kingres.orphan_*`), old copies (`kingres_old_*`), unfinished records of moves and table operations | the same for a clone with data (a clone is refused while a move or operation is unfinished, rule 6, so no unfinished record exists; finished leftovers are carried and are the administrator's to clean, as in the source); **for a structure-only clone they are dropped**, because they hold real rows of users' tables (11.3) | data |
| The table snapshots of the source (schema `kingres_snapshot`) | **left out**: dropped in the copy (7.6, N7) | they would double the space and no record names them |
| Policies of time partitioning (`kingres_timepart`) | present and **switched off** (`enabled = false`), listed in the plan | R21; a clone that starts to drop partitions by itself is a surprise, and the import does the same |
| Publications | present as definitions and listed as a warning; no slot, no subscription | P11 |
| Extension versions | the versions the source had (an older extension version stays older; the clone is updated by the ordinary extension update) | files |
| The logical side of the ledger | 7.4 | R18 |

### 7.2 Outside the copy (PostgreSQL does not copy it, P7), and what the task does about it

| Item | Where it lives | A clone gets | Going back does |
|---|---|---|---|
| Owner of the database | `pg_database.datdba` | the owner named in the request, default the signed-in role (it must exist and the actor must be able to act as it: section 10.1) | the live owner moves to the incoming database (rule 10) |
| ACL of the database (`GRANT CONNECT ...`) | `pg_database.datacl` | the ACL of the source copied by `GRANT` for each grantee that exists (request `copyGrants`, default true); PUBLIC keeps its default `CONNECT` unless the source had it revoked | carried from the live database |
| Connection limit | `pg_database.datconnlimit` | the source's value (request may change it) | carried |
| Comment on the database | `pg_shdescription` | the source's comment, without a marker | carried |
| Settings of the database and of a role in the database (`ALTER DATABASE ... SET`, `ALTER ROLE ... IN DATABASE ... SET`), among them the durability `synchronous_commit` (R4) | `pg_db_role_setting` (keyed by database oid) | every row of the source copied by `ALTER DATABASE ... SET` / `ALTER ROLE ... IN DATABASE ... SET` with the values read as the service role and quoted by `sqlx` (a value is quoted as a literal; the parameter name is checked against `pg_settings`); durability is also applied by `setDurability` (R4) | carried |
| Roles, memberships | cluster-wide, shared catalogs | nothing to do (the role exists); the dependencies of the roles on objects are copied by PostgreSQL (`copyTemplateDependencies`) | the incoming database keeps its own dependencies, which name the same roles; a role cannot be dropped while a snapshot's dependencies name it (12.2), so the incoming database never names a role that is gone |
| Security label of the database, cumulative statistics | `pg_shseclabel`, the statistics keyed by database oid | none | those of the database that takes the name (a going back leaves the new oid without the live one's label and statistics; said in 13.5) |
| Logical replication slots, subscriptions, replication origins | per instance, tied to a database oid (P11) | none | refused while a logical slot or a subscription ties the live database (13.2) |
| Physical replication | per instance | the standbys receive the copy (P6) | the standbys replay the renames |

### 7.3 The secret and the identity of the nodes

The copy carries the secret of the source in `kingres.cluster_secret` and the catalog that names the same servers. The token of a node-to-node session is bound
to the database **name** (R15), so a clone under a new name cannot make a token for the source; but two databases that share a secret are one secret to protect
twice, and "a copy under the same name has the secret, and is ended by the rotation". The rule for a clone is therefore: **step N4 calls
`kingres.rotate_secret()` in the clone, on the map group primary of the clone, before the clone is opened**. It runs in one two-phase transaction on every
primary of the clone only (the secret is per database, R15), refuses while a distributed transaction is prepared (none can be: the clone has no session yet),
and leaves the source's secret as it was. **[Needs verification]** T8: that the rotation works in a closed clone under its private name (the token of a session
from the leader's own sessions is bound to the private name, and the rename to the final name needs no cache to be cleared because the token is computed at
each connection), that the source's sessions are unaffected, and that after the rename the clone routes a distributed query.

A **going back** keeps the secret that the snapshot held, on every group alike (all copies are of the same moment, so they agree); the live database's secret,
if it was rotated since, is in the kept `beforeGoBack` snapshot. The sessions that were open when the swap happens are all gone (the closure ended them), so no
token of the old secret is in use. The operator who wants a fresh secret after going back calls the existing rotation.

### 7.4 The ledger (decision C-c)

What is certain (R18, R19, R28): the chain identity is in the database from the creation of the extension; a template copy has the same one; the publication keys a
log by it (the origin has **no database name**) and a second database that publishes the same chain would continue the first one's log, a silent fork; a database
whose chain is behind what was published is refused until an administrator acknowledges a new epoch; and **no SQL changes the row of `kingres.ledger_chain`**: the
guard refuses `UPDATE` and `TRUNCATE` of the ledger tables for everybody, the manual-write setting of the recovery procedure included (R28). There is no function that
turns a ledger off, converts a ledger table, or gives a copy a new identity. The recovery setting cannot re-key even an empty ledger (the guard refuses the
update), so no step of this phase tries to.

The owner decided (C-c) to refuse both for any database that has the ledger, and the design builds exactly that:

| Case | Clone (data or structure, from the live database or from a snapshot) | Going back |
|---|---|---|
| The extension `kingres_ledger` is not installed (ledger mode `off`) | allowed | allowed |
| The extension is installed, **whatever the chain holds** (tables, blocks or nothing) | **refused** (`ledger_in_use`, 409) naming the database and the tables, if any | **refused** (`ledger_in_use`), for the live database and for the snapshot (either having the extension) |

**What this narrows, against what the owner asked.** The owner asked to clone and to go back for databases in general. A database created with the ledger switched on
(`ledger.mode = optIn`) cannot be cloned or gone back to in the first release, even if no ledger table has been enabled in it yet. What the owner gains: no clone can
fork a published chain, no going back can rewind one silently, and no ledger code is changed or run in this phase. What the owner loses: ledger customers cannot clone
for testing or go back. The way to give them that is a new function in `kingres_ledger`, a fresh chain identity for a copy; **the owner first decided (C-n) that the function is added in this phase and then, on 2026-11-30 (R-P23-2), that
it ships in the release that calls it**: the refusal stays (C-c), the function is not built or tested in this phase, and its design below is kept for the release that decides to lift the refusal for
a database whose ledger is empty (the decision L-1, section 28.1). A detached state that the publisher honours stays out.

**The function (design kept for the release that decides L-1; not built in this phase, R-P23-2).** `kingres.ledger_renew_chain()` in `kingres_ledger`, a new extension version taken in merge order at that release, on both majors from one source
([ADR 0023](../adr/0023-one-extension-source-for-several-majors.md): the compat header only if the two majors differ). It gives the chain of the database it runs in a fresh 32-byte
identity, and it is the one place where the protection of `ledger_chain` (R28) lets a change through, so how it passes is the first thing its tests attack:

- **The exception is the C counter of the guard, never a setting.** `guard.c` has one mechanism for "the extension's own code is writing": the backend-local counter `kl_write_depth`, raised and
  lowered by `kl_write_enter` and `kl_write_leave` (SQL cannot raise it), and the narrow-update pattern of `kl_policy_update_allowed` (it checks the exact old and new values of one column). The
  function raises the counter inside `PG_TRY`/`PG_FINALLY` and lowers it in the `FINALLY`. A PostgreSQL setting that the function sets and resets would not do: a superuser can `SET` any such
  name before the call, and `UPDATE kingres.ledger_chain` would then work for any superuser, the service role included, on a chain that is **not** empty, which is exactly what R28 forbids.
- **All three triggers of `ledger_chain` learn the exception, each as narrowly as the policy update does.** `kingres_ledger_block_modify` (`BEFORE UPDATE OR DELETE`) lets through one `UPDATE` of
  the one row of `ledger_chain` when the counter is raised and the old and the new `chain_id` are both 32 bytes, and nothing else (no `DELETE`); `kingres_ledger_block_truncate`
  (`BEFORE TRUNCATE`) and `kingres_ledger_guard_write` (`BEFORE INSERT`) stay as they are and are tested to refuse while the function runs; the constraints
  `ledger_chain_singleton_check` and `ledger_chain_id_check` are untouched. All three triggers are `ENABLE ALWAYS` (`kingres_ledger--0.3.sql:535-538`, `:585-586`, `:619`, `:643`).
- **"Empty" is defined by data the database holds and is checked under the locks that every writer takes.** The function takes the registry lock and the lock of the block builders first, then
  refuses (a named error, nothing changed) unless: there is no row in `ledger_blocks`, `ledger_entry`, `ledger_tx`, `ledger_pending`, `ledger_digest`, `ledger_verification`, `ledger_removed` and the
  client-key and attestation tables; there is no user ledger table in `ledger_table` (only registrations made at install time); and the identity sequences of those tables are in their initial state
  (`is_called = false`), so a chain that once had content and was emptied by hand (the removal recipes of the README: a row above the head, a removed block) is refused too. The function cannot see what
  was published outside the database and does not try: it refuses when the database has ever held content, and the publisher's own refusal of a restored or rewound database stays.
- **It leaves a trace that does not go away.** The function writes the old identity into `ledger_removed` (the old row as `removed`, the new row as `inserted`, `source_table = 'ledger_chain'`), so
  `ledger_verify` reports the renewal for as long as that row exists. **A renewed database therefore reports that finding for ever**; that is by design, and it decides how usable L-1 is
  (below): a clone whose identity was renewed carries that finding from its first verification.
- **It can be executed by nobody in this release.** `EXECUTE` is revoked from PUBLIC and granted to no role: only a superuser can call it, and the check inside is on the identity of the caller
  (`superuser_arg` of the current and the session user, as `kl_manual_write_allowed` does) and never on a role name. Since nothing in the control plane calls it while C-c stands, granting it
  to the service role now would widen the guard for nothing; the grant waits for the decision L-1.
- The update script, the full install script, the README of the extension, the extension registry and `CHANGELOG` change with it, and its tests (every point of this list, on both majors) belong to that release.

**What this does to what the owner decided.** The ledger refusal of C-c stays whole, and this phase touches no ledger code.

**What lifting L-1 would need beyond calling the function** (so that the later decision is informed): one call per group (each group's database has its own chain, a row inserted at `CREATE
EXTENSION` in each database, `kingres_ledger--0.3.sql:303`); the call before the clone is opened and before any ledger worker or `ledger_enable` can run in it; the clone carries the
`ledger_removed` rows, so its first `ledger_verify` reports an `operator_removal` finding at once; the publisher keyed by chain identity sees the clone as a new chain (the intended result), and an old
client signature made with the old `chain_id` stops verifying in the clone. A function that ships and is called by nobody is not testable end to end through the product, which is why the owner chose (R-P23-2) to ship it in the release that calls it.

A **snapshot** of a database with the extension is allowed: it is a copy that nobody connects to and nothing publishes; the refusal is at going back and at cloning
**from** it.

### 7.5 Why nothing of the source's own SQL is run as the service role

A clone could be made by dumping the source's structure and running the dump. The project chose against that for the import (R22): a dump is text written by
the objects of a database whose owner is not trusted (an object name or a comment can carry a psql meta-command or a statement), and running it with the
service role's rights is the attack the grammar of phase 14 exists to stop. A clone made by `CREATE DATABASE ... TEMPLATE` runs **no text of the source at
all**: PostgreSQL copies files, and the later steps use statements the control plane wrote, with identifiers and values read from the catalog and quoted by
`sqlx`. The two steps that act inside the copy (the new secret, the emptying of tables in section 11) call fixed functions of the extensions after the schema
trust check of `internal/extguard` (rule 12), as the other tasks that open a service session in a user database do.

### 7.6 The steps that make a copy new (the "adoption"), in order

One function, `adoptCopy`, used by the clone with data, the clone with structure, the clone from a snapshot, and (as a shared piece, section 24) by the restore
of a database under a new name of phase 22 and the incoming transfer of phase 24. Each step is idempotent and acts on the private database.

| Step | Does | On |
|---|---|---|
| N1 | Checks that the private database exists on every group, carries the marker, is owned by the service role, refuses clients (`CONNECTION LIMIT 0`); the launchers of the extensions skip only a database with `datallowconn = false` (R20), so their workers can run in the private clone before N4, with the source's catalog and secret: they act on the clone only and the tokens are bound to its name (R15), and T8 tests that they do nothing harmful | every group |
| N2 | Checks the catalog of the copy against the fingerprint of the source (8.3) and the sizes against the source's (a copy that is more than 1 percent smaller or larger than its source, per group, is a failure: `pg_database_size`; this is a plausibility check and **not** a verification of content) | every group |
| N3 | Starts the sessions that the following steps need: the leader's service session to the private database on the map group primary, through the schema trust check (`extguard.Shard`, then `requireExt`) | map group primary |
| N4 | `kingres.rotate_secret()` (7.3) | map group primary |
| N5 | Writes the registry: the `database_setting` row (copied from the source's, with the new name, `created_by` the actor, `created_at` now), the `config_value` rows of level `database` copied, the sketch/approximate-aggregate columns copied | system database |
| N6 | Switches every policy of time partitioning off, through the extension's own function as the import does (R21) | map group primary |
| N7 | Drops the table snapshots of the source: `kingres_snapshot` tables one at a time through the cluster session (a cascading drop is refused by the extension, R16), then the schema | map group primary |
| N8 | Mode `structure` only: empties the data (section 11.3) | every group |
| N9 | Applies the database properties of 7.2 (owner at the open step, ACL, settings, comment, connection limit) | every group |
| N10 | Refuses a database whose extension set includes `kingres_ledger` (7.4); this is checked at the plan and here once more, and nothing is changed for it | map group primary |
| N11 | **The catalog check of the import (R27)**: the private database's `kingres.node` rows, compared by host and port with the system database's copy (`checkImportCatalog`), refused while a failover or a planned switchover is unfinished; `kingres.check_cluster()` returns no row; a distributed `SELECT count(*)` of one distributed table works (the router and the new secret work). It is **not** a comparison with the source's catalog, which can itself be stale | map group primary |
| N12 | Takes the final name on every group (rename, repeated safely as the import's), **runs the catalog check again** (`recheckImportCatalog`, which reverts the renames on a difference or an unfinished failover), then, after the point of no return, records the clone in `db_clone` and opens the database (owner, `CONNECT`, connection limit) | every group |

## 8. The quiet state of a database: close, check, copy, open

This section is used by the clone with data, by the snapshot of a database and by going back. It is written for one database on every group.

### 8.1 The phases

The leader runs each phase as **one step that acts on every group in parallel** (not one step per group: the closed time of the source is the sum of what the
phases take, and a sequence over groups would multiply it); the step's detail names the group it waits for. Each call is a `/clone/step` kind (section 18) on the
server that runs the primary instance of the group, **naming the instance** (R7 is why: a server can run two primaries after a failover and the steps of
`database.create` do not reach the second).

**The source is never marked as not accepting connections** (R26). Sealing it with `ALLOW_CONNECTIONS false` is not done: the failover and the registration of
standbys list databases by `datallowconn`, so a sealed source would be skipped by them (its catalog stale after the failover) or would have made their walk
fail. The closure is `CONNECTION LIMIT 0` plus the ending of sessions and a repeated check, and it leaves the service role (a superuser, P9) able to open the
database, which the failover and the registration need.

| Phase | What it does on each group | State recorded (`db_closure_group.state`) |
|---|---|---|
| A. Door | reads the original `datconnlimit` and the comment (the leader writes them into `db_closure_group` **before** the next call), sets the comment `kingres-closure:<task>:<nonce>:<original limit>` (rule 2) and `ALTER DATABASE <src> CONNECTION LIMIT 0` (P9: every ordinary role is refused at once, atomically), then ends the sessions of every role except the service role's own, in rounds, until two rounds in a row find none (the loop of `withdrawLocal`, R8) | `door` |
| B. Quiet | reads `pg_prepared_xacts` of the database; when there are prepared transactions of the extension, calls `kingres.recover_prepared_transactions()` **through the instance of each group** (it resolves the transactions that node originated, R14, and any node can be the origin) and waits at most `clone.quietSeconds`; when a prepared transaction remains that the extension does not own (a user's own two-phase commit) the task stops and names its `gid`, owner and age: **it is never rolled back** (rule 3) | `quiet` |
| C. Copy | after **every** group has reported in one round "no session of any role, no worker, no prepared transaction" (the leader writes `stage = copying` in `db_closure` only then), on every group at once: ends any session or worker that is there, and runs the copy of section 10 or 12 at once. PostgreSQL waits up to 5 seconds for stragglers and fails with 55006 when one remains (P2); the group then repeats "end sessions, run the statement" until `clone.quietSeconds` is over, **stepping back to phase B** when the reading shows a prepared transaction (a prepared transaction can only be resolved by a session, and the service role can still open the database) | `copying` |
| D. Open | for each group: `CONNECTION LIMIT <orig>`, the original comment; reads the row back; deletes the group's closure row; when the last group is open deletes `db_closure` | `open` |

**Why this is an atomic cut.** Before any group copies, every group refuses ordinary roles, has no session, and has no prepared transaction. A distributed transaction needs
sessions on several groups; none can exist, so none is in flight and none can start (the groups refuse clients). The residual: a **superuser other than the service role**
can still connect (P9) and write. The closure ends such sessions in every round and the plan **lists the superuser roles that can log in** so that the administrator knows
whom to keep away; a superuser who writes during the window is outside what the closure can stop and outside what the cut promises. It is said in the guide and in the plan.

**What a client sees.** A non-superuser gets "too many connections for database" (53300, P9) from phase A to the end of phase D; a client that connects while the
copy runs queues on the database lock and then meets the connection limit (P3). A connection pool of the application retries and reports an outage; this is the outage
the confirmation names. **[Needs verification]** T3 (both majors): the message and its order, that `CONNECTION LIMIT 0` refuses a non-superuser and not the service role,
that a queued connection is refused and not served when the lock is released, and that the failover's catalog follow-up and the standby registration open the source
throughout phases A to C (the service role is a superuser, P9).

### 8.2 What can keep the copy from starting

A background worker that is already in the database (P2 counts workers; the launchers of the extensions start workers in a database that accepts connections, so they come
back every recovery interval and the retry of phase C absorbs them), a session of a superuser that an administrator has open, an autovacuum (PostgreSQL sends it SIGTERM
itself while it waits, P2), a prepared transaction (phase B), an unfinished `CREATE INDEX CONCURRENTLY`. The retry of phase C is bounded by `clone.quietSeconds` and then the
task reopens and fails, naming what it saw.

### 8.3 The fingerprints

The leader reads, before phase A and again at every phase boundary and before the rename, and compares **the strict fingerprint**:

- the rows of `kingres.node` of the **map group primary's** copy (group, host, port, role, `is_active`), the catalog term and the **map version** of `kingres.map_version`;
- the list of active servers and, for each group, the instance that is its primary (id, server);
- for a clone or a snapshot: no unfinished task of the layout set `S` (section 5.4), no unfinished failover or planned switchover (`failoverUnfinishedSQL`).

A difference means a layout task, a failover or a restart of a server happened: the task stops with 409 `layout_changed` (or `server_unreachable` when a group cannot be
reached), goes to phase D and ends as failed with the reason. **The task never tries to carry on across a change of topology**: a copy made on a group that is no longer the
primary of its group would be of a database that is not the group's. The same comparison runs **every second during phases A to C** for the failover and switchover part only
(the watch of section 3).

**The stored fingerprint** of a snapshot (`db_snapshot.topology`) is narrower: the set of groups, the primaries (server and instance), the nodes with host, port and role, and the
**catalog term**, and **not the map version**. What a going back needs is a catalog that names the primaries that are the primaries (R14); the bucket map and the distributed
tables of the snapshot are consistent with the data of the snapshot (every group's copy is of the same moment), so a snapshot stays usable across `create_distributed_table`,
`alter_distributed_table` and a rebalance. The cost the owner accepted (C-k): the snapshot is refused after a failover, after a server or a standby is added or removed, and
after anything else that changes the catalog term or the node list. **[Needs verification]** T12: move buckets and create a distributed table after a snapshot, go back, and
`check_cluster()` is clean and the router works.

### 8.4 Deadline and cancel

`db_closure.deadline_at` is the start of phase A plus `clone.maxClosedSeconds`. The copy step runs the statement in a session whose backend pid is recorded;
a second session of the leader waits for the deadline, the engine's cancel and the one-second watch of a failover, and on any of them calls `pg_cancel_backend(pid)`: PostgreSQL rolls the statement
back and removes what it had copied (P13, `createdb_failure_callback`). The step is `Interruptible`; the task is `Cancellable` until the point of no return of the task (the
opening, 10.2 step 11, and 13.3 step 11). A cancel in phase A to C ends in phase D; a cancel of a task that has already reopened the source only removes the private copies.

### 8.5 What the closure does to other things on the instance

- **`FILE_COPY` forces two immediate checkpoints on each instance that copies** (P4): the other databases of the instance feel an I/O burst; with `WAL_LOG` there
  is none but the whole database passes through the buffer ring and the WAL (P4), and the standbys receive that WAL.
- **A standby replays the copy after the primary has finished it, and applies nothing else meanwhile** (P6). The source is already open again by then. A **failover** waits for
  the standby to apply what it received, and a **planned switchover** is refused while the standby cannot replay the old primary's mark within ten seconds (R29), so the failover
  time grows by the standby's replay time. This is a property of PostgreSQL that no task can remove, and it is the one place where a clone can slow a failover. The plan shows
  the estimated replay time per standby (the standby's own method and file system: 16.1) and **refuses** a clone whose estimate exceeds `clone.maxStandbyReplaySeconds` (default
  60; 409 `standby_replay_too_long`, naming the standby); where the standby shares blocks the replay is seconds. The planned switchover is refused for the length of the replay and
  the console says why (`CodeStandbyBehind`). The owner accepted this bounded delay with C-a.
  **What the two limits of C-a mean together.** Where the primary does not share blocks, a standby replays the same files at about the same speed on its own disk, so a database that takes the primary 30 minutes
  to copy is refused at the plan for its standby (about 30 minutes is more than 60 seconds). On a file system that does not share blocks, a cluster that has standbys can therefore clone or snapshot only a database
  whose copy takes about a minute (at 200 MB/s, about 12 GB); the 30 minutes of `clone.maxClosedSeconds` matter only where there is no standby or where blocks are shared. The picture of "perhaps an hour of
  outage" is true for a cluster without standbys on ext4 and is not reachable with standbys; the plan text says which case a cluster is in, and the same limit refuses `copyOpen` (13.1) for any database above
  that size.
  **How the estimate is made, and why it can be trusted only so far.** The figure is the probe's copy speed (16.4) with a safety factor of 2; nothing stops the replay once the primary has finished, so the
  bound holds only as well as the estimate. The real replay time of every copy (the standby's lag at the end) is recorded and replaces the probe's figure for the next estimate; and for a **standby** a missing
  measurement refuses the plan (`standby_replay_too_long`, reason "not measured") instead of estimating.
- **Autovacuum** is not stopped by the closure: it connects to a database whatever its state (P10), the postmaster's launcher may start a worker for the source, and a worker
  that starts during the copy queues on the database lock (P3) and runs when the copy ends; PostgreSQL sends SIGTERM to a worker it finds while it waits (P2). A closed snapshot
  is vacuumed to freeze it (P10).
- **The monitor and the metrics** see the source with a connection limit of 0: the console banner says why (section 20) and the alert of an unreachable database is suppressed
  for a database with a `db_closure` row (section 22).

## 9. The closure record and its recovery

### 9.1 What survives what

| Event | What happens | Where |
|---|---|---|
| The task step fails | `OnFail` runs the reopening (phase D) from `db_closure`/`db_closure_group` and removes the private copies whose marker matches | `Definition.OnFail` (R9) |
| The task is cancelled | the same (the cancel guard allows it up to the point of no return) | `Cancellable` |
| The manager leader dies or its lease is lost | the new leader's engine resumes the task (steps are idempotent and read the record), or the deadline passes and the resumed task cancels the copy and reopens | engine |
| `kingresd` of one server restarts during the copy | the statement on that server fails (connection lost); the step fails; phase D | |
| An instance restarts or fails over during the closure | the one-second watch or the fingerprint (8.3) finds it, or the call fails; phase D from the new primary (the closure state is a connection limit and a comment, WAL-logged catalog rows, so the promoted standby has them) | |
| The task finished as failed or was cancelled, and the closure row is still there (the reopening could not reach a server) | the **startup scan** of the leader (once at the start of a leader, zero cost when no row exists) calls the same reopening for each closure whose task is not active, raises the alert `databaseClosedStale` and clears it when the database is open; the console shows a "Reopen" button on the database; the REST call `reopenDatabase` does the same on request | `cmd/kingresd` leader start; section 17 |
| **The closure row is lost** (the system database's last rows after an asynchronous failover of the map group) | the startup scan also lists databases that carry a `kingres-closure:` comment on any group and **have no row**, raises `databaseClosedStale` for them and offers `reopenDatabase`, which restores the connection limit written in the stamp and clears the comment (the original comment is lost only in this case, and the console says so) | the stamp of rule 2 |

### 9.2 Why the startup scan is not a keeper

It runs only at the start of a leader and on request; it starts nothing when no closure row and no stamp exists; and it undoes what this feature did to a database, which is
what the administrator expects of a task that failed. It does not restart, fail over or change an instance. A database that is left closed by something that is **not** ours
(an administrator's own `CONNECTION LIMIT 0`) carries no stamp and is not touched.

### 9.3 `reopenDatabase`

`POST /databases/{databaseName}/reopen`, role `kingres_admin`, always allowed (rule 1). It answers 409 `closure_task_running` when the closure's task is pending,
running or paused (the answer names the task and says to cancel it); 404 when there is no closure row and no stamp. Otherwise it runs phase D as a task of kind
`database.reopen` (subject `database/<name>`), which is also the only task that a database whose closure is stale may start. The audit record names the
original task.

## 10. Clone with data

Decided (C-a): **the copy of files first**, with the closure of the source said plainly, a confirmation, a time limit and a standby limit. The logical way is 10.5.

### 10.1 The request and what is checked at once

`POST /databases/{databaseName}/clone` with `mode: "data"`. The handler, in the order of the answers it can give:

1. The part is switched on (403 `clone_snapshot_disabled`); the role is `kingres_admin` (403); the source exists and is not a protected name (404); the new name
   matches `dbNameRE`, is not protected and does not start with a private prefix (400 `validation_failed` on `/name`, as `PrepareCreateDatabase`, R1).
2. The **signed-in role** may do what PostgreSQL itself demands for the copy: it is a superuser, or it can act as the owner of the source and has `CREATEDB`
   (P7: "to copy a DB that's not marked datistemplate you must be superuser or the owner"), checked with `asRole` in the source's `postgres` session as
   `UpdateDatabase` does for the owner change (R1/R5), and the owner it asks for exists (400 `/owner`). The control plane runs the copy as the service role, so
   this check is the only thing that stops a role from copying a database it could not read: a role that is `kingres_admin` but not the owner of the source
   is refused with 403 `forbidden` and the reason "the role is not the owner of the database".
3. The name is free on **every** server and in the registry (409 `already_exists`); no unfinished task names the source or the target (409
   `operation_in_progress` on the same subject, `database_task_running` when the trigger `KX-P23-C` refuses); no layout task is unfinished (409 `source_busy`, naming the task); no closure exists for the source (409
   `database_closed`).
4. The plan of section 16 is computed and refused when it fails: `insufficient_disk` (naming the server and instance), `servers_mixed_versions`,
   `shared_blocks_required` (when `clone.requireSharedBlocks`), `in_doubt_transactions` (found at the plan: a prepared transaction that is not the
   extension's), `ledger_in_use`, `standby_replay_too_long`, `tablespace_in_use`.
5. The confirmation: the body carries `acknowledgeClosure: true` and `expectedClosedSecondsMax` (the number the plan showed, rounded up; a clone whose plan
   is now more than twice that is refused with 409 `plan_changed`, so the administrator confirms what they were shown).

The answer is 202 with the task `database.clone`, subject `database/<new name>` (like `database.import`, R9): the **source** is protected by the triggers of
5.4, not by the subject, so the source's own page is not blocked for reading. `GET /databases/{new name}` answers with `status: creating`.

### 10.2 The steps of the task `database.clone`

| # | Step | Does | Interruptible | A failure leaves |
|---|---|---|---|---|
| 1 | Check the request | section 10.1, 1 to 5 again (the world may have changed), the strict fingerprint recorded, no failover or switchover unfinished | no | nothing |
| 2 | Plan the copy | the storage report of every server, the strategy of every instance, the space, the standby replay estimates; writes the private names (`kingres_clone_<task id>_<nonce>` for the clone; the nonce from `newNonce`, R8) and the plan into the task input; writes the `db_clone` row | no | the row `running` |
| 3 | Record the closure | the original `datconnlimit` and comment of every group into `db_closure`/`db_closure_group`, the stamp (rule 2); `stage = door` | no | the record |
| 4 | Close the door | phase A on every group | yes | phase D on fail |
| 5 | Wait for quiet | phase B | yes | phase D |
| 6 | Copy the database | phase C: on every group at once `/clone/step` kind `copy`; the detail says which group is the slowest so far; the one-second watch of a failover | yes (cancels the statement) | phase D, the private copies removed |
| 7 | Open the source | phase D | no | the record, the alert, the startup scan |
| 8 | Check the copies | N1, N2 (the source is open: the comparison is with the figures read at the closure) | yes | the private copies removed |
| 9 | Make the copy new | N3 to N11 as sub-steps of one step with a detail per sub-step (each idempotent); N11 is the catalog check against the system database and refuses while a failover is unfinished | yes | the private copies removed |
| 10 | Take the final name and check again | the registry row is written first, then the rename on every group (one step per server for the detail, run in sequence: a rename is fast), repeated safely by the marker rule of the import (R8); then **the catalog check again** (`recheckImportCatalog`): a difference or an unfinished failover **reverts the renames** and fails the task, retryable (R27) | no | before the point of no return: the private copies, renamed back and removed |
| 11 | Open the database | **the point of no return**: the commit mark `clone-committed:<private>` is written and read back (`Committed`/`Mark`, R9), then the owner, `CONNECT`, the connection limit; the `db_clone` row `done`. From here the task never removes the database but rolls forward | no | a task paused as committed, resumable; the database whole |
| 12 | Finish | audit, an event for the console | no | |

The code of steps 10 and 11 is the import's (`renameFinal`, `importForwardOnce`, `importRollForward`, `checkImportCatalog`, `recheckImportCatalog`, R8, R27), made generic in
the name of its marker and prefix, in the database it checks and in its open step; the import's tests keep running against the generic code (build step 4). **The point of
no return is the opening and not the first rename**, as in the import: until the database is opened the renames can be put back, which is what lets the catalog recheck
undo a failover that raced the rename.

**One result on every group or none.** Before step 11 the only things that exist are: the source (open again since step 7), and private copies with the task's marker
(removed by `OnFail` on every server by marker; a server that is down is retried by the task `replicate.apply` machinery, R9's neighbour, so the removal waits for it
and never gives up, as the role changes do, `fanout.go:21-33`). A target name that the administrator creates by hand between the check and the rename is a failure of the
rename step before it commits (the name is checked again on every group inside the step); a database at the private name that does not carry the marker is never touched.

### 10.3 What the request chooses

`name`; `mode` (`data` or `structure`); `owner`; `copyGrants` (true); `copySettings` (true); `connectionLimit` (the source's); `strategy` (`auto`, `fileCopy`,
`walLog`: the setting's default); `from` (nothing: the live source; or a snapshot id, 12.5); `acknowledgeClosure`; `expectedClosedSecondsMax`;
no flag that overrides the ledger refusal (C-c). There is no choice of bucket count, placement or encoding: a clone is the same database (P7: same encoding
and locale), and a different layout is what the export and import of phase 14 are for.

### 10.4 What the console says before it starts

The plan screen (section 20) shows, per server, the instances, their share of the database, the strategy and whether blocks are shared, the free space after
the worst case, the estimate of the closed time (from the storage report: bytes of the slowest group divided by the measured or default copy speed, or
"seconds" when shared), the list of what the clone will not carry, the warnings (publications, logical slots, policies that will be off), and a button that
says "Close the database on every server and clone". It is the only place where the owner's decision C-a (the outage) is made visible to the person who makes it.

### 10.5 The logical way, later

A copy while the source stays open needs a consistent cut across groups and a way to move rows: the barrier of `create_restore_point` raised by a session of
the control plane (`kingres.internal_restore_barrier`, R13) while a `REPEATABLE READ` snapshot is opened on every primary, then the rows copied per group
into a database created from the structure. The cut is sound only if no distributed transaction is in doubt (a prepared one that is half resolved is in
one group's snapshot and not in the other's: R13's list of what the barrier does not cover), which is checked inside the barrier. The structure has to come
from the import's path and therefore has the **refusals of R22** (no functions, triggers, grants, policies). It is a second pipeline with its own review and
its own tests; the roadmap places it after the template way and this design does not build it. What this document builds for table snapshots (section 14)
uses the same cut for one table.

## 11. Clone as a template (structure only)

### 11.1 What is wanted

A new database with the same structure and no rows: tables, indexes, how each table is distributed and partitioned, extensions, grants, and, because it is a
template for an application, its functions, triggers, views and policies.

### 11.2 The choice, with the evidence

| | A. Copy, then empty | B. The structure path of the export and import (phase 14) | C. A dump of the structure, run as the service role |
|---|---|---|---|
| Carries functions, triggers, rules, policies, RLS, event triggers, grants, publications | **yes** (it is a copy of the catalog) | **no**: the import's grammar refuses them (R22) and an export refuses a database that has some of them | yes |
| Carries how each table is distributed and partitioned | **yes**: the catalog is copied and kept | yes, recreated from the catalog document with the tables empty (14c step 7) | no (a dump has no sharding catalog) |
| Needs the source closed | **yes**, for the length of the full copy | no | no |
| Cost in time and space | **the whole database is copied first** and then emptied (temporary disk use at the peak; time as for a data clone; bounded by `clone.templateMaxBytes`) | proportional to the structure only | proportional to the structure only |
| Needs `dataTransfer.enabled` (off by default), TLS, an archive in staging | no | **yes** (R22), and there is **no structure-only mode of the export**: it would have to be added | no |
| Runs text written by the owner of the source as the service role | **no** | no (it runs as the importing role) | **yes**: the class of attack the grammar exists for (7.5) |
| New code | the emptying step, reuse of everything else | a new mode of the export, a new import entry without an archive | a restore pipeline that must be made safe |

**Chosen: A, with a size limit, and the other two named as what they cost.** The decisive facts: B refuses exactly the things a template of an application
contains (functions, triggers, grants, policies) and needs a feature that is off by default; C is the attack of phase 14. A's price is the copy of the data
(and the closure of the source for it), which is the price of a data clone; the limit `clone.templateMaxBytes` (default 10 GiB) refuses a source for which
that price is not sensible, and the refusal says what to do: take a snapshot once and clone **from the snapshot** (12.5), which needs no closure of the live
database, or raise the limit. Decided by the owner (C-g); the other answers (a promise of a lighter way later, or no structure-only clone at all) were not chosen.

### 11.3 How the data is emptied

After N3 and N4 of step 9 (the private clone has a working catalog and a new secret) and before it is opened, on **every group at once**, in the private copy:

1. **Refusals first**: a ledger table (R18: it cannot be truncated), a user table with an enabled `TRUNCATE` trigger (code of the table's owner that would run
   as the service role: `truncate_trigger_present`, listing them), a user table that is a foreign table, a table that the trust check (`lockTrusted`/
   `tableTrusted`, R8) says holds code of a role that is not a superuser in a default or generated column (a `TRUNCATE` does not run them, but a refusal here
   keeps the rule uniform with the import).
2. **One statement per group**: `SET kingres_shard.enable_routing = off` in the service session of the group (superusers only, R16: with routing off a `TRUNCATE`
   clears this node only and the hook does nothing), then **one** `TRUNCATE <every user table of every user schema, partitioned parents included> RESTART
   IDENTITY` (schema-qualified, quoted by `sqlx`, the list read from the catalog of that group). One statement because PostgreSQL refuses to truncate a table
   that a foreign key references unless the referencing table is in the same statement, and because the extension refuses a `TRUNCATE` of several distributed
   tables when routing is on (R16); with routing off, the group's own partitions, the reference tables (whole on every node) and the ordinary tables are all in one
   statement per group. The statement is not a distributed transaction and does not need to be: the clone is private, closed and removed whole if any group fails.
3. **The leftover copies of moves and operations are dropped**: on every group, with routing off, every table `kingres_old_*` and `kingres.orphan_*` (they hold real rows of users' tables: `README` 959 and 1036-1040) is dropped before the `TRUNCATE`; other tables in schemas that are not user schemas that estimate to hold rows are listed in the plan as a warning and left. Sequences that no column owns are restarted by `ALTER SEQUENCE ... RESTART` (list read from the catalog); large objects are removed with `lo_unlink` for
   every row of `pg_largeobject_metadata`; the tables of extensions that hold run history (`kingres_timepart`'s runs) are left, as the policies are, and reported.
4. `ANALYZE` is not run (the autovacuum does it); the files of the old rows are removed at the commit of the `TRUNCATE`.

**[Needs verification]** T14: that one `TRUNCATE` of all tables with routing off on a group leaves every group empty and the catalog intact; that
`RESTART IDENTITY` restarts the identity and `serial` sequences of the distributed tables on each node; that a reference table is empty on every node; that a
user-partitioned table keeps its partitions (empty); that `check_cluster()` is clean afterwards.

### 11.4 What a structure-only clone carries and does not

It carries every table class with its distribution (same colocation groups, same bucket count, same bucket placement: the catalog is copied), its partitions
(a time-partitioned table keeps its empty partitions: the report lists their number), indexes, constraints, functions, triggers, views, policies, grants
inside the database, extensions, the database-level grants and settings (7.2). It does **not** carry rows, large objects, sequence values, ledger history,
run history, table snapshots, warm policies; its policies are switched off. A different bucket count or placement is not offered (that is what `alter_distributed_table`
is for after the clone). The time of a structure clone is the time of a data clone plus the `TRUNCATE`, and the source is closed for the same window: the plan
says so.

## 12. Snapshots of a database

### 12.1 What a snapshot is

A snapshot of a database is a **copy of it that nobody may connect to, kept on the same servers**: on every group, a database named
`kingres_snap_<snapshot id>_<nonce>`, owned by the service role, with `ALLOW_CONNECTIONS false` and a marker comment `kingres-snapshot:<id>:<nonce>`, made by the
phases A to D of section 8 and the copy of section 10 (the same strategies, the same checks of space and of topology). `CREATE DATABASE` does not look at
`datallowconn` of its template (`src_allowconn` is read and never tested, `dbcommands.c:697`, `:997`; `template0` is the everyday template that cannot be
connected to), so a snapshot can be the template of a later clone (12.5).

Nothing of the adoption of section 7.6 is done to a snapshot: it keeps the secret, the catalog and the ledger identity of its source, because it is never
opened. What is recorded instead (`db_snapshot`): the topology fingerprint of the closure, the settings row, the extensions with their versions, the sizes per
group, and how long the source was closed.

Steps of the task `database.snapshot.create` (subject `database/<name>`; one unfinished task per database): Check the request; Plan the copy; Record the
closure; Close the door; Wait for quiet; Copy the database (the statement creates it with `ALLOW_CONNECTIONS false` and the marker, so it is hidden from the first instant); Open the source; Record the snapshot. A failure removes the private copies by
marker (rule 4) and leaves no row (`state = 'failed'` is kept for the console to show why, deletable).

### 12.2 Where it lives, and what that means

- **On the disks of the servers that hold the database**, on each instance's own file system (the primary's, and each standby's, which copies by replaying the
  record: P6). A snapshot of S bytes costs up to S per instance, so `S x (1 + replicas)` in the cluster; where blocks are shared the cost grows as the live
  database is written (F2); the space check assumes the worst case.
- **It survives a failover**: the standby replays the primary's `CREATE DATABASE` (P6), so the promoted standby holds the snapshot. It does **not** exist on a
  server that joins afterwards (R3: `CollectGlobals` and `/globals/apply` skip a database that does not accept connections), so a snapshot is of the cluster as
  it was and a going back is refused when the topology differs (13.2).
- **It is not a backup** (section 1). A lost disk, a deleted data directory, a `DROP DATABASE` of the whole cluster's files takes it too. The console and the
  guide say so where the button is.
- **It ages**: the autovacuum connects to it and freezes it (P10), so its files change (hint bits, freezing) though its contents do not, and on a file system
  that shares blocks it slowly unshares.
- **It protects the roles it names**: `DROP ROLE` fails while a database holds objects of the role, and a snapshot's `pg_shdepend` entries count (P7:
  `copyTemplateDependencies`); `ApplyRoleDrop` will report it. The guide says to delete snapshots first (section 22).
- **It is hidden**: `importdb.ListSQL` and `CollectGlobals` filter by `datallowconn` (R3); every other list of databases that the control plane makes
  (the failover walk, the rebalance, `membership/facts.go`) must recognise a snapshot and a clone under construction like an import's private database
  (`importdb.IsPrivate`: prefix, marker and owner): the function is generalised to the four prefixes `kingres_import_`, `kingres_clone_`, `kingres_snap_` and `kingres_transfer_` (phase 24 needs the fourth; 24.1)
  with their markers, in the three places that use it today (`cmd/kingresd/failover.go:1250`, `membership/facts.go:155`, `rebalance/pg.go:1165`). **[Needs
  verification]** T11 and T7: a failover and a rebalance with a snapshot and with a clone under construction present do not touch them.

### 12.3 Listing, space, going back "yes or no"

`GET /databases/{db}/snapshots` lists the snapshots with label, kind, age, expiry, taken by, sizes (recorded at the copy), and `canGoBack` with the reason from the
same checks as 13.2, read now. `GET .../snapshots/{id}` adds the per-group sizes and the topology and settings recorded. The current size of a snapshot is
read by the storage report on demand (a closed database cannot be asked by a session, so the size is `pg_database_size(<name>)` from the `postgres` database).

### 12.4 Limits and expiry

`databaseSnapshots.maxPerDatabase` and `databaseSnapshots.maxBytesPercent` (section 6) are checked at the plan and again at the first step. **Nothing expires by default (C-j).** `expires_at` is
set only when an administrator sets it, on the request, in `expireAfterDays` (default 0, never) or later with `PATCH`; a `beforeGoBack` snapshot never gets one from the system. **One job**, run by the
manager leader's scheduler (`internal/scheduler`, the one hourly tick) and only while part 2 is on, reads the setting at every tick, lists snapshots whose `expires_at` has passed, and submits
`database.snapshot.delete` for each with `createdBy` `system`, one per tick and **never while a layout task, a failover or a closure is unfinished** (it gives way and tries at the next tick). The job is
off when the part is off; it deletes nothing that has no `expires_at`, and so nothing that an administrator did not give a date.

**What the owner accepted with C-j.** The state kept before a going back, and every manual snapshot without a date, stays on every server and every standby until an administrator
deletes it, and it holds a full copy of the database there (on a file system that does not share blocks, the full size). They accumulate. Because they count in `maxPerDatabase` and in
`maxBytesPercent`, a forgotten one eventually **blocks new snapshots** (409 `snapshot_limit`) and a going back by `copy` or `copyOpen`; it never blocks a going back by `swap`, a delete, a failover or the
ordinary use of the database. **The limits that remain, because a disk that fills is a failure of the whole server and not of one feature:** the count per database (5), the share of the fullest disk
(30 percent), and the free space after the worst case (`clone.freeSpacePercent`, 15; rule 7), which refuses a snapshot, a clone and a going back by `copy` or `copyOpen` when a server would end below it. The
console shows, for every snapshot and every kept state, its age and its size, a line "kept since <date>, <size> on every server", and the totals against the two limits; the alert
`snapshotSpaceHigh` at 80 percent of `maxBytesPercent` is the warning that the accumulation is reaching its limit (section 22).

**What the limits do not cover, and what is done about it.** The limits act when a snapshot is made. After that the live database grows and its WAL grows while up to 30 percent of the disk is held by states that
never expire, so a disk can fill for reasons that have nothing to do with snapshots, and the only remedy is an administrator deleting one. Therefore: the existing alert `diskSpaceLow` names the kept states and snapshots of the
server with their sizes first, as the things to delete; **a delete of a snapshot is never refused by a layout task, a failover, a closure or the exclusions of 5.4 in a disk emergency** (it is refused only while a revert or a
clone from that very snapshot is running, 5.4, because that task needs it); `DROP DATABASE` writes a WAL record and forces a checkpoint, which on a completely full disk can itself fail (general knowledge: WAL segment allocation), so the guide says to delete at the
alert and the threshold of `diskSpaceLow` is reached before that. **Sizes are counted by what is true:** a going back by `copy` or `copyOpen` adds one snapshot of the size of the **old live database** (the kept state) to the share of 12.4, and needs free space of the size of the **snapshot** (the copy that becomes live); a going back by `swap` adds the same kept state to the share and needs no space, so after a swap the sum of snapshots can exceed the share without any refusal (a delete is never blocked, a new snapshot and a going back by `copy` are refused until something is deleted, and the console shows this). The `sizes` of the new `beforeGoBack` row are recorded at step 10 of 13.3.

**Two costs of keeping states for ever that the owner did not see in the question, now stated.** (1) **`pg_upgrade` stops** while any snapshot exists: it requires every database that is not `template0` to accept connections (`src/bin/pg_upgrade/check.c:1150-1210`, `check_proper_datallowconn`), and every snapshot and kept state has `datallowconn = false` (rule 8). A cluster that has ever gone back can therefore not be upgraded by `pg_upgrade` until the kept states are deleted by hand; whether KingresDB's own major upgrade uses `pg_upgrade` is for the designs of phases 19 and 21, which must list the snapshots by name and size in their pre-upgrade check. The console line "kept since <date>, <size>" says "blocks a major upgrade". (2) **Every base backup carries them**: they are in the data directory, so they grow the backups of phase 22 and the restore times without limit (section 24). Both are in the guide's list of limits.

`database.snapshot.delete` (subject type `snapshot`, id `db:<snapshot id>`: a delete must work for a snapshot whose database no longer exists, and the contract gives
one subject type per kind, section 19): drops `kingres_snap_<...>` on every group with `DROP DATABASE`
(no sessions exist; P11: a logical slot cannot tie a snapshot because nothing connects), tolerating a server that has left the cluster (it is skipped and
named), and deletes the row. It is allowed when the part is off (rule 1), takes the instance's immediate checkpoint that `DROP DATABASE` makes (`databases.go:494`),
and a delete started by an administrator never gives way to a layout task, a failover or a closure (only the expiry job does; see below).

### 12.5 A clone from a snapshot

`POST /databases/{db}/snapshots/{id}/clone` (the same request as a clone with `from` set): `CREATE DATABASE <new> TEMPLATE kingres_snap_<...> STRATEGY ...` on every
group. **The live database is not closed and not touched**: the template has no session by construction (P2 is satisfied at once) and the copy only reads it.
This is the cheap way to get "the database as it was" in a place where it can be used, and it is also the way to make a structure-only clone of a database
that is too big for 11.2: take one snapshot (one closure), then make clones from it as often as wanted. The task `database.clone` replaces steps 3 to 8 by one step that makes the copy
(`CREATE DATABASE ... TEMPLATE` from the snapshot) and checks it (N1, N2), and
runs the adoption of 7.6 with the snapshot's recorded settings; its topology check is 13.2's (the clone's catalog would name old primaries after a failover,
R14), and its ledger rule is 7.4's.

## 13. Going back to a snapshot of a database

### 13.1 What it does, and the choice made at each going back (C-d)

Going back **replaces the live database under a closure**: the database that holds the live name is renamed to a private name and kept as a snapshot of kind `beforeGoBack`; another database
takes the live name; the properties of the database (owner, ACL, settings, comment, connection limit) move from the old live database to the one that takes the name; the control plane
records the result and opens the database. Everything written since the snapshot is in the kept snapshot **until an administrator deletes it: it never expires by itself (C-j)**.

**The administrator chooses how the incoming database is made, at every going back, among three methods.** The request carries `method`: `swap`, `copy` or `copyOpen`; there is no default value, no setting and no
remembered choice, a request without it is refused (400 `validation_failed`), and the plan shows the three methods side by side with what each costs on this cluster now.

| | `swap`: swap names, keep the old state | `copy`: copy the snapshot into place, under the closure | `copyOpen`: copy while the database is open, then a short closure |
|---|---|---|---|
| The database that takes the live name | the chosen snapshot itself | a copy of the snapshot, made under a private name (`kingres_clone_*`, the copy of 12.5) **after the live database was closed** and before the names are swapped | the same copy, made **before** the closure while the live database keeps serving; then the closure and the swap |
| The chosen snapshot afterwards | **consumed**: it is the live database and is no longer a snapshot; to go back to that point again, go back to the kept state, or take a new snapshot after the going back | **stays**, and can be used again | **stays**, and can be used again |
| Disk and time for a copy | none: a rename moves nothing | a full copy of the database on every server and every standby, made while the live database is closed (the standby replays it: `clone.maxStandbyReplaySeconds` applies) | the same full copy, made while the live database is open |
| Databases on disk afterwards | the live one and the kept state | the live one, the snapshot and the kept state | the live one, the snapshot and the kept state |
| Snapshots counted afterwards | the same number (one consumed, one made) | one more | one more |
| Closed window | seconds | **as long as a clone** of this database on this cluster (the copy time of the slowest instance, 16.3), bounded by `clone.maxClosedSeconds` | **seconds**, like `swap`: the closure holds only the checks and the renames |
| What the live database pays | nothing | nothing (nobody uses it) | **the costs below, while the copy runs** |
| Refused in addition | | `snapshot_limit`, `insufficient_disk`, `standby_replay_too_long`, `closure_deadline` for the copy | the same, and **`sync_apply_in_use`** |
| What the administrator loses | the chosen snapshot, as a snapshot | nothing but what every going back drops: the database is closed from the moment of the confirmation, so nothing is written after it | what every going back drops **and everything written during the copy and until the closure** (it is in the kept state like every other write since the snapshot); the confirmation says when that is |

**What `copyOpen` costs the live database while the copy runs** (decided by the owner on 2026-11-30 as a third method; the plan and the confirmation state these costs, 13.5):

- `FILE_COPY` forces **two immediate checkpoints that flush every dirty buffer of the instance** (P4) while production runs, and up to `clone.maxClosedSeconds` (30 minutes by default) of sequential read and
  write of the whole snapshot on the same disks; `WAL_LOG` writes the whole database into the WAL of the open instance.
- The standby replays the copy after the primary has finished it and applies nothing else meanwhile (P6, R29): commits of the live database that are waiting for a standby wait for that replay, and a synchronous
  standby that runs out of space during the replay blocks the commits of the open database (section 25). **That is why `copyOpen` is refused when any database on the servers uses `syncApply`** (durability
  `remote_apply`, which makes every commit wait for the standby to apply it): the refusal is on the registry (`kingres_cp.database_setting.durability = 'syncApply'` of any database), on the effective
  `synchronous_commit` of every instance that copies (read by the storage report, 16.1) and on any per-database or per-role setting that gives `remote_apply`; the answer is 409 `sync_apply_in_use` naming
  the databases or instances, and the other two methods stay available. During a closure none of this matters, because nobody commits.
- A read replica serves stale data for the replay time.
- Commits can be slower for the length of the copy even without `syncApply`: the disks and the checkpointer are busy. The plan shows the estimated copy time and says it.

**Consistency, which does not depend on the method.** Every method brings in a database that was cut under a closure of section 8 (no session, no prepared transaction on any group): `swap` uses the snapshot
itself, `copy` and `copyOpen` use a copy of it, and a database copy carries no prepared transaction (it carries the files; `kingres.dtx_*` rows of the snapshot belong to its cut). So the incoming database
is consistent across groups whenever it is copied, and an open live database does not enter it. What the live database does during `copyOpen` only changes what is dropped. The closure, the quiet phase and the
catalog check that follow are the same for the three methods.

**The closure's task and the copy's clock.** For `copyOpen` the open copy runs **before** the closure record exists, so its start is kept in the task input (`copyStartedAt`) and bounded by the same
`clone.maxClosedSeconds`; a new leader reads it from the input and cancels the copy when the limit has passed. A failover that starts during the open copy cancels it within a second, as it does a closure (section 3).

### 13.2 What is refused, before anything is closed (the plan and the first step both run these)

| Refusal (code) | When |
|---|---|
| 403 `clone_snapshot_disabled`, 403 `forbidden` | the part is off; the role is not `kingres_admin` or cannot act as the owner of the live database |
| 400 `validation_failed` | `method` is missing or is not `swap`, `copy` or `copyOpen` |
| 409 `sync_apply_in_use` | **method `copyOpen` only**: a database on the servers uses `syncApply` (13.1); the answer names the databases or instances |
| 409 `snapshot_limit`, `insufficient_disk`, `standby_replay_too_long` | **methods `copy` and `copyOpen` only**: the count would be exceeded by one more snapshot, the share of the disk by the size of the **old live database** that becomes the kept state, the free space after the worst case by the size of the **snapshot** that is copied (the two sizes differ: `swap` and `copy` both add the kept state to the share, and only `copy` needs space for a copy), or a standby would replay the copy for longer than the limit (8.5); the plan shows these for `copy` and `copyOpen` and not for `swap` |
| 409 `snapshot_not_ready` | the snapshot is not `ready` on **every** group (a database `kingres_snap_<...>` with the marker, owned by the service role, exists on each; read now) |
| 409 `topology_changed` | the **stored fingerprint** (8.3: groups, primaries, nodes with host, port and role, catalog term) differs from the live one: a failover since, a server or a standby added or removed. The answer lists the differences. Going back to an older catalog would put back a catalog that names a primary that is not the primary any more (R14). **The map version is not compared**: a distributed table created, altered or rebalanced since does not stop a going back (C-k) |
| 409 `settings_changed` | `sharding_enabled`, `bucket_count`, `ledger_mode`, or the extension set or any extension **version** of the live database differs from the snapshot's (R5: these only ever change one way, so the database cannot be put back to where they were without losing the change) |
| 409 `ledger_in_use` | the live database or the snapshot has the extension `kingres_ledger` (7.4) |
| 409 `logical_slots_present` | a logical replication slot or a subscription ties the live database on any primary (P11): the consumer would be left reading a database that no longer has the name; the request may carry `acknowledge: ["logicalSlotsLeft"]` and the slots are listed in the confirmation |
| 409 `source_busy`, `database_task_running`, `database_closed` | a layout task, a failover or a switchover, another task on the database or its tables, or a closure exists (5.4) |
| 409 `in_doubt_transactions` | at the closure: a prepared transaction that is not the extension's |
| 409 `servers_mixed_versions` | rule 14 |
| 400 `validation_failed` on `/confirm` | the body's `confirm` is not the exact name of the database |

### 13.3 The steps of the task `database.snapshot.revert` (subject `database/<name>`)

| # | Step | Does | Interruptible |
|---|---|---|---|
| 1 | Check the request | 13.2; reads the live strict and stored fingerprints and settings; allocates the `beforeGoBack` snapshot row (`creating`) and its private name | no |
| 2 | Record the closure | `db_closure` (reason `goBack`) and per group, the stamp | no |
| 3-4 | Close the door, wait for quiet | phases A and B on the **live** database (the live database is never marked as not accepting connections: R26) | yes |
| 5 | Verify | on every group: the incoming snapshot exists with its marker, has no session, is owned by the service role; no session of any role in the live database (retry as phase C); the strict fingerprint once more; no failover or switchover unfinished | yes |
| 6 | Swap the names | per group, **in one transaction**: `ALTER DATABASE <live> RENAME TO <before name>`, `ALTER DATABASE <before name> ALLOW_CONNECTIONS false`, `ALTER DATABASE <snapshot name> RENAME TO <live>`, `ALTER DATABASE <live> ALLOW_CONNECTIONS true CONNECTION LIMIT 0`, `COMMENT ON DATABASE` for the markers (a rename is transactional: `RenameDatabase` updates the catalog row and needs no session, P8, and `AlterDatabase` runs in a transaction block, `dbcommands.c:2368`, with `SET TABLESPACE` the only exception; **[Needs verification]** T12 that all of it commits together and replays on a standby). **After it the database that holds the live name accepts connections for the service role only** (limit 0), so the failover and the registration of standbys list it and follow its catalog like any database's (R26). The swap is **reversible** until step 11 | no |
| 7 | Carry the properties | the owner, ACL, comment (the original, from the closure record), connection limit and every `pg_db_role_setting` row **of the old live database** (read by its oid, now under the other name) onto the database that took the name (rule 10) | no |
| 8 | End the sessions on the standbys | `pg_terminate_backend` on every standby of every group for the **old live database** (it is the `beforeGoBack` snapshot now; the same for all three methods) and for none other: a rename replays on a standby without ending its sessions (`dbcommands.c:1970-1996` checks the local process array only), so a reader on a hot standby (R14's README, hot standby reads) would stay bound to the old oid and read the discarded data for ever; pooled connections to a standby reconnect to the new database | no |
| 9 | Check the catalog | **the catalog check of the import (R27)**: the live-named database's `kingres.node` rows against the system database's copy by host and port, no failover or switchover unfinished; `kingres.check_cluster()` empty. **On a difference or an unfinished failover the swap is reverted** on every group (the same transaction, backwards, by the markers) and the task fails, retryable; this is rule 16 and the reason the swap is reversible | yes |
| 10 | Reconcile | the table snapshots of the database (7.2 and 13.5), `database_setting` (equal by 13.2, so only `created_*` stay), the warm policies of phase 20 (`warmup.Rebind` of the database, best effort: every `pg_database.oid` of the live name changed, so every policy would be `tableChanged`, R21), the `db_snapshot` rows (method `swap`: the chosen one deleted; method `copy`: the chosen one kept; the `beforeGoBack` one `ready` with its fingerprint and label and **no expiry**, C-j) | no |
| 11 | Open the database | **the point of no return**: the commit mark `goback-committed:<id>` is written and read back (`Committed`/`Mark`, R9); then per group the connection limit of the live database, the comment and the stamp removed; `db_closure` removed; the caches of the control plane that name the database or its oid are dropped (the invalidations the end of an import makes, R8: **[Needs verification]** which they are, T12). **The catalog check is run once more immediately before the mark** (as `recheckImportCatalog` does after the last rename): a failover that raced steps 6 to 9 reverts the swap instead of opening a database that names a demoted primary | no |
| 12 | Finish | audit, an event, the `beforeGoBack` snapshot announced | no |

**Methods `copy` and `copyOpen` (C-d) add steps and change others; the rest is as written.** Step 1 also allocates the private name of the copy, runs the refusals of the `copy` columns of 13.2, and records the
estimate of the copy. **Method `copy`:** steps 2 to 4 (record the closure, close the door, wait for quiet) are as written. **Step 4a, copy:** on every group `CREATE DATABASE kingres_clone_<id>_<nonce> TEMPLATE <the
snapshot's private name> STRATEGY ... ALLOW_CONNECTIONS false`, owned by the service role, with the marker comment, **while the live database is closed** (the snapshot has no session by
construction, P2 holds at once). The copy is created closed at once, like the snapshot's own copy (12.1): a copy made as an ordinary database would be listed by the failover walk and by
`CollectGlobals` (R3) and open to `CONNECT` for PUBLIC until step 6, and a session in it would make the rename of step 6 fail (`CountOtherDBBackends`, P8). It is interruptible and **inside the
closure's deadline** (`db_closure.deadline_at`, 8.4: the closure started at step 3, so one clock bounds the quiet wait and the copy); a cancel, the deadline or a failover cancels the statement, removes the copies,
reopens the live database and ends the task. **Method `copyOpen`:** the same statement runs as **step 1a, before step 2**, with the live database open, with `copyStartedAt` kept in the task input and the same
limit (13.1); a cancel, the deadline or a failover during it removes the copies and ends the task before anything was closed. **Step 1b, check the copy:** the copy exists on every group with the size of the snapshot
(N1, N2 of 12.5). Steps 2 to 5 follow as written. **After the open copy and before the closure the task reads the strict and the stored fingerprints again** (the topology may have changed during the copy, 13.2): a difference ends
the task before the closure and removes the copies. For `copy`, **step 4b** is the check of the copy (N1, N2). Step 5 (verify) is as written. In **step 6** the incoming database is the copy and not the snapshot, and the
step sets `ALLOW_CONNECTIONS true`, `CONNECTION LIMIT 0` and the markers on it as it does for the snapshot. In **step 10** the `db_snapshot` row of the chosen snapshot **stays** `ready`, and the `beforeGoBack` row is
added with the size of the old live database (`sizes`, read at step 1 and recorded here, which the limits of 12.4 use). The point of no return is still step 11; before it a cancel or a failure reverts the renames and
**removes the copy**. The whole task is one subject, one task (`KX-P23-A` to `KX-P23-C` hold from step 1, 5.4). The `/clone/step` kind `copy` of these methods carries the snapshot as its template and refuses
any other source: the template name is checked against the prefix `kingres_snap_` and its marker, so a fenced call cannot copy a live database that is open.

The engine rule (R9): before step 11 a cancel or a failure **reverts a swap that was made**, reopens the live database and the task ends (`OnFail`); after step 11 a failure pauses
the task as committed with the note "going back has passed its point of no return; it only goes forward", and `Resume` finishes it. `CanceledNote` for an operator that
cancels a committed task says what state the cluster is in and that going back to the `beforeGoBack` snapshot afterwards undoes it.

### 13.4 Undoing a going back

Going back to the `beforeGoBack` snapshot, which is an ordinary snapshot: the same task, the same checks (the topology must still be equal), the same choice of method. With `swap` the
result is the state before the first going back and the kept state is consumed (the state that was live before the undo becomes the new `beforeGoBack`); with `copy` the kept state stays as well.

### 13.5 What is lost, said plainly (the confirmation text)

The console and the CLI print this before they ask for the name of the database; the plan returns the pieces:

0. **The method you chose, what it costs, and when it takes effect.** `swap`: "snapshot #n becomes the live database and is no longer a snapshot; nothing is copied; the database is closed for about `<seconds>` seconds from the moment you confirm". `copy`: "a full copy of snapshot #n (`<size>` on every server and standby) becomes the live database; the snapshot stays; one more snapshot of `<size>` is kept on every server; **the database is closed from the moment you confirm for about `<estimated copy seconds>` while the copy is made, and goes back at about `<time>`**". `copyOpen`: "a full copy of snapshot #n (`<size>` on every server and standby) is made **while the database stays in use, for about `<estimated copy seconds>`**, and the database goes back at the closure after that, at about `<time>` (a closure of a few seconds); **everything written until then is dropped as well**, and an application that must not write after your decision has to be stopped by you. **While the copy runs the servers write out everything in memory twice and use the disks heavily, commits can be slower, replicas read stale data, and the standbys apply nothing else while they copy; the method is refused when any database uses the strictest write confirmation (`syncApply`)**; the snapshot stays; one more snapshot of `<size>` is kept on every server". The plan returns `estimatedClosedSeconds`, `estimatedCopySeconds` and `closureAt` for each method and prints the three texts, and the confirmation prints the one of the method chosen.
1. **Every write since `<taken at>` (`<age>` ago) disappears from `<db>`.** It is kept in the snapshot "before going back", which **does not expire by itself**: it stays on every server and standby, at `<size>`, until you delete it (section 12.4);
   it is not in the database any more, and an application that saw it (an order number, an email) has seen something that is not there. The console says where the kept state is
   when the going back ends: it is the only copy of those writes, and it counts against the limits of 12.4 until it is deleted.
2. **Sequences go back with the data**: identity and `serial` values issued after the snapshot are issued again.
3. **Objects created since are gone and objects dropped since are back**: tables, functions, grants inside the database; table snapshots taken since are in
   the kept snapshot (the registry is rebuilt from what the database holds); settings of the database (owner, grants, per-database parameters) are **not** rewound; the
   security label and the cumulative statistics of the database (keyed by its oid) are those of the database that took the name, which has none from the live one.
4. **Every session on a primary is ended**, and so is every session on a standby that reads the old database, on every server; the database is unavailable for the closure (the
   plan's estimate: seconds, since a rename moves nothing).
5. **The warm tables of phase 20 are cold** and their policies are re-bound (the database is another one under the name).
6. **A logical consumer** (a slot, a subscription) stays attached to the database that was live, which is now the kept snapshot (only when acknowledged).
7. **The ledger**: not applicable; a database with the extension cannot go back (7.4).

## 14. Snapshots of a table

### 14.1 What is supported

| Class of table | Supported | How the snapshot is kept |
|---|---|---|
| Ordinary heap table (one node: it lives on the map group primary when the database is sharded) | **yes** | an ordinary table next to the source's node |
| Reference table | **yes** | a reference table (`create_reference_table`), so that a going back is a statement that every node can run (R16; **[Needs verification]** T17 whether an ordinary table on the map group primary would do, which saves a copy per node) |
| Hash-distributed table | **yes** | a distributed table **colocated with the source** (same distribution column, same colocation group), so that its rows are on the same groups, follow every bucket move and split with the source, and the copy and the reload are the colocated `INSERT ... SELECT` that the extension ships whole to every group (R16, R17) |
| User-partitioned table (RANGE/LIST/HASH parent) on one node | **yes (step 14)** | one plain table that holds the rows of every partition; a going back loads them through the parent (choices 92, 93) |
| User-partitioned distributed table (the bucket partitions partitioned again) | **not yet: T18** | needs a decision on how a plain snapshot table colocates with a partitioned distributed one; **[Needs verification]** T18; refused with the reason |
| Columnar table on one node | **yes (step 14)** | a columnar table too (choice 94) |
| Columnar distributed or reference table | **not yet: T18** | the colocated bucket moves of columnar relations (R17: "run `kingres.columnar_compact` afterwards"); **[Needs verification]** T18; refused with the reason |
| Ledger table and its history table | **refused** (`table_is_ledger`): `TRUNCATE` is rejected on ledger tables (R18) and a copy would carry a history that cannot be put back | |
| Partition leaf, bucket partition, foreign table, unlogged or temporary table, a table of an extension (`kingres`, `kingres_snapshot`, `pg_*`), a table that holds code of a role that is not a superuser (the trust check of the import, R8) | **refused** (`table_not_supported`, with the reason) | |

### 14.2 Where it lives

In the **same database**, in the schema `kingres_snapshot` (owned by the service role, `REVOKE ALL ... FROM PUBLIC`, readable by members of `pg_read_all_data`
only, as any table of a superuser), as `kingres_snapshot.t<id>_<nonce>`. It is in the same database because a copy of a table has to be made by a statement
that sees both tables, on the node where the rows are; PostgreSQL has no statement that copies between databases and the project refuses the extensions that
would (`postgres_fdw`, `dblink`). It has columns of the source and nothing else: `CREATE TABLE ... (LIKE <source> EXCLUDING ALL)` copies names, types,
collations and `NOT NULL`, and none of the defaults, constraints, indexes, identity or generation (a generated column becomes a plain column that holds the
value). Its **comment** is a small JSON document `{"kingresTableSnapshot": id, "label": ..., "takenAt": ..., "signature": ..., "class": ...}`, so the registry
(`table_snapshot`) can be rebuilt by reading the database (after a clone, a going back or a restore: 13.3 step 10).

**What it costs the user's database that it lives in:** objects in a schema the user did not make (the console and every list of tables filter the schema
`kingres_snapshot`, as they filter `kingres`: a change in `listTables`, the export of a database, the structure of section 11); the rows of the snapshot in the
`pg_dump` of a user who dumps the whole database (the guide says to exclude the schema, `-N kingres_snapshot`); the database export of phase 14 must **skip the
schema**, a change of its collector (build step 9, section 27); colocation with the source (14.6).

### 14.3 Taking one: the cut

The cost the owner must know first: **no cheap copy exists** (section 1): the snapshot is a full copy of the table's rows, without its indexes, per group.

| Class | Consistency | Does the source's writers wait? |
|---|---|---|
| Ordinary, reference | one statement `INSERT INTO snap SELECT ... FROM src` in `READ COMMITTED`: one statement snapshot, a state the table really had on that node | no |
| Hash-distributed | **a cut across groups with no distributed transaction half in it**: (1) an early look: every group reports no prepared transaction of the database, else the snapshot waits `clone.quietSeconds` for `kingres.recover_prepared_transactions()` **through every group's instance** and then refuses (`in_doubt_transactions`); (2) the leader raises the **barrier** of `create_restore_point` on every primary with `kingres.internal_restore_barrier('on', ttl)` in one session per group and waits until none is in flight (`'state'`); (3) **inside the barrier, in the same session of each group, `pg_prepared_xacts` of the database is read again before any snapshot is taken**: a transaction whose second phase failed or was deferred to recovery is "over for the barrier" (R13) and committed on one group while still prepared on another, so it would be in one group's copy and not in the other's; any row aborts the cut (the barriers are lowered, recovery is called, the cut is retried at most three times, then `in_doubt_transactions`); (4) in the same session each group starts a `REPEATABLE READ` transaction and takes its snapshot (`SELECT pg_catalog.txid_current_snapshot()`); (5) every barrier is lowered (`'off'` with its generation), a matter of milliseconds; (6) in each session, with `kingres_shard.enable_routing = off`, `INSERT INTO <snap> SELECT * FROM <src>`: with routing off both read and write the group's own partitions only, which are the same buckets because the snapshot is colocated; the statement runs under the snapshot of step 4; the row counts of source and snapshot are compared in the same transaction | **no** for the copy; for the milliseconds of the barrier, transactions about to prepare on any table of the database wait (the barrier is database-wide, R13) |
| Fallback if T16 fails | `LOCK TABLE <src> IN EXCLUSIVE MODE` in each group's session in node order, as the blocking `create_distributed_table` does (R16 says `LOCK` is local, so the leader takes it per group), then the same copy | yes: writers of **this table** wait for the whole copy, and a writer that holds locks on the next node forms a distributed deadlock that the extension's detector cancels (`README` "Waiting") |

**The barrier is cluster-wide and not exclusive.** `kingres.internal_restore_barrier('on')` does not wait for or refuse an existing barrier: it raises a new generation and takes the ownership (`ha.c:906-916`); the earlier owner's lowering then finds another generation and answers `held = false`. Four callers use the barrier (phase 19's restore point, phase 22's point before and after a backup, this cut, phase 24's cutover); two at once do not serialise, they invalidate the first. The wrapper of 24.1 therefore **uses the cut only if `held` was true on every group when it lowered its barrier** (the same check `create_restore_point` makes, README "the barrier was up the whole time"); otherwise the cut is dropped and retried, at most three times, then the task fails with `barrier_contended` and the snapshot is removed. Each caller stalls the commits that are about to prepare for the milliseconds it holds the barrier, and a second caller makes the first retry. A cluster test with two callers at once is in T16.

The barrier belongs to the backend that raised it and falls when that session ends or aborts, and expires by itself (R13), so a leader that dies leaves no
barrier up. The session that holds the `REPEATABLE READ` snapshot is a long transaction of the service role in the user's database for the copy: it holds back
the vacuum horizon of that database for as long as the copy takes (bounded by `tableSnapshots.maxCopySeconds`, default 3600, section 6), which the guide says.
**[Needs verification]** T16: with a write load of multi-node transfers whose total is invariant, the sum over the snapshot equals the invariant on every
snapshot taken (a hundred of them), on both majors; the number of in-flight transactions at the barrier; whether the service role may call
`internal_restore_barrier` from the leader's sessions (it is a superuser function, R13) and whether a new public wrapper in `kingres_shard` is cleaner
(a version of the extension, so a decision of the owner's team, not of this design).

The row counts, bytes and the signature are recorded in `table_snapshot` when the copy ends; `state = ready`.

### 14.4 The task `table.snapshot.create` (subject `table/<db>/<schema>.<table>`, R11's form; one unfinished table task per table)

Steps: Check the request (switch, role, the class, the refusals of 14.1, the limits `maxPerTable`, `maxBytes`, free space on every server for the worst case:
the heap of the table per group, the reference table times the nodes; no layout task, no table operation of `kingres.table_operations`, no unfinished table
task of the table; mixed versions); Make the snapshot table (create, distribute or make reference, comment, privileges, registry row `creating`); Take the cut and copy
(the table above); Check the copy (counts, signature); Record (row `ready`, audit). Failure removes the snapshot table through the cluster session and the row.
`Interruptible` in the copy; `Cancellable` throughout (the source is never changed).

### 14.5 What happens to a snapshot when the table changes

- A **console operation** that changes the table's structure or distribution (`table.alter`, `table.undistribute`, `table.distribute`, `table.partition`,
  `table.setStorage`, a drop or a rename by the console) is refused with 409 `table_has_snapshots` naming the snapshots, because a colocated snapshot is a member of
  the table's colocation group and because a going back needs the same structure; the administrator deletes the snapshots or accepts that the operation
  deletes them (`deleteSnapshots: true` on those requests: an additive field of the existing requests).
- A **statement of a user** (`ALTER TABLE ADD COLUMN`, a `DROP TABLE`) cannot be refused by the control plane: the snapshot becomes `sourceChanged` (the signature differs)
  or `sourceMissing` (the table is gone), detected when the list or the going back reads the catalog, and is then **only deletable** (and, for
  `sourceChanged`, a going back is refused with the difference named).
- A **bucket move, split or rebalance** moves the snapshot with the source (colocated, R17): it costs the moved bytes twice, and the plan of the rebalance counts the
  snapshot's weight. A table with snapshots that a user finds expensive to move is the reason `tableSnapshots.maxPerTable` is small.
- **Expiry**: `expires_at` as for databases; the job of 12.4 deletes expired table snapshots too, and gives way the same way.

### 14.6 What the colocated snapshot costs (said once)

A snapshot of a distributed table is a table of the colocation group of its source. So: the group's `kingres.colocation` row has one more table (the console's
list of colocated tables shows it, marked); a bucket move or split of the group moves or copies it too (R17: "a bucket move moves the colocated tables of a group
together"); `alter_distributed_table` of the source with `cascade_to_colocated` would take the snapshot with it (which is why the console operations refuse,
14.5); the rebalance sees its bytes. None of this is a defect: it is the price of getting, without code in the extension, a copy that stays on the groups of
its source, can be moved with it, and can be reloaded by a statement the extension ships whole.

## 15. Going back to a snapshot of a table

### 15.1 Reload under a lock, not a swap

**Chosen: the table is emptied and refilled from the snapshot in one distributed transaction. The table object, its structure, and everything that depends on
it (views, grants, foreign keys, sequences, publications, triggers) are not touched.**

| | Reload (chosen) | Swap of names (what the online operations do, R17) |
|---|---|---|
| What must be carried by hand | nothing: the table object stays | sequences, owner, privileges, comments, foreign keys (`NOT VALID`), views (a blocker today), storage parameters (R17: the list is long and each item had findings in review) |
| Structure of the snapshot | must equal the table's now (signature) | the snapshot's own, which then differs from what dependents expect |
| Lock | `ACCESS EXCLUSIVE` on every node from the `TRUNCATE` to the commit: **readers wait too** for the copy | readers wait only at the swap; writers wait for the whole copy (the blocking variants) or not at all (the online ones, which need a capture trigger and a replay engine) |
| Cost of the lock | the time of one copy of the table (bounded by `tableSnapshots.maxLockHoldSeconds`, the size by `maxBytes`) | seconds at the swap for the online kind, which the extension has written for distribute, undistribute and alter and not for "restore from a copy" |
| New extension code | none | a function of `kingres_shard` that rebuilds from a given source: a new increment of the extension |
| Failure | one transaction: everything rolls back | the extension's undo, which exists for its own operations |

A swap that does not interrupt readers is what a later increment would add, in the extension, if a table too big for the lock is a real case. This phase
keeps the lock honest: the plan shows the estimate (the table's bytes over the copy speed), the readers' wait, and the limit; a table over the limit is
refused with a message that says to take a database snapshot instead.

### 15.2 What is checked before the lock (`table_snapshot_checks`)

`signature` equal (else 409 `table_changed`, naming added, dropped and retyped columns); the table is the one the snapshot was taken of (`bound_table_oid`: a dropped
and re-created table with the same columns needs `acknowledge: ["tableReplaced"]`); class unchanged; for a distributed table the colocation group and its
bucket count unchanged (409 `layout_changed`) and the snapshot table is still a member of it; **no foreign key references the table** (PostgreSQL refuses
`TRUNCATE` of a referenced table: 409 `table_referenced`, listing the tables; a key from the table to others is fine and is checked by the reload);
no trigger or rule on an ordinary table (409 `table_has_code`, since the reload runs as the service role; distributed and reference tables cannot have
triggers, R16); the table is not a ledger table; no layout task, table operation or other table task; the snapshot is `ready` on every group; free space is not needed
(the reload frees what the `TRUNCATE` drops) except for `keepBefore`.

### 15.3 The statements

By the service role in one session on the map group primary (the extension propagates and commits in two phases, R16), after the schema trust check and
`lockTrusted`'s table check, as typed and qualified SQL with identifiers from `sqlx`. **The first statement of the transaction takes the table's lock** so that the
kept copy is exact: a copy made before the lock would be wrong, because a row committed while the kept copy was read would have been in neither the kept copy nor the table
(`INSERT ... SELECT` takes only `ACCESS SHARE`, so writers go on until the `TRUNCATE`).

```
BEGIN;                                         -- READ COMMITTED
SET LOCAL lock_timeout = '<the short per-attempt wait>';       -- the task retries up to lockWaitSeconds
SET LOCAL statement_timeout = '<maxLockHoldSeconds>s';        -- per statement; the task bounds the whole hold
-- the lock, first:
LOCK TABLE <table> IN ACCESS EXCLUSIVE MODE;              -- an ordinary table: its one node
SELECT kingres.lock_table_everywhere('<table>'::regclass); -- a distributed or reference table instead (C-n): every node, see below
-- keepBefore (default true): the exact state before, now that no writer can be in the table
INSERT INTO kingres_snapshot.t<before> (<all columns>) SELECT <all columns> FROM <table>;
TRUNCATE TABLE <table>;                        -- propagated
INSERT INTO <table> (<columns without generated ones>) [OVERRIDING SYSTEM VALUE]
    SELECT <the same columns> FROM kingres_snapshot.t<id>;     -- colocated: shipped whole
COMMIT;
ANALYZE <table>;                               -- local, per group, best effort
```

**The lock on every node (C-n).** `LOCK` is local (R16: the extension does not propagate it), so for a distributed or a reference table the first statement is the new function of `kingres_shard`,
`kingres.lock_table_everywhere(relation regclass)`, which takes `ACCESS EXCLUSIVE` on the table here and on its partitions or its copy on every node, **inside the caller's transaction** (the locks are held
to its end, in the same two-phase transaction as the later statements), and refuses outside a transaction block and on a standby. For an ordinary table the first statement is the local `LOCK TABLE`.
The no-op `ALTER TABLE ... OWNER TO` of the first draft is not used. How the function works matters as much as what it takes:

- **A lost session must abort the transaction, never lose the lock silently.** A remote session that carries only a lock is not a writer and, at `READ COMMITTED`, not a snapshot holder, and
  `discard_connection` tells the transaction that a session was lost ("the transaction must not commit", `note_session_lost`) only for a session that wrote as a user or runs at a snapshot
  isolation level (`node_conn.c:1174-1186`; the lost-work test of `abort_savepoint_failed` and the node timeout is computed from the same flags, `:3549-3560`). Without more, a connection lost or a group that
  failed over between the lock and the `TRUNCATE` would clear the cached session, the next statement would open a new one (`kingres_shard_begin_xact`, `:1459`), and the kept copy would be read on that node
  without the lock: a row committed in that gap would be in neither the kept copy nor the reloaded table. **So the function registers each node's session as a user write**
  (`kingres_shard_begin_write_xact`, which sets `wrote` and `wrote_user`, `:2622-2633`), so that a lost session aborts the transaction; this makes the lock participants two-phase writers
  (`use_2pc`, `:3160`), one more `PREPARE` per node, which the estimate of the plan includes. The kept copy is then exact, or the transaction aborts and the table and the kept copy are unchanged.
- **Short waits, no queueing while holding.** The extension's blocking calls do not queue for `ACCESS EXCLUSIVE` on one node while holding it on others: the bucket move sets a short `lock_timeout` and
  `deadlock_timeout = 100 ms`, refuses when long holders exist, and uses `try_lock_phase` (`bucket_move.c:1342-1356`, `:1520`, `:1643`); the README says why ("Waiting": a writer that holds a lock on the
  next node and waits for the call's lock on this one is a distributed deadlock PostgreSQL cannot see). The function follows that pattern: it tries each node with `NOWAIT` or a short
  `lock_timeout`, and on a holder it **releases what it holds**, raises `lock_busy` naming the holder (a pid and a node), and the task retries the whole function until
  `tableSnapshots.lockWaitSeconds` is over. Nothing queues on node 3 while node 1 and node 2 are locked against every reader and writer. The short `lock_timeout` is applied to the remote sessions too
  (`fanout.c:1056` does it for writers).
- **Order.** The local table first, then the other nodes in node-id order, the order the README promises for writes and the blocking calls. A user's propagated `ALTER TABLE`, the extension's
  `table.alter` and a bucket move take theirs in that order; a different order is a distributed deadlock that only the detector resolves, with the user's transaction possibly the victim.
- **Privilege.** `SECURITY INVOKER`, with the check of `LOCK TABLE ... IN ACCESS EXCLUSIVE MODE` (`UPDATE`, `DELETE` or `TRUNCATE` on the table); `EXECUTE` is not granted to PUBLIC. A role that can only read
  a table cannot ask for a cluster-wide `ACCESS EXCLUSIVE` on it.
- **The hold is bounded by the task, not by one setting.** `SET LOCAL statement_timeout` applies to each statement, so the kept copy, the `TRUNCATE` and the reload each start a fresh timer and the whole
  hold from the lock to the commit could be about three times `tableSnapshots.maxLockHoldSeconds`. The task keeps the start of the transaction and cancels the session when the hold passes the setting;
  the plan says "per statement" for the individual timeouts and states the whole hold as the bound.
- **Version.** The plan refuses (409 `extension_version_required`, naming the database, the group and the version to update to) unless the `kingres_shard` of **every group the function reaches** has it,
  not only the map group's.

The function is a new version of the extension (section 23). **[Needs verification]** T17 and T31: that the function takes the lock on every node before the first read, that a writer started before it
waits and one started after it waits, that it runs in the same transaction as the later statements, that it is not rejected for a table that has dependent objects, that on a standby it is refused,
and **that a session killed, a connection dropped or a group failed over after the lock and before the first read aborts the transaction at `READ COMMITTED` and leaves the table and the kept copy unchanged**.
T31 also runs the function against a concurrent propagated `ALTER TABLE`, a `TRUNCATE` and a bucket move, in both start orders, and a lock followed by a distributed read of the same table in the same
transaction (the colocated `INSERT ... SELECT` and the scan fragments must reuse the session that holds the lock; `fragment_scan.c` and `dist_scan.c` were not read for this). Because the function exists, the fallback of the
first draft (a kept copy that is not exact) is gone: the kept copy is taken after the lock on every node and is exact, or the going back is refused.

`keepBefore` makes a second snapshot (label "before going back to #n") **inside** the lock so that it is the state that was replaced; its table is made
(distributed, colocated) **before** the transaction, empty, and removed by `OnFail` if the transaction does not commit. The lock lasts for two copies instead of
one: the plan says so, and the request may set `keepBefore: false`. A count check follows inside the transaction: the rows of the table equal the snapshot's
recorded rows or the transaction is rolled back (`restore_count_mismatch`). Any error (a constraint the old rows violate against rows that exist now,
`restore_violates_constraints`; a timeout; a node that fails) **rolls back the whole transaction on every node**: the table is as it was.

**When the colocated statement is not shipped.** The extension ships `INSERT ... SELECT` whole only when every expression is built in and immutable on built-in types
and the target has no trigger, rule or row-level security (R16, README "What qualifies"): a table with a column of a user-defined type that the shipping analysis does not
accept takes the row router instead, which is correct and slower (every row passes through the map group primary). The plan says which of the two a table will get
(`SET client_min_messages = debug1` shows it; the leader asks `EXPLAIN` of the statement before it starts), and the estimate of the lock uses the slower rate.

**What the statements do and do not do.** Identity and `serial` sequences are **not** rewound (the next value stays above any row, so no value is reused for a
different row; this differs from going back for a database, 13.5); generated columns are recomputed; a publication that publishes `TRUNCATE` sends the `TRUNCATE`
and the rows to its subscribers (listed in the plan); the table's pages in memory are cold afterwards (phase 20's keeper re-warms; the table keeps its oid: a
`TRUNCATE` changes the file, not the oid, so no policy is re-bound; **[Needs verification]** T17, the oid across `TRUNCATE` on a distributed table).
**[Needs verification]** T17: that the statements above are accepted for each class (the colocated `INSERT ... SELECT` is shipped whole; `OVERRIDING SYSTEM
VALUE` on a distributed table; a `TRUNCATE` and an `INSERT` of the same table in one distributed transaction), and what happens when a node dies between
the `TRUNCATE` and the commit (`recover_prepared_transactions()` finishes it).

### 15.4 The task `table.snapshot.revert` (subject `table/<db>/<schema>.<table>`)

Steps: Check the request; Make the table for the state before (when `keepBefore`; it is filled inside the lock, 15.3); Reload the table (the transaction; **not interruptible once the `TRUNCATE`
is sent**: a cancel is a rollback request that the statement timeout and the cancel of the session honour, and the task waits for the result); Check the table;
Record. It is cancellable until the reload starts. No point of no return other than the commit of the transaction, whose outcome the step reads back (the
count of rows) when the leader was lost: the step is made idempotent by recording the transaction's intent in the task input (`reloadId`) and a marker row in
the snapshot table's comment, as the table import records its commit intent (R8's neighbour in the import design).

## 16. Space, strategy and the file system probe

### 16.1 The storage report (a new internal call, because R12)

`POST /storage/report` (policy `LeaderOnly`, R24) with `{database}` answers, for each instance the called server runs (primary and standbys):

```
{ instanceId, groupId, role, dataDirTotalBytes, dataDirFreeBytes, deviceId (opaque, equal for instances on one file system),
  walDeviceId, walDirFreeBytes (the device of pg_wal, which may differ),
  fsType (statfs f_type as hex, for display), databaseBytes (pg_database_size, also on a standby), 
  fileCopyMethodEffective (SHOW file_copy_method), fileCopyMethodHasClone (pg_settings.enumvals contains 'clone', P5),
  blocksShare: "yes" | "no" | "unknown", probedAt, replayLagBytes (standby), copyBytesPerSecond (measured by the probe) }
```

Free space is read with `statfs` of the instance's data directory by the called server itself (the service user can: `diskFreeOf` does it for its own
disk, R12), so the report extends what exists to the other servers. The leader groups instances by `deviceId` and computes, for each file system, `need =
sum of databaseBytes of the instances that copy` (the worst case, rule 7; a snapshot's bytes are counted for the same file systems for the limit of
`maxBytesPercent`) **plus, for the file system of `pg_wal`, the WAL that the strategy writes**: nothing to speak of for `fileCopy`, the size of the database for
`walLog` (P4), and in both cases the WAL that a lagging standby's slot retains while it replays; when `pg_wal` is on the data device the two add up. It refuses when
`free - need < clone.freeSpacePercent` of the total, naming the server and the instance. **A server that cannot be asked (down, mixed version) is a refusal, not a
skip**: the import's check skips an unknown server (R12) and this one does not.

**A standby that runs out of space while it replays the copy is the dangerous case.** `copydir` in `dbase_redo` raises its error in the startup process, which is fatal; the
standby restarts, meets the same record and fails again, the primary's cancel of the statement cannot stop it (the statement has finished), and a synchronous standby that is down
blocks the primary's commits (P6). So the storage report is **read again for every standby immediately before the copy statement runs**, with a reserve twice
`clone.freeSpacePercent` for a standby, and a standby that no longer has room stops the task before the copy (`insufficient_disk`). The failure row of section 25 says what to do if it
happens anyway (free space on the standby, or rebuild the standby: the standby of that group is replaced by the existing standby operations).

**The replay estimate.** For each standby the leader estimates the time its startup process needs: for `fileCopy` with `copy`, `databaseBytes` over `copyBytesPerSecond` of that
standby; for `clone` where its probe says it shares, seconds; for `walLog`, the volume over the standby's measured replay rate (the same figure). The plan shows it and the task
refuses above `clone.maxStandbyReplaySeconds` (8.5, section 6).

### 16.2 The strategy of each instance (`clone.strategy = auto`)

1. `fileCopy` with `file_copy_method = clone` when `blocksShare = yes` and the instance's build has `clone` (`fileCopyMethodHasClone`). A copy is a metadata
   operation: seconds, two immediate checkpoints (P4), almost no WAL (P4), no space at the start (F2).
2. Else `walLog` when `databaseBytes <= clone.walLogBelowBytes`: no checkpoint, the whole database through a bulk ring and into the WAL (P4), the standby replays
   blocks (P6).
3. Else `fileCopy` with `file_copy_method = copy`: two checkpoints and one pass over the files; the standby copies the directory itself (P6), which is the
   longest delay of the three for it.
The request's `strategy` overrides (`fileCopy` or `walLog` for every instance) and the setting `clone.fileCopyMethod` (`auto`, `clone`, `copy`, default `auto`, section 6) overrides the method; `clone` forced on a file system that cannot share is the **kernel's silent fallback** (P5: no error) and the plan says
"a forced clone on `<fs>` copies". The strategy is set in the **session** of the statement with `SET file_copy_method` (`PGC_USERSET`, P5): no instance setting
is changed, no reload is made.

### 16.3 What the plan says

Per server and instance: the share of the database, the file system and whether it shares (probe), the strategy, the effect on the instance (two checkpoints /
WAL volume), free space before and after the worst case, **the estimated closed time** and how it was estimated (shared: "seconds, measured on this platform at `<date>`
or not measured"; copy: bytes of the slowest instance divided by the copy speed that the probe measured, marked as an estimate); the standby's effective method
and the replication lag it will see (P6); what the clone will not carry (7); warnings.

### 16.4 The probe

On the plan request, and not otherwise, each server's `kingresd` creates two files below the instance's own data directory (`<data>/base/pgsql_tmp/kingres_probe_<pid>_a`,
8 MiB, written with `O_EXCL`), calls `ioctl(FICLONE)` from one to the other (`unix.IoctlFileClone`), and removes both at once, and at its start removes any
`kingres_probe_*` it finds. A success means the extents can be shared (F1); `EOPNOTSUPP`, `EINVAL` and `EXDEV` mean they cannot; another error is `unknown`. It
also measures the copy speed: it writes a sample larger than the memory the page cache can hold for it (the larger of 1 GiB and a quarter of the server's memory, capped at 4 GiB), `fsync`s it, copies it with `copy_file_range`, `fsync`s the copy and records the time, so that the figure is the disk's and not the cache's (a 64 MiB sample would be served from memory and give a speed far above what a database of tens of gigabytes with many files sustains);
the estimate then applies a safety factor of 2 (8.5). The sample files are removed at once. The service user owns the directory (it runs
`initdb`), so **no privilege is added**; non-Linux servers answer `unknown`. The result is shown with its date; it is a measurement, kept for ten minutes in
memory only so that a plan screen does not probe twice; it is never a switch. **The plan call is a `GET` with a side effect** (it writes and removes these files on every server): it is limited to one probe per server per ten minutes and one plan per database per ten seconds (429 `rate_limited`). **[Needs verification]** T1: the verdict against the real behaviour of
`CREATE DATABASE ... STRATEGY file_copy` with `file_copy_method = clone` on ext4, XFS with and without reflink, Btrfs, OpenZFS 2.2 and NFS 4.2, by free-space
delta and by time; that `IoctlFileClone` is in the vendored `golang.org/x/sys`; that a file in `pgsql_tmp` is on the same file system as `base/<oid>` on every
supported layout (the default tablespace is `base/`; a tablespace elsewhere is out of scope: a database with a user tablespace is refused,
`tablespace_in_use`, because `CREATE DATABASE` would copy it per tablespace, P4, and the probe would not cover it).

### 16.5 The file system as a recommendation (C-b)

The facts above give the owner two honest statements: where blocks are shared a clone or a snapshot of any size costs seconds of closure and almost no space at
first; where they are not, the cost is the database's size in time and in space. The owner decided (C-b): describe which file systems share blocks (XFS with reflink, Btrfs and OpenZFS 2.2 or later), say that nothing in KingresDB requires them, recommend none and make no
install-time check; the probe and the plan are what tell an administrator which they have. The guide goes no further (no suitable file systems named, none recommended).

## 17. REST contract draft

Additive to 0.35.0, revision **0.x.0 (taken at merge)**, following the conventions of `openapi.yaml` (R25): paths under `/databases/{databaseName}`, `x-required-role`, 202 with a
`Task` and `Location`, problem bodies with the codes below, `confirm` typed names for destructive operations, closed enums for audit actions and task kinds.
Roles: `kingres_admin` > `kingres_ops` > `kingres_readonly` (each includes the one below); the roles of every operation are in the table.

### 17.1 Operations

| operationId | Method and path | Role | Answer | Notes |
|---|---|---|---|---|
| `getCloneSnapshotSettings` | `GET /settings/clone-snapshot` | readonly | 200 `CloneSnapshotSettings` | section 6; the three switches and every limit with its range and default |
| `updateCloneSnapshotSettings` | `PUT /settings/clone-snapshot` | admin | 200 | validated against the ranges; 400 `validation_failed` per field; applies to the next task |
| `getDatabaseClonePlan` | `GET /databases/{databaseName}/clone-plan?mode=data\|structure&from=<snapshotId>` | ops | 200 `ClonePlan` | runs the storage report and the probe on every server (a few files of 8 MiB and 64 MiB written and removed, section 16.4): **a `GET` with a side effect**, rate-limited to one plan per database per ten seconds (429 `rate_limited`), and no change of any database |
| `cloneDatabase` | `POST /databases/{databaseName}/clone` | admin | 202 `Task` (`database.clone`, subject `database/<new name>`) | body `DatabaseCloneRequest` |
| `reopenDatabase` | `POST /databases/{databaseName}/reopen` | admin | 202 `Task` (`database.reopen`) | always allowed; 409 `closure_task_running`; 404 `not_found` when not closed |
| `listDatabaseSnapshots` | `GET /databases/{databaseName}/snapshots` | readonly | 200 `DatabaseSnapshotList` | not paginated (at most 50); each item has `canGoBack` and its reason |
| `createDatabaseSnapshot` | `POST /databases/{databaseName}/snapshots` | admin | 202 `Task` (`database.snapshot.create`, subject `database/<name>`) | body `DatabaseSnapshotRequest` |
| `getDatabaseSnapshot` | `GET /databases/{databaseName}/snapshots/{snapshotId}` | readonly | 200 `DatabaseSnapshot` | |
| `updateDatabaseSnapshot` | `PATCH /databases/{databaseName}/snapshots/{snapshotId}` | admin | 200 | `label`, `note`, `expiresAt` (null: never) only |
| `deleteDatabaseSnapshot` | `DELETE /databases/{databaseName}/snapshots/{snapshotId}?confirm=<label or id>` | admin | 202 `Task` (`database.snapshot.delete`, subject `snapshot/db:<id>`) | allowed with the part off |
| `getDatabaseSnapshotGoBackPlan` | `GET /databases/{databaseName}/snapshots/{snapshotId}/go-back-plan` | ops | 200 `GoBackPlan` | the checks of 13.2, what is lost (13.5), the estimate |
| `revertDatabaseToSnapshot` | `POST /databases/{databaseName}/snapshots/{snapshotId}/go-back` | admin | 202 `Task` (`database.snapshot.revert`, subject `database/<name>`) | body `GoBackRequest`: `method` (`swap`, `copy` or `copyOpen`, **required, no default**, C-d and R-P23-1), `confirm` (the database's exact name), `acknowledge[]`; there is no flag that lets a ledger database through (C-c) |
| `cloneDatabaseFromSnapshot` | `POST /databases/{databaseName}/snapshots/{snapshotId}/clone` | admin | 202 `Task` (`database.clone`) | the request of `cloneDatabase`; no `acknowledgeClosure` needed (nothing is closed) |
| `listTableSnapshots` | `GET /databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots` | readonly | 200 `TableSnapshotList` | |
| `getTableSnapshotPlan` | `GET .../tables/{tableName}/snapshots/plan` | ops | 200 `TableSnapshotPlan` | class, bytes per group, the cut that will be used, space, the lock |
| `createTableSnapshot` | `POST .../tables/{tableName}/snapshots` | admin | 202 `Task` (`table.snapshot.create`, subject `table/<db>/<schema>.<table>`) | |
| `getTableSnapshot`, `updateTableSnapshot`, `deleteTableSnapshot` | `GET`, `PATCH`, `DELETE .../snapshots/{snapshotId}` | readonly, admin, admin | 200, 200, 202 `Task` (`table.snapshot.delete`, subject `snapshot/table:<id>`) | as for databases |
| `getTableSnapshotGoBackPlan` | `GET .../snapshots/{snapshotId}/go-back-plan` | ops | 200 | the checks of 15.2, the lock and its estimate, the publications, `keepBefore` cost |
| `revertTableToSnapshot` | `POST .../snapshots/{snapshotId}/go-back` | admin | 202 `Task` (`table.snapshot.revert`, subject `table/...`) | body `TableGoBackRequest`: `confirm` (`schema.table`), `keepBefore` (true), `acknowledge[]` |

**Existing operations that change, additively:** `listDatabases` and `getDatabase` get `closure` (`null`, or `{ reason, since, deadline, taskId }`) and `snapshotCount`;
the `status` enum gets the value `closed` (a client that does not know it shows the raw value, as with `creating`); `listTables` and `getTable` never show the schema
`kingres_snapshot`, and `getTable` gets `snapshotCount`; the requests of `alterTableDistribution`, `undistributeTable`, `distributeTable`, `setTablePartitioning`,
`setTableStorage` get the optional `deleteSnapshots` (14.5); `listTasks` and the task-kind table of `api/README.md` get the new kinds; the audit enum gets the new
operation ids; the alert-kind enum gets the new alerts of section 22 (`databaseClosedStale`, `cloneOverDeadline`, `snapshotSpaceHigh`, `snapshotExpiring`, `snapshotKeptStateOld`, `snapshotIncomplete`).

### 17.2 Schemas (central types, sketched)

```yaml
DatabaseCloneRequest:
  required: [name, mode]
  properties:
    name:            { type: string, pattern: '^[a-z_][a-z0-9_]{0,62}$' }
    mode:            { enum: [data, structure] }
    owner:           { type: string }                       # default: the signed-in role
    copyGrants:      { type: boolean, default: true }
    copySettings:    { type: boolean, default: true }
    connectionLimit: { type: integer, minimum: -1 }         # default: the source's
    strategy:        { enum: [auto, fileCopy, walLog], default: auto }
    acknowledgeClosure:       { type: boolean }             # required for a clone of a live database; the confirmation of the outage
    expectedClosedSecondsMax: { type: integer, minimum: 1 } # the number the plan showed, rounded up
    acknowledge:     { type: array, items: { enum: [publicationsKept] } }   # nothing overrides the ledger refusal (C-c)
ClonePlan:
  properties:
    mode, source, from (snapshot id or null)
    servers:   [ { serverId, instances: [ { instanceId, groupId, role, deviceId, fsType, databaseBytes, blocksShare, strategy,
                   fileCopyMethodEffective, replayLagBytes, freeBytesBefore, freeBytesAfterWorstCase } ] } ]
    closure:   { willClose: boolean, estimatedSeconds, estimateBasis: [shared, measured, assumed], deadlineSeconds }
    carries:   [ string ]        # what the clone has (section 7)
    leavesOut: [ string ]        # what it does not
    warnings:  [ { code, detail } ]      # publicationsKept, logicalSlots, policiesWillBeOff, publicationsOfTableSnapshots ...
    refusals:  [ { code, detail } ]      # the codes of 17.3; when not empty the clone cannot start
DatabaseSnapshot:
  properties:
    id, databaseName, label, note, kind: [manual, beforeGoBack], state: [creating, ready, failed, deleting, incomplete],
    takenAt, takenBy, expiresAt, closedMilliseconds, sizes: [ { groupId, instanceId, bytes } ], totalBytes,
    topology: { groups: integer, servers: [ string ], catalogTerm }, canGoBack: boolean, cannotGoBackBecause: [ code ]
GoBackRequest:   { method: [swap, copy, copyOpen], confirm: string, acknowledge: [ logicalSlotsLeft, ... ] }     # method required (C-d)
GoBackPlan:      { snapshot, takenAt, ageSeconds, checks: [ { code, ok, detail } ], willBeEnded: { sessions: integer },
                   keptAs: { label, expiresAt: null },        # never an expiry (C-j)
                   methods: [ { method: swap|copy|copyOpen, available: boolean, refusals: [ code ], extraBytesPerServer, extraSnapshots, estimatedCopySeconds,
                               estimatedClosedSeconds, snapshotAfter: consumed|kept, text: string } ],      # the three side by side, the text is the confirmation of 13.5 item 0
                   lost: [ string ], logicalSlots: [ string ], warnings: [...] }
TableSnapshot:   { id, schema, table, label, note, state: [creating, ready, failed, deleting, sourceMissing, sourceChanged], tableClass,
                   rows, bytes, takenAt, takenBy, expiresAt, canGoBack, cannotGoBackBecause: [ code ] }
```

### 17.3 Problem codes

| Status | Code | When |
|---|---|---|
| 403 | `clone_snapshot_disabled` | the part is off (rule 1) |
| 403 | `forbidden` (existing) | the role is not `kingres_admin`, or cannot act as the owner of the source / the table |
| 404 | `not_found` (existing) | database, snapshot, table; `reopenDatabase` on a database that is not closed |
| 400 | `validation_failed` (existing) | name, owner, label, flags; per-field errors |
| 409 | `already_exists` (existing) | the new database name exists on a server or in the registry |
| 409 | `operation_in_progress` (existing) | a task on the same subject |
| 409 | `source_busy` | a layout task of `S` (5.4) is unfinished; names it (`KX-P23-A` and `KX-P23-B` map to this) |
| 409 | `database_task_running`, `database_closed`, `closure_task_running` | another task on the database (`KX-P23-C` maps to the first); the database is already closed; the closure's task is still alive |
| 409 | `closure_deadline` | the copy passed `clone.maxClosedSeconds` and was cancelled (section 25) |
| 409 | `plan_changed` | the plan now says the closed time is more than twice what the request confirmed |
| 409 | `insufficient_disk` (existing) | names the server and the instance (rule 7) |
| 409 | `shared_blocks_required` | `clone.requireSharedBlocks` and an instance would copy |
| 409 | `servers_mixed_versions` | rule 14; names the server |
| 409 | `in_doubt_transactions` | a prepared transaction that the extension cannot resolve; names `gid`, owner, age |
| 409 | `layout_changed`, `server_unreachable` | the fingerprint of 8.3 changed, or a group could not be reached, during the task |
| 409 | `sync_apply_in_use` | going back by `copyOpen` while a database on the servers uses `syncApply` (13.1); names them |
| 409 | `ledger_in_use` | 7.4 (the ledger extension is installed) |
| 409 | `extension_version_required` | a table going back (15.3) in a database whose `kingres_shard` is older than the version that has `kingres.lock_table_everywhere`; names the database and the version |
| 409 | `standby_replay_too_long` | a standby is estimated to replay the copy for longer than `clone.maxStandbyReplaySeconds` (8.5); names it |
| 429 | `rate_limited` | the plan of one database asked more than once in ten seconds |
| 409 | `tablespace_in_use` | the database has objects in a tablespace other than its default (16.4) |
| 409 | `truncate_trigger_present` | a structure clone and a user table with an enabled `TRUNCATE` trigger |
| 409 | `snapshot_limit` | `maxPerDatabase`, `maxPerTable` or `maxBytesPercent` |
| 409 | `snapshot_not_ready`, `topology_changed`, `settings_changed`, `logical_slots_present` | 13.2 |
| 409 | `table_is_ledger`, `table_not_supported`, `table_has_code`, `table_referenced`, `table_changed`, `table_has_snapshots`, `restore_violates_constraints`, `restore_count_mismatch` | 14 and 15 |
| 409 | `in_doubt_transactions` (table) | the cut of 14.3 |
| 422 | `unprocessable_entity` (existing) | a plan that cannot be made (a server down) |
| 503 | `service_unavailable` (existing) | the task engine is not running |

## 18. Internal API

Two new calls in the closed table of `internalapi.Calls` (R24), both `LeaderOnly`, both added to the contract test of the table, and neither takes a path, a
program name or SQL text:

| Call | Does |
|---|---|
| `POST /storage/report` | the report of 16.1 for the instances this server runs |
| `POST /clone/step` | `{kind, instance, params}` -> `{result}`: one operation of the quiet state or of the copy on **one named instance** of this server. It exists because `POST /apply` returns an error and no result (`ApplyLocal`, R24) and the phases of section 8 need to read what they found (sessions left, prepared transactions, the originals of the closure, the sizes) |

The kinds of `/clone/step` are a closed set with structured parameters, and the destructive ones are **fenced** like the failover's (the leader proves the live run of its
task with the fence header; a leader whose run was superseded cannot close a database, `fenceRequired`, R24): `inspect` (read the originals, sessions, prepared
transactions, size, `pg_replication_slots`), `door`, `quiet`, `copy` (the strategy and method in the parameters; sets `file_copy_method` in the session
only), `cancelcopy` (the pid), `open`, `drop-private` (a private name with its marker only), `rename` (a rename or the swap of 13.3 step 6 and its reversal, by marker rules), `catalog` (the catalog check of R27 for a named database), `endstandby` (13.3 step 8), `props`
(owner, ACL, settings, comment, connection limit), `empty` (11.3), `rotate-check`. Every kind validates names as identifiers (`dbNameRE`, the prefixes), refuses the
protected names, opens its sessions through the schema trust check where it enters a user database (`extguard`), and returns a closed JSON result.

The per-group calls reach the instance that is the primary of the group **by instance id** (R7); a call to a server that no longer runs that primary answers
`not_primary` and the task stops with `layout_changed` (8.3). The `/apply` kinds `database.create` and `database.drop` are not changed.

## 19. Tasks

| Kind | Subject | Steps (names) | Interruptible | Cancellable | Pause / resume | A failure leaves |
|---|---|---|---|---|---|---|
| `database.clone` | `database/<new name>` | 10.2 (12 steps) | the closure and copy steps | until the opening (step 11) | after the point of no return a failure **pauses** as committed and `Resume` goes forward (`Committed`, `Mark`: `clone-committed:<private>`) | before: nothing (source open, copies removed). After: a named database that is whole, a paused task |
| `database.snapshot.create` | `database/<name>` | 12.1 | the closure and copy | throughout | no point of no return | nothing (the snapshot is removed on a failure, the row `failed`) |
| `database.snapshot.revert` | `database/<name>` | 13.3 (12 steps; 14 with method `copy` or `copyOpen`: a copy and a check of the copy, under the closure for `copy` and before it for `copyOpen`) | until step 11 | until step 11 | after step 11 (the opening) a failure pauses as committed; `Resume` rolls forward | before: the swap reverted, the copy of method `copy` or `copyOpen` removed and the live database reopened. After: the opening finishes on the others |
| `database.snapshot.delete` | `snapshot/db:<id>` | Check; Drop on server `<id>` (one per server; a server that has left the cluster is skipped and named); Remove the record | no | yes | resumable | `incomplete` snapshot, deletable again |
| `database.reopen` | `database/<name>` | Read the closure; Open on every group; Remove the record | no | no | | a stale closure and its alert |
| `table.snapshot.create` | `table/<db>/<schema>.<table>` | 14.4 | the copy | throughout | | the snapshot table removed |
| `table.snapshot.revert` | `table/...` | 15.4 | no after the `TRUNCATE` | until the reload | | the table as it was (rolled back) |
| `table.snapshot.delete` | `snapshot/table:<id>` | Check; Drop the table through the cluster session; Remove the record | no | yes | | the row `deleting`, deletable again |

All are durable and idempotent (R9). The manager leader runs them through the existing engine (`StartTask` with `RunNow` in its own goroutine, R9); none is a
`SubmitHeld` task and none is held by the poll loop of another feature: the subject is never a server, an instance or `cluster/...` (rule: never share a subject with
an operation an administrator needs, a failover above all). A task claimed by a leader that has lost its lease stops at the next write (the engine's lease epoch).

**When the manager leader changes during a closure**: the new leader's engine resumes the task from its recorded step; each phase of section 8 re-reads the closure
record and the group states before it acts, so a phase that was half done on some groups is finished on the others and not repeated on those that are done. If the
deadline has passed, the resumed task cancels the copy and reopens.

## 20. Console

- **Databases page.** The closed source stays in every list (it accepts the service role, R30, and the store's listing is joined with `db_closure` for the `closure` field and the status `closed`). A badge on a database that is closed ("Closed for a clone, since 10:42, until 11:12 at most") or has a clone being made; a "Clone" button in
  the row menu (only with the part on); the list never shows `kingres_clone_*` and `kingres_snap_*` (R3, 12.2).
- **Database page, tab "Clone".** The form (name, mode data or structure, owner, grants and settings, strategy under "advanced"); the **plan** (a table per server with the
  figures of 16.3; what the clone carries and leaves out; warnings; refusals in red with the reason); the confirmation: a checkbox "I understand that `<database>` will be
  closed on every server for up to `<N>` minutes", a typed name for structure clones of a big database, and a button that names the window; the progress of the task (the
  steps of 10.2 with the group that is slowest); the history of clones (`db_clone`).
- **Database page, tab "Snapshots".** The list (label, age, expiry, size, kind, can go back), "Take a snapshot" (the same plan and the same confirmation of the closure),
  per snapshot: "Go back to this", which opens the plan of 13.1 with **three choices side by side and none preselected**: "Swap names, keep the old state", "Copy the snapshot into place (the database is closed for the copy)" and "Copy while the database is open, then a short closure" (its costs on the open database printed under it, and the choice disabled with the databases named when one uses `syncApply`), each with its cost on this cluster (the extra disk per server, the extra snapshot, the estimated copy time, the closed window), what is lost under it (13.5, the text of item 0 changes with the choice), and its refusals in red; the button stays disabled until a choice is made and the typed name of the database is entered, "Clone from this" (no closure), rename the label, set or clear an expiry (empty by default; a kept state has none), delete; for every snapshot and kept state its age, size and "kept since"; the space
  meter against `maxBytesPercent` and the count against `maxPerDatabase`, with the line that kept states stay until they are deleted; a line that says in plain words **"A snapshot is kept on the same servers. It is not a backup."**
- **Table page, tab "Snapshots".** The list, "Take a snapshot" (the plan: class, bytes per group, whether writers wait: they do not for the barrier cut), "Go back" (the lock
  and its estimate, `keepBefore`, the readers' wait, the publications that will see a `TRUNCATE`), delete.
- **Settings page, section "Clone and snapshots".** The three switches (each with the sentence that says what is off), the limits of section 6 with ranges and defaults, "applies to
  the next operation".
- **A closed database** shows a banner on every page that names it, with "Reopen" (admin) that calls `reopenDatabase`, and the alert `databaseClosedStale` links to it.
- **States.** Off: the tabs say "Switch on in Settings" and do not call the plan; empty: "No snapshots yet"; error: the problem's code and text, never a stack; a plan that is
  loading shows the servers it is waiting for.
- Texts are English; the pages follow `web/src/pages/` (R25) and the component tests of the existing setup.

## 21. kingres-cli

Every operation of 17.1 gets a command (R25: `coverage_test.go` fails otherwise), with `--output` in the usual formats and the usual exit codes:

| Command | Operation | Notes |
|---|---|---|
| `database clone plan DATABASE [--mode data\|structure] [--from-snapshot ID]` | `getDatabaseClonePlan` | prints the table of 16.3 |
| `database clone DATABASE NAME [--mode ...] [--owner R] [--strategy S] [--no-grants] [--no-settings] [--yes]` | `cloneDatabase` | async (`--wait`); without `--yes` prints the plan and the window and asks for the database name |
| `database reopen DATABASE` | `reopenDatabase` | |
| `database snapshot list\|show DATABASE [ID]` | `listDatabaseSnapshots`, `getDatabaseSnapshot` | |
| `database snapshot create DATABASE [--label L] [--note N] [--expires-in-days D] [--yes]` | `createDatabaseSnapshot` | async |
| `database snapshot update\|delete DATABASE ID ...` | `updateDatabaseSnapshot`, `deleteDatabaseSnapshot` | `delete` has `Confirm` |
| `database snapshot go-back plan DATABASE ID`; `database snapshot go-back DATABASE ID --method swap\|copy\|copy-open [--ack ...] [--yes]` | `getDatabaseSnapshotGoBackPlan`, `revertDatabaseToSnapshot` | the plan prints the three methods with their costs (`copy-open` is the method `copyOpen`); `--method` is required (exit code 2 without it, and `--yes` does not supply it), the text of 13.5 for the chosen method is printed and the exact name is asked |
| `database snapshot clone DATABASE ID NAME [...]` | `cloneDatabaseFromSnapshot` | |
| `table snapshot list\|show\|plan\|create\|update\|delete TABLE [ID]`, `table snapshot go-back plan\|run TABLE ID [--no-keep-before] [--ack ...]` | the table operations | `TABLE` as the existing `table` commands write it |
| `settings clone-snapshot show\|set` | `getCloneSnapshotSettings`, `updateCloneSnapshotSettings` | |

Tests: golden outputs for each command against the contract fixtures, the confirmation prompts, `--yes` refused when the plan has refusals, the exit codes for 409
codes, and the coverage test. Packaging (`kingres/packaging`) needs no change: the CLI is one binary.

## 22. Alerts, metrics, audit, roles

- **Alerts** (the closed alert-kind enum grows): `databaseClosedStale` (critical: a closure row whose task is not active; cleared when the database is open),
  `cloneOverDeadline` (warning: a closure past 80 percent of `maxClosedSeconds`), `snapshotSpaceHigh` (warning: snapshots at 80 percent of `maxBytesPercent`),
  `snapshotExpiring` (info: 14 days before the expiry that an administrator gave to a snapshot; **there is no expiry of a `beforeGoBack` snapshot, so no warning of one**, C-j), `snapshotKeptStateOld` (info: a `beforeGoBack` snapshot older than 90 days that still holds a full copy; it only tells, it deletes nothing), `snapshotIncomplete` (warning). The existing `diskSpaceLow` names the kept states and snapshots of the server with their sizes in its detail (12.4). The usual "unreachable database" alert is suppressed for a database with a `db_closure` row, so a
  planned closure is not a page.
- **Metrics** (the leader's `GET /metrics`): the closed window of the last operation per database (gauge), a histogram of closed windows, snapshot count and bytes per database,
  the number of closures now.
- **Audit**: `cloneDatabase`, `reopenDatabase`, `createDatabaseSnapshot`, `updateDatabaseSnapshot`, `deleteDatabaseSnapshot`, `revertDatabaseToSnapshot`,
  `cloneDatabaseFromSnapshot`, `createTableSnapshot`, `updateTableSnapshot`, `deleteTableSnapshot`, `revertTableToSnapshot`, `updateCloneSnapshotSettings`; the expiry job
  records `deleteDatabaseSnapshot` with actor `system`. Reads are not audited (R11). The audit record of a clone, a snapshot or a going back carries the names, the
  snapshot id and the closed milliseconds, never a row of data.
- **Roles**: as the table of 17.1. `kingres_ops` may plan and read; `kingres_admin` may start, change settings and delete. The PostgreSQL-level rule (10.1, 2) is on top:
  the signed-in role must be the owner of the database (or of the table) or a superuser; the control plane checks it with `asRole` as the other owner operations do.
- **A role cannot be dropped while a snapshot names it** (P7 and 12.2): the guide and the message of `ApplyRoleDrop` say to delete the snapshots first.

## 23. Upgrade and mixed versions

- **From the previous release.** The migration adds five tables, a function and a trigger; nothing in an existing table changes (no new column of `database_setting`).
  The three switches are off after the upgrade (rule 1). No PostgreSQL parameter is changed and no instance is restarted. **One extension gets a new version (C-n, R-P23-2, R-INT-1):** `kingres_shard` 0.11, the next version after the 0.10 of the tree, taken in merge order (the version changes to the next free one if another phase merges first), with the function `kingres.lock_table_everywhere`, its update script, its full install script and its tests on both majors from one source. **`kingres_ledger` gets no new version in this phase**: `kingres.ledger_renew_chain` ships in the release that calls it, and everything else of this phase leaves the ledger extension as it is. Phase 8 takes the next version of each extension at its own merge and gates its mode on the presence of its own objects, not on a version number (R-INT-1); the owners of the extensions go one at a time (phase 20's header, then phase 22 only if its scratch restore needs a change, then this phase, then phase 8). An existing database keeps its
  version until an administrator updates the extension by the existing way; the clone, the database snapshot and the going back of a database **need nothing from either function**, and only the
  going back of a table needs `lock_table_everywhere` (409 `extension_version_required` otherwise). The barrier of 14.3 uses what the extension has today. Packages and the extension registry carry the new version.
- **Mixed versions.** The new internal calls exist only on servers of the new version; a plan or a task that needs them first reads `InternalVersion` of every server
  (`/state`, R24) and refuses with 409 `servers_mixed_versions` naming the first server that does not report it (rule 14). A server of the old version that joins
  later is not asked to take part (a snapshot of the old topology, 13.2, is then refused as `topology_changed` for a going back). An old `kingresd` that is the leader
  never sees the new task kinds (they are not in its definitions); a rolling upgrade that changes the leader mid-closure resumes the task only on a leader that knows it,
  and a closure row that no leader can resume is cleared by the startup scan of the first new leader.
- **Downgrade.** A closure row or a snapshot row left by a newer version is ignored by an older one; a **closed database** left behind would stay closed: the
  procedure (guide) is `ALTER DATABASE ... CONNECTION LIMIT <the limit written in the stamp>` and clearing the comment by hand, and a note in the release says to reopen before a downgrade.

### 23.1 In a container (a cluster formed by the operator of phase 21)

Phase 23 ships after phase 21. On a cluster that the operator forms, each instance writes to the volume claim of its pod, the instance ports (5432 and 6432 upward) and the internal port are reachable
only from the cluster's own pods, and a pod's address can change when it is recreated. What that means here, and what is refused:

- **The copy is inside each pod's own volume and needs no port from outside.** `CREATE DATABASE ... TEMPLATE` runs in each instance and copies files of its own claim; the leader reaches the instances through
  the internal port, which pods already use; no new port is opened and nothing is routed through a service. The standby copies on its own claim.
- **The volume must hold the copies.** A clone, a snapshot and a going back by `copy` need a full copy per instance on its claim, and the claims of phase 21 are sized for "headroom for WAL, logs, a base
  backup in progress and a rebuild", not for snapshots. The storage report reads the free space of the claim (`statfs` of the data directory, which is the volume), so **the plan refuses with
  `insufficient_disk` rather than fill a claim**; the chart (phase 21) must offer a claim allowance for clone and snapshot headroom, which this design relies on and which is for that phase's guide to say. A
  network volume that cannot share blocks is shown as such by the probe (16.4), and the closed window is the full copy; a volume class that does share (a clone-capable CSI driver) is used when the probe says
  so.
- **A pod that restarts during a closure is an instance restart:** the statement fails, the task reopens and fails, and the closure's stamp (rule 2) and record survive the pod; the startup scan of the
  leader handles a closure left by a pod that never came back. A recreated pod with a **new address** changes the node list that the catalog holds, which the strict fingerprint reads as a change of topology
  (8.3): the task stops, and a snapshot made before the change is refused for going back (`topology_changed`) unless the operator keeps the names stable. **[Needs verification]** how phase 21 keeps the host
  recorded in `kingres.node` across a pod's recreation (its design says the addresses are re-resolved every few seconds); if the host is the pod's own name and stays, snapshots survive a pod
  recreation, and if it is an address they do not.
- **The probe's files** are written below the instance's data directory, which is the claim: no other volume is touched, and the container's file system is not written (the unit's `ProtectSystem=strict`
  equivalent in the image is the read-only root).
- **Refused in a container:** nothing is refused outright; what cannot be known is shown as "unknown" (a claim whose `statfs` is not trusted refuses the plan as `server_unreachable`). The console says
  "this volume does not share blocks" or "unknown" and does not hide a button that can succeed.

## 24. Relation to phases 20, 22 and 24

- **Phase 20 (warm tables).** A policy keeps `bound_database_oid` and `bound_table_oid` (R21). A **clone** is another database with other tables: **no policy is copied**, the clone starts cold
  with Warm-up off for it; the console offers "Add the same tables to Warm-up" after the clone (an action of the administrator, not of the task). **Going back** for a database gives the
  live name another `pg_database.oid`: every policy of the database would become `tableChanged`, so step 10 of 13.3 calls `warmup.Rebind(database)`, best effort, and the phase's
  keeper re-warms. **Going back for a table** keeps the oid, so no policy changes; the keeper sees the pages cold. A snapshot database is never warmed: the keeper's list of databases
  filters by `datallowconn` and by the prefixes of 12.2. The keeper of phase 20 gives way to a closure **by its own rule**: it waits for an unfinished task whose kind is in its `giveWayKinds` list, and **every task kind of this phase (`database.clone`, `database.reopen`, `database.snapshot.create`, `.delete`, `.revert`, `table.snapshot.create`, `.delete`, `.revert`) is added to `giveWayKinds`** in the commit that adds the kind (the exhaustive test of phase 20 fails until it is); the keeper does not read `db_closure`. A closure that outlives its task (the startup scan, section 9) is the `databaseClosedStale` alert and the keeper's pass of that database fails its connection and is retried, as for any database that does not accept connections.
- **Phase 22 (backup).** A snapshot is quick and on the same servers; a backup is slow and survives them. The restore of one database or table of phase 22 "loaded under a new name"
  needs the same registration as a clone: `adoptCopy` (7.6) is one function the two phases share, and so are the private prefixes and the generalised rename (build step 4, the helpers named in 24.1); phase 22's first step keeps the import path as it is and is rebased on step 4 when that merges. A backup
  that takes a base backup of an instance copies the snapshot databases with it (they are in the data directory) and says so; **a snapshot is not part of any backup's logic** and a
  restore of an instance brings back the snapshots it had, whose registry rows may then be wrong, which is why the table snapshot is self-describing (14.2) and the database
  snapshot is found by its marker (`reconcile` on the leader's start lists `kingres_snap_*` databases whose marker has no row and raises an alert instead of deleting anything).
  A snapshot of a database too large to copy is a restore point of phase 22 (roadmap).
- **Phase 24 (live transfer).** An incoming transfer creates a database from outside and registers it like a clone (`adoptCopy` steps N1 to N12, or its own mechanism with the reason said in its design; 24.1); an outgoing transfer reads a
  consistent source and is, for the closure and the cut, in the position of 10.5.

### 24.1 The code that phases 22 and 24 reuse, by name

Phase 23 defines these pieces once; phases 22 and 24 are told to use them by these names, or to say why they do not (the integration plan checks both sides):

| Name | What it is | Used by |
|---|---|---|
| `importdb.IsPrivate` and the four private prefixes | `kingres_import_` (today), `kingres_clone_`, `kingres_snap_` and `kingres_transfer_` (phase 24), each with its marker and the owner test; the lists, the failover walk, the rebalance, the monitor and the export collector skip a database that matches | 23, 24; phase 22's restore under a new name uses the import path in its first step and is rebased on it |
| `adoptCopy` (7.6, N1 to N12) | the steps that make a copied database new: new secret, registry row, policies off, no table snapshots, the catalog check, the rename and the opening | 23; 22 for a database or table restored under a new name; 24 for an incoming transfer's registration |
| `renameFinal`, `importForwardOnce`, `importRollForward` generalised | the rename on every group, repeated safely by the marker, and its roll-forward after the point of no return | 23, 24; 22's restore |
| `checkImportCatalog` and `recheckImportCatalog` generalised | the comparison of a named database's catalog with the system database's, refused while a failover is unfinished, run again after the last rename with a revert | 23; 22's and 24's registration of a database made outside the cluster |
| the closure (phases A to D of section 8, the record `db_closure`, the stamp, the startup scan, `reopenDatabase`) | closing a database to clients on every group, resolving in-doubt transactions, and always reopening | 23; 24's cutover may use it for its last short window instead of its own |
| the barrier wrapper (14.3) | raising `kingres.internal_restore_barrier` on every primary from the control plane, reading `held`, lowering | 23; 19's restore point, 22's before-and-after-backup point and 24's cutover call the same wrapper, so that its rule below is written once |
| `kingres_cp.task_databases(task)` (5.4) | the databases a task acts in, from the subject and the input field `database` | every exclusion that names a database |

## 25. Failure modes

| Event | What happens | What is left | Recovery |
|---|---|---|---|
| A group cannot be reached at the plan | the plan refuses (`server_unreachable`), nothing is closed | nothing | retry |
| A group is unreachable after the closure started | the task stops, reopens every group it can reach; a group it cannot reach stays closed with its row | `db_closure_group` row, alert `databaseClosedStale` | the group's server comes back; the leader's startup scan, or `reopenDatabase` |
| `kingresd` (leader) killed in any phase | the new leader resumes (section 19); the deadline applies | | none needed |
| An instance restarts during the copy | its statement fails; the task fails and reopens; the private copies are removed (by marker) on every server | | retry the clone |
| A failover or a switchover starts during the closure or the copy | the one-second watch (section 3) cancels the copy, the source is reopened, the task fails (`layout_changed`); the failover has been delayed by at most that second and the rollback of the half copy, and has followed the source's catalog like any open database's (R26) | | retry after the failover |
| A failover races the final rename of a clone, or the swap of a going back | the catalog check after the last rename (or after the swap) finds the difference or the unfinished failover and **reverts the names** (R27); the task fails, retryable; nothing is opened | the private copies removed, or the old live database back under its name | retry |
| A standby replays the copy while the primary has reopened | the standby applies nothing else for its copy time (P6): a failover waits for it, a planned switchover is refused (`CodeStandbyBehind`, R29); the plan bounded the estimate (`standby_replay_too_long`) | | wait; the console shows the standby behind |
| ENOSPC on one group's primary during the copy | PostgreSQL removes the half copy (P13); the task fails; the others' copies are removed | | free space; retry |
| ENOSPC on a **standby** during its replay of the copy | the startup process fails fatally and meets the same record again; the primary's cancel cannot help; a synchronous standby that is down blocks the primary's commits. The space of every standby is read again just before the copy with a double reserve (16.1) so this should not happen | the standby restarting | free space on the standby, or replace the standby (the standby operations of phase 5); the alert for a standby that is not streaming |
| The closure record is lost (the map group fails over and loses its last rows) | the stamp in the database's comment survives (rule 2); the startup scan lists it | a database with `CONNECTION LIMIT 0` and a stamp | `databaseClosedStale`, then `reopenDatabase` |
| The copy passes the deadline | `pg_cancel_backend`; the half copy is removed; the source reopens; the task fails (`closure_deadline`) | | raise `maxClosedSeconds` or use a faster file system |
| A prepared transaction cannot be resolved | the task stops at the quiet phase naming it; the source reopens | | finish the transaction; retry |
| A session or a worker keeps coming back | the retry of phase C repeats "end sessions, run the statement" for `quietSeconds`, then the task stops and reopens (8.2) | | find the session (named in the detail) |
| The clone's rename fails on one server | before the opening: the renames are reverted and the copies removed; after it: rolled forward by `Resume` (the import's rule, R8) | | none or resume |
| Another database is created by hand under the target name between the check and the rename | the rename step fails before it commits; the copies are removed | | choose another name |
| `rotate_secret` fails in the clone | the clone is removed (a clone with the source's secret is not opened) | | retry |
| A going back fails before step 11 | the swap, if made, is reverted on every group, the copy of method `copy` or `copyOpen` is removed, and the live database reopens | | retry |
| A going back fails after step 11 on some groups | paused as committed; `Resume` finishes the opening on the others; an operator who cancels gets the `CanceledNote` | a mixed state only while paused | resume |
| The kept `beforeGoBack` snapshot is deleted by an administrator (it never expires by itself, C-j; an expiry an administrator set by hand is the other cause) | the way to undo is gone; the console said where it was and the deletion asks for its label | | take a snapshot first |
| A standby is full or slow while a going back by `copyOpen` copies, and the live database is open | the plan refused `syncApply` databases, so no commit waits for the standby's apply; commits of other databases are not delayed by the apply of the copy beyond the lag; a full synchronous standby blocks commits as in the row above, which is a cost of this method the owner accepted (13.1) | the copy removed on failure | free space; retry |
| A going back by `copyOpen` is cancelled or a failover starts during the open copy | the copy is cancelled within a second, the copies are removed, nothing was closed | | retry |
| The chosen snapshot is deleted while a going back by `copy` or `copyOpen` copies it | refused: the delete is excluded while a revert or a clone from that snapshot is unfinished (5.4) | | wait for the task |
| A table going back loses a node's session after the lock | the transaction aborts (the lock function registered the session as a write, 15.3); the table and the kept copy are unchanged | the empty `keepBefore` table, removed by `OnFail` | retry |
| A user drops the table of a snapshot | the snapshot is `sourceMissing`; deletable only | | delete |
| A table reload hits a constraint violation | the whole transaction rolls back on every node (`restore_violates_constraints`) | the table as it was; the empty `keepBefore` snapshot table removed by `OnFail` | change the data or the constraint |
| A node dies between `TRUNCATE` and commit of a table reload | the extension's two-phase recovery finishes or rolls back (`recover_prepared_transactions`) | the table whole, old or new | the recovery worker does it |
| The leader dies holding the barrier session of a table snapshot | the barrier falls with the session and expires by itself (R13); the `REPEATABLE READ` session ends | the half snapshot table (task resumes or `OnFail` removes it) | resume |
| A database is dropped by SQL while it has snapshots | the snapshots are physically intact (other databases); their rows say `database_name` of a database that is gone | `kingres_snap_*` databases | the console shows them under "Orphan snapshots" for deletion only |
| A server is removed from the cluster while snapshots exist | the removal is **not** refused by this phase; the snapshots of the old topology can no longer be gone back to; their delete skips the missing server | | delete them |
| Autovacuum on a snapshot (P10) unshares blocks | space grows on a sharing file system | | the space check assumed the worst case |

## 26. Tests

Every rule of section 4 has a test; the table maps them. All cluster tests run on **PostgreSQL 18 and 19** from one source, and the file-system tests on ext4 and on a
file system that shares blocks (XFS with reflink, or Btrfs) in scratch loop files of the developer's machine (no hosted CI).

| Test | What | Kind | Rules |
|---|---|---|---|
| T1 | The probe's verdict against the real behaviour of a `file_copy` clone on ext4, XFS (reflink on and off), Btrfs, OpenZFS 2.2, NFS 4.2: free-space delta, time, `IoctlFileClone` available | spike, then a test on the platforms present | 7, 15 |
| T2 | The standby of a copied database: its effective method, its replay lag, `remote_apply` stall on another database, `WAL_LOG` against `FILE_COPY`; the standby's own `file_copy_method` | cluster | 15 |
| T3 | The closure ladder: `CONNECTION LIMIT 0` refuses a non-superuser and not the service role; the client message and its order; a queued connection is refused after the lock; **the failover's catalog follow-up, the standby registration and the listings open and list the source throughout phases A to C**; the statement's 5-second wait; autovacuum SIGTERM; the launchers of the extensions start workers in a closed source and the retry absorbs them | cluster, both majors | 3, 6 |
| T4 | A prepared transaction of the extension in doubt, **originated on a primary that is not the map group primary**, at the closure: resolved by `recover_prepared_transactions` through that group's instance, never rolled back; a user's own prepared transaction stops the task naming it; a prepared transaction found in phase C steps back to B | cluster | 3 |
| T5 | **The atomic cut:** a write load of multi-node transfers with an invariant total, a clone and a snapshot taken a hundred times; the invariant holds in every copy; zero half transactions | cluster, both majors | 3 |
| T6 | A fault at every step and phase (kill the leader, kill `kingresd` on a server, an error from every `/clone/step` kind): the source is open, no private database remains, no closure row remains, and the marker rule never drops a database it did not make | fault matrix | 2, 4 |
| T7 | A failover during every phase: the failover's own time is measured with and without a clone running and the difference is bounded by the watch interval plus the rollback of the half copy; the task reopens; the source's catalog names the new primary afterwards (`check_cluster`); a standby registered during the window is registered in the source; private and snapshot databases are not touched by the walk | cluster | 6 |
| T8 | The new secret: tokens of the clone differ from the source's; the source's sessions are unaffected; after the rename a distributed query works in the clone; `rotate_secret` with a prepared transaction refuses; **`rotate_secret` while the clone's standbys still replay the copy** (it needs the standbys' confirmation of an earlier rotation); the workers of the extensions that start in the private clone before N4 do nothing harmful | cluster | 5 |
| T9 | The clone's catalog equals the source's on every group; `check_cluster` clean; after a failover and a bucket move (clone made after them) | cluster | 5 |
| T10 | The exclusion triggers both ways (`KX-P23-A` to `KX-P23-C`), `backup.*`, `transfer.*`, `wal.move` and `cluster.upgrade` rows of 5.4, a failover not refused, the source's own `database.*` tasks refused while a clone runs, `task_one_active_per_subject` | SQL and cluster | 6 |
| T11 | A snapshot is hidden (lists, `CollectGlobals`), survives a failover, is absent on a server added later, is vacuumed for wraparound, protects a role from `DROP ROLE` | cluster | 8 |
| T12 | Going back, method `swap`: the swap, two renames and the comments in one transaction, properties follow the name (owner, ACL, settings incl. durability, comment, connection limit), policies re-bound, the `beforeGoBack` snapshot, going back to it, each refusal of 13.2; the chosen snapshot is consumed and the count is unchanged | cluster | 9, 10 |
| T13 | Going back with a crash at every step including after the point of no return; `Committed`/`Mark`; `Resume`; the `CanceledNote` | fault matrix | 2, 9 |
| T14 | Structure-only: one `TRUNCATE` per group with routing off, `RESTART IDENTITY`, reference tables empty on every node, partitions kept, large objects removed, **`kingres_old_*` and `kingres.orphan_*` dropped**, non-empty tables of extension schemas listed, `check_cluster` clean, the size limit, refusals (ledger extension, `TRUNCATE` trigger) | cluster | 5 |
| T15 | The ledger: a clone, a clone from a snapshot and a going back are refused for any database that has the extension, empty chain included; a snapshot of one is allowed; the publication of the original is unaffected; nothing changes `ledger_chain` | cluster | 5 |
| T16 | The barrier cut for a distributed table snapshot (invariant under load, a hundred snapshots, **two callers of the barrier at once: the first cut is dropped and retried, never used**), **a transaction whose second phase is deferred to recovery inside the barrier aborts the cut instead of being half in it**, the service role's use of `internal_restore_barrier`, the fallback by locks, the long transaction's effect on vacuum | cluster, both majors | 11 |
| T17 | The statements of 15.3 per class (the first-statement lock on every node: `kingres.lock_table_everywhere` takes `ACCESS EXCLUSIVE` on every node and a writer waits before and after it; colocated `INSERT ... SELECT`, `OVERRIDING SYSTEM VALUE`, reference snapshot as reference table, `TRUNCATE` + `INSERT` in one distributed transaction), **a writer inserting continuously during a reload with `keepBefore`: the rows lost are zero**, rollback at each fault point, a node dying before the commit, oid kept across `TRUNCATE` | cluster | 11 |
| T18 | User-partitioned and columnar tables: take and go back (decides whether they enter the first step) | cluster | 11 |
| T19 | The three switches: off means no task, session, statement, job (a statement log of the whole system with the parts off); a part off still allows delete and reopen | cluster | 1 |
| T20 | Console: the plan, the confirmations, the banner, the states; component tests and the existing browser test | console | 1, 13 |
| T21 | Contract tests of every operation, the internal calls' table, the audit enum, the task-kind table, no SQL text in an internal call; code review rule 12 as a lint of the new package | Go | 12, 13 |
| T22 | Table snapshots with a bucket move, a split, a rebalance and with the console operations refused (`table_has_snapshots`); a user's `DROP TABLE` | cluster | 11 |
| T23 | CLI: every command, golden outputs, prompts, `--yes`, exit codes, the coverage test | Go | 13 |
| T24 | Space: the worst case on a sharing file system after the live database is rewritten; the reserve; ENOSPC at the copy leaves nothing; the measurements of 16.3 and of the defaults of section 6 | cluster | 7 |
| T25 | Expiry job: gives way to a layout task and a failover, deletes only what an administrator gave an expiry (never a `beforeGoBack` snapshot, never anything with the default settings), off when the part is off; the limits that remain (count, share of the disk, free space) refuse as 12.4 says and never block a going back by `swap` | cluster | 1, 8 |
| T26 | Upgrade from the previous release (a snapshot of 0.2.0 upgraded); mixed versions refused with the server named; a closure row left by an old leader | cluster | 14 |
| T27 | A clone running and a failover started at each second of the copy: the failover's catalog step is delayed by no more than the watch and the rollback; a planned switchover while a standby replays a copy is refused with `CodeStandbyBehind` and succeeds afterwards; `standby_replay_too_long` is raised by the plan | cluster, both majors | 6 |
| T28 | A failover racing the rename of a clone and the swap of a going back at every step: the names are reverted, no database that names a demoted primary is opened, `check_cluster` clean after the retry | cluster, fault points | 9, 16 |
| T29 | The closure stamp: the system database's closure row deleted by hand at every phase, the leader restarted, the stamp found, `databaseClosedStale` raised, `reopenDatabase` restores the connection limit | cluster | 2 |
| T30 | Going back, methods `copy` (C-d) and `swap`: the copy is made while the live database is closed and nothing is written meanwhile; the snapshot stays `ready` and the count grows by one; `snapshot_limit`, `insufficient_disk` and `standby_replay_too_long` refuse only this method; a method missing or unknown is refused; a cancel, the deadline or a failover during the copy removes the copy on every group and closes nothing; a crash at every step, the point of no return as in T13; the copy is made **under the closure** and the closed window is the copy time within `maxClosedSeconds`; the copy is created closed (`ALLOW_CONNECTIONS false`) and no failover walk lists it; the template check refuses any source but a `kingres_snap_` database; going back to the kept state with each method | cluster, fault matrix | 9 |
| T32 | Going back, method `copyOpen` (R-P23-1): the copy is made while the live database is open under a write load, then the closure is seconds; the writes made during the copy are in the kept state and not in the live database; the commit latency of the open database during the copy is measured and printed next to the plan's text, with the two checkpoints, the stale replica and the standby's apply; **refused with `sync_apply_in_use` when any database has `syncApply`, by the registry, by the effective `synchronous_commit` of an instance and by a per-database or per-role setting**; the copy is created closed and no walk lists it; a cancel, the clock `copyStartedAt` (also after a leader change) or a failover during the open copy removes the copies and closes nothing; the fingerprints are read again before the closure; a standby at ENOSPC during the replay; the confirmation text names the costs and the time of taking effect | cluster, fault matrix | 9 |
| T31 | The extension function `kingres.lock_table_everywhere` (C-n), on both majors: `kingres.lock_table_everywhere` (the lock on every node before the first read, a writer before and after waits, one transaction, refused outside a transaction block and on a standby, a table with dependents; **a session killed, a connection dropped or a group failed over after the lock and before the first read aborts the transaction at `READ COMMITTED` and the table and the kept copy are unchanged**; the short waits and `lock_busy` with nothing queued on other nodes; a concurrent propagated `ALTER TABLE`, `TRUNCATE` and bucket move in both start orders; a lock followed by a distributed read in the same transaction; a role that can only read the table is refused); the update script from the version in the tree keeps every existing catalog; the install from scratch equals the upgrade. (The tests of `kingres.ledger_renew_chain` belong to the release that builds it, 7.4.) | pg_regress, cluster | 3 |

## 27. Build order and taking turns

1. **This design, reviewed; the contract revision 0.x.0 (taken at merge)** (paths of section 17, schemas, codes, the README task-kind table, the changelog) **and three ADRs**: a copy by
   closure and file copy, not by dump (7.5 and 11.2); a table snapshot is a colocated table and going back is a reload (14, 15); a snapshot is a database that nobody connects to
   (12). Verified by the contract linter and the review.
2. **Spikes** (they may change the design): T1 (probe and file systems), T3 (the closure ladder), T12 (two renames in one transaction), T16 (barrier cut), T17
   (statements). Delivers a written result in section 29 of this document, as phase 14 did.
3. **Migration `NNNN_p23_clone_snapshot`, the exclusion triggers, the settings store, the two internal calls as skeletons** with their contract tests. Verified by T10 and T21. **Also the extension increment (C-n):** `kingres.lock_table_everywhere` in `kingres_shard` (0.11, taken in merge order), its own small change with its update script and its tests (T31), on both majors, **made only when no other line of work has that
   extension open** (the rule of one line of work at a time on a contrib extension, architecture "Phases 9 to 12"; phase 20 task 8 regenerates a header of `kingres_shard` and adds no SQL object, so the two are
   ordered at the time and the later one rebases). The lock function is needed by step 13. **`kingres.ledger_renew_chain` is not part of this phase** (R-P23-2).
4. **Generalise the import's private-database code**: `importdb.IsPrivate` for four prefixes (`kingres_import_`, `kingres_clone_`, `kingres_snap_`, `kingres_transfer_`) and the shared helpers named in 24.1, the rename and roll-forward (`renameFinal` and neighbours), `withdrawLocal`'s rounds,
   into functions that both tasks use; the import's own tests keep passing unchanged. **Takes turns with phases 22 and 24**, which use the same functions: one of the three phases
   does the refactor and the others rebase.
5. **Storage report, probe, plan** (`getDatabaseClonePlan` with the refusals). Verified by T1, T2, T24.
6. **The closure engine**: phases A to D, the record and the stamp, the startup scan, the one-second watch of a failover, `reopenDatabase`, the fingerprint. Delivers `database.reopen` and a test-only closure task. Verified by T3, T4, T6, T7, T27, T29.
7. **Clone with data**: `database.clone` (10.2), `adoptCopy`, the CLI and a minimal console tab. Verified by T5, T8, T9, T6, T7, T15.
8. **Database snapshots**: create, list, show, update, delete, the expiry job, the console tab. Verified by T11, T25.
9. **Going back for a database**, the three methods (C-d, R-P23-1: `swap` first, then `copy`, which reuses the copy of step 11 and is made under the closure, so step 11 is done before the `copy` part of this step, then `copyOpen`, which is the same copy before the closure); `copyOpen` is verified by T32, and the `beforeGoBack` snapshot; the **export collector skips `kingres_snapshot`** and the lists filter it. Verified by T12, T13, T28, T30, T32.
10. **Structure-only clone** (11.3). Verified by T14.
11. **Clone from a snapshot** (12.5). Verified by T5, T9 on the clone of a snapshot.
12. **Table snapshots**: ordinary, reference, distributed (create, list, delete, the console refusals of 14.5, the bucket-move behaviour). Verified by T16, T22.
13. **Table going back** (15). Verified by T17.
14. **User-partitioned and columnar tables** after T18: C-e puts ordinary, reference and distributed tables (steps 12 and 13) in the same release as the database snapshots; these follow when T18 passes, in the same release if done and in the next one if not.
15. **Documentation**: a guide chapter "Clone and snapshots" (what each is, what it costs, **"a snapshot is not a backup"**, the file systems of C-b, the outage), `limitations.md`, the operator
    guide, the wiki, `CHANGELOG`, the kingres-cli reference. Verified by the documentation checks of `dev/documentation.md`.
16. **The release gate**: T1 to T32 on both majors; the cluster tests with the parts on and off; the upgrade test.

**The release (C-f).** The phase ships in release 0.4.0 ([ADR 0058](../adr/0058-release-0-4-0-carries-phases-22-23-24-and-17.md)). Phase 22 is the first item of 0.4.0 and this phase follows it; phase 24 follows phase 22, and phase 17 is the last item, run before 0.4.0 is released; the shared code of step 4 is refactored once, early, by whichever of the phases 22, 23 and 24 comes first. Table snapshots are in the same release as the database snapshots (C-e); if their tests are not finished when the database parts are, the owner's wish (one release) is held and the release waits for them, except that partitioned and columnar tables may follow in the next one.

**Taking turns.** The contract revision number (0.x.0), the migration number (NNNN), the exclusion codes (`KX-P23-*`), the extension versions, the ADR numbers, the rows of the task-kind table of `api/README.md`, the audit enum and the
alert-kind enum are shared with phases 19 to 22 and 24: each phase takes the next free number **at its merge** and rebases its schema additions; no step above is blocked by
another phase's design, but steps 3 and 4 touch files that phases 22 and 24 touch (`internalapi.go`, `fanout.go`, `importdb`), and are merged first so that those phases build on them.

## 28. Open points

### 28.1 Decisions of the owner and what stays open

Every question of the first draft and the three of the second round were decided on 2026-11-30 (the tables "Owner decisions of 2026-11-30" near the top). **What is still open for the owner:**

| Id | Question | Why it is open |
|---|---|---|
| **L-1** | Whether a database whose **ledger is empty** may be cloned, now that the design of `kingres.ledger_renew_chain` exists (C-c refuses every ledger database; R-P23-2 moves the function to the release that decides this) | Not decided. Until it is, the function is not built and a customer with the ledger cannot clone. Lifting it needs the function in `kingres_ledger`, the control plane to call it in the adoption (7.6) and a test of the publisher with the clone's new identity. |

### 28.2 Points the design leaves to a test (all marked [Needs verification] above)

The probe against the real file systems (T1); the standby's replay (T2); the closure's message and order, and that the failover and the standby registration open the source throughout (T3); the
two renames, the connection settings and the comments in one transaction (T12); the bucket map and a new distributed table after a snapshot (T12); the barrier cut driven from the control plane,
the deferred-second-phase abort and the fallback (T16); the lock function on every node (T17, T31), the rows lost during a reload, the statements of the reload and the oid across `TRUNCATE` (T17);
user-partitioned and columnar tables (T18); the costs of a copy made while the live database works (`copyOpen`, T2, T32); the name of the task-input column and the complete list of kinds that act in a database (T10); the invalidations that the end of an import makes and that
going back must also make (T12); the fence header of a clone task on the `/clone/step` destructive kinds (T21); the call that lists and disables the policies of `kingres_timepart`, as the import does (T14).

### 28.3 Details settled here that are not the owner's to settle

The closure is `CONNECTION LIMIT 0` plus the ending of sessions and **never** `ALLOW_CONNECTIONS false` on a live database (8.1, R26); the closure is stamped in PostgreSQL (rule 2); prepared
transactions are never rolled back and are resolved through every group (rule 3); the strict fingerprint stops the task and the stored one omits the map version (8.3); the catalog of an opened
database is checked against the system database's and reverted on a difference (rule 16, R27); the snapshot of a distributed table is colocated (14.6); a going back for a table is a reload that
takes the lock first (15.1, 15.3); the console operations refuse while table snapshots exist (14.5); a snapshot is hidden by `datallowconn` and the prefixes (12.2); the reference snapshot is a
reference table until T17 says otherwise; a structure clone is refused above 10 GiB by default and when the source has the ledger extension or an enabled `TRUNCATE` trigger, and it drops the
leftover copies of moves and operations.

## 29. Differences from the roadmap text

- **Task 2 (template).** The roadmap says "the structure of a database without its rows (tables, indexes, how each table is distributed and partitioned, extensions, grants)". The design
  keeps all of that and adds functions, triggers, policies and views, because the way chosen (copy then empty) carries the whole catalog; and it states the price (the data is
  copied first, the source is closed for it) and a limit (11.2).
- **Third fact, "a snapshot is a kept clone ... going back replaces the live database by it".** By the owner's decision C-d the administrator chooses at each going back: a swap in which the live database becomes a snapshot and the chosen
  snapshot is consumed, or a copy of the snapshot that takes the name while the snapshot stays (13.1); both keep the state before going back as a snapshot (task 7).
- **Fifth fact, "going back swaps the table under a lock".** The design reloads the table under a lock instead of swapping names (15.1): the swap of the online operations carries by hand a
  long list of dependents, each of which had review findings, and a reload leaves every dependent as it is.
- **Second fact, "PostgreSQL copies a database only when nobody else is connected to the source".** Refined: the check counts background workers and prepared transactions, waits at most
  five seconds, applies to both strategies, and the new connections queue on a lock (P2, P3); a prepared transaction is a reason to wait, not to roll back (rule 3).
- **First fact, "a barrier of the kind `create_restore_point` raises".** For a **database** the closure replaces the barrier (3): with no session anywhere no distributed transaction can be in
  flight; the barrier is used for a **table** snapshot, where the database stays open (14.3).
- **Task 7 refusals.** The roadmap lists a bucket move, a rebalance, a table operation, an import; the design adds a schema move, a bucket split, `server.add`, `server.remove`, `server.leave`,
  another task on the database, a topology that differs from the snapshot's, a changed bucket count, sharding, ledger mode or extension version, a logical slot, and a ledger table.
- **Free space.** The roadmap says "the space check before"; today's check of the import skips every server but the leader's (R12), so this phase adds an internal call to make it possible
  (16.1) and **refuses** when a server cannot be asked.
- **New refusals not in the roadmap:** a database with objects in a user tablespace (16.4), and a snapshot makes `DROP ROLE` of the roles it names fail (22).
- **The contract.** `listDatabases` gains `closure` and the status value `closed` (17.1), and the requests of five table operations gain `deleteSnapshots`.
- **Not in the roadmap, added:** the closure record and its recovery (9), the startup scan, `reopenDatabase`, the expiry job (12.4), the clone from a snapshot (12.5), and the `beforeGoBack`
  snapshot **without any expiry** (the first draft had seven days; the owner decided otherwise, C-j).
- **Narrowed by the review of 2026-11-29 (said again, because each narrows what the owner asked):** a database with the ledger extension, even with no ledger table, cannot be cloned or gone
  back (7.4, C-c); a snapshot is refused for going back after a failover or a change of servers (8.3, C-k); a table whose rows a foreign key references cannot be gone back (15.2, C-l); the
  database being copied is closed to every client, and a standby that would replay a copy for more than a minute makes the plan refuse (8.5, C-a).
- **Changed by the owner's decisions of 2026-11-30:** going back has two methods chosen at each going back (C-d; a third was added in the second round); no snapshot expires unless an administrator says so, and the limits that remain are the count, the share of the disk and the free space (C-j); the two extension functions are added (C-n), which removes the no-op `OWNER TO` lock of 15.3 and its fallback, adds two tests (T30, T31) and a new problem code (`extension_version_required`); the ledger refusal stands (C-c) and its lifting is the open point L-1.
- **Decided in the second round of 2026-11-30:** a third method at each going back, `copyOpen` (R-P23-1); `kingres.ledger_renew_chain` leaves this phase and `kingres_ledger` gets no new version (R-P23-2); the extension version is taken in merge order, `kingres_shard` 0.11 (R-INT-1).
- **Corrected after the review of 2026-11-30:** `copy` is again made under the closure, as the owner was told, and the open copy became the third method `copyOpen` by the owner's decision (13.1); the ledger function passes the guard by the C counter, not a setting, is checked for emptiness by data under the locks, writes `ledger_removed`, and is executable by nobody (7.4); the table lock function registers its sessions as writes so that a lost session aborts the transaction, waits briefly and retries, has a fixed order, a privilege check and a hold bounded by the task (15.3); the standby limit and the closure limit are explained together and the estimate is measured on a large sample with a safety factor (8.5, 16.4); the limits act only at creation and what follows is stated, with the emergency delete, the sizes and the costs of `pg_upgrade` and backups (12.4); the plan names when a going back takes effect (13.5).
- **Corrected after the cross-phase review:** the numbers are placeholders (contract, migration, exclusion codes `KX-P23-*`, extension versions) and phase 8 is relied on to gate on capability; `D(db)` and `S` now list the kinds of phases 19, 20, 22 and 24 and the input field `database` is named (5.4); the shared helpers are named and the private prefixes are four (24.1); the barrier is described as cluster-wide and not exclusive, with the rule that a cut is used only if `held` was true (14.3); a section for clusters formed by the operator (23.1).
- **Changed from the first draft by the review:** the live source is never marked as not accepting connections (the failover walks would skip it, R26); the catalog check of the import and its
  revert are reused for a clone and for a going back, and the point of no return moved to the opening (R27, rules 9 and 16); the kept copy of a table reload is taken after the table's lock;
  the new chain identity for an empty ledger is removed (R28); the closure is stamped in PostgreSQL; prepared transactions are resolved through every group and checked inside the table cut;
  the exclusion matrix covers every task that acts in the database; the space check counts the WAL and re-reads the standbys; the stored fingerprint of a snapshot omits the map version.

## 30. Choices taken at the implementation (branch `p23-impl`, first increments)

The owner wants no question for a routine choice: where this design left a decision, the recommended option was taken and is written here with its reason. A reader of the code finds each of these as written.

| # | Choice | Reason |
|---|---|---|
| 1 | `kingres.lock_table_everywhere(relation regclass, wait_ms int DEFAULT 200)`: the second argument is new and optional; a call with the one argument of 15.3 is the same call. | 15.3 says the call tries each node for a short time and gives up; the time has to be somewhere, and a default keeps the signature of the design callable. The task passes `tableSnapshots.lockWaitSeconds` in pieces of its own retry, one call per try. |
| 2 | The nodes are every active primary for a hash-distributed table, a reference table and a table of a distributed schema; any other table (and a call in a session that another node opened) is locked on this node only. | The table exists on every node in the first three cases; for an ordinary table a lock on the others would name a table that is not there. The design's "for an ordinary table the first statement is the local `LOCK TABLE`" is the same call. |
| 3 | `kingres.internal_try_lock_table(regclass)` is executable by PUBLIC. | It is `SECURITY INVOKER` and runs `LOCK TABLE ... NOWAIT`, so it gives a role nothing that the role cannot do with `LOCK TABLE`. The remote session of a call is opened for the role of the caller, so the role must be able to call it on every node without a grant there. `lock_table_everywhere` itself is not granted to PUBLIC (15.3). |
| 4 | A busy node ends the call with SQLSTATE `55P03` and a message that starts with `lock_busy:`; the transaction ends with the error. The call does not catch the error to release the locks of the nodes before: the error aborts the transaction, which releases them everywhere. | 15.3 says "releases what it holds, raises lock_busy"; the abort of the transaction is the one way that cannot leave a lock on a node whose session is slow to answer. The task retries with a new transaction. |
| 5 | `kingres_shard` 0.11 asks, like every version, for the same version on every node (`kingres.internal_check_node_versions()` and the exact comparison of the library and the extension); the 409 `extension_version_required` of 17.3 is the answer of the control plane before it ever calls the function. | The rule of the extension since 0.2; a mixed cluster is refused by the handshake, so no node answers `function does not exist`. |
| 6 | The exclusion codes are the plan's `KX017` (A), `KX018` (B) and `KX019` (C), written in the migration `0095_p23_clone_snapshot.sql` (the placeholder file number) and in `task.CodeClosureAgainstLayout`, `CodeLayoutAgainstClosure` and `CodeSameDatabase`; `task.IsExclusionCode` accepts the class `KX` and three digits (the rule of the plan, section 3.2). | One function that no phase edits again; a code that is missing from a closed list was an HTTP 500 in the resume of a failover. |
| 7 | `server.remove` and `server.leave` of a server that is down are marked by the field `serverDown: true` in the task input and are in no row (5.4, limit (a)). | The trigger cannot know which servers have an instance running; the task that is made for a dead server says so. The code that makes those tasks sets the field when the integration with phase 21 and 19 lands (open). |
| 8 | A paused closing task refuses a task of `S` only while its `db_closure` row exists (limit (b)), but a paused task counts for `KX019`, the rule of the same database. | The design states (b) for `S`; a half-made clone of a database is still a clone of it, and a second task in the same database would meet the private copy. |
| 9 | `database.snapshot.delete` and `table.snapshot.delete` are not in `D(db)`: they are related only to the going back, the clone and the table going back that use the snapshot (input field `snapshot`), both ways. | The delete of a snapshot is the one task that a disk emergency starts while another snapshot is being made (12.4); making it wait for any task of the database would stop that. |
| 10 | `backup.verify` is in the layout set `S` with `backup.run`, `backup.restore.cluster` and `backup.restore.instance`; `backup.restore.table`, `backup.restore.database` and every `transfer.*` kind are in `D(db)`. | The names of the integration plan (section 2.3, 5.4); phase 22 and 24 may rename them, and the two tests that classify the kinds (`TestP23EveryTaskKindOfTheContractIsClassified`, the scenarios of `exclusion_p23_test.go`) are where a rename is made. |
| 11 | The settings document is read over the defaults, and a stored member that this version does not know is an error, not ignored. | An older document keeps working when a version adds a setting; a document from a newer version is not guessed at (no part is taken to be on or off by accident). |
| 12 | `getCloneSnapshotSettings` is answered by the manager leader (it is in `leaderBoundReads`), and the change is serialised by an advisory lock of its own (`pg_advisory_xact_lock`) in the transaction that reads and writes the document. | The document is in the leader's system database; two administrators changing different groups at once must both stay. |
| 13 | The audit event of a change carries `changed`: `{ path: { old, new } }` for each setting that differs (`clonesnap.Changes`); a change that changes nothing adds none. The settings hold no secret. | The audit says what was switched on or off and by how much. |
| 14 | The change of the settings is partial and the contract schema of the update is closed (`additionalProperties: false` at every level, no `minProperties` inside a group); `PUT` keeps its name and means "set these members". | The design says `PUT`; a full replacement would make a client that knows an older document lose a setting it did not send. Same as `updateLedgerSettings`. |
| 15 | The step of the build order that generalises the rename (`renameFinal`, `importForwardOnce`, `importRollForward`) is done with the first task that needs it (step 7), not in step 4; step 4 makes the four prefixes, the markers, the name guards and the prefix checks of the rename and the drop. | A shared function shaped without its second user is shaped by a guess; the import's tests and the clone's tests then drive the one function. |
| 16 | The standby's reserve is twice `clone.freeSpacePercent` in the plan too, not only at the re-read before the copy (16.1); an instance that shares blocks is charged nothing at the copy; a primary with no measured speed is estimated with an assumed 50 MiB per second and the plan says `assumed`. | The same rule in the plan and in the task, so that a plan that passes does not fail at the re-read; the assumption is stated, and the standby, which cannot be assumed (8.5), is refused instead. |
| 17 | The refusals of the plan are in the 200 body (`refusals`), not an HTTP error: a server that cannot be asked is `server_unreachable`, a structure-only clone of a source over `clone.templateMaxBytes` is `unprocessable` (17.3 names no code for it), and the others use the codes of 17.3. Only the part being off (403), an unknown database or snapshot (404), a bad query value (400) and the rate limit (429) are HTTP errors. | The plan is the one place that shows every refusal at once; a clone that is started later repeats the checks and answers with the code of 17.3. |
| 18 | `getDatabaseClonePlan` is answered by the manager leader (`leaderBoundReads`), because `POST /storage/report` is `LeaderOnly`. The limit of one plan per database per ten seconds is kept in memory on the leader, so a change of leader resets it; the probe has its own limit (ten minutes per data directory, in memory on each server). | A limit that survives a change of leader would need the system database for a protection against nothing but a few seconds of file writes. |
| 19 | The report names the instance by the directory id on its server (the id the standby records and the preload instances use), reads its numbers in the database `postgres` of the instance (so no session enters the user database and no schema trust check is needed), and finds a tablespace in use with `pg_tablespace_databases`. The probe of one report has a budget of 20 seconds (a call between servers has 30); a probe that is cut short is not kept, so the next plan measures again. | The report is a read of an instance that never runs the source's own SQL (7.5). A long sample on a slow disk then shows as `assumed` (a primary) or as the refusal "not measured" (a standby), which is the honest answer. |
| 20 | `from` (a snapshot id) is accepted by the plan from now on and answers 404 `not_found` until the snapshots exist (step 8); the check `database_closed` of the plan comes with the closure record (step 6). | The query and the schema do not change when those steps land. |
| 21 | The closure record has two columns more than 5.3 sketches: `nonce` (the nonce of the stamp, so that a resumed task and the reopening check the stamp they wrote) and `fingerprint` (the strict fingerprint of 8.3 as JSON, so that a resumed task compares with what the closure was made on and never with what a new leader reads). The migration 0095 is not released, so it is changed in place. | A task that is resumed by another leader has no memory; the topology it must compare with has to be in the record. |
| 22 | The kinds of `/clone/step` of the closure engine are `inspect`, `stamps`, `door`, `quiet`, `end` and `open` (`copy` and `cancelcopy` come with the clone, step 7). `inspect` and `stamps` are read only and need no fence header; every other kind is refused (400) without the fence header of a task run. The fence is decided per kind in `internalapi.handle`, not per call, because one call carries both reads and changes. | Section 18 says "the destructive ones are fenced"; the table `fenceRequired` is per call. |
| 23 | `end` is a kind of its own (phase C, repeated): it ends every session including the service role's, and the background workers, reads the state again and returns it. The door ends the sessions of every role but the service role's (R26: the failover and the standby registration open the source throughout); the copy cannot have any session at all (P2), so the leader loops `end` until one round finds every group quiet (`clonesnap.CopyMayStart`), bounded by `clone.quietSeconds`, and a prepared transaction of the extension that shows up there steps back to phase B (`quiet`) for that group. | 8.1 says "ends any session or worker"; the service role's own sessions must go for the copy and must stay for the door. |
| 24 | A prepared transaction is "the extension's own" when its gid is `kingres_<node id>_...` (the form of the gids of the distributed transactions); every other one is a user's own two-phase commit, is reported by `gid`, owner and age (409 `in_doubt_transactions`) and is never rolled back. The call `kingres.recover_prepared_transactions()` is made through the instance of every group, after the schema trust check, and only when the sharding extension is installed in the database. | Rule 3. |
| 25 | The watch reads the deadline from the closure record at every tick (not from memory), so a task that another leader resumed watches the same time; a record that has vanished is not a reason to cancel (the reopening handles it). The watch looks at the failover and switchover part only (8.3: the layout set cannot start while a closure exists, by the exclusion). | 8.4. |
| 26 | The reopening finds the primary of each group in the topology now, not in the record (the record keeps the instance id of the closure, for information): a failover during the closure moved it, and the stamp and the limit are in the promoted standby's catalog. A group that has no primary in the topology, or whose server cannot be reached, leaves its row and the closure row in place and the task fails with the retryable `server_unreachable`; the startup scan and `reopenDatabase` are the ways out. | 9.1. |
| 27 | `servers_mixed_versions` is decided from the answer of a server to the calls of the phase: a server that answers 404 to `POST /storage/report` (the plan) or to `POST /clone/step` (the task) does not know them and is named; it is not "unreachable". `InternalVersion` is not bumped for it. | 23: "the first server that does not report it"; the unknown-call answer is what an earlier `kingresd` gives, and the preload list already uses it. |
| 28 | The closing task's input names the closed database in `source` when it is a clone and in `database` otherwise (`closureInput.closed()`); the record is keyed by that name. | 5.4, the input field. |
| 29 | The kinds of `/clone/step` of the clone are `copy`, `cancelcopy`, `drop-private`, `rename` (direction `take` or `back`), `catalog` (a read) and `props`; the copy session sets its `application_name` to `kingres-copy:<private name>`, so `cancelcopy` finds the backend by the name of the private database and no pid crosses the wire. `props` also opens (owner, `CONNECT`, the limit) and finishes (the marker goes, the source's comment comes). The properties of 7.2 are read by `inspect` with `withProps`. | The call names a private name and nothing else; a pid would have to be trusted. |
| 30 | The refactor of choice 15 is made at the two layers that differ between the import and the clone. The local layer is shared: `renameTakeOn`, `renameBackOn`, `openOn`, `finishOn` take the connection of an instance (the import opens its home instance, the clone the named one), and `rollbackPreparedVia` takes the way to the database. The roll forward after the commit mark is `rollForwardLoop` (the import's `importRollForward` is a wrapper); `commitImport`, `checkImportCatalog` and `recheckImportCatalog` are used as they are. The orchestration over the servers (`importRenameFinal`, `importForwardOnce`) stays the import's: it is per server and per task input, while the clone's is per group. | A second user shaped the shared parts; forcing the per-server orchestration into one function would have changed 600 lines of the import for no reuse. |
| 31 | The clone puts the commit mark `clone-committed:<private name>` in step 11, not step 10; step 10 ends with the names taken, the catalog compared again and the registry row written; `OnFail` puts the names back and removes the row while there is no mark. | 10.2 says the point of no return is the opening. |
| 32 | The facts that a later step needs (the sizes and the catalogs of the source per group at the closure, the fingerprint of the closure) are kept in `db_clone.strategy` (JSON), written by the copy and by the opening of the source. | A step is idempotent and may run on another leader; the facts must survive. |
| 33 | N2 tolerates 1 percent plus 1 MiB between the source and each copy and compares the nodes of `kingres.node` of the copy with those the source had. The properties of 7.2 are read from the source after it is open again (the closure is not held for them). A setting that PostgreSQL keeps as a list is carried as the stored text. | The forks that `wal_log` does not copy make a small database differ by more than 1 percent. |
| 34 | `cloneDatabase` makes its own plan without the limit of one plan in ten seconds (the administrator has just asked for one to confirm it), refuses with the first refusal of the plan and its code, and answers `plan_changed` when the estimate is more than twice the number confirmed. `mode` defaults to `data`; `structure` is 400 until build step 10. The role check is one query: superuser, or `CREATEDB` and able to act as the owner of the source and as the new owner. | 10.1. |
| 35 | The startup scan is the scheduler job `closure-scan` (leader only, every five partition intervals, the first run at the start of the leader): it calls `ScanClosures` and raises or clears the alert `databaseClosedStale` (`warning`, subject `database:<name>`); `listDatabases` and `getDatabase` carry `closure` and the status `closed` (the leader reads the record, a follower takes the leader's answer). | The scheduler already has the leader term and the alert sink. |
| 36 | `getDatabaseClonePlan` has the query parameter `for` (`clone`, the default, or `snapshot`). With `snapshot` the switch that decides is `databaseSnapshots.enabled` and not `clone.enabled`; nothing else of the plan changes. `PlanInstance` has `dataDirTotalBytes` (the size of the file system), which the share limit and the console meter need. | The two parts have their own switches (rule 1), and the plan of a snapshot must work with clone off; the share limit needs the total of the disk and the plan is the one place that has it. |
| 37 | A snapshot is hidden by its name, not by a parameter: `stepCopy` adds `ALLOW_CONNECTIONS false` to the statement when the private name starts with `kingres_snap_`, so no new kind of `/clone/step` and no new parameter exist. The fence table of the internal API is unchanged. | The statement creates it hidden from the first instant (12.1); making the prefix decide leaves no request that makes a visible snapshot or a hidden clone. The checks of the copy (`Record the snapshot`) read `datallowconn` back. |
| 38 | The private name of a snapshot is `kingres_snap_<id>_<nonce>` with the id of the row of `db_snapshot`, taken from the sequence by the request (`nextval`) and written with `OVERRIDING SYSTEM VALUE` by the step `Plan the copy`. The marker is the one of `importdb.Marker` (`kingres-snap:<id>_<nonce>`), not the text `kingres-snapshot:` that 12.1 sketches. | One rule for the marker of the four prefixes (step 4); the id is known to the request so that the name is in the task input and a resumed task finds its row. |
| 39 | The `sizes` of a snapshot is `{ "<group>": { instance, server, source, bytes } }`: the size of the source and of the copy on the primary that copied. The step `Record the snapshot` compares them as N2 does (1 percent plus 1 MiB) and refuses a copy that is not hidden, not marked, or missing on a group. The count of the limits and the meter use `bytes`. | The copy is checked against the source of the same closure; the sizes are what the list shows. |
| 40 | The count limit (`maxPerDatabase`) counts every snapshot of the database but a failed one, at the request and again in the first step with the task's own row left out. The share limit adds, for each instance of the plan (standbys too), what the snapshots of every database hold on that group (the recorded `bytes`) to the size of the source there, and refuses over `maxBytesPercent` of that instance's file system, naming the instance that is over by most; an instance whose file system size is not known is not checked. | 12.4 "assumes the worst case" and counts what the snapshots of all databases hold on the fullest disk. |
| 41 | A failed snapshot keeps its row (`failed`; the task id is in the row, the console links to it) and is deletable; when the removal of the copies fails on some group (a server did not answer) the row is `incomplete` and the alert `snapshotIncomplete` names it. `database.snapshot.delete` drops on the primary of every group of the topology now; a group of the stored topology that is no longer in it (its server left) is named in the detail and skipped. | 12.1, 12.4 and the failure table. |
| 42 | `canGoBack` and `cannotGoBackBecause` of a list or a read are the checks that read the row and the topology (`snapshot_not_ready`, `topology_changed`, `server_unreachable` when the topology cannot be read); the plan of the going back (step 9) adds the others. The map version is not compared (C-k). | The list must not make a probe or a connection to every database; step 9 owns 13.2 in full. |
| 43 | The expiry job is `snapshot-expiry` of the leader's scheduler, every 60 partition intervals (one hour by default), at most one snapshot per run, only while `databaseSnapshots.enabled`, and it gives way (does nothing, tries at the next run) while a layout task, a failover or a closure record exists. It deletes a snapshot only when `expires_at` is set and has passed. The alerts `snapshotIncomplete` and `snapshotExpiring` (14 days before a date an administrator gave) are raised by `snapshot-alerts`, subject `database:<name>\|snapshot:<id>`; `snapshotSpaceHigh` and `snapshotKeptStateOld` come with the kept state of step 9 and the storage report of the console. | 12.4 and 22. |
| 44 | The delete confirmation is the label of the snapshot, or its id when it has none (the design says "label or id"); the console types the label and the command line repeats the id. `listDatabases` and `getDatabase` carry `snapshotCount` (any state but failed; absent when 0). The task subject of a delete is `snapshot/db:<id>`, a new subject type of the contract. | 17.1. |
| 45 | The going back (step 9) makes its row changes **after the commit mark**, as the first act of the roll forward: the chosen snapshot is deleted for `swap`, and the row of the kept state goes from `creating` to `ready` with the stored fingerprint of the closure, its closed time and no expiry. 13.3 puts the reconcile (step 10) before the mark; a step that fails before the mark reverts the swap, and rows that had been changed would then have to be put back as well. The row of the kept state is written `creating` at step 1 (with its sizes, so the limits of 12.4 count it) and removed by `OnFail`. The steps are 13.3's with the reconcile folded into the opening: Check the request; Copy while open (`copyOpen`); Check the open copy; the four closure steps; Check the copy (`copy`); Verify; Swap the names; Carry the properties; End the sessions on the standbys; Check the catalog; Open the database; Finish. Table snapshots and the warm policies of phase 20 are not reconciled yet (they wait for step 12 and phase 20's merge). | 13.3. |
| 46 | `swap` is one `/clone/step` kind with the directions `forward` and `back`. Forward, in one transaction: the live database is renamed to the kept name, given to the service role, hidden (`ALLOW_CONNECTIONS false`, limit 0) and marked; the incoming database takes the live name, accepts connections with limit 0 and carries **the stamp of the closure**. The closure's own opening (the original limit and comment of the old live database, from the record) then finishes it, so a going back needs no second opening code and the startup scan and `reopenDatabase` stay the ways out. Back reverts all of it by the markers (the owner of the old live database is passed in the parameters). Both directions read a swap that was made as done. | 13.3 step 6. |
| 47 | The properties are carried by a form of `props` (`Props.Carry`): the owner, the exact ACL (`REVOKE ALL ... FROM PUBLIC` and the grants, only when the old ACL was explicit: `datacl` not null) and the settings of the database and of its roles; only on a database that carries the stamp. The old database's properties are read by `inspect` before the closure and kept in the row of the kept state. The comment and the connection limit are not carried by a statement: the opening restores them from the closure record. | 13.3 step 7. |
| 48 | `endstandby` ends, on the standbys, the sessions bound to the **oid** of the old live database (read from the primary after the swap, per group) with `datid`, never by name (a rename replays without ending sessions). It is called once per server and group with the instance 0, which means every standby instance of that server in that group; it acts only on an instance in recovery. | 13.3 step 8. |
| 49 | The facts that a later step needs (the properties, the strict fingerprint of step 1, `copyStartedAt`) are kept in the `settings` document of the row of the kept state, not in the task input: the input cannot be changed, and a new leader reads the row. | 13.3, 13.1. |
| 50 | The checks of 13.2 are one function (`goBackBase`) for the plan, the request and step 1; each check is a row with its code, whether it passed and why not. The method-specific refusals (`goBackMethodRefusals`) are the count (one more snapshot), the share (the old live database becomes a snapshot), the plan of copying the snapshot (space, standby replay, shared blocks, servers) and, for `copyOpen`, `syncApply`. `swap` has no limit check at all. The plan reads the storage report twice (the snapshot as the source of the copy, the live database as the kept state; the probe is cached). | 13.2. |
| 51 | `syncApply` is found three ways, all in the answer of the plan: the registry (`database_setting.durability`), the instance's own `synchronous_commit`, and every `pg_db_role_setting` row that sets `remote_apply`; the last two are read by the storage report (`InstanceStorage.RemoteApply`). | 13.1. |
| 52 | The estimated closed window of `swap` and `copyOpen` is a fixed 8 seconds (`goBackSwapSeconds`: the checks and the renames); of `copy`, the copy estimate of the plan of the snapshot plus 8 seconds. | 13.5. |
| 53 | The CLI has `database snapshot go-back plan DATABASE ID` and `database snapshot go-back DATABASE ID --method swap\|copy\|copy-open [--ack logicalSlotsLeft]`; `match` knows four-word command names; `--method` has no default (a missing one is a usage error, exit 2, and `--yes` does not supply it); the typed `DATABASE` is the confirmation (`confirm` in the body). The method-specific text of 13.5 is in the plan; the command's own question names the loss and the kept state. | 21. |
| 54 | The export collector and the dump skip the schema `kingres_snapshot` (the filter of the facts, `--exclude-schema`). | 27 step 9. |
| 55 | The four alerts of the snapshots are raised by one job (`snapshot-alerts`). `snapshotSpaceHigh` has the subject `group:<n>` and is judged from one storage report of the cluster (database `postgres`; the probe is cached) against the sizes recorded in the rows; when a server cannot be asked the alert is left as it is, neither raised nor cleared. `snapshotKeptStateOld` has the subject of the snapshot and is raised for a `beforeGoBack` row of state `ready` older than 90 days. | 22. |
| 56 | `diskSpaceLow` names the snapshots and kept states by the `server` recorded in the `sizes` of the row (the server that copied a group, which is the primary at the copy); a standby that holds the same copy is not named, and a server that became primary by a failover is named only through its own records. At most five are named, largest first, and the rest is counted. | 12.4, 22. |
| 57 | The metrics are read from the rows at the scrape (`kingres_database_*`): the last closed window per database (from the snapshots and the clones with data), a histogram with the buckets 1, 2, 5, 10, 30, 60, 300 and 1800 seconds, the count and the bytes of the snapshots per database (the bytes are what the copies hold on the servers that took them, not times the standbys) and the number of closures now. | 22. |
| 58 | A role held by a snapshot is found from `pg_shdepend` (the shared catalog, readable from any database) joined to `pg_database` by the prefix `kingres_snap_`; `deleteRole` refuses with 409 naming the snapshot ids before `DROP ROLE`, and `DropRole` of a server (`role.drop`) adds the ids to its message when the drop fails there. | 12.2. |
| 59 | The "Orphan snapshots" view needs a list that the per-database list cannot give, so the contract has one more read, `listOrphanDatabaseSnapshots` (`GET /orphan-snapshots`, `kingres_readonly`, at most 50, newest first), and the reason `database_gone` in `cannotGoBackBecause`. Deleting uses `deleteDatabaseSnapshot` with the name of the gone database, as the design already allowed. | 17.1, 25. |
| 60 | The audit of the requests stays as it was (names, task id); each task of phase 23 writes a second event of the same action when it ends (source `system`, `details.phase` `finished`, outcome success or failure, the database, the snapshot id, the closed milliseconds, never a row of data). The expiry job's event has actor `system` and `details.phase` `started`. | 22. |
| 61 | The emptying is one more kind of `POST /clone/step`, `empty` (not read only, so fenced), with `Params.Check` for the refusals alone. It acts only on a database that carries the marker of a clone's private name. The refusals are read on every group before any group is changed: an enabled `TRUNCATE` trigger on a user table (`truncate_trigger_present`) and a foreign table (422). | 11.3 step 1. |
| 62 | The trust check of the import (`tableTrusted`) is not applied: it refuses any trigger, rule or policy, which a template must keep, and a `TRUNCATE` runs no default or generated-column code, so the only code that a `TRUNCATE` runs is a `TRUNCATE` trigger, which is refused. A ledger table needs no check here: the task refuses the ledger extension earlier (N10). The refusals are read after the properties of N9 and before the emptying, in the same step, so the secret of N4 has been renewed when a refusal comes; the private copy is removed whole by the failure path. | 11.3 step 1. |
| 63 | What is truncated: the ordinary and partitioned tables that are not partitions and not members of an extension, in schemas other than the system's (a partitioned parent empties its partitions, which stay). What is dropped first: the tables of the schema `kingres` named `orphan_*` and `kingres_old_*` (the patterns of `extguard`). What is left and named in the detail: tables of extensions other than the sharding extension that estimate to hold rows (the run history of the time-partitioning extension). A structure clone is `N12` in the detail of the step `Make the copy new`. | 11.3 steps 2 and 3. |
| 64 | `kingres-cli database snapshot go-back` asks the plan before the question, only on a terminal and without `--yes` (the plan makes every server write files), and prints the text of the chosen method (13.5 item 0) and the list of what is lost; the question itself is unchanged. This ends the open item of choice 53. | 21. |
| 65 | A clone from a snapshot (step 11) is the task `database.clone` with the input field `snapshot` (the id; the exclusion rules of 5.4 read that name, so a delete of the snapshot is refused while the clone runs). The step list of a kind is one list, so every clone has the step `Copy the snapshot` after `Plan the copy` (it does nothing for a clone of the live database), and the five steps of the closure do nothing for a clone from a snapshot. The operation is `cloneDatabaseFromSnapshot` (`POST /databases/{db}/snapshots/{id}/clone`, `kingres_admin`, audit action of the same name) with its own closed body `CloneFromSnapshotRequest` (the body of `cloneDatabase` without `acknowledgeClosure` and `expectedClosedSecondsMax`), and `kingres-cli database snapshot clone DATABASE SNAPSHOT-ID NEW_NAME`. | 12.5, 17.1, 21. |
| 66 | The plan with `from` reads the storage report of the snapshot's own database (its size on each instance), closes nothing (`closure.willClose` false), does not look at a closure record of the live database, and does not apply `clone.templateMaxBytes` to `mode: structure` (a clone from a snapshot is the way to make a structure of a database above the limit, 11.2 and 12.5). The checks of 13.2 that concern the snapshot are refusals of the plan: `snapshot_not_ready` (not ready, or not there and hidden on every group), `topology_changed` (the stored fingerprint against the live one, the map version not compared) and `ledger_in_use` (the snapshot has the extension). A snapshot of a database that no longer exists is 404 (only a delete is allowed for it). | 12.5, 13.2. |
| 67 | What a clone from a snapshot takes from where: the registry row (the sharding, the buckets, the durability, the ledger mode, the approximate aggregates) is the one **recorded with the snapshot**, and the durability setting of the clone follows it; the grants, the settings and the comment of the database, and the rows of `config_value` of level `database`, are the **live database's now**, because the snapshot records no more than the registry row and the extensions. The guide says so. `settings_changed` of 13.2 is not a refusal: the clone carries the extension versions of the snapshot, as a clone of the live database carries those of the source. | 12.5, 7.6 N5. |
| 68 | The private copy of a clone from a snapshot is the one copy of a snapshot that stays connectable: `StepParams.Connectable` with `FromSnapshot` makes `stepCopy` leave out `ALLOW_CONNECTIONS false` (the steps that make the copy new connect to it, with the connection limit 0). It is refused unless the template is a snapshot and the private name starts with `kingres_clone_`, so a copy of a going back stays hidden and no request makes a snapshot connectable. | 12.1, 12.5. |
| 69 | The checks N1 and N2 of a clone from a snapshot use the size that the snapshot has now (read by `inspect` at the copy, not the size recorded at its creation) and the catalog (`kingres.node`) that the live database has at the copy, which the unchanged topology makes the catalog of the copy; the strict fingerprint is read at the copy step and compared at the check of the copies and at the rename, as for a clone of the live database. No watch of a failover runs during the copy: nothing is closed, a failover only ends the copy statement or changes the fingerprint, and a task of the layout set cannot start (the clone is a closing kind). | 8.3, 12.5. |
| 70 | Step 12 is built for the **ordinary class** only: one node, the map group primary of a sharded database. A reference, a distributed, a user-partitioned or a columnar table, a partition, a view, an unlogged table, a table of the system or of an extension is refused with 409 `table_not_supported` and the reason (a ledger table with `table_is_ledger`, a table that reaches code of a role that is not a superuser with `table_has_code`). The cut across the groups for the distributed class and the reference class were built in the next increment (choices 78 to 85); C-e (the same release as the database snapshots) holds until step 13 (the going back of a table) is built too. | 14.1, 14.3, 27 steps 12 and 14. |
| 71 | The task `table.snapshot.create` has the subject `table/<db>/<schema>.<table>` (one unfinished table task per table) and the input fields `database`, `schema`, `table`, `tableClass` (the field the exclusion rules read: an ordinary table closes nothing), `snapshotId` and `nonce`; the steps are `Check the request`, `Make the snapshot table`, `Copy the rows`, `Check the copy`, `Record the snapshot`. The id is taken from the sequence of `table_snapshot` by the request and written with `OVERRIDING SYSTEM VALUE` by the step that makes the table. The table is `kingres_snapshot.t<id>_<nonce>` made by `CREATE TABLE ... (LIKE <source> EXCLUDING ALL)`, owned by the service role, `REVOKE ALL FROM PUBLIC`; a schema `kingres_snapshot` that a role that is not a superuser owns is refused (its owner could drop and rename what is in it). The copy is one `INSERT ... SELECT *` at `READ COMMITTED` with `statement_timeout` of `tableSnapshots.maxCopySeconds`; a copy that already holds rows is a finished one (the statement is atomic), so a repeated step does not copy twice. | 14.2 to 14.4. |
| 72 | The comment of a snapshot table is the document `{"kingresTableSnapshot": id, schema, table, label, note, class, signature, boundOid, takenAt, takenBy, rows, bytes, expiresAt}`; `takenAt` is written only by the last step, so a table without it is a snapshot that was never finished. The signature is a digest of the columns (name, type, not null, generated, collation) in order. The states `sourceMissing` and `sourceChanged` are **not stored**: the list and the read compute them from the catalog (the table is gone; its signature or its oid is not the one recorded). A snapshot that has them can only be deleted (and `canGoBack` is false for every snapshot of a table until step 13). | 14.2, 14.5. |
| 73 | The space check of a table snapshot is the two limits (`maxPerTable`, and the table's size against `maxBytes`, 409 `snapshot_limit`); **superseded by choice 83**: the plan asks the servers for a storage report and `insufficient_disk` is raised. | 14.4. |
| 74 | The trust of the copy is `reachFinding`, the walk of the import: the copy runs as the service role and an `INSERT` into the snapshot table runs the checks of a domain, so a table whose columns reach a function that a role that is not a superuser owns is refused (`table_has_code`). | 14.1, R8. |
| 75 | The refusal of 14.5 is made in `StartTask` for the five kinds `table.distribute`, `table.undistribute`, `table.alter`, `table.partition` and `table.setStorage`: 409 `table_has_snapshots` naming the snapshots (a failed or a deleting one does not count). The opt-in `deleteSnapshots` of those requests is built (choice 84). | 14.5, 17.1. |
| 76 | The registry is rebuilt by `ReconcileTableSnapshots`, which the roll forward of a going back calls after the commit mark and before the opening (it is idempotent): a row that no snapshot table backs is removed (the snapshots taken since are in the kept state), a snapshot table with a finished comment and no row gets its row back (the id is kept), a table of the schema that was never finished is dropped. `dropDatabase` deletes the rows of the database. The expiry job deletes an expired table snapshot after the database ones, one snapshot per tick. | 13.3 step 10, 14.2, 14.5. |
| 77 | The CLI has `table snapshot list | plan | show | create | update | delete DB/SCHEMA.TABLE [ID]`; the console has a panel "Snapshots" on the page of the table (the plan is a read of the catalog, so it needs no probe and no confirmation of a closure). | 20, 21. |
| 78 | **The cut of 14.3 is one function of the extension, not sessions of the leader.** `kingresd` reaches the instance of its own server only (`ServiceConn`), and a control session of the extension is replaced when it is left inside a transaction (`ctl_get`), so neither the leader nor `internal_node_exec` can hold a `REPEATABLE READ` transaction on every group across the steps of the cut. `kingres_shard` 0.11 therefore has `kingres.copy_table_cut(source, target, attempts default 3)` (PL/pgSQL, superuser, one call on the node of the leader) and four C functions for sessions that stay open with their transaction until they are closed or the transaction of the caller ends (`internal_session_open`, `_exec`, `_close`, `_close_all`, `src/bucket_move.c`). The sequence is 14.3 as written: barrier up on every primary, wait for none in flight, `pg_prepared_xacts` read inside the barrier (a row ends the attempt, `recover_prepared_transactions()` is called, the attempt is repeated), `REPEATABLE READ` and `pg_current_snapshot()` on every node, barriers lowered with the generation check of `create_restore_point()` (a barrier that did not stay up drops the cut), then every node copies its own buckets with `enable_routing = off` in the same transaction, compares the rows copied with the rows read, and commits; the target must be empty. After the attempts: `in_doubt_transactions` (SQLSTATE 55000) or `barrier_contended` (55P03). The control plane maps the first to the problem `in_doubt_transactions` and the second to `source_busy` (retryable; no new code is added to the contract for it). Tests: `t/371_copy_table_cut.pl` (T16: twelve cuts under a multi-node write load in which each transaction writes two rows that must be seen together; a prepared transaction inside the barrier; a second caller of the barrier, with one attempt and with three; a node that is down; the table in its own schema) on both majors, and four mutants (no look at the prepared transactions, no check that the barrier stayed up, a `READ COMMITTED` copy, no check that the target is empty), all killed. | 14.3, 27 step 12. |
| 79 | **The commits of the nodes are not one act.** A node that fails after another has committed leaves a part of the copy; the function does not undo the committed nodes. The task step `Copy the rows` therefore starts a distributed copy from an empty table (`TRUNCATE` of the snapshot table) unless the registry already records the rows of a finished copy, and the failure path drops the table. | 14.3, 14.4. |
| 80 | **The reference class** is copied like the ordinary one (one `INSERT ... SELECT` at `READ COMMITTED`, which the extension runs on every node because the target is a reference table); its snapshot table is made a reference table by `create_reference_table` after it is created, which is repeatable (a table already in `kingres.dist_table` is left). Whether the statement is shipped whole for every column type is T17, on a cluster. | 14.1, 14.3. |
| 81 | **The distributed class**: the snapshot table is `CREATE TABLE ... (LIKE <source> EXCLUDING ALL)` and then `create_distributed_table(snapshot, <the column of the source>, colocate_with => source)`; the schema `kingres_snapshot` and the comment and the `REVOKE` on a distributed table are tested in `t/371` (F). A distributed table is a partitioned table whose partitions are the buckets, so the facts read `relkind 'p'` with a row in `kingres.dist_table` as the distributed class; a distributed table whose bucket partitions are partitioned again is the user-partitioned class (step 14). The size of a partitioned table is the sum of its leaves on the node that is asked, so for a distributed table it is the buckets of the first server (the plan says so). The plan has `cut: barrier` for the class, with the warning of the milliseconds of the barrier and the long transaction. | 14.1, 14.3. |
| 82 | **The version check** (`extension_version_required`, 17.3) is made by `kingres.node_extension_versions()` (the version of `kingres_shard` on every active primary, asked from the node of the leader; NULL for a node that cannot be asked) and the existence of `copy_table_cut` on the node of the leader. It is made for the distributed class in the plan and in the first step of the task, and names the group and the version; the going back (step 13) uses the same function for `kingres.lock_table_everywhere`. A reference table needs no new function. | 14.3, 15.3. |
| 83 | **The space check of a table snapshot** (this replaces choice 73): the plan and the first step ask the storage report of every server and refuse with 409 `insufficient_disk` (naming server, instance, group, free and needed bytes) when an instance that will hold the copy has less free space than the heap of the table plus 10 percent: for an ordinary table the instances of group 0, for the other classes every instance. An instance with no measured free space is skipped; a server that cannot be asked, or that runs an earlier version, is a warning of the plan, not a refusal (the plan of a table must work while a server is down), and the task asks again. No report at all (no managed instance) is no check. | 14.4. |
| 84 | **`deleteSnapshots`** (the opt-in of 14.5) is a member of the body of `distributeTable`, `alterTableDistribution`, `setTableStorage` (and `setPartitionStorage`), `createTablePartition`, `attachTablePartition` and `detachTablePartition`, and a query parameter of `undistributeTable` and `dropTablePartition`; it defaults to false. The handler marks the context (`WithDeleteSnapshots`); `StartTask` then does not refuse and, as the last thing before the task is submitted, deletes the snapshots of the table (the snapshot table is dropped, the row is removed, one audit event `deleteTableSnapshot` for each), so that a request that is refused for another reason deletes nothing. A snapshot that is still being made is not deleted (409 `table_has_snapshots` naming its task). kingres-cli has `--delete-snapshots` on `table distribute`, `table reference`, `table alter` and `table undistribute`; the console shows a checkbox, not selected, in the dialogs of distribute, alter, undistribute and storage when the table has snapshots. | 14.5, 17.1. |
| 85 | **`snapshotCount` on `Table`** (contract 0.43.0, optional, absent when there is none) is filled by `AnnotateTables`, so it is on `getTable` and on the list of tables, with one read of the registry for the page; it counts the snapshots in any state but `failed`. | 17.2, 20. |
| 86 | **The transaction of a going back of a table** (15.3) is made in the control plane, with no new SQL in `kingres_shard` (the lock function of 0.11 is all it needs): on one session of the service role, `BEGIN`, `SET LOCAL lock_timeout` (one second, one attempt) and `statement_timeout` (`tableSnapshots.maxLockHoldSeconds`), then the lock first (`LOCK TABLE ... ACCESS EXCLUSIVE` for an ordinary table, `kingres.lock_table_everywhere(table, 200)` for a reference or a distributed one), the marker check, the kept copy and its count, `TRUNCATE`, the reload `INSERT ... SELECT` (columns that are not generated; `OVERRIDING SYSTEM VALUE` only when a column is `GENERATED ALWAYS AS IDENTITY`), the count against the snapshot's recorded rows, the marker, `COMMIT`, and then `ANALYZE` best effort. A lock that is busy (`55P03`, which both the local `LOCK` and `lock_busy` of the function raise) rolls the attempt back and the step tries again every 300 milliseconds until `tableSnapshots.lockWaitSeconds` is over, then fails with 409 `source_busy` (not retryable). The whole hold is bounded by a context with the timeout `maxLockHoldSeconds` that starts when the lock is held, because `statement_timeout` is per statement; a hold that runs out is a stop with the table as it was (`unprocessable_entity`, not retryable). A constraint that the old rows violate (SQLSTATE class 23) is 409 `restore_violates_constraints`; the kept copy count and the reload count are 409 `restore_count_mismatch`; both roll back. | 15.3. |
| 87 | **The marker and the point of no return.** The last statement before `COMMIT` is `COMMENT ON TABLE <snapshot table>` with the document of the snapshot plus `"reloadedBy": "<reloadId>"` (the id is in the task input, `reloadId`). A step that finds the marker equal to its id has nothing to do: this is read **inside the transaction after the lock is held**, so a leader that was lost, whose session may still be alive, cannot commit between the check and the lock of the next run. The task mark `reload-committed:<reloadId>` is written after the commit; `Cancellable` is true only while the mark is empty, `Committed` pauses a task that has it (`Resume` goes forward: Check the table, Record), and the OnFail hook reads the marker in the comment as well as the mark, so a failure after a commit keeps the kept state and a failure before it drops the kept state's table and its row. The step "Reload the table" is not interruptible (a cancel that arrives while it runs is taken at the next boundary, after the commit, and pauses the task as committed). **[Needs verification]** T17 on a cluster: that a `COMMENT ON TABLE` is accepted inside the distributed transaction after the `TRUNCATE` and the `INSERT` of a distributed table; if the extension refuses DDL after writes, the going back of the cluster classes fails visibly (the transaction rolls back) and the marker has to move to a row of an ordinary table of the map group. | 15.3, 15.4. |
| 88 | **The kept state** (`keepBefore`, default true) is a table-snapshot row and table made by the step "Make the table for the state before" with the machinery of the snapshot (`tsMake`, the class of the source, colocated for a distributed table), empty and not finished (no `takenAt` in the comment), filled inside the lock, and made a snapshot (rows and bytes read, finished comment, state ready, no expiry) by the step "Record the going back" or by the hook after a commit. Its label is "before going back to #n". It counts against `tableSnapshots.maxPerTable` like any snapshot: a going back that would pass the limit is refused (409 `snapshot_limit`), and the way out is to delete a snapshot or to go back with `keepBefore: false`. A resumed task does not count its own row. The free space is checked for the kept copy only (`insufficient_disk`): the reload frees what the `TRUNCATE` drops. | 15.3. |
| 89 | **What the plan refuses, in order** (the first one is the answer of the request): the snapshot is not ready, its table is gone, it has no recorded count (`snapshot_not_ready`); the table is gone (`table_changed`); the refusals of the class (`table_is_ledger`, `table_not_supported`, which still names a user-partitioned or columnar table until step 14); the class is not the snapshot's, the columns differ (`table_changed`, naming added, dropped and retyped columns), the table was made again without `tableReplaced`; for a distributed or a reference table the snapshot table left the colocation group or the class (`layout_changed`); a foreign key points to the table (`table_referenced`, naming the tables); a trigger, a rule, or code of a role that is not a superuser (`table_has_code`); a hold estimate over `maxLockHoldSeconds` (`snapshot_limit`, with the advice to take a snapshot of the database); the count limit with `keepBefore`; for the cluster classes the version of `kingres_shard` on every group (`extension_version_required`, with `shardVersionFinding` generalised to a `shardNeed`: `needCut` for the snapshot, `needLock` for the going back); the free space; a closed database (`database_closed`). The role must be a superuser or have `SELECT`, `INSERT`, `UPDATE`, `DELETE` and `TRUNCATE` on the table (403 `forbidden`), because the reload runs as the service role. No layout task or other table task can run beside it (the exclusion rules, KX017 to KX019, already name `table.snapshot.revert` as a closing kind of the subject `table/<db>/<schema>.<table>`). The check of an unfinished `kingres.table_operations` row is not made: the lock function answers `lock_busy` for a table that an operation holds. | 15.2. |
| 90 | **The estimate of the hold** has no measure of the table: `bytes * copies / rate` plus one second, with 100 MiB/s on one node and 25 MiB/s for a cluster class (the reload may pass through the row router), `copies` 2 with the kept state. The plan says it is an assumption; the console and the guide say so. `canGoBack` of a table snapshot in the lists is true for a state ready whose table is as the catalog says; the plan makes every other check and puts the codes of its refusals in `cannotGoBackBecause`. The plan reads the catalog only (no storage probe, unlike a plan of a database). | 15.1, 17.2. |
| 91 | **Contract.** `getTableSnapshotGoBackPlan` (`GET .../snapshots/{snapshotId}/go-back-plan?keepBefore=`, `kingres_ops`) and `revertTableToSnapshot` (`POST .../go-back`, `kingres_admin`, body `confirm` = `schema.table`, `keepBefore` default true, `acknowledge` [`tableReplaced`]); 221 operations and 174 paths; the task kind `table.snapshot.revert` (subject `table/<db>/<schema>.<table>`, input field `snapshot` that the exclusion rules read) and the audit action `revertTableToSnapshot`; schemas `TableGoBackRequest`, `TableGoBackPlan`, `TableGoBackLock`, `TableGoBackKeep`. The plan is read by the leader (`leaderBoundReads`). kingres-cli: `table snapshot go-back plan` and `table snapshot go-back` (`--no-keep-before`, a flag of the new kind `negbool`; `--ack`; the typed confirmation is `schema.table`, the part of the argument after the database; the question is preceded by the lost list, the refusals and the notes of the plan). Console: the "Go back" button of every snapshot that can be gone back to opens the plan, the kept-state switch (the plan is read again), the `tableReplaced` acknowledgement when a refusal asks for it, and the typed name. | 17, 20, 21. |
| 92 | **Step 14 builds the classes that one node decides, and refuses the classes only a cluster test can decide.** Supported now: an ordinary table that is **columnar** and an ordinary table that the user **partitioned** (`relkind p`, not in `kingres.dist_table`), on one node, as the class `ordinary` of the registry (no new value of `table_class`, so no change of the migration); the plan has the new field `layout` (`heap`, `columnar`, `partitioned`). Refused with 409 `table_not_supported` and the reason, until T18 on a cluster: a distributed table whose bucket partitions are partitioned again (`Nested`) or whose buckets are columnar (`ColumnarLeaves`), and a columnar reference table (`tsFacts.clusterUnverified()`). No setting turns them on: the owner's rule is that a class enters when its cluster test passes. | 14.1, 27 step 14, T18. |
| 93 | **A table that the user partitioned** is copied by one `INSERT ... SELECT` from the parent at `READ COMMITTED` into one plain heap table (`CREATE TABLE ... (LIKE parent EXCLUDING ALL)` does not carry the partitioning); its size is the sum of its leaves. The comment of the snapshot records the layout, the number of partitions and a digest of their names and bounds. A going back is the same transaction as for any table: `LOCK TABLE` of the parent (which locks the partitions), `TRUNCATE` of the parent (every partition), and `INSERT` through the parent, so each row goes to the partition that takes it now. **A change of the partitions since the snapshot is a warning of the plan, not a refusal** (the rows go where they fit; a detach and attach of the same partition is no change); a row for which no partition exists stops the transaction with 23514, which is 409 `restore_violates_constraints` with the server's message ("no partition of relation ... found for row"), and the table is as it was. A going back that needs partitions that were dropped is done by making the partitions again first. The message of the server (never its detail, which names the values of the row) is now part of `restore_violates_constraints`. | 14.1, 15.3. |
| 94 | **A columnar table** is copied into a table made `USING columnar` (`LIKE` does not carry the access method; `tsFacts.columnar()`), so the copy is compressed like its source; a table with partitions that are columnar (a time-partitioned table whose old partitions were converted) is not columnar itself: its copy is one plain heap table. The reload is the ordinary statements into the columnar table (`TRUNCATE` and `INSERT` are transactional in the access method); a columnar table has no foreign key, `AFTER ROW` trigger or publication, so those refusals do not meet it. The kept state of a going back is made the same way. | 14.1, 15.3. |
| 95 | **A table that takes part in classic inheritance is refused** (`INHERITS`: it has a child that is not a partition, or it is a child; declarative partitions are not inheritance in this sense): `TRUNCATE` of a parent empties its children and a copy of it holds their rows, so a snapshot would hold rows of other tables and a going back would move them into the parent and lose their extra columns. The facts read it (`tsFacts.Inherits`), and 409 `table_not_supported` with the reason is given by the plan of a snapshot, the request, and the plan and the request of a going back (a snapshot taken before a child was made is then only deletable). | 14.1, 15.2. |
| 96 | **The columns are read again inside the transaction of a going back**, after the lock and after the marker check: the statements were made from the columns read before the lock, so a column added while the task waited would be reset by the reload or lost from the kept copy. A difference is 409 `table_changed` (non-retryable), naming the columns, and nothing is changed. | 15.3. |
| 97 | **The hook after a failure treats an unreadable outcome as unknown** (the marker or the snapshot row cannot be read, or the mark is `MarkUnreadable`): the kept state and its row are left as they are (neither recorded nor dropped), with a line in the log, because it may be the only copy of what was replaced. | 15.4. |
| 98 | **The cause of a failure of the reload** that the task shows is the server's message and SQLSTATE (`safeCause`), never its detail; an error that is not the server's is a word (a time limit, a cancel, a connection). `firstSentence` is kept for the places that must say nothing. | 15.3. |
| 99 | **The path out of an unknown outcome** (choice 97) is the delete that exists: the kept row stays in state `creating` with the table, its `note` says that the outcome is not known and what to do, and because the task is over the delete of the snapshot (confirmed with the label) is accepted (it is refused only while a live task holds the row), drops the table and removes the row. Chosen over a new state `unknown` because it needs no change of the contract, the registry check or the console, and because dropping a copy that may be the only one stays the explicit act of an administrator who has read the note. The row counts toward `maxPerTable` until then, which says that something is left to settle. A table with classic inheritance is refused whatever the extension does: `kingres_shard` makes partitions and no inheritance links, so the facts query is enough; **T18 on a cluster confirms it** (a distributed, reference and bucket table of a database must give `Inherits` false). | 15.4. |
| 100 | **The closure has fault points for the tests** (`fault.Hook.ClosurePoint`, the fault-file members `closureHoldPoint`, `closureHoldMaxSeconds`, `closureHoldSkip`, `closureExitPoint`, `closureExitSkip`; the setting `fault-dir` only, a nil hook does nothing). The points are `closure:record:after`, `closure:door:after`, `closure:quiet:after`, `closure:copy:before` (after the stage `copying` is written, before the watch starts), `closure:copy:after` and `closure:open:before`. A hold stands the task still at the point for as long as the file names it, at most `closureHoldMaxSeconds` (default 60), so that a test can look at a closed database (T3: the refusal a client gets, a failover or a standby registration meanwhile); an exit point ends the process as a kill does (T13: the startup scan or the resume must put the database back). The crash at a step boundary of any task is the existing `taskExitPoint`; these points are inside the steps. | 26, T3, T13. |

## 31. A sweep removes the private clone databases that a failed clone left on a server that was down (decision of 2026-12-08)

**The finding.** `TestCloneWithAServerKilledAtEachSecond` (the 2 second case, PG19) ended with a `kingres_clone_*` database on the killed server. `cloneOnFail` drops the private copy on every group, but the group whose server is dead cannot be reached, so the drop of that group fails and is not repeated. `ScanClosures` handles closure stamps only; it never looks at private databases. The server comes back with the leftover and nothing removes it.

**The decision (owner-delegated, taken by the integrator).** A sweep removes the orphaned private clone databases:

1. *What is a leftover.* A database on a group's primary that (a) has the clone prefix `kingres_clone_`, a name of the form `kingres_clone_<task id>_<nonce>`, (b) carries the marker made from its own name and is owned by the service role (the rule of `importdb`, checked again by the drop step), and (c) belongs to a task that exists in the system database, is of the kind `database.clone`, is in the state `failed` (a cancel is a failure with the code `canceled`), is not committed (no commit mark, so it is not the database of a clone that went forward) and was last updated more than two minutes ago (the time for `cloneOnFail` itself to finish; a drop that runs twice is harmless). The nonce in the name must be the nonce of the task input.
2. *What is never removed.* A database of a task that is pending, running, paused or done; a database whose task is not found (it is left, and counted in the pass so that a person can look); a database of any other kind of task (a going back keeps its `Before` copy under the same prefix on purpose); a snapshot, import or transfer database; a user database; a name that is not a private name.
3. *How.* One new read-only step kind of `POST /clone/step`, `list-private` (the databases of the instance that have the clone prefix, carry their marker and are owned by the service role), and the existing `drop-private` step for the removal (it repeats every check of the rule). A group that cannot be reached is skipped and counted; the next pass asks it again.
4. *When.* The manager leader runs the sweep as a scheduled job (every `partitionSchedulerInterval`, one minute by default), so a group that was unreachable in one pass is swept by the first pass in which it answers: that is the pass on the server's return. A server that is still down is never an error of the job.
5. *Audit and log.* Every removal writes one audit event (action `cloneDatabase`, actor `system`, details `phase: leftoverRemoved`, the private name, the group, the server and the task) and one log line. No new audit action and no REST change: the contract is unchanged.
6. *Mixed versions.* A server of an earlier version answers `list-private` with not found; the sweep skips that group.
7. *The fence.* The drop is a step that changes a database, so a server that has a fence registry (every production server) refuses it without the fence header (`400`). The job is not a step of a task, so its drops carry a reserved task number, `ops.CloneSweepFenceTask` (`1<<42`, next to the `1<<40` and `1<<41` of the credential store; the task ids of the engine count up from 1 and never reach it), with the term of the scheduler as the epoch (`fence.Token{Task: 1<<42, Epoch: term}`). The receiver keeps the highest epoch per task number and persists it: the term of the current leader is accepted, a lower term (a leader that was overtaken) is refused with `409 fenced` and the drop is retried by the next pass of the right leader. The list step is read only and needs no token.
8. *A server that cannot report its instances.* The topology of the sweep (not the one of a clone, which stays strict) skips a server that cannot report its instances and any group whose primary cannot be found; those groups are named as unreachable and every other group is swept in the same pass.
9. *A leftover with no task row is a manual cleanup case.* A private database whose task row is gone (purged by retention, or never written) is never dropped, because nothing proves that it is not in use. The sweep logs it once per name and process at warning level ("has no task row any more ... needs a manual cleanup") with the database, group and server, and counts it as unknown in the pass; an administrator checks that no clone uses it and drops it by hand.

**Tests.** Unit tests of the rule (names, states, the commit mark, the grace, the nonce, other kinds, an unknown task, an unreachable group, a mutant check of each guard) in `internal/ops/clonesnap_sweep_test.go`, among them a net that enforces the fence header like the receiver (a current term drops, no token and an old term are refused), the skipped groups and the single log line of an orphan; the sweep token against the real receiver in `internal/internalapi/clone_step_test.go`; the step kind in the table of `internal/internalapi/clone_step_test.go`. The cluster test `TestCloneWithAServerKilledAtEachSecond` waits for the sweep, bounded (5 minutes after the return of the server), instead of failing at once.
