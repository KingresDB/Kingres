<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Memory warm-up of tables from the console: design of phase 20

*Note of 2026-11-29: the mentions of `pg_cron` below (its five worker slots and the default of 8 workers) were written while pg_cron was bundled. pg_cron was taken out of release 0.2.0 on 2026-11-29 and is a refused entry of that release (planned to return), so no entry sets `workerSlots` in 0.2.0 and the example of "adding `pg_cron`" applies only after it returns; the argument about the slots is unchanged.*

Status: written 2026-11-29 and revised three times the same day: after three reviews (one of the facts against the code, two of safety and
operability); after a re-check of that revision together with the owner's decisions M10 to M15; and after a check of the parts that revision added
together with the owner's decisions M16 to M18 and the replacement of M14; then **decided by the project owner on 2026-11-30** (the section "Owner decisions of 2026-11-30" below: M19 to M29); corrected the same day after a review of the parts that recorded those decisions;
and **decided by the owner a second time on 2026-11-30** on the three points that review raised (M30 to M32: the stop of M25 by a signal from
`kingresd`, only while Warm-up is on, and the cheap detection of a loss as a trigger only); **ready for implementation**; nothing of it is built. The work log of
2026-11-29 and of 2026-11-30 lists each change. It implements the decisions M1 to M32 of
[architecture.md](../architecture.md) ("Phase 20: memory warm-up of tables from the console"), [ADR 0047](../adr/0047-tables-are-kept-in-memory-by-warming-them-and-the-feature-is-off-until-an-administrator-switches-it-on.md)
[ADR 0048](../adr/0048-the-mark-of-a-warm-table-is-a-policy-in-the-system-database-of-the-control-plane.md),
[ADR 0049](../adr/0049-a-memory-calculator-bounds-the-shared-buffers-of-a-server-by-a-ceiling-of-its-physical-memory.md) (M15) and
[ADR 0051](../adr/0051-the-wal-of-a-server-lives-below-one-fixed-root-and-the-service-gets-no-new-access.md) (M14 as now decided; it supersedes
ADR 0050). The whole phase ships with
release 0.3.0 (M6), all four parts, after phase 19, which another session builds for the same release. The contract revision is written here as
**0.x.0 (taken at merge)** and the migration as **`NNNN_20_warmup`**, and the one new exclusion code as **`KX-P20-A`**: every number is a placeholder taken at the merge from the allocation table of the integration plan of the releases (section "Build order", "Taking turns with phase 19"). What is marked
**[Recommendation]** is a proposal of this document that the owner has not been asked about, or that stays open until a measurement (section 26); what is marked
**[Needs verification]** was not settled by reading and names the test that settles it. Every number of a default is provisional until the
measurements of task 21 (section "Measurement plan").

The phase builds on the configuration of phase 13 ([config-phase13.md](config-phase13.md): the managed list, the override file, the restart order),
on the extension registry and the preload list of phase 15 ([extension-management-phase15.md](extension-management-phase15.md)), on the task engine
and the scheduler of the manager leader, and on the sharding layout of [`contrib/kingres_shard/README.md`](../../../contrib/kingres_shard/README.md).

## Owner decisions of 2026-11-30

The owner answered the open points that were put to them (O4, O7, O8, O13, O17, O19, O23, O24, O29, O30, O31). Ten were decided as recommended; **one differs from the recommendation: O23 (M25), a stop button in the console for the automatic prewarm**. The decisions are numbered after M18 as in the architecture section. The points that this design settled by itself as recommended without asking the owner (O1, O2, O6, O9, O10, O11, O12, O15, O16, O18) are **decisions of the design, not of the owner**; they are listed in section 26 and the owner may overrule them. O9b (the cheap detection of a loss that task 7 of the architecture section recommends) was put to the owner and is M32 below.

| Id | Question | The decision | Where in this design |
|---|---|---|---|
| M19 | O4 | The worker-slot refusal applies only when the change adds `pg_prewarm`; for every other library the console shows a warning (0.2.0's behaviour stays for clusters that do not use Warm-up); the Warm-up page offers one restart that raises the slots and adds the library together | 14 ("Adding the library") |
| M20 | O7 | A policy whose table was dropped and recreated stays on the old identity as "table missing"; the page offers one click to adopt the new table of the same name; nothing is adopted automatically | 5, 7 (`adoptWarmPolicy`) |
| M21 | O8 | The console refuses to mark an unlogged table and says why | 7 (`table_not_warmable`), 11 |
| M22 | O13 | When an advice is applied, the quota of a server becomes a total divided among its instances (explicit shares); servers without an advice keep today's values; the first advice may make some caches smaller (listed and confirmed), and the local quota change of that server is locked until the shares are removed | 13, 15 |
| M23 | O17 | The WAL move in 0.3.0 is the simple one: stop, copy, start; the free-space and size checks are computed from the server's instances; no pre-copy and no way back from the console | 17 |
| M24 | O19 | A table is warmed completely or not at all, in order of priority, up to the budget; the rest is "over budget" | 12, 13 |
| M25 | O23 | **The console has a button that stops the automatic prewarm of an instance while it loads** (differs from the recommendation, which was a documented manual stop only). Designed in section 14, "Stopping the automatic prewarm from the console"; how it stops PostgreSQL's leader is M30 and when it is available is M31 | 7, 8, 14, 18, 19, 20, 22, 23, 25 |
| M26 | O24 | The sessions in user databases run as the service role, restricted by the trust check of the extension schemas, the private schema, the fixed statements and at most two sessions per instance; no dedicated database user, no reload | 8, 10, 14 |
| M27 | O29 | The WAL file systems are an allowlist: `ext4`/`ext3`/`ext2`, `xfs`, `btrfs`, `zfs`; any other type is refused with its reason | 17 |
| M28 | O30 | The standbys of groups with strict durability (`syncApply`) are not warmed unless an administrator switches it on (`keeper.warmSyncApplyStandbys`, off) | 6, 12 |
| M29 | O31 | A WAL move of a standby is refused when the log its primary keeps could reach half of the slot limit, and is rolled back before its point of no return when it passes three quarters | 17 |

**Second round, 2026-11-30.** A review of the parts above raised three questions (R-P20-1 to R-P20-3); the owner answered them the same day, all as
recommended.

| Id | Question | The decision | Where in this design |
|---|---|---|---|
| M30 | R-P20-1 | **The stop of M25 is made by a signal from `kingresd`**: only while a worker of the load exists, `kingresd` finds the autoprewarm leader among the children of the instance's postmaster by its process title and owner, requires exactly one candidate, pins it with `pidfd_open`, checks again, sends `SIGTERM` through the handle, and then ends the per-database worker by SQL; every use is audited | 14 ("Stopping the automatic prewarm from the console"), 7, 8, 22, 23, 25 |
| M31 | R-P20-2 | **The stop works only while Warm-up is on**: it is behind the master switch and the part `autoPrewarm` like every other action of the phase; rule 1 and ADR 0047 keep no exception | 3 (rule 1), 7, 14, 18 |
| M32 | R-P20-3 | **The cheap detection of a loss is added as a trigger only**: the block-read counters of the statistics only bring the next exact reading of the buffers forward; the console never shows a figure estimated from them | 6, 10 (R7), 12, 18, 23, 24 |

**What the second round costs, plainly.** M30: one more kind of act for `kingresd`, a signal to a PostgreSQL process from outside `pg_ctl`, with the
risk stated in section 14 (a signal to a wrong process would end it) and the checks that keep it from happening; no new privilege is needed, because
`kingresd` and the instances run as the same operating-system user in every packaging. M31: an operator whose Warm-up is off must switch it and the part
on before the button works; switching on starts no warming by itself, but parts that were left on, such as the keeper, start again with it. M32: one
statement per database with warm tables at a set interval, a baseline per relation in the memory of each server, two settings, and a trial of how the
counters behave (T-P14).

**What the choice that differs costs, plainly (M25).** One more action to build, secure and test on both majors. A review of the source showed that the process that drives the load (the "autoprewarm leader") is invisible to SQL, so it cannot be ended by the SQL functions PostgreSQL offers; ending only the per-database worker lets the leader start the next one. A real stop therefore needs `kingresd` to send an operating-system signal to that one process (M30), and it works only while Warm-up is on (M31) (section 14). A stop leaves the instance without a periodic dump of the buffer list until it is next started, and the automatic prewarm starts again at the next start of the instance unless the library is taken out of the preload list.

## Sources read

| Source | What it settled |
|---|---|
| `kingres/docs/architecture.md` "Phase 20", ADR 0047, ADR 0048 | The decisions M1 to M15, the ten rules, the 24 tasks and the table of settings that this design must cover without contradicting |
| `src/bin/pg_rewind/filemap.c`, `libpq_source.c`, `src/bin/initdb/initdb.c` (`pg_check_dir` results), `src/backend/utils/misc/guc_tables.c` (`default_transaction_read_only`), `internal/instance/manager.go` (`WriteIdent`), `internal/failover/service.go` (the automatic failover's submit) | What a rewind does to a file inside `pg_wal`; that `--waldir` refuses a non-empty directory; that a session can switch read-only off; that a new peer-map entry needs a reload; that the automatic failover passes the exclusion triggers |
| `contrib/pg_prewarm/pg_prewarm.c`, `autoprewarm.c`, `pg_prewarm--*.sql` (and the 19 variant by `git show origin/kingres-19:...`) | The lock and its length, the arguments and modes, the usage count, recovery, the autoprewarm workers, file, contexts and stop conditions |
| `contrib/pg_buffercache/pg_buffercache_pages.c`, `pg_buffercache--*.sql`, `pg_buffercache.control` (18 and 19) | What reading the view costs, the lock-free summary functions, what differs between the majors |
| `src/backend/storage/buffer/bufmgr.c` (`PinBuffer`), `freelist.c` (`have_free_buffer`), `src/backend/utils/adt/partitionfuncs.c`, `regproc.c`, `src/backend/storage/lmgr/proc.c` | Usage count on a hit, the free-list test of the autoprewarm, that `pg_partition_tree` takes a lock on every partition, that `to_regclass` takes none, that `lock_timeout` covers a lock taken inside a function |
| `src/backend/port/sysv_shmem.c`, `src/backend/storage/ipc/ipci.c`, `src/backend/postmaster/postmaster.c`, `src/backend/utils/misc/guc_tables.c`, `doc/src/sgml/runtime.sgml`, `wal.sgml` | `huge_pages`, `huge_pages_status`, `shared_memory_size_in_huge_pages`; moving `pg_wal` |
| `src/bin/initdb/initdb.c`, `src/bin/pg_basebackup/pg_basebackup.c`, `src/backend/backup/basebackup.c` | `--waldir` of both tools, what a base backup copies |
| `kingres/control-plane/internal/instance/localsettings.go`, `render.go`, `managed.go`, `manager.go`, `standby.go`, `internal/standby/agent_ops.go`, `internal/cluster/init.go`, `member.go`, `join.go`, `instances.go`, `internal/localsettings/localsettings.go` | The memory formula in three places, that a standby instance is a copy of the settings of the server's own instance, the quota PATCH, the restart token, `ServiceConnAt` |
| `internal/extregistry/preload.go`, `registry.go`, `kingres/extensions/extensions.yaml`, `internal/ops/ext_preload.go`, `internal/instance/preload.go`, `contrib/kingres_shard/src/ext_registry.h` | The preload entries, the restart order, the task `preload.update`, the closed `ApplyLocal` set |
| `internal/pgconfig/policy.go`, `restart.go`, `agent.go` | `startRisk` refuses `huge_pages`; `config.restart` finds its instances by `pg_settings.pending_restart`; the floors of worker processes |
| `internal/task/task.go`, `internal/task/pgstore.go`, `cmd/kingresd/internal.go` (`runEngineOnLeader`), `internal/scheduler/scheduler.go`, `internal/partsched/partsched.go`, `cmd/kingresd/partition_sched.go`, `internal/sysdb/migrations/` (0011, 0013, 0014, 0016, 0046) | Steps, subjects, pause and skip, `Dynamic`; the one poll loop of the leader and `RunNow`; `Interruptible` needs `Cancellable`; jobs are registered before `Run` and `Every` is fixed at `Add`; the exclusion triggers of the kinds that stop an instance; the last migration is 0046; the partition policy is kept in the user database, not in the system database |
| `internal/internalapi/internalapi.go`, `internal/ops/fanout.go`, `internal/peerclient/peerclient.go` | The call table with its policies, the body limit of a call, `POST /apply` returns an error and no result, `peerclient.Do` can return a body and has a client timeout |
| `internal/extguard/extguard.go`, `internal/cluster/cluster.go` (`safeServiceSession`), `internal/ops/extensions.go`, `internal/ops/ext_tasks.go` | How a superuser session of the service role is protected in a database whose owner is not trusted |
| `internal/monitor/alerts.go` (`parseSubject`), `internal/api/analytics.go` (`SubjectEscape`) | The segments of the stored subject of an alert |
| `internal/config/ha.go`, `cmd/kingresd/ha_standby.go`, `internal/instance/manager.go` (`Start`, `lifecycle`, `stopTO`), `internal/standby/agent_ops.go`, `syncnames.go`, `internal/lease/manager.go` | `SlotLimitBytes`, `StandbyReplaceAfter`, the lifecycle lock of an instance, the paths that start a stopped instance by themselves, the synchronous grace |
| `kingres/packaging/deb/kingres.service`, `contrib/pg_prewarm/pg_prewarm--1.1--1.2.sql`, `contrib/kingres_shard/src/kingres_shard.c`, `kingres_shard--0.10.sql` (`kingres.table_operation`) | Where the packaged service may write; who may call the functions of `pg_prewarm`; the lock waits and the catalog of the online operations of `kingres_shard` |
| `src/backend/access/transam/xlog.c` (`ValidateXLOGDirectoryStructure`), `src/backend/utils/adt/ruleutils.c` (`pg_get_expr_worker`), `src/include/catalog/pg_inherits.h` | What PostgreSQL does with a missing `pg_wal`; that `pg_get_expr` with a relation opens and locks it; `inhdetachpending` |
| `contrib/kingres_shard/README.md`, `contrib/kingres_columnar/src/*.c`, `README.md` | The layout of a distributed table on a node, shadows and orphans, that the columnar table has one main fork read through the buffer manager |
| `kingres/api/openapi.yaml` 0.35.0, `kingres/api/README.md` | The conventions of the contract: problem codes, 202 with a task, roles, closed enums of audit, task kinds and alert kinds |
| `kingres/control-plane/internal/cli/`, `kingres/web/src/router/index.ts`, `pages/`, `components/` | How a command and a page are added |
| `kingres/docs/dev/documentation.md`, [config-phase13.md](config-phase13.md), [extension-management-phase15.md](extension-management-phase15.md) | The rules and the shape of a design document |

## Contents

1. Scope, decisions, what the phase does not do
2. Facts checked in this repository
3. The ten rules: mechanism and test
4. Pieces and where they live
5. Data model (system database)
6. Settings
7. REST contract draft
8. Internal API
9. Tasks
10. The chunk: how a relation is warmed
11. Resolving the relations of a table on an instance
12. The keeper
13. Size report and memory advice
14. Automatic prewarm
15. Memory profiles
16. Huge pages and host checks
17. The WAL directory
18. Console
19. kingres-cli
20. Alerts, metrics, audit, roles
21. Upgrade and compatibility
22. Failure modes
23. Tests
24. Measurement plan
25. Build order
26. Open points, and what was decided
27. Differences from the architecture section

## 1. Scope, decisions, what the phase does not do

**Scope.** Four parts, one release (M6): (1) a Warm-up section of the console that reports the size of chosen tables against the memory of every server,
advises and writes the memory quota, and runs `pg_prewarm` on every server (M1); (2) the automatic prewarm, by making the library `pg_prewarm` an
allowed preload library (M2); (3) warm tables: a policy per table, a keeper that keeps them warm, a budget, honest figures (M3, M7); (4) the memory
architecture: profiles, huge pages as a checked step, the WAL on a separate device, including moving the WAL of an existing server (M4, M8). The design of
all four is this one document (M9). Everything is off until an administrator switches it on and every part has its own switch (M5).

**Decisions implemented.**

| Id | How this design implements it |
|---|---|
| M1 | Section 7 (`/warmup/...`), 9 (task `memory.run`), 13 (report and advice), 18 (the page) |
| M2 | Section 14 (registry entry, generated files, preload task, worker slots) |
| M3 | Sections 5, 9, 11, 12 (policies, tasks, relation resolution, the keeper), 6 (budget and every other setting) |
| M4 | Sections 15 (profiles), 16 (huge pages), 17 (WAL directory and its move) |
| M5 | Section 3 (the ten rules), 6 (every part a setting) |
| M6 | Section 25 (one release; the order of building is internal) |
| M7 | Section 5 (`kingres_cp.warm_policy`; no SQL object, no new version of `kingres_shard` for warm tables) |
| M8 | Section 17 (the move is the last task of the build order) |
| M9 | This document |
| M10 | Section 25 (the WAL move ships with 0.3.0 without a condition; a failing fault test of it holds the release back) |
| M11 | Section 15 (all four profiles, three of them labelled "provisional until measured"; bounded by the calculator of M15) |
| M12 | Sections 5, 7, 9, 14 (the switch of Warm-up per database installs the two extensions automatically, visibly and audited, never half on) |
| M13 | Section 9 (a manual run that loses its leader stays paused until one click; the engine unchanged) |
| M14 (as now decided) | Section 17 (the WAL of a server lives below one fixed root, `/var/lib/kingres/wal`; no capability, no helper, the unit not widened; the operator only mounts the device there); [ADR 0051](../adr/0051-the-wal-of-a-server-lives-below-one-fixed-root-and-the-service-gets-no-new-access.md), which supersedes ADR 0050 (the first form: a capability below a list of mount roots) |
| M16 | Section 9 (the engine unchanged; a resume that the poll loop takes is retried automatically) |
| M17 | Section 17 (the WAL of the instance that holds the system database is never moved in place) |
| M18 | Section 17 (a switchover is required before the WAL of a primary that has a ready standby is moved) |
| M15 | Section 13 "The memory calculator" (one ceiling per server of its physical memory, default 50 percent, that every memory-changing path of the phase passes and that never refuses the existing state); [ADR 0049](../adr/0049-a-memory-calculator-bounds-the-shared-buffers-of-a-server-by-a-ceiling-of-its-physical-memory.md) |
| M19 | Section 14, "Adding the library to the cluster" (the slot rule refuses only for `pg_prewarm`; one offered restart) |
| M20 | Section 5 and 7 (a recreated table stays "table missing"; adopt by one click) |
| M21 | Sections 7 and 11 (an unlogged table is refused) |
| M22 | Sections 13 and 15 (the quota divided among instances when an advice is applied) |
| M23 | Section 17 (the simple move: no pre-copy, no way back) |
| M24 | Sections 12 and 13 (whole tables only) |
| M25 | Section 14 "Stopping the automatic prewarm from the console", and sections 7, 8, 18, 19, 20, 22, 23, 25 |
| M26 | Sections 8, 10 and 14 (the service role with safeguards) |
| M27 | Section 17 (the allowlist of file systems) |
| M28 | Sections 6 and 12 (`syncApply` standbys not warmed by default) |
| M29 | Section 17 (the slot rule of a move) |
| M30 | Section 14 (the stop by a signal from `kingresd` to the autoprewarm leader, pinned by a process handle) |
| M31 | Sections 3, 7, 14 and 18 (the stop only while Warm-up is on) |
| M32 | Sections 6, 10 (R7), 12 and 18 (the cheap detection of a loss as a trigger of an exact reading only) |

**What the phase does not do** (ADR 0047, repeated only as far as the design depends on it). No unlogged table, no tablespace on a memory file
system, no in-memory access method, no core patch; "warm" is a tendency and not a guarantee (a page can be evicted whenever another page needs the
buffer, `src/backend/storage/buffer/bufmgr.c`); writes still reach the disk through the WAL and the durability level of the database is not changed;
no function of `pg_buffercache` that evicts or dirties a buffer is ever called (rule 7: no call evicts a page); no new SQL object in any user
database beyond the extension `pg_prewarm` and the schema `kingres_warmup` that holds it (and `pg_buffercache` with its own `kingres_warmup` schema in the
one reading database of each instance, never in a user database; section 14), all created only when an administrator switches Warm-up on for that
database (M12); `huge_pages` stays refused on the Configuration page; the helper of phase 19 is not widened, and the service gets no new access of any kind (M14). The documents and the console say "warm" and never "pinned" or "in-memory table".

## 2. Facts checked in this repository

### PostgreSQL (18.7 in this tree; the variant of 19 read with `git show origin/kingres-19:<path>`)

| # | Fact | Where it was read |
|---|---|---|
| P1 | `pg_prewarm()` takes `AccessShareLock` on the relation with `relation_open` and releases it at the end of the same call with `relation_close`; for an index it first takes `AccessShareLock` on the table, then on the index. The call is one lock for its whole length: a call over a large relation is one long lock. Same in 19. | `contrib/pg_prewarm/pg_prewarm.c`, `pg_prewarm()` (lock taken before the `RELKIND_HAS_STORAGE` check, released after the loop) |
| P2 | Arguments: `pg_prewarm(regclass, mode text default 'buffer', fork text default 'main', first_block int8 default null, last_block int8 default null)`. Null means 0 and `nblocks - 1`. A `first_block` or `last_block` outside `0..nblocks-1` raises `ERRCODE_INVALID_PARAMETER_VALUE` (22023), checked against the size at the moment of the call. Modes: `prefetch` (only `PrefetchBuffer` hints, does not wait), `read` (`smgrread` into a private buffer: the operating system cache, **not** the shared buffers), `buffer` (a read stream into the shared buffers). Only `buffer` serves the goal. Every loop calls `CHECK_FOR_INTERRUPTS()`, so a cancel or a `statement_timeout` ends it. | `pg_prewarm.c`; `pg_prewarm--1.1--1.2.sql` and `pg_prewarm--1.1.sql` (the declaration) |
| P3 | `buffer` mode opens the stream with `READ_STREAM_MAINTENANCE \| READ_STREAM_FULL \| READ_STREAM_USE_BATCHING` and a null strategy, so a block already in the shared buffers is pinned with `PinBuffer(buf, NULL)`, which raises its usage count by one up to `BM_MAX_USAGE_COUNT` (5). A second warm-up of a resident relation therefore makes its pages harder to evict. **[Needs verification]** by test T-P3 (usage counts of a resident relation before and after a call, read from `pg_buffercache_usage_counts()` and the view); the stream-to-`PinBuffer` link was not followed to the end. | `pg_prewarm.c` (the stream arguments); `src/backend/storage/buffer/bufmgr.c` `PinBuffer` lines 3119-3123 (18), 3337-3341 (19) |
| P4 | `pg_prewarm.c` has no `RecoveryInProgress()` test and writes nothing (no WAL, no transaction id), so it can run in a hot standby. An `AccessShareLock` held on a standby conflicts with the replay of an `ACCESS EXCLUSIVE` lock of the primary (`DROP`, `TRUNCATE`, a vacuum truncation, most `ALTER TABLE`): replay waits for the holder, up to `max_standby_streaming_delay`, and then cancels the holder. **[Needs verification]** by test T-P4 on both majors (a chunk on a standby, a `DROP TABLE` on the primary: the replay is delayed by at most the chunk). | `pg_prewarm.c` (absence of the test); the recovery conflict rule is PostgreSQL's documented behaviour, not read in this task |
| P5 | A partitioned table or partitioned index has no storage: the function raises `ERRCODE_WRONG_OBJECT_TYPE` (42809, "does not have storage") after it took the lock. Only leaves (and plain tables, indexes, TOAST tables, materialized views) can be warmed. | `pg_prewarm.c`, the `RELKIND_HAS_STORAGE` check |
| P6 | **Automatic prewarm, what both majors share.** The leader is a background worker "autoprewarm leader" registered in `_PG_init()` only when the library is loaded by `shared_preload_libraries` and `pg_prewarm.autoprewarm` is true (`PGC_POSTMASTER`, default true, **defined only in that case**); `bgw_start_time = BgWorkerStart_ConsistentState`, so it also starts in a hot standby. It dumps `autoprewarm.blocks` (relative path, so the data directory; written as `autoprewarm.blocks.tmp` and renamed with `durable_rename`) every `pg_prewarm.autoprewarm_interval` seconds (`PGC_SIGHUP`, default 300, 0 means only at shutdown; this one is defined also when the library is loaded by a session) and once more at shutdown; a dump takes the header lock of every buffer (`apw_dump_now`, `LockBufHdr` per buffer) and writes one line of about 25 bytes per used buffer (about 200 MB at 64 GiB of shared buffers). It loads the file **once**, when it creates its shared state (`first_time`), by launching one dynamic worker "autoprewarm worker" (`bgw_type` exactly that) per database, one at a time (`BGW_NEVER_RESTART`). So it needs two slots of `max_worker_processes`. It does not load again after a promotion. The records are sorted (`qsort`, `apw_compare_blockinfo`) by database, tablespace, relation file, fork and block, not by how hot they were. A worker opens each relation with `try_relation_open(..., AccessShareLock)` inside a transaction and keeps the lock until every recorded block of that relation is read: the lock is held for the whole relation, not per chunk; the load has no rate limit. | `contrib/pg_prewarm/autoprewarm.c` (`_PG_init`, `autoprewarm_main`, `apw_load_buffers`, `autoprewarm_database_main`, `apw_dump_now`, `apw_start_*_worker`) |
| P6a | **Automatic prewarm on 18.** A worker stops quietly as soon as `have_free_buffer()` is false (the free list of the buffer pool is empty; `freelist.c:174`; tested at `autoprewarm.c` 414, 465, 529, 576), and the leader launches no further database worker then. So on 18 the load fills only buffers that were never used, never displaces a page, and ends when the pool is full; with a pool smaller than the list the first relations in the sort order win. | `contrib/pg_prewarm/autoprewarm.c` (18), `src/backend/storage/buffer/freelist.c` (18) |
| P6b | **Automatic prewarm on 19.** There is no `have_free_buffer()` test (the function is gone from 19's `autoprewarm.c`). Instead, after the sort, the list is cut to its first `NBuffers` records ("autoprewarm capping prewarmed blocks to %d (shared_buffers size)", `autoprewarm.c:374-382` of 19), and the workers read every remaining record: **the load does not stop when the pool is full**; when the pool already holds pages (clients that reconnected after the start, the replay of a standby) it displaces them by the ordinary clock sweep. With a list longer than the pool (the pool was made smaller) the first `NBuffers` records in the sort order are loaded. | `git show origin/kingres-19:contrib/pg_prewarm/autoprewarm.c` (the diff against 18 is 68 lines; these are the ones that change behaviour) |
| P7 | The list file is **not** in the exclusion list of a base backup, so `pg_basebackup` copies the primary's `autoprewarm.blocks` and a new standby loads it at its first start. **[Needs verification]** by test T-P7 (the standby log line "autoprewarm successfully prewarmed N of M previously-loaded blocks"). | `src/backend/backup/basebackup.c` `excludeFiles[]` |
| P8 | **`pg_buffercache`.** The view `pg_buffercache` is `pg_buffercache_pages()`: a loop over all `NBuffers` buffers that takes and releases the buffer header lock (`LockBufHdr`/`UnlockBufHdr`) of each, takes no partition lock (the result is not one snapshot) and calls `CHECK_FOR_INTERRUPTS()` per buffer. In 18 (version 1.6) it first allocates one record per buffer (about 40 bytes each, `MemoryContextAllocHuge`: 8 million buffers, that is 64 GiB of shared buffers, are about 320 MB of private memory of the session); in 19 (version 1.7) it streams into a tuplestore. `pg_buffercache_summary()` (since 1.4) and `pg_buffercache_usage_counts()` read the `state` word of each header with `pg_atomic_read_u32` **without** the header lock (the source says so), so they are cheap and instance-wide only. Access is revoked from PUBLIC and granted to `pg_monitor`; the service role is a superuser. | `contrib/pg_buffercache/pg_buffercache_pages.c` (18: `pg_buffercache_pages`, `pg_buffercache_summary`, `pg_buffercache_usage_counts`; 19: lines 120-175), `pg_buffercache--1.2.sql`, `--1.2--1.3.sql`, `--1.3--1.4.sql` |
| P9 | Between the majors: 19 has version 1.7 (the script `pg_buffercache--1.6--1.7.sql` adds `pg_buffercache_os_pages(bool)` and the view `pg_buffercache_os_pages`, redefines `pg_buffercache_numa`, adds `pg_buffercache_mark_dirty`, `_mark_dirty_relation`, `_mark_dirty_all`); 18 has 1.6. The view `pg_buffercache` and the two summary functions are not touched by the script, so the statements of this design are the same on both majors. The functions that evict or dirty (`pg_buffercache_evict*`, `pg_buffercache_mark_dirty*`) exist and are never called. | `pg_buffercache.control` (18: 1.6; 19: 1.7), `pg_buffercache--1.6--1.7.sql` |
| P10 | `pg_partition_tree()` calls `find_all_inheritors(rootrelid, AccessShareLock, NULL)`: it **locks every partition** of the table for the statement. The keeper must not use it (rule 5: with 8192 leaves this is 8192 locks, each of which can queue behind an `ACCESS EXCLUSIVE` request). `to_regclass(text)` resolves through `regclassin`, whose `RangeVarGetRelid(..., NoLock, ...)` takes no relation lock. The tree is read from `pg_inherits` instead. | `src/backend/utils/adt/partitionfuncs.c:85-88`; `src/backend/utils/adt/regproc.c:908` |
| P11 | `lock_timeout` covers a lock taken inside a function such as `relation_open` in `pg_prewarm()`: the wait is armed in `ProcSleep` (`LockTimeout`, `proc.c`) and the statement ends with "canceling statement due to lock timeout" (SQLSTATE 55P03) after `lock_timeout`. | `src/backend/storage/lmgr/proc.c` (lines 1382-1399, 1708); `src/backend/tcop/postgres.c:3443` |
| P12 | `huge_pages` is `PGC_POSTMASTER`, values `try` (default), `on`, `off`; with `try` a failed huge mapping falls back to ordinary pages, with `on` the server does not start (`sysv_shmem.c` lines 636-640, 722-730). `huge_pages_status` is `PGC_INTERNAL` (`on`, `off`, `unknown`), set when the shared memory is created. `shared_memory_size_in_huge_pages` is `PGC_INTERNAL` with `GUC_RUNTIME_COMPUTED`, computed in `ipci.c` as `size / huge page size + 1`, `-1` when huge pages are not supported. Because it is runtime-computed, `postgres -D <dir> -C shared_memory_size_in_huge_pages` does **not** print it before the lock: the early exit of `-C` is only for parameters without `GUC_RUNTIME_COMPUTED` (`postmaster.c:790-814`, "We won't be able to use -C on running servers for those GUCs"); this one is printed after `CreateDataDirLockFile(true)` (`postmaster.c:910`, printed at 987-995). So `-C` for it fails with the lock-file error beside a running instance, and on a stopped instance it takes the instance's lock for a moment (a start at the same moment would fail). The design therefore never runs `-C` on an instance's own directory: a running instance is asked with `SHOW`, a planned value is computed on a scratch data directory (section 16). The same in 19. | `src/backend/port/sysv_shmem.c`, `src/backend/storage/ipc/ipci.c:365-385`, `src/backend/postmaster/postmaster.c:790-814, 910, 987-995`, `src/backend/utils/misc/guc_tables.c:2420-2430, 5350-5358`, `doc/src/sgml/runtime.sgml:1441-1465`; 19: `guc_parameters.dat` |
| P13 | `initdb --waldir=DIR` (`-X`) requires an absolute path; a missing directory is created, an existing one must be empty (`pg_check_dir`), and `pg_wal` of the new cluster becomes a symbolic link to it. `pg_basebackup --waldir=DIR` exists in both majors with the same rules. Moving `pg_wal` of an existing cluster is the documented procedure "move the directory while the server is shut down and make a symbolic link at the old place". | `src/bin/initdb/initdb.c:2955-3014`; `src/bin/pg_basebackup/pg_basebackup.c:2386, 2753-2790`; `doc/src/sgml/wal.sgml:893-899` |
| P14 | `pg_statio_all_tables.heap_blks_read` / `pg_statio_all_indexes.idx_blks_read` and the per-instance statistics are kept per instance, reset by a crash and by `pg_stat_reset`, and flushed with a delay of about a second. The `_user_` variants of these views leave out the schemas `pg_toast`, so a TOAST relation is found only in the `_all_` views (by `relid`). Whether the reads of `pg_prewarm` itself are counted in them is not settled; the trigger of M32 (R7) does not depend on it, because its baseline is taken again after every pass (T-P14). | not read in this task; PostgreSQL's documented statistics views |
| P15 | `pg_get_expr(expr, relid)` with a valid `relid` opens the relation with `try_relation_open(relid, AccessShareLock)` and closes it at the end (`ruleutils.c:2786-2799`): one lock per row of a query that calls it over the partitions. With `relid = 0` it opens nothing; a partition bound has no column reference, so it can be deparsed that way. **[Needs verification]** (test R-2) that `pg_get_expr(c.relpartbound, 0)` gives the same text as with the relation, on both majors. `pg_inherits.inhdetachpending` is true for a partition whose `DETACH ... CONCURRENTLY` has not finished: it is still a row of `pg_inherits`. | `src/backend/utils/adt/ruleutils.c` (`pg_get_expr_worker`); `src/include/catalog/pg_inherits.h:37` |
| P16 | At start PostgreSQL requires `pg_wal` to exist and be a directory (`stat`, so a symbolic link is followed): when it is missing or a dangling link the start ends with FATAL "required WAL directory ... does not exist"; PostgreSQL never creates `pg_wal` itself. Inside an existing `pg_wal` it creates `archive_status` and `summaries` when they are missing ("creating missing WAL directory"). So a link to an empty directory (an unmounted device whose mount point is empty) gets those two subdirectories and then fails to find its checkpoint record. | `src/backend/access/transam/xlog.c` (`ValidateXLOGDirectoryStructure`, lines 4091-4145) |

### KingresDB (this tree)

| # | Fact | Where it was read |
|---|---|---|
| K1 | `MemorySettings(mb)` returns `shared_buffers = mb/4`, `effective_cache_size = mb/2`, `maintenance_work_mem = min(mb/16, 2048)`, each as a string with `MB`. The same three lines are written again in `cluster/init.go` (~250) and `cluster/member.go` (~397) into `ManagedSettings.Extra` when the instance is made; `RenderManaged` derives them from `MemoryMegabytes` first and lets `Extra` and the override file win (`render.go` 318-345; `managed.go` `DerivedDefaults`). `work_mem` is not derived; and because it is not in `DerivedDefaults`, an `Extra` entry `work_mem` would be written **after** the `include_if_exists` of the override file (`render.go:352-367`) and would beat the Configuration page. | `internal/instance/localsettings.go:16`, `render.go`, `managed.go:96`, `internal/cluster/init.go`, `member.go` |
| K2 | **A standby instance is a copy of the settings of the server's own instance.** `createLocked` reads `Settings(AccessSourceID())`, clones it (so also `MemoryMegabytes` and `Extra["shared_buffers"]`) and gives it to `InitStandby`. So every instance of a server (its own primary and each standby it runs for another group) gets the **same** `shared_buffers = quota/4`: the quota is the size of each instance and not the sum of them. A server that runs two instances uses `2 x quota/4` for the shared buffers. A change of the quota through `PATCH /this-server/settings` writes the managed settings of one instance (`InstanceID`, the server's own) only: the settings of the standby instances stay as they were made. | `internal/standby/agent_ops.go:44-96`; `internal/localsettings/localsettings.go:307-380` |
| K3 | `PATCH /this-server/settings` is local and never forwarded; the quota range is 512 to 2^24 MiB (`MinMemoryMB`, `MaxMemoryMB`); a quota above the machine's memory is 422 `exceeds_memory`; the change is written to the managed file and **not reloaded** ("kingresd does not reload it, so an instance never runs half of a change"); the postmaster token of the running instance is kept in `local-settings.json` as the restart token, so `restartRequired` stays true until the instance has been restarted. The cluster setting `memory.quotaMegabytes` (written at `cluster init`, `init.go:407`) is the quota given to a server that joins. | `internal/localsettings/localsettings.go`; `internal/membership/store.go:164` |
| K4 | `config.restart` (`POST /config/restarts`, `restartPendingInstances`) finds its instances by `pg_settings.pending_restart` (`pgconfig/agent.go:178, 1046`), which PostgreSQL sets at a **reload** when a `PGC_POSTMASTER` parameter in the file differs from the running value (`instance/configfile.go:172`; `ops/ext_state.go:97` does the same for `shared_preload_libraries`). A change of the managed file that was not followed by a reload is therefore **not seen** by `config.restart`. | `internal/pgconfig/restart.go`, `agent.go` |
| K5 | `shared_buffers`, `effective_cache_size` and `maintenance_work_mem` are `DerivedDefaults`: not managed, written before the include of the override file, so an override of the Configuration page wins over them. `huge_pages`, `huge_page_size`, `shared_memory_type`, `dynamic_shared_memory_type` are `startRisk`: refused on the page (`code config_parameter_refused`). `Floor("max_worker_processes")` is 8. | `internal/instance/managed.go:96-100`; `internal/pgconfig/policy.go:167-225, 289` |
| K6 | The registry entry `pg_prewarm` is `supported`, `bundled`, `contrib`, class `pureTypes`, placement `perNode`, no `preload`; its limit text says "(the library is not preloaded)". The models of preload entries are `pgaudit` (rank 20, class `[preload, hooks]`, `needsPreload`, a required setting) and `pg_cron` (rank 30, `[preload, workers]`, `workerSlots: 5`); ranks must be unique and at least 1; `needsPreload` is optional (`registry.go` 378-410). The generator writes `internal/extregistry/registry_gen.go` and `contrib/kingres_shard/src/ext_registry.h` (the entry is line 234 there) and a test fails when they differ from the YAML. | `kingres/extensions/extensions.yaml`; `internal/extregistry/registry.go`; `ext_registry.h` |
| K7 | The preload task: `PUT /cluster/preload` starts `preload.update` (subject `cluster/preload`): per-server check (the file, a scratch instance), per-server write, record, then with `restart: true` and `acknowledgeDowntime` the restarts in the order of `RestartOrder` (standbys first, then primaries, the map group last when a library is added), then a read back; a server that does not come back gets the previous list (`preload_rolled_back`). `restart: false` writes the lists and leaves the restart to `config.restart`. Hazard kinds: `server.failover`, `replication.restorePreferredPrimaries`, `instance.stop`, `instance.restart`. | `internal/ops/ext_preload.go`; `internal/extregistry/preload.go`; `openapi.yaml` `setPreloadLibraries` |
| K8 | `POST /apply` carries `kind` and a structured body; `ApplyLocal` (`ops/fanout.go:90`) is a closed `switch` of kinds, each with `strictJSON` input; the peer call `Apply(ctx, server, kind, params) error` returns **an error and no result**. Calls that return data have their own entries in the call table (for example `POST /config/state`, `GET /time`), each with a policy (`LeaderOnly`, `AnyPeer`, ...); the internal protocol version stays 1 when a call is added. | `internal/ops/fanout.go`; `internal/internalapi/internalapi.go:95-260` |
| K9 | Tasks: a step is idempotent; `Dynamic` builds the steps of a task from its input and must give the same answer each time; `Interruptible` lets a cancel end a running step; `PauseError`/`Pause()` pauses, `Skip()` skips; at most one unfinished task per `(subject type, subject id)` (`ErrSubjectBusy`); `Engine.ActiveFor(kind, type, id)` asks whether one is active; `Committed`/`Cancellable`/`OnFail`/`CanceledNote` exist; the sysdb has exclusion triggers `KX001`-`KX009` between some kinds (migrations 0009, 0011, 0013, 0014, 0016, 0041, 0045, 0046). A task survives a change of the leader: the next leader claims it by lease and runs the step again. **How tasks run on the leader:** one sequential poll loop (`runEngineOnLeader`, `cmd/kingresd/internal.go:272-290`) calls `Engine.RunOnce`, which claims one task and runs it to its end before it claims the next (`task.go:654-665`). A task started by a REST handler runs in parallel only because the handler calls `RunNow` in a goroutine of its own (`ops/databases.go:172`, `failover/service.go:382`, `rebalance/service.go:444`); a paused task is resumed the same way (`Resume`, then `RunNowID` in a goroutine, `ops/dbimport_service.go:1909-1922`). A task that the next leader takes over after a change of the leader is claimed by the poll loop and runs **inside** it: a long step then holds every other task of the cluster. `Interruptible` takes effect only when the kind has a `Cancellable` (`watchCancel`, `task.go:966`); otherwise a cancel acts at the next step boundary. The context of a step is derived from the context given to `RunNow` (`run`: `runCtx := context.WithCancel(ctx)`), so a value that the caller put into it reaches the step; `Env.Task.Epoch` grows with every claim. **The poll loop claims any `pending` task** (`pgstore.go:106-112`, every 2 s): between the commit of `Submit` (or of `Resume`, which makes a paused task `pending`) and the `ClaimID` of a goroutine's `RunNow`, the loop can take the task, and `RunNow` then returns nil ("somebody else runs it", `task.go:646-648`); `RunNow` also leaves the task to the loop while the engine's gate is closed (`task.go:639-641`). `SubmitHeld` creates a task and claims it under the engine's `claimMu`, so no poller can take it in between (`task.go:1378-1400`); there is no such method for a resume. A task whose guard is held (`GuardKey`, a shared advisory lock) is claimed by nobody, neither by the loop nor by `ClaimID` (`pgstore.go:104-121`). | `internal/task/task.go`, `internal/task/pgstore.go`, `cmd/kingresd/internal.go` |
| K10 | The scheduler runs on the manager leader only. `Job{Name, Every, Jitter, Run}`; `Add` "must be called before `Run`" (a job is registered at the start of `kingresd`) and fixes `Every` (`scheduler.go:141-150`); `lead1` copies the job list when a term starts and starts one loop per job. A pass that returns an error is logged and tried again at the next time. The per-table precedent `partsched` registers its jobs at start, keeps its policy in the user database (`kingres_timepart`), and starts a task per due run. | `internal/scheduler/scheduler.go:57, 141-160, 197-255`; `cmd/kingresd/partition_sched.go` |
| K11 | A service session to a local instance is `Service.ServiceConnAt(ctx, id, port, db)`: the unix socket of that instance (peer authentication for a copy, the service password for the server's own), `application_name = kingresd`, `search_path = pg_catalog` forced in the startup parameters (`safeServiceSession`). A standby instance is reached the same way. The leader reaches other servers with `peerclient.Do(ctx, server, method, path, in, out)`. | `internal/cluster/instances.go`; `cluster.go:447` |
| K12 | A distributed table is, on every node, a table partitioned by hash with one partition `<table>_bNNNN` per bucket the node's group owns; a user-partitioned one has below each of these a leaf `<partition>_bNNNN` per user partition; a reference table is whole on every node; a distributed schema holds rows on one group and empty shells elsewhere; a move builds the target as an unattached copy and the source becomes `kingres.orphan_*`; an online table operation builds `kingres_shadow_<oid>` and swaps by rename. All of these are ordinary PostgreSQL tables and partitions on the node, so the node's own `pg_inherits` says what is attached **now**. | `contrib/kingres_shard/README.md` ("Tables of the schema", "User-partitioned tables", "Moving a bucket", online operations) |
| K13 | `kingres_columnar` stores a table in the main fork only ("One main fork, no other fork") and reads and writes it through the buffer manager (`ReadBuffer` in `kc_storage.c`). **[Needs verification]** by test T-C1 that a columnar scan after `pg_prewarm` shows `Buffers: shared hit` for the stripes (the scan code was not read to the end). Ledger tables and their history tables are ordinary heap tables. | `contrib/kingres_columnar/src/kc_storage.c`, `README.md` |
| K14 | `rebalance.maxStandbyLagBytes` (default 67108864) is a setting of the cluster; `RebalanceWindow {from, to, timeZone}` is the existing type of a daily window (`from` later than `to` wraps over midnight). | `openapi.yaml` `RebalanceSettings`, `RebalanceWindow` |
| K15 | The WAL directory is refused today: `req.DataPaths.WalDirectory != nil` gives 422 `unsupported` in `cluster/init.go` (~82) and `join.go` (~74); `initdb` is called without `--waldir` (`instance/manager.go` ~257) and `pg_basebackup` without `--waldir` (`standby.go` ~159); the contract has `DataPaths.walDirectory` and `LocalSettings.dataPaths.walDirectory`; the setup page has the field. The check that exists for the log directory is `validateDirectoryPath` (absolute, clean, at most 1024 bytes) plus `checkDirectory` (exists, is a directory, a file can be created and removed); it does **not** test that the directory is empty. | `internal/cluster/init.go`, `join.go`, `internal/instance/manager.go`, `standby.go`, `internal/localsettings/localsettings.go:403-440`, `web/src/pages/SetupPage.vue:54,135,445` |
| K16 | `serverinfo.Resources(disks map[purpose]path, quota)` reports the disks by purpose with `statfs`; `PhysicalMemoryMB` is known to the local settings; the alert `memoryPressure` and `diskSpaceLow` exist. | `internal/serverinfo/res_linux.go:49-102` |
| K17 | Contract conventions: problem details with a code, 202 with `Location` and a `Task` for every operation that starts one, `x-required-role` of `kingres_readonly`, `kingres_ops`, `kingres_admin`, the closed enums `AuditAction` (operation ids plus a closed list of non-operation events), `TaskKind` and `AlertKind`, a mechanical check (`scripts/check-contract.mjs`). The contract is 0.35.0. `exceeds_memory` is not a problem code: it is the code of a field error inside a 422 (`localsettings.go:319`). `TaskKind` has no drain kind (`/servers/{id}/drain` exists as an operation). | `kingres/api/openapi.yaml`, `kingres/api/README.md` |
| K18 | **Sessions in a database whose owner is not trusted.** The service role is a superuser and opens sessions in user databases. `safeServiceSession` forces `search_path = pg_catalog` in the startup parameters (`cluster.go:443-452`), so an unqualified name of an extension's object is not found. `extguard.Verify(ctx, conn, ext)` decides in one query that an extension can be trusted before the service role reads or calls anything in its schema: the extension's owner and its schema's owner are superusers, no role that is not a superuser (nor PUBLIC) has CREATE on the schema, and every object of the schema is a member of an extension owned by a superuser; the answer is Installed, Absent or Untrusted; a `Guard` caches it for one transaction or one pass. It is applied today to the five KingresDB extensions (`extguard.All`), not to contrib entries; the entries `pg_prewarm` and `pg_buffercache` have no `schema:` in the registry. An extension in `public` fails the check whenever `public` holds anything of the users or is owned by the database owner. | `internal/extguard/extguard.go`, `internal/cluster/cluster.go`, `internal/ops/extensions.go:225-236`, `kingres/extensions/extensions.yaml` |
| K19 | **Alert subjects.** The stored subject is segments separated by `\|`; `parseSubject` knows `server:`, `behind:`, `group:`, `tableschema:`, `tablename:`, `database:` and `task:`; any other segment is the `aspect`; names are escaped with `api.SubjectEscape`. | `internal/monitor/alerts.go:339-380`, `internal/api/analytics.go:199-206` |
| K20 | **Internal calls.** A new call needs an entry in `Calls` and in `handled` (`internalapi.go:75, 218`). The request body limit is 1 MiB, 16 MiB only for `ToLeader` calls and a few named ones (`internalapi.go:598-605`). `peerclient` has a client timeout (default 30 s) and does not retry a timeout. | `internal/internalapi/internalapi.go`, `internal/peerclient/peerclient.go:83-100, 244` |
| K21 | **Exclusion of the kinds that stop an instance.** `instance.stop` and `instance.restart` (subject `instance`) and `config.restart` are refused while their group is being failed over (KX004), and a failover or a restore of the preferred primaries is refused, **anywhere in the cluster**, while one of them is `pending` or `running` (KX005; migration 0016 is the current text: `state IN ('pending', 'running')`, so a paused one does not refuse a failover). The automatic failover passes the same trigger (it submits `server.failover` with `eng.Submit`, `failover/service.go:836`), with the subject `server/<serverId>` (`failover/service.go:26`); the unique index "one unfinished task per subject" counts `pending`, `running` **and `paused`** (`0001_init.sql:23-25`), so any task with the subject `server/<id>`, paused or not, refuses every failover of that server. `config.restart` and `config.apply` also exclude the preload tasks both ways (KX008/KX009, 0046), and the preload task treats `instance.stop` and `instance.restart` as hazards in Go (`preloadHazardKinds`). Nothing in the triggers excludes `instance.stop` and a rebalance. | `internal/sysdb/migrations/0016_failover_excludes_database_changes.sql`, `0046_preload_task_exclusion.sql`, `internal/ops/ext_preload.go:199-220` |
| K22 | **Replication slots and old primaries.** `kingresd` drops a physical slot that retains more than `SlotLimitBytes` (default 4 GiB) after an alert at `SlotWarnBytes` (1 GiB); a standby whose slot was dropped cannot stream again and is rebuilt. `StandbyReplaceAfter` (30 min) applies to the record of an old primary whose server does not answer, not to a stopped standby of a server that answers. `instance.Manager` serialises the start and stop of one instance with a lifecycle lock (`lifecycle`); its stop is `pg_ctl stop -m fast -w` with a timeout of 60 s (`stopTO`). **Two paths start a stopped instance by themselves:** the standby agent starts every standby instance that is not up (`standby/agent_ops.go:295-303`), and the lease manager starts a primary that `kingresd` found stopped at its start (`lease/manager.go:503-516`). The primary of a synchronous group stops waiting for a standby that is gone after `StandbySyncGrace` (30 s, `standby/syncnames.go:112-124`); until then every `sync` and `syncApply` commit of the group waits. An automatic failover acts on a dead server, not on a stopped instance. The service's shutdown stops every instance (`Manager.StopForShutdown`, `manager.go:807`, run by `ExecStop` with `-stop-instances`), the lease manager fences a primary that lost its lease (`Manager.StopImmediate`, `manager.go:734`), and "nothing but" the lease manager's path starts a primary (`lease/manager.go:519`). A rebuild of a standby removes its data directory and runs `pg_basebackup -D` into it (`RebaseStandby`, `instance/standby.go:360-368`). `wal_level = logical` is fixed (`render.go:265`) and `max_slot_wal_keep_size` is refused on the Configuration page (`pgconfig/policy.go:129`). | `internal/config/ha.go:39-48, 89-90`; `internal/instance/manager.go:136-139, 349-380`; as cited |
| K24 | **Where the packaged service may write, today.** The unit runs as the user `kingres` with `ProtectSystem=strict`, `ReadWritePaths=/var/lib/kingres` ("the only other place the service may write"), `NoNewPrivileges=yes`, an empty `CapabilityBoundingSet=` and an empty `AmbientCapabilities=`; `kingresd` and everything it starts (`initdb`, `pg_basebackup`, the instances) see every other path read-only, and `kingresd` is not root. M14 keeps all of this: the WAL root `/var/lib/kingres/wal` is below the path the service may already write; the unit only gains a constant `ExecStartPre=+` of `systemd-tmpfiles` for that directory and `RequiresMountsFor` (section 17). `ExecStop` runs `kingresd -stop-instances`; `KillMode=process`; a manager-only restart (`systemctl kill --kill-whom=main`) keeps the instances running, a `systemctl restart` stops and starts them (`kingres/packaging/README.md`, the table of restarts). On the RPM targets no SELinux policy module or file context is shipped: the service and PostgreSQL run in `unconfined_service_t` and `/var/lib(/.*)?` is `var_lib_t` (`kingres/packaging/rpm/README.md`, "SELinux"). | `kingres/packaging/deb/kingres.service:13-48, 68-89`; as cited |
| K26 | **What PostgreSQL's tools do with a file inside `pg_wal`.** `pg_rewind` treats `pg_wal` as a directory also through a link (`filemap.c:286-330`), lists the source with `pg_ls_dir(..., true, false)`, which returns dot files (`libpq_source.c:252-259`), copies a regular non-relation file "in toto" (`filemap.c:801-808`) and removes a file that only the target has (`filemap.c:749-759`); `kingresd` rewinds an old primary after a failover (`instance/standby.go:274`). `initdb --waldir` and `pg_basebackup --waldir` refuse a directory that is not empty, a dot file included (`initdb.c:2990-3000`, the results 2 to 4 of `pg_check_dir`). So a marker file must never be inside the directory that `pg_wal` points at. `default_transaction_read_only` is `PGC_USERSET` (`guc_tables.c:1666`): any session can switch it off, so it is no guard against the session itself. `WriteIdent` replaces `pg_ident.conf` and "the caller reloads the instance" (`instance/manager.go:705-722`): a new peer-map entry needs a reload of every instance. | as cited |
| K25 | **What PostgreSQL grants on the two extensions.** `pg_prewarm()` is executable by PUBLIC and checks only `SELECT` on the relation (`pg_prewarm.c:149`); `autoprewarm_start_worker()` and `autoprewarm_dump_now()` are created with no `REVOKE` (`pg_prewarm--1.1--1.2.sql`) and test no privilege (`autoprewarm.c:825`); `pg_buffercache` is granted to `pg_monitor`. The online operations of `kingres_shard` ask for their locks with 200 ms and retry (`kingres_shard.rebuild_lock_timeout`, `kingres_shard.c:107, 444`), and the extension records them in `kingres.table_operation`. | as cited |
| K23 | **How the other cluster settings are read.** The jobs and tasks that depend on a cluster setting read `kingres_cp.cluster_setting` when they need it, on the leader (`rebalance/automatic.go:119` at every round, `ops/ext_preload.go:88`, `cmd/kingresd/autofailover.go:45`); none keeps a process-wide copy that a follower would hold stale. | as cited |

## 3. The ten rules: mechanism and test

Each rule has the code that enforces it and the test that shows it (section 23 lists the tests by number). The two that need the most care, 1 and 5,
come first in detail.

### Rule 1: off means nothing

**What "off" is.** The master switch is `enabled` in the cluster setting `warmup` (section 6). It is false in a new cluster and absent in a cluster
upgraded from 0.2.0, which reads as false. Every part has its own switch (`manual`, `autoPrewarm`, `keeper`, `advice`, `profiles`, `walMove`), each false.
`walMove` is separate from the others in one more way: switching the master on never switches it on, and the move needs both (section 17).

**How the switch is read, so that it cannot be stale.** There is **no process-wide copy** of the switches. Every decision reads the document `warmup` of
`kingres_cp.cluster_setting` from the system database at the moment it decides, on the manager leader, as the other cluster settings are read (K23):
`warmup.Settings.Read(ctx)` returns the switches with the `generation` that every write of the document increments. A follower never decides anything
for the phase (it has no job, no task and no internal call of its own; a REST request of the phase is answered by the leader), so a value it could hold
stale does not exist. The only reuse of a value is inside one running slice loop, for at most two seconds (so the loop does not read the system database
before every chunk); the switch that a REST handler, a task preparation, a step start, a keeper tick and a scheduler gate see is always read fresh. The
read is one primary-key read of the system database and nothing on any instance of the users.

**A read has three answers, not two.** **On**: the work goes on. **Off** (a read that succeeded and says off): the work stops, the scheduler is reconciled,
and the open alerts of that part are closed with the reason "switched off". **Unreadable** (the system database cannot be reached, a timeout, a full
pool): nothing new is started in this tick, request or slice, but nothing is stopped or closed either: a running run or pass gives way and waits, as for
any state that cannot be read (rule 6), up to `maxWaitMinutes`; a keeper tick does nothing and the loop stays; the alerts stay; a REST request answers 503
with the reason. A gate that cannot be read at a term start starts the keeper's loop, whose ticks then do nothing until a read says on; so one failed read
never makes the keeper dormant for a term while the setting says on (test 3.22 checks the comeback).

1. **REST.** Every handler of the new operations calls `requirePart(ctx, part)` as its first line (a fresh read) and answers 409 `warmup_disabled` (problem
   code, section 7) before it reads a table, resolves a name or opens a session, **except**: `getWarmup`, `getWarmupSettings` and `updateWarmupSettings`
   (they read the settings only; `updateWarmupSettings` is the only way to switch something on); the ways out of what was started before, which stay
   reachable while off (point 9): `getWalDirectory`, `revertStagedMemory` (the revert mode of `memory.apply` does not read the switch, so a staged change can
   always be taken back), the resume and cancel of an unfinished `wal.move` or `memory.apply`, and `setWarmupDatabase` with `enabled: false`; and
   `checkSetupMemory`, and `calculateMemory` without `fresh`, which read stored figures, open no session and start nothing.
2. **The scheduler.** The job `warmup.keeper` is **dormant** while `enabled && keeper.enabled` reads off: the scheduler gets one small addition, a job with
   `Gate func(ctx) (bool, error)` that is not started by `lead1` when the gate reads off and is started or stopped by `Scheduler.Reconcile()`. The gate
   reads the setting fresh. `lead1` evaluates every gate **when a term starts, before it starts any job loop**, so a server that becomes the leader later
   starts the keeper only if the setting says on (or cannot be read) at that moment, whatever it saw before. `Reconcile` is called by the handler of
   `updateWarmupSettings` on the leader and by the keeper's own tick (below). A dormant job has no goroutine, no timer and no pass. The test reads the list
   of running loops (a method `Scheduler.Running() []string`, also used by the test of rule 8).
3. **The keeper's tick re-reads.** Each tick of a running keeper reads the setting first; when it reads off, the tick returns at once and calls
   `Reconcile`, which stops the loop; when it cannot read, the tick does nothing and the loop stays. So a keeper that was started under a value that was
   later changed through a path that did not reach this leader's `Reconcile` (a write and a leader change at the same moment) runs at most one empty tick.
4. **Task preparation and steps.** `PrepareWarmupRun`, `PrepareMemoryApply` (in its stage mode), `PrepareWarmupInstall` and `PrepareWalMove` read the
   setting and refuse a switch that is off with the same code, so a task of the kinds `memory.run`, `memory.apply` (stage), `warmup.install`, `wal.move` is
   never created while off. A run (`memory.run`) and a keeper pass read the setting again at the start of every step and in the slice loop at least every
   two seconds (rule 2), so a run that a new leader takes over meets the value of the moment. **`memory.apply`, `warmup.install` and `wal.move` do not read
   it after their `Prepare*`**: a switch stops starting, never finishing (section 9, point 5), because a move that stopped an instance, an install that
   created objects on half of the nodes or an apply that staged half of the servers must be brought to an end, and an off switch must not lengthen an
   outage or hide the way out.
5. **The internal API.** The new calls (section 8) are answered by a server only for the leader's term (policy `LeaderOnly`); a server never starts warming
   by itself. With the feature off the leader makes none of these calls except those of an operation that is finishing (point 4) and of a way out (point
   1): there is no code path from a timer or an event to them that does not pass 1 to 4. (The local recovery of a WAL move at the start of `kingresd`,
   section 17, is not work of the feature but the end of an operation that an administrator started; it needs no switch and no system database.)
6. **Sessions.** A session of the phase is opened only inside the handler of a `LeaderOnly` call on the server that holds the instance (`warmup/local`),
   and the leader read the switch before it made the call; the server does not read the switch itself (a follower holds no copy of it). There is no other
   `ServiceConnAt` call in the package. The test replaces the session opener of `warmup/local` with a counting one and the leader's caller with a recording
   one.
7. **Settings and preload.** Nothing in the phase writes `kingres-managed.conf`, the override file or the preload list. The task `memory.apply` writes only
   a **staged** record in the local settings of each instance, which no running instance reads (section 13); `preload.update` is the existing task that an
   administrator starts. The profile function (`instance.MemoryPlan`, section 15) is pure and runs at instance creation and rendering only, as
   `MemorySettings` does today; for a server whose stored profile is `balanced` (every server of an upgraded cluster) it returns today's bytes (test 15.1).
8. **Metrics and alerts.** The warm-up counters and the alert checks are registered by `warmup.Service.Start()`, which the keeper's reconcile calls when
   the setting says enabled, and `Stop()` when it reads off. The existing sampler of the monitor is not changed and never reads `pg_buffercache`.
9. **What stays reachable while off, and why.** `GET /warmup` (one object: `enabled: false`, the switches, and the unfinished operations of the phase:
   moves, installs, applies, staged memory), `GET /warmup/settings`, the setup field `dataPaths.walDirectory` (there is no cluster yet; it is an
   installation option and does nothing unless the administrator fills it), the read-only fields that already exist, the memory calculator (it computes
   from stored figures), and **every way out of something already started** (point 1). Everything else, including the host report, the start of a
   WAL move and the stop of a running automatic prewarm (M25, which also needs the part `autoPrewarm`), answers 409 `warmup_disabled` (design decision
   O2, section 26). The stop of M25 is behind the switch by the owner's decision M31, with no exception, and test 3.1 covers it like every other
   action.

**Not behind the switch** (the honest list of what changes for a cluster that never switches the feature on, each with a test that shows it unchanged in
effect or documents the difference; test 3.21):

- the migration's empty tables and its own exclusion function and trigger (section 5), which name kinds that do not run while off;
- the installation options of a server, which an administrator fills or not: the WAL directory at the setup and the join, and the profile (section 15);
- the start guard of `Manager.Start` (the WAL marker, section 17; the state file of a move), which acts only for an instance that has a `WalRoot` or a
  state file;
- the worker-slot rule of a preload change, which refuses only the addition of `pg_prewarm` and is a warning for every other library (section 14), so the
  preload check answers as in 0.2.0;
- the best-effort `warmup.Rebind` at the end of the table operations of the console and the removal of policies in `database.drop` (section 5): with the
  feature off, one read of the setting and nothing else; an error never fails the operation;
- `MemoryPlan` in place of the three literal lines of the setup, byte for byte the same for `balanced` (test 15.1);
- `work_mem` added to `DerivedDefaults`, which changes nothing while no profile derives a `work_mem`;
- the second source of pending settings in the configuration state (staged memory), empty while nothing is staged;
- the memory calculator (M15, section 13): it guards only a server that the phase has touched (one with shares, a staged change, or a profile in force
  or staged other than `balanced`). A change of the quota alone through `PATCH /this-server/settings` on a server without shares, without a staged change
  and with `balanced`, and the quota at the setup and the join, are answered as in 0.2.0 (the calculator shows the result as a figure and a warning, it
  does not refuse), so no existing operation starts to refuse what 0.2.0 accepts;
- **the packaged unit (M14, section 17)**: every server of 0.3.0 has the `tmpfiles.d` rule that creates `/var/lib/kingres/wal` and puts its owner
  right, a constant `ExecStartPre=+` that applies it at each start of the service, and `RequiresMountsFor=/var/lib/kingres/wal` (harmless when no device
  is mounted there); the capability sets and the writable paths are unchanged;
- the guard of the instances under a WAL move (section 17): the operations of the manager and of the standby agent on an instance that has a move's state
  file are limited (the shutdown stop and the fence of the lease are never refused); it acts only where a move exists;
- and what an administrator started before switching off: a library already in the preload list (the automatic prewarm runs, section 14), a staged
  memory change (it stays staged until a restart or a revert), extensions that were created, and a submitted `memory.apply` or `wal.move` (they finish).

**What switching on does at once:** nothing but storing the switch and reconciling the scheduler. The first session, the first task and the first change of a
setting happen when an administrator uses a part (an action) or when a keeper pass is due.

**Tests.** 3.1 (unit): a recording dialer, engine and scheduler are given to every entry point of the package with the setting off; nothing is dialled,
submitted or started, each REST handler answers 409. 3.2 (cluster, both majors, a fresh cluster and a snapshot of 0.2.0 upgraded to the new build): run ten
minutes with `log_statement = 'all'` and `log_connections` on every instance; no session with `application_name = 'kingres-warmup'`, no row of kind
`memory.*` or `wal.move` in `kingres_cp.task`, no row in the `warm_*` tables, `kingres_cp.cluster_setting` has no key `warmup` or one with `enabled: false`, the
files `kingres-managed.conf`, the override file and the preload list are byte-identical before and after, `Scheduler.Running()` has no `warmup.*`. 3.3: the
same after switching on and off again: what the administrator did stays (rule 2), nothing runs. **3.20 (cluster, both majors): the switch and a change of
the leader.** (a) The feature and the keeper are on and a policy exists; the administrator switches the master off through the leader A; A is stopped at
once (before its next tick), B becomes the leader: no keeper loop starts on B (`Scheduler.Running()`), no task is submitted, no `kingres-warmup` session
appears on any instance for ten minutes. (b) The same with a fault point that kills A between the write of the setting and its `Reconcile`. (c) The
reverse: switched on through A, A killed before `Reconcile`: B starts the keeper at its term start. (d) A run is going when the master is switched off and
the leader changes: the new leader's poll loop claims the task, which pauses itself (section 9); its resume reads off and ends it canceled; no slice is
sent. (e) **Off during a committed move, an install and an apply:** at every committed phase of `wal.move` (fault points), between two nodes of
`warmup.install` and between two stage steps of `memory.apply`, the master and `walMove` are switched off: the move goes on to `done` or to its rollback
and the instance is running at the end; the install finishes or is undone (never half on); the apply finishes; the WAL card, the tasks' resume and cancel
and `revertStagedMemory` answer while off; `walMoveIncomplete` is raised while the instance is down. (f) **A failed read is not off:** the system
database is made unreachable for one tick and for one term start: the keeper's loop stays (or is started), its alerts stay, a run gives way and goes on
when the read succeeds again; only a read that says off stops anything. **3.21
(cluster, both majors): what is not behind the switch.** The whole statement and connection log (`log_statement = 'all'`, `log_connections`) of ten
minutes on every server, across a leader change, compared with the same run of the 0.2.0 build: the same statements except the reads of the `warmup`
setting in the system database; no new process, no new file under the data root, no alert row; `checkPreloadLibraries` answers as in 0.2.0 for `pg_cron`
on the default of 8 workers; a `table.alter` with `warmup.Rebind` made to fail succeeds.

### Rule 5: a bounded wait in front of another statement

The architecture's first wording ("it never waits in front of another statement") cannot hold literally: PostgreSQL has no way to read a relation into
the shared buffers without a relation lock (P1). What the design delivers, and what the rule now says (architecture section, ADR 0047 note of
2026-11-29): **a statement that needs a lock that conflicts with `ACCESS SHARE` on a table that is being warmed waits, on each node, for at most one
chunk** (at most `limits.chunkStatementTimeoutMs`, default 1 s, normally about `limits.chunkTargetMillis`, default 100 ms, **plus a write to storage that is
in flight** when the ceiling is reached), and the statements queued behind it wait with it for that time; the warm-up's own lock request **never queues
longer than `limits.lockTimeoutMs`** (default 100 ms) and blocks nobody while it waits. The bound holds under these conditions: the statements of the
warm-up are only the ones of the allowed list (rule 4), every one of them runs under the `lock_timeout` and a `statement_timeout` of its session (the chunk
session or the reading session, section 10); the bound is per statement and node: a statement that arrives while a chunk runs meets that one chunk, and
because a refused lock parks the **whole table** on that instance and every relation is preceded by a lock probe of the root of its table (point 4), a
DDL statement that walks the leaves of a partitioned table meets one chunk and not one per leaf; a DDL statement through the router meets at most one chunk on each node, in parallel. A chunk that reads into a full pool can have
to write a dirty victim page itself, and that write is not interrupted (section 10, "What the ceiling of a chunk is"): on a stalling device the bound is
the device's time. On a standby, the replay of a conflicting lock waits the same bound (P4), and with it the commits of a database with durability
`syncApply` of that group; that is why the standbys of such a group are not warmed unless a setting says so (section 12). It does **not** cover the
automatic prewarm of part 2, which is PostgreSQL's own worker and holds its lock for a whole relation (P6, section 14).

**What a chunk is.** One statement in one short transaction on a session that the phase owns:

```sql
SELECT <schema>.pg_prewarm($1::pg_catalog.oid::pg_catalog.regclass, 'buffer'::pg_catalog.text, 'main'::pg_catalog.text,
                           $2::pg_catalog.int8, $3::pg_catalog.int8)
```

`<schema>` is the schema of the extension as `extguard.Verify` returned it for this session (section 10: the extension and its schema are checked before
the first call, K18), quoted as an identifier; every argument is typed, so no overload that another role could make in that schema can be chosen instead
of the extension's function; `$1` is the identifier (OID) of a relation that the keeper resolved moments earlier, never a name typed by a user; `$2` and
`$3` are the first and last block. The session is opened as the service role (decision M26) with these start-up parameters: `application_name = kingres-warmup`, `lock_timeout = <lockTimeoutMs>` (default 100 ms),
`statement_timeout = <chunkStatementTimeoutMs>` (default 1000 ms), `default_transaction_read_only = on` (a default, not a guard: it is `PGC_USERSET`, K26,
so the guard that nothing writes is that only the statements of the allowed list are ever sent, `sqlcheck`, rule 4),
`idle_in_transaction_session_timeout = 5s`, `search_path = pg_catalog`. The statement is sent alone (extended protocol), so it is its own transaction: no
snapshot and no lock is held between two chunks, and nothing keeps `xmin` back for the vacuum.

**What a chunk delays, exactly.** The lock of P1 is held for the whole chunk, so a statement that needs a conflicting lock on that relation, in practice
`ACCESS EXCLUSIVE` (DDL, `TRUNCATE`, `VACUUM FULL`, a plain `DROP`), waits for **at most the time of one chunk**, and every statement that queues behind that
one waits with it. The design therefore bounds the chunk and states the wait instead of claiming that it is zero:

1. **The chunk is short.** `chunkBlocks` is an upper bound (default 1024 blocks, 8 MB); the slice controller keeps each chunk near `chunkTargetMillis` (default 100 ms) by
   halving the block count when a chunk took longer than twice the target and doubling it (up to the bound) when it took less than a quarter; the smallest chunk is
   32 blocks.
2. **The chunk has a ceiling.** `statement_timeout` ends it at the next check for interrupts (P2: the loop checks at every block, and a wait for a read is
   such a check), which releases the lock. The delay of another statement is therefore at most `chunkStatementTimeoutMs` (default 1 s) plus a write in
   flight (section 10), and normally about `chunkTargetMillis`. A chunk that ends by the ceiling means the storage is slow: the pass of the instance stops
   (`waiting: storage slow`) and the next one starts with the chunk halved.
3. **We never queue.** Our own wait for the lock is `lock_timeout` (P11, default 100 ms): when an `ACCESS EXCLUSIVE` request is already waiting or granted, our
   `ACCESS SHARE` request waits at most that long and then fails with 55P03. A request of ours that waits behind another does not block anyone (a waiting
   share request blocks nothing).
4. **A lock that is not granted** ends the chunk with outcome `locked`: **the whole table** (every relation of the policy) is parked on that instance for
   `min(1 s x 2^n, 60 s)` after its n-th consecutive refusal, and the loop goes on with another policy only. **Before each relation** the server also probes
   the root of its table: `pg_catalog.pg_relation_size(<root>::pg_catalog.regclass)` takes `ACCESS SHARE` on the root for a moment under the same
   `lock_timeout` (a partitioned root has no storage and answers 0); when a DDL statement holds or waits for `ACCESS EXCLUSIVE` on the root, the probe is
   refused and the table is parked before any chunk. So a DDL statement that takes `ACCESS EXCLUSIVE` on the root and then on each leaf (in the order of
   `find_all_inheritors`) meets at most the one chunk that was running when it began, also when the relation it waited for ended with that chunk or when
   a user's session holds it up on another leaf; one busy table does not stop the instance; after five consecutive refusals in one pass the table is `skipped_locked` for the rest of the
   pass and counted.
5. **No pre-check of `pg_locks`.** Reading `pg_locks` takes every lock-manager partition lock for the time of the scan; on a busy node this would be a cost
   to everybody, so the design relies on `lock_timeout` and does not look.
5a. **The catalog reads lock nothing that a user waits for.** The queries of section 11 read catalogs only; R2 deparses a partition bound with
   `pg_get_expr(..., 0)` and only when "newest N" needs it, so it opens no partition (P15); the size `pg_relation_size` takes `ACCESS SHARE` for a moment
   under the same `lock_timeout`. The exact reading of the buffers (R5) takes no relation lock and runs in the reading session with its own longer
   `statement_timeout` (section 10), so it can neither be cut by the one-second ceiling of a chunk nor hold a relation lock for its length.
6. **A standby** (P4): the chunk on a standby holds an `ACCESS SHARE` lock that the replay of an `ACCESS EXCLUSIVE` record waits for. The same ceiling applies
   (replay is delayed by at most one chunk, far below `max_standby_streaming_delay`); a chunk that is cancelled by a recovery conflict (SQLSTATE 40001, 40P01
   or 57014) is `conflict`, not a failure. Replay is one process, so a delay of it delays every commit of the group that waits for replay (durability
   `syncApply`, `remote_apply`), not only those of the table, and the byte lag of rule 6 is too coarse to see a delay of a second: so the standbys of a
   group that holds a `syncApply` database are not warmed unless `keeper.warmSyncApplyStandbys` is on, and a replay delay above
   `limits.maxReplayDelayMillis` (default 200 ms) is a reason to give way (section 12).

**Surviving a change of the table while a relation is being warmed.** The loop never holds a name: it holds a relation identifier, and it re-resolves
before each relation and at least every 10 seconds inside a relation (query R3 of section 11: is this OID still attached under the root, and is the root still the
table of the policy).

| Event during a pass | What happens |
|---|---|
| `ALTER TABLE` (including a rewrite) of the table or a leaf | The `ALTER` waits for at most the running chunk; our next chunk meets its lock request and fails after `lock_timeout` (`locked`); after the `ALTER` finished, a rewrite has given the relation a new file but the same OID, and warming goes on with the file that exists (the old blocks are gone from the pool by themselves). A rewritten index has a new OID: the next resolution finds it. |
| `DROP TABLE` or `DROP INDEX` | The drop waits for at most one chunk. Our next call on the OID fails: `relation_open` raises `could not open relation with OID n` (internal error 'XX000') or the call fails with 42P01/22023. The loop does not read the message: on any error that is not `locked`, `timeout`, `conflict` or a lost connection it asks R3 for that OID; when the relation is gone or no longer attached, the relation is dropped from the plan (`changed`, not a failure) and the pass is re-planned from R1. A reused OID is harmless: the call is read-only and warms the wrong relation once. |
| Detach of a partition; attach | The detached relation fails R3 and is dropped from the plan; an attached one is found by the next R1 (the next pass, or a re-plan, whichever is first). |
| Bucket move | Until the cut-over the target copy is not attached (K12) and is not seen; at the cut-over the target partition is attached and the source becomes `kingres.orphan_*`: not under the root, so R3 drops it. Warming also gives way while the move runs (rule 6), so in practice the plan is made again after it. |
| Shadow swap of an online table operation | Shadow relations hang under `kingres_shadow_<oid>`, not under the root, and are never planned. At the swap the root's OID changes; R3 finds that the root is no longer the table the policy is bound to and re-plans; the binding of the policy follows because the task that made the swap re-binds it (section 5), and when it was done by SQL the policy becomes `tableChanged` and nothing is warmed (section 5). |
| `TRUNCATE`, `VACUUM FULL`, `CLUSTER` | New file, same OID: the next chunk reads the new file; a first/last block beyond the new size gives 22023, which re-reads the size (R4) and continues or ends the relation. |
| Rename of the table by SQL | The name no longer resolves (R1 finds nothing): `tableMissing`, no work; the policy is not moved to the new name. |

**Tests.** 3.4 (cluster, both majors): a warm-up of a table of several GB runs while a session repeatedly does `ALTER TABLE t ADD COLUMN ... DEFAULT ...`
(no rewrite), `ALTER TABLE ... SET (fillfactor)`, `LOCK TABLE ... IN ACCESS EXCLUSIVE MODE` and a select behind it: the longest wait of the `ALTER`
(measured from the client) is at most `chunkStatementTimeoutMs` plus a margin, the select behind it waits no longer than the `ALTER` plus its own time; the
`pg_stat_activity` view never shows a `kingres-warmup` backend with `state_change` older than the ceiling. 3.5: `DROP TABLE`, a detach, a bucket move, a shadow swap and a
rename while a run is going: the run does not fail, the plan is made again, no error reaches a user session, `pg_locks` never shows a lock of ours on a relation
that was dropped. 3.6: the same on a standby (a `DROP` on the primary during a chunk on the standby: `pg_stat_replication.replay_lag` rises by at most the ceiling),
and the commit latency of a `syncApply` database of the group while its standby is warmed with `keeper.warmSyncApplyStandbys` on (p99 rises by at most the
ceiling) and with it off (no rise). 3.4b: a distributed table with user partitions (128 buckets x 30 partitions on a node) is warmed while `ALTER TABLE`
runs through the router: the whole `ALTER`, timed from the client, waits for at most one chunk per node plus a margin. 3.4c: the same on a throttled data
device (`dm-delay`) with a dirty, full pool: the wait is measured and the pass stops after the first chunk that ends by the ceiling. 3.4d: the online
operations of `kingres_shard` started by SQL (their 200 ms lock tries) while a run goes: refusals counted with and without the run.

### Rules 2, 3, 4, 6 to 10

| Rule | Mechanism | Test |
|---|---|---|
| **2. Every part has its own switch.** | Six switches in the setting `warmup` (section 6). `updateWarmupSettings` with a part switched off, or the master switched off: (a) increments the `generation` of the document, which every slice loop reads at least every two seconds, and on the leader tells the running slices of that part to stop (`POST /warmup/stop`, read by the server before every chunk), so the runs end `canceled` with the detail "switched off" and the keeper's passes end at the next chunk, and at the latest within one slice (`limits.sliceMillis`, default 1 s; the two seconds for which a slice loop may reuse a read are inside it, because the leader's stop call reaches the server before its next chunk); (b) reconciles the scheduler (the keeper loop stops) and closes the open alerts of that part with the reason "switched off"; (c) does not touch a submitted `memory.apply`, `warmup.install` or `wal.move`, which finish (section 9, point 5), and does not remove the extensions installed for a database (M12); (d) writes nothing else: no setting of PostgreSQL, no preload change, no policy, no row is removed. Taking the library off the preload list, reverting a staged memory change and changing a quota back are separate actions of the administrator (REST `setPreloadLibraries`, `revertStagedMemory`, `applyMemoryAdvice`). **What a switch cannot stop:** the automatic prewarm, once its library is in the preload list, is PostgreSQL's own worker and runs whatever the switches say (section 14); a WAL move that has passed its point of no return is finished, not abandoned (section 17). | 3.7: switch off during a run: the run ends within one slice (measured; normally at the next chunk), the policies and the settings are unchanged, `preload` and the managed files are byte-identical. 3.8: each switch alone: a part that is off refuses its actions and leaves the others working. 3.20 (rule 1). |
| **3. Nothing restarts by itself.** | No code of the phase calls the restart function of an instance, and **nothing that the phase writes changes a running instance**: `memory.apply` writes a staged record that no running instance reads, with no reload (section 13); the staged values are taken up only by a start that an administrator asked for (`POST /config/restarts`, the restart of an instance, the restart of a preload change, all with `acknowledgeDowntime` and their order); a start that nobody asked for (a reboot, a crash, a rebuild) starts with the values in force. The move of the WAL stops instances and is an explicit task with its own switch and acknowledgement. A CI check (a Go test with `go/ast`) fails when a package of the phase imports the restart methods of `instance.Manager` or the task kinds `instance.restart`/`config.restart` other than through the tasks of those names, or calls a reload. The console shows "restart required" per setting and per instance with a button that opens the existing restart dialog. | 3.9: apply an advice, wait 10 minutes: every instance has the same postmaster start time and the same `pg_settings` (no value changed, no `pending_restart`); the restart list has the instances with the staged values; `POST /config/restarts` restarts them in order and they run the new values; a reboot of one server before that starts it with the old values. 3.10: the AST check. |
| **4. Warming only reads.** **True wording:** it issues only reading statements and writes no row, no statistic that the planner uses and no setting. What it does cause, and the rule now says: its backend may write out dirty pages of other relations when it takes their buffers (section 10), it raises the usage count of pages it reads again (P3) and the cumulative I/O statistics, and an exact reading writes a temporary file (R5). | The guard is the closed list of statements: a list of the allowed statements is a constant and the session opener refuses any other text (`sqlcheck`). `default_transaction_read_only = on` is set as a default only: it is `PGC_USERSET` (K26), so it guards against a mistake in the list, not against the session itself; with the dedicated role of O24 the guard would also be that the role has no privilege to write. The only functions and relations used are `pg_prewarm` with mode `'buffer'`, the catalog reads of section 11, `pg_buffercache` (view and the two summary functions), `pg_relation_size`, `pg_settings`, `pg_stat_activity`, `pg_last_wal_receive_lsn`, `pg_last_wal_replay_lsn`, `pg_last_xact_replay_timestamp`, `pg_postmaster_start_time`, `pg_is_in_recovery`, and the two catalog tables of `kingres_shard` that rule 6 reads (`kingres.bucket_move_status`, `kingres.table_operation`, after `extguard.Verify` of `kingres_shard`); no `ANALYZE`, `VACUUM`, `CREATE` and no function of `pg_buffercache` that evicts or dirties (the install of `warmup.install`, section 14, is an administrator's operation with its own statements, not warming). | 3.11: with `log_statement = 'all'` a run issues only statements of the allowed list; `pg_stat_user_tables.n_tup_*`, `last_analyze`, `last_autovacuum` and the planner statistics (`pg_stats`) of the warmed table are unchanged; the plan of a fixed query is identical before and after; the writes and the temporary bytes of the feature's backends (`pg_stat_io`, `pg_stat_database.temp_bytes`) over a run into a dirty, full pool and over a reading are measured and shown, not asserted zero. |
| **6. It gives way.** **True wording:** one relation at a time per instance, one instance at a time per server, all servers at the same time, under a limit of megabytes read per second; warming stops within one slice (1 s by default) and one chunk when a listed operation starts on its table or group, or the standbys of its group lag; operations started by SQL are seen when the catalog of `kingres_shard` records them (bucket moves, online table operations) and are otherwise met by rule 5's bound only. | A token bucket limits the bytes per second (`readLimitMegabytesPerSecond`, default 64). Before each slice the leader evaluates `GiveWay(scope)` (section 12), uncached, so warming stops **within one slice** (`limits.sliceMillis`, default 1 s) and the chunk in flight after a reason appears: an unfinished task whose kind is in `giveWayKinds` and that touches the table (or any table, for the kinds that are cluster-wide) or the group, an unfinished bucket move or online table operation of the table in the catalog of `kingres_shard` (started by a task or by SQL), an unfinished failover or switchover of the group, a standby of the group that lags by more than `maxStandbyLagBytes` or whose replay is behind by more than `maxReplayDelayMillis` (the replay delay matters only where a chunk can cause it, on a standby being warmed, so the server reads it there at the start of each slice: `pg_last_wal_receive_lsn()`, `pg_last_wal_replay_lsn()` and `pg_last_xact_replay_timestamp()`; it is seen within one slice. The byte lag of the group's standbys comes from the monitor's sample and is up to one sampling period old), the hours window, the manual pause, `pauseAllWarming`; a state that cannot be read is a reason to give way. While one holds, the instance waits (detail text names it) and sends no chunk; after `maxWaitMinutes` (default 30) it is skipped. The run's subject `warmup/run` and the keeper (not a task) are used by no operation of an administrator (section 9). A unit test makes `giveWayKinds` exhaustive: it fails when a task kind is registered that is in neither the list nor the list of kinds that are known not to matter. | 3.12: start a bucket move, a rebalance, a failover, a table operation, an export and an import in turn while a run is going: the time from the start of each operation to the last chunk of the run is measured and is at most one slice plus one chunk (the bound, not "zero"), the operation is not delayed beyond its own time, the run continues afterwards; the same with the task table made unreadable (no chunk: fail closed) and with an online table operation started by SQL. 3.13: a standby made to lag, and one whose replay is held back, stop the chunks of its group. 3.14: the exhaustive-kinds test, also over the kinds of phase 19 once merged. |
| **7. A budget.** **True wording:** the policies and the one-off runs of an instance may claim at most the budget of its running pool; a selection that does not fit is refused with the figures; no call of the feature evicts a page, but reading into a full pool displaces other pages, re-warming makes warm pages harder to evict than others, and the automatic prewarm is not bounded by the budget. | Section 13: the budget of an instance (of the **running** pool, never a staged one), the same arithmetic for a one-off run (section 7), the re-warm allowance per hour (section 12), the refusal of a policy that does not fit with the figures of every instance (409 `warm_budget_exceeded`), the state `overBudget` for a policy that no longer fits after a growth, the alert `warmBudgetExceeded`; **no call of the feature evicts a page** (no function that evicts or dirties is ever called; a policy over budget is not warmed at all, a whole policy is in or out). **What the rule does not promise, and the rule's wording now says so** (architecture section, ADR 0047 note): reading into a full pool displaces other pages by PostgreSQL's ordinary replacement, which no call can prevent; the budget bounds how much of the pool the warm set may take, not which pages are displaced (section 22). The automatic prewarm of part 2 is not bounded by the budget and on 19 also displaces pages (P6b, section 14). | 3.15: a selection above the budget is refused with the figures, and so is a one-off run above it; a bucket that arrives on a full node gives `overBudget` and the alert and no warming of the part that does not fit; the sum of warmed bytes of an instance never exceeds the budget (measured through `pg_buffercache` by relation); a table at its target for an hour costs zero blocks read by the keeper; under a workload larger than the rest of the pool the bytes re-read per hour stay under the allowance and the reason `evictedFasterThanWarmed` appears. |
| **8. A failure stays inside the feature.** **True wording:** a failed warm-up fails no statement of a user and changes nothing; the feature uses connections, I/O and memory of the instance and of `kingresd` within stated caps. | A failure on an instance ends that instance's part of the run or pass with a recorded failure and the work goes on with the next instance (a run's task fails only when its own steps cannot read or write the system database); it sends nothing to a user session, changes nothing, raises `warmupFailing` after three consecutive failed passes of an instance, and the keeper waits `min(interval x 2^n, maxFailureBackoffMinutes)` after n consecutive failures. **The caps:** at most two sessions per instance (section 10), and a third reserved for the stop of M25 (section 14); one inspect per server and one exact reading per instance and per server at a time (sections 8, 12); no list of relations in the leader's memory (section 10); a policy of more than `maxRelationsPerPolicy` relations is refused; the chunk session is renewed every 1000 relations; the re-warm allowance per hour (section 12). | 3.16: a refused connection, a killed session, an instance that restarts during a pass, a table with a broken index: user sessions are unaffected, the alert is raised, the back-off grows, a later success clears both. 3.16b: an instance at `max_connections` while a run goes: users lose no slot they had, and the monitor keeps its connection. 3.16c: a table with 50 000 relations on an instance: the memory of `kingresd` and of the sessions, and the lease renewals of the leader's primary during the pass, stay within their bounds. 3.16d: an administrator's task submitted during a run and during a keeper pass starts within seconds (the engine's loop is free, section 9). 3.16e: two exact readings asked at once: one runs. |
| **9. Honest figures.** **True wording:** the share shown was read from the buffers at the time shown; nothing is estimated (the block-read counters of M32 only bring a reading forward and are never shown). | The console shows `residentBytes / expectedBytes`, both read (R5, and R4 or `relpages` for the expected size, marked when it is not exact), with `observedAt` and its age; "stale" when the keeper is dormant, paused or giving way and the reading is older than its interval; the intention (`targetPercent`) is shown next to it, never in its place; a policy below its target for longer than `alerts.belowTargetMinutes` raises `warmTableBelowTarget`. No figure is computed from what the keeper did (blocks it read) or estimated from statistics counters. | 3.17: evict a table by reading a larger one, the page shows the new share within one reading interval, `below target` and the alert follow; the figure of the page equals a direct query of the view; after the keeper stops the page shows the age and "stale"; a `VACUUM FULL` between the plan and the reading raises no false alert. |
| **10. Roles and audit.** | `kingres_admin`: switches, settings, the switch of Warm-up per database (which installs the extensions, M12), policies, the preview, advice apply and revert, WAL move; `kingres_ops`: start, pause, resume and stop a run, `pauseAllWarming`, refresh the report and the host report, compute an advice, the memory calculator with fresh figures; `kingres_readonly`: every `GET`, which never reads a server (section 7), and the memory calculator on stored figures. Every role of the contract's role list (`kingres_stats` too) is in the matrix. Every changing or running operation is in the audit log by its operation id (the closed enum `AuditAction`); the keeper's passes are audited by the non-operation event `warmupKeeperPass` once per pass that read at least one block (so an idle keeper writes nothing). | 3.18: a role matrix over every operation and every role (a table-driven test of the REST layer, as for the other tags); 3.19: every operation leaves one audit row with the actor, and a keeper pass leaves one row only when it worked; 3.18b: a reader that calls every `GET` in a loop causes no server call and no session. |

## 4. Pieces and where they live

New code is kept in new packages and new files; edits to files that phase 19 also edits are small and listed in section 25.

| Piece | Where | What it does |
|---|---|---|
| `internal/warmup` | new package | Settings reader (`Settings.Read`, no process-wide copy), policy store (system database), the planner (queries R1 to R5), the supervisor (`GiveWay`, token bucket, slice controller), the keeper job, the report and the advice arithmetic, the dialer, alert checks, metrics |
| `internal/warmup/local` | new package, runs on every server | The server side of the internal calls: opens sessions to its own instances through `Service.ServiceConnAt`, checks the two extensions with `extguard.Verify`, runs the catalog queries and the chunks, reads host files, never decides anything |
| `internal/ops/memory.go`, `memory_tasks.go`, `warmup_install.go`, `walmove.go` | new files | The task definitions `memory.run`, `memory.apply`, `warmup.install`, `wal.move` (each with `Cancellable`), the `Prepare*` functions, the REST-facing methods that start a task with `SubmitHeld` in a goroutine of their own, the term hook that resumes a move paused by the poll loop (section 9) |
| `internal/instance/memory.go`, `memcalc.go`, `walmove.go` | new files; `localsettings.go`, `managed.go`, `manager.go` edited | `MemoryPlan(share, profile, maxConnections)` (the one formula) and `MemoryCalc` (the calculator of M15); `Profile`, `MemoryShare` and `Staged` fields of `ManagedSettings`; `work_mem` added to `DerivedDefaults`; `MemorySettings` becomes a wrapper for `balanced`; the adoption of a staged change at a requested restart; the WAL marker check in `Start`, the guard of the instances under a move, the retry of a refused start, and the local recovery of a WAL move at the start of `kingresd` (section 17) |
| `internal/walcheck` | new package | The checks of the WAL root through one handle (a mount point, another device, the type, the owner, the contents, the size, the write probe) and the mount source from `mountinfo` (section 17) |
| `internal/standby` | edited | The agent respects the guard of an instance under a move; a rebuild keeps the instance's memory fields and empties its WAL directory below the root before the base backup; a new instance on a server that the phase has touched gets the share of the calculator (section 13) |
| `internal/pgconfig` | edited | The state of an instance lists its staged memory settings as pending, and the restart of `config.restart` asks the manager to adopt them (section 13) |
| `internal/hostcheck` | new package | Reads `/proc/meminfo`, `/proc/sys/vm/*`, `/sys/kernel/mm/transparent_hugepage/*` and runs `postgres -C` on a scratch data directory for the planned huge page count |
| `internal/internalapi`, `internal/wire` | edited | New calls in the call table (`Calls`, `handled`) and their types (section 8) |
| `internal/sysdb/migrations/NNNN_20_warmup.sql` | new file | Tables of section 5; a trigger function and a trigger of its own for the pairs with `wal.move` and `memory.apply` (the shared exclusion functions are not edited) |
| `internal/scheduler` | edited | `Job.Gate` (evaluated at every term start), `Reconcile()`, `Running()` |
| `internal/extregistry`, `kingres/extensions/extensions.yaml`, generated files | edited | The `pg_prewarm` entry |
| `cmd/kingresd` | edited | Wiring (a new file `warmup_wiring.go`), the keeper job |
| `kingres/api/openapi.yaml`, `internal/api` | edited | The contract of section 7 |
| `web/src/pages/WarmupPage.vue`, `web/src/components/warmup/*`, `web/src/composables/useWarmup.ts` | new files | The page of section 18; edits to `TableDetailPage`, `ServerDetailPage`, `ThisServerPage`, `SetupPage`, the router and the navigation |
| `internal/cli/commands_warmup.go` | new file | The commands of section 19 |
| `kingres/packaging/host/kingres-memory-host.sh` | new file, installed owned by root, mode 0755, in a root-owned directory | The root script of section 16 (huge pages only) |
| `kingres/packaging/deb/kingres.service`, the RPM unit, and a new `/usr/lib/tmpfiles.d/kingres-wal.conf` | edited when step 13 is built (M14) | The `tmpfiles.d` rule for `/var/lib/kingres/wal`, `ExecStartPre=+/usr/bin/systemd-tmpfiles --create /usr/lib/tmpfiles.d/kingres-wal.conf`, `RequiresMountsFor=/var/lib/kingres/wal`; `ProtectSystem=strict`, `ReadWritePaths` and the empty capability sets unchanged; a packaging test runs the WAL setup and move under the real unit on both targets |
| `internal/monitor` | edited | The runner on every server raises `walMoveIncomplete` and `walDirectoryUnrecognised` from local state, independent of every switch (section 20) |

## 5. Data model (system database)

One migration of `kingres_cp`, written here as `NNNN_20_warmup.sql` (a placeholder: the number is taken at the merge from the allocation table of the integration plan, see
section 25). The switches and parameters are **not** columns: they are one JSON document in the existing table `kingres_cp.cluster_setting` under the key
`warmup` (K3: the store of `memory.quotaMegabytes` and the other cluster settings), validated in Go against the ranges of section 6; a table of
settings would need a migration for every new parameter and has no advantage here. Per-server overrides and everything that is a set of rows are tables.

```sql
-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- kingres_cp NN: warm tables, what the keeper last saw, the runs of the warm-up (phase 20; ADR 0048).
-- Applied inside one transaction by internal/sysdb; do not add BEGIN/COMMIT.

-- One row per warm table. The policy names the table by database, schema and name (what an administrator sees and what is resolved on every
-- instance at every pass) and remembers WHICH table that name meant when it was bound (bound_*), so that another table that later takes the name
-- is not adopted silently: see "How a policy recognises its table".
CREATE TABLE kingres_cp.warm_policy (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    database_name    text    NOT NULL,
    schema_name      text    NOT NULL,
    table_name       text    NOT NULL,
    -- options (task 15)
    enabled          boolean NOT NULL DEFAULT true,          -- false: kept, not warmed (a pause of one table)
    warm_indexes     boolean NOT NULL DEFAULT true,
    warm_toast       boolean NOT NULL DEFAULT false,
    newest_partitions integer CHECK (newest_partitions IS NULL OR newest_partitions BETWEEN 1 AND 100000),
    priority         integer NOT NULL DEFAULT 100 CHECK (priority BETWEEN 1 AND 1000),   -- a higher number is warmed first
    target_percent   integer NOT NULL DEFAULT 95  CHECK (target_percent BETWEEN 50 AND 100),
    warm_standbys    boolean,                                -- null: follow the cluster setting keeper.warmStandbys
    -- the identity of the table the policy was made for
    bound_database_oid oid   NOT NULL,                       -- pg_database.oid on the map group primary
    bound_table_oid    oid   NOT NULL,                       -- pg_class.oid of the root on the map group primary
    bound_relkind      "char" NOT NULL,                      -- 'r' or 'p'
    bound_signature    text  NOT NULL,                       -- md5 of the ordered (attname, atttypid::regtype) of the root
    bound_at         timestamptz NOT NULL DEFAULT now(),
    bound_by         text    NOT NULL,                       -- the role of the administrator, or 'system' for a re-bind after a console operation
    -- state of the binding, written by the keeper and by the operations of the console
    binding          text    NOT NULL DEFAULT 'ok' CHECK (binding IN ('ok', 'tableMissing', 'tableChanged')),
    binding_checked_at timestamptz,
    revision         bigint  NOT NULL DEFAULT 1,             -- optimistic check of a PUT
    created_at       timestamptz NOT NULL DEFAULT now(),
    created_by       text    NOT NULL,
    updated_at       timestamptz NOT NULL DEFAULT now(),
    updated_by       text    NOT NULL,
    UNIQUE (database_name, schema_name, table_name)
);

-- What the keeper last saw of one policy on one instance. One row per (policy, instance); rewritten when a pass or a reading ends (not every tick).
CREATE TABLE kingres_cp.warm_observed (
    policy_id        bigint  NOT NULL REFERENCES kingres_cp.warm_policy (id) ON DELETE CASCADE,
    server_id        text    NOT NULL,
    instance_id      integer NOT NULL,                       -- node_id of the instance
    role             text    NOT NULL CHECK (role IN ('primary', 'standby')),
    state            text    NOT NULL CHECK (state IN ('unknown', 'off', 'absent', 'warming', 'warm', 'belowTarget', 'overBudget', 'waiting', 'tableMissing', 'tableChanged', 'failed')),
    reason           text,                                   -- for waiting, failed, overBudget: a fixed key and its argument
    relations        integer NOT NULL DEFAULT 0,
    expected_bytes   bigint  NOT NULL DEFAULT 0,
    expected_exact   boolean NOT NULL DEFAULT false,         -- false: estimated from pg_class.relpages
    resident_bytes   bigint,                                 -- null until read; always read from the buffers (R5), never estimated
    observed_at      timestamptz,                            -- time of the reading of resident_bytes
    last_pass_at     timestamptz,
    last_pass_reason text,                                   -- interval, start, promotion, moveEnd, newPartition, belowTarget
    consecutive_failures integer NOT NULL DEFAULT 0,
    next_pass_not_before timestamptz,                        -- the back-off
    plan_signature   text,                                   -- md5 of the sorted OIDs of the plan, from the server: a change is a new plan
    cursor           jsonb,                                  -- {planSignature, ordinal, block} of an unfinished pass, kept on the leader's side; the list stays on the server
    PRIMARY KEY (policy_id, server_id, instance_id)
);

-- What the keeper keeps per instance (not per policy): the re-warm allowance of the hour (section 12).
CREATE TABLE kingres_cp.warm_instance (
    server_id        text    NOT NULL,
    instance_id      integer NOT NULL,
    rewarm_hour      timestamptz,                            -- the hour of the re-warm allowance
    rewarm_bytes     bigint  NOT NULL DEFAULT 0,             -- bytes re-read in that hour, over every policy of the instance
    PRIMARY KEY (server_id, instance_id)
);

-- The databases for which an administrator switched Warm-up on (M12), and what the switch installed (section 14). A policy or a run of a database
-- that has no row here, or a row with enabled false, is refused with warmup_database_off.
CREATE TABLE kingres_cp.warm_database (
    database_name    text    PRIMARY KEY,
    enabled          boolean NOT NULL DEFAULT false,
    state            text    NOT NULL CHECK (state IN ('installing', 'on', 'off', 'failed')),
    reason           text,                                   -- for failed: a fixed key and the node it names
    install_task_id  bigint,                                 -- kingres_cp.task.id of the last warmup.install
    installed        jsonb   NOT NULL DEFAULT '[]',          -- [{server, instance, database, extension, schema, version, created: bool}]: what is there and what this switch created
    changed_at       timestamptz NOT NULL DEFAULT now(),
    changed_by       text    NOT NULL
);

-- Per-server overrides (budget, read limit, memory ceiling). A row exists only for a server that has an override.
CREATE TABLE kingres_cp.warm_server_setting (
    server_id        text    PRIMARY KEY,
    budget_percent   integer CHECK (budget_percent IS NULL OR budget_percent BETWEEN 5 AND 90),
    read_limit_mb_s  integer CHECK (read_limit_mb_s IS NULL OR read_limit_mb_s BETWEEN 1 AND 1024),
    ceiling_percent  integer CHECK (ceiling_percent IS NULL OR ceiling_percent BETWEEN 10 AND 60),   -- the memory ceiling of M15 for this server
    updated_at       timestamptz NOT NULL DEFAULT now(),
    updated_by       text    NOT NULL
);

-- A run that an administrator or an operator started, and what came of it. Its task is task_id (one task per run, no child tasks). The keeper's passes
-- are not runs: they are recorded in warm_observed and by the audit event warmupKeeperPass (section 12).
CREATE TABLE kingres_cp.warm_run (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    task_id          bigint,                                 -- kingres_cp.task.id of the task memory.run
    scope            jsonb   NOT NULL,                       -- {"policies":[ids]|null,"servers":[ids]|null,"tables":[{database,schema,table}]|null}
    state            text    NOT NULL CHECK (state IN ('pending', 'running', 'paused', 'succeeded', 'partial', 'failed', 'canceled')),
    paused           boolean NOT NULL DEFAULT false,         -- the manual pause (not the task state)
    paused_at        timestamptz,                            -- a pause ends the run after limits.maxPauseMinutes (section 9)
    pause_reason     text,                                   -- null, or claimedByLoop when the task paused itself after the poll loop claimed it (section 9)
    started_by       text    NOT NULL,                       -- a role
    started_at       timestamptz NOT NULL DEFAULT now(),
    finished_at      timestamptz,
    relations        bigint  NOT NULL DEFAULT 0,
    blocks_read      bigint  NOT NULL DEFAULT 0,
    seconds_reading  double precision NOT NULL DEFAULT 0,
    chunks           bigint  NOT NULL DEFAULT 0,
    chunks_locked    bigint  NOT NULL DEFAULT 0,
    chunks_timeout   bigint  NOT NULL DEFAULT 0,
    seconds_gave_way double precision NOT NULL DEFAULT 0,
    error_code       text
);
CREATE INDEX warm_run_started ON kingres_cp.warm_run (started_at DESC);

-- The part of a run on one instance (worked by the goroutine of its server inside the step "Warm" of the run's task).
CREATE TABLE kingres_cp.warm_run_item (
    run_id           bigint  NOT NULL REFERENCES kingres_cp.warm_run (id) ON DELETE CASCADE,
    server_id        text    NOT NULL,
    instance_id      integer NOT NULL,
    state            text    NOT NULL CHECK (state IN ('pending', 'running', 'succeeded', 'skipped', 'failed', 'canceled', 'interrupted')),
    relations        integer NOT NULL DEFAULT 0,
    blocks_read      bigint  NOT NULL DEFAULT 0,
    millis           bigint  NOT NULL DEFAULT 0,
    skipped_locked   integer NOT NULL DEFAULT 0,
    waiting_reason   text,                                   -- the give-way reason now, or the last one
    cursor           jsonb,                                  -- {policyId, planSignature, ordinal, block}: where a resumed run goes on (section 10)
    error_code       text,
    PRIMARY KEY (run_id, server_id, instance_id)
);

-- Per relation, for the display of a run (at most 2000 rows per run, the first ones in the order of the plan; the resume does not need them: it uses the
-- cursor of the item).
CREATE TABLE kingres_cp.warm_run_relation (
    run_id           bigint  NOT NULL,
    server_id        text    NOT NULL,
    instance_id      integer NOT NULL,
    ordinal          integer NOT NULL,
    relation         text    NOT NULL,                       -- schema.name as the instance has it, with the leaf and the bucket suffix
    kind             text    NOT NULL CHECK (kind IN ('heap', 'index', 'toast', 'columnar')),
    blocks_total     bigint  NOT NULL,
    blocks_read      bigint  NOT NULL,
    millis           bigint  NOT NULL,
    outcome          text    NOT NULL CHECK (outcome IN ('done', 'locked', 'changed', 'timeout', 'conflict', 'failed', 'gaveWay')),
    PRIMARY KEY (run_id, server_id, instance_id, ordinal),
    FOREIGN KEY (run_id, server_id, instance_id) REFERENCES kingres_cp.warm_run_item (run_id, server_id, instance_id) ON DELETE CASCADE
);
```

**The exclusion triggers.** `memory.run` takes part in none of them (a run only reads and gives way by its own rule 6), and `warmup.install` only in the row of an unfinished upgrade below; an install otherwise
is excluded from the extension tasks of its database by `ActiveFor`. The shared trigger functions `kingres_cp.task_exclusion()` and
`kingres_cp.task_exclusion_preload()` are **not replaced or edited**: several phases of the same releases add rules, and a copy of a shared function's
text would drop the rules of whoever merged before. The migration adds **a function and a trigger of its own** on `kingres_cp.task`,
`kingres_cp.task_exclusion_warmup()` (the precedent of the import's and the preload's own triggers), which fires on the insert of any task and refuses
only the pairs in which one side is `wal.move` or `memory.apply`; its rows are also the phase's input to the one exclusion matrix that the integration plan
of the releases holds. Where a rule has the meaning of an existing code it raises that code (KX001, KX002, KX004, KX005, KX008, KX009); the one new rule
raises **`KX-P20-A`**, a placeholder taken at the merge from the integration plan's table and added to `task.IsExclusionCode` (or to the class rule that
plan chooses), so that a refusal is a 409 and never a 500.

| The kind that acts | Refused while ... is pending or running (paused counts only where said) | Code | Why |
|---|---|---|---|
| `wal.move` | a failover or a restore of the preferred primaries of a group that has an instance on the move's server | KX004 | as `instance.stop` today (K21) |
| failover, restore of preferred primaries of such a group | `wal.move` of that server (`pending`, `running`; a **paused** move refuses no failover) | KX005 | narrowed to the groups of the server: a move lasts minutes, and the automatic failover of a dead server must not wait for it; the move's subject is its own (`walmove/<serverId>`), so "one unfinished task per subject", which counts a paused task, never holds a failover of the server either (K21, section 9) |
| `instance.stop`, `instance.restart`, `instance.start` of an instance on the move's server; `server.remove`, `server.leave` of that server | `wal.move` of that server (`pending`, `running`) | `KX-P20-A` | the instance is stopped and its WAL copied; a **paused** move refuses none of them (a dead server can be removed after its move was canceled); the instance itself stays protected by the guard of section 17 |
| `wal.move` | any of the kinds of the row above on that server | `KX-P20-A` | the same pair, the other way |
| `wal.move` and `rebalance`, `bucket.split`, `schema.move` | each other, both ways | KX001, KX002 | a cut-over to or from a stopped instance would hold the locks of distributed tables until it timed out |
| `wal.move` and the preload tasks | each other, both ways, as `config.restart` | KX008, KX009 | both stop instances |
| `memory.apply` and the preload tasks | each other, both ways, as `config.apply` | KX008, KX009 | both write the local settings of every instance |
| `wal.move`, `memory.apply` (stage), `warmup.install` | an unfinished `cluster.upgrade` of phase 19 (also `paused`: the cluster is in a mixed state while it is paused) | `KX-P20-A` | an upgrade restarts instances server by server and a mixed cluster runs two versions; a move or a staged change in between would be taken up by the wrong binaries |
| `cluster.upgrade` | `wal.move` (`pending`, `running`) | `KX-P20-A` | the same pair, the other way; phase 19's preflight may refuse it too, and this row holds whatever that preflight says |

`config.restart` and `standby.reconcile` are not refused (they are cluster-wide): their plans skip an instance that has a move's state file and say so
(section 17, "The guard of the instances under a move"). A keeper pass and a run are not tasks and are in no trigger: they give way by `giveWayKinds`
(section 12), which includes `cluster.upgrade`, so **no warming runs while an upgrade is unfinished**, a paused upgrade included.

**The kinds of release 0.4.0** (phases 22, 23 and 24) do not exist when this phase is merged. What this phase relies on, for the integrator to check on
their side: phase 22 refuses `backup.run`, `backup.verify`, the restores of a table and a database, `backup.restore.cluster` and `backup.restore.instance` while a
`wal.move` is pending or running, and refuses `wal.move` while any of them is pending or running (an instance is stopped and its WAL is being copied; the
rows are phase 22's, code `KX-P22-A` and `KX-P22-B`); phase 23 refuses `database.clone`, `database.snapshot.*`, `database.revert`, `database.reopen` and the
table snapshot kinds while **any** `wal.move` is pending, running or (a paused one counts only while its closure row exists) paused, and refuses `wal.move` while one of
them is, both ways and cluster-wide, because a database is on every group and a move of any server stops an instance that a clone copies (`KX-P23-A` and `KX-P23-B`; this
phase's table does not repeat these rows, and a `wal.move` that is refused for a running clone says so in the console); phase 24 counts the WAL its slots retain in the WAL allowance of section 17 and needs no exclusion with
`wal.move` (a slot survives the restart of a move). Each of these phases adds its rows in a function of its own, never in this one, and adds its kinds to
`giveWayKinds` or to the list of kinds known not to matter (the exhaustive test of section 23 fails until it does). The keeper of this phase gives way to a clone, a
snapshot and a going back **only by that list** (phase 23 adds its kinds to it), and does not read the closure record of phase 23; a database that does not accept connections makes the keeper's pass of
that database fail its connection and be retried, as for any other.

The table of the engine needs no change (section 9).

**Why the policy is not in `kingres_shard` or in the table's own database.** ADR 0048 decided it (M7); the partition policy of phase 12 lives in the user
database because its work is DDL in that database; the work here is the control plane's alone, so it follows the other control-plane state (K10).

**How a policy recognises the table it was made for (the question that ADR 0048 left to this design).** The name is what an administrator knows and
what every instance resolves, but a name can be taken by another table (a dropped and re-created one, a restored one, one that a migration tool made again
with the same definition). The policy therefore carries the identity of the table at the moment of binding, read on the **anchor instance**: the primary of
the map group (it holds the catalog; a plain table of a sharded database lives there only, and every distributed table has its parent there too):

- `bound_database_oid` (`pg_database.oid` of the database), `bound_table_oid` (`pg_class.oid` of the root), `bound_relkind`, and `bound_signature`, the md5 of
  the root's ordered columns (`attname`, `atttypid::regtype`).
- The keeper (and the operations that read a policy) runs query R1 (section 11) on the anchor and compares. **No row**: `binding = tableMissing` (nothing is
  warmed, the policy stays). **A row with the same `pg_database.oid` and `pg_class.oid`**: `binding = ok`. **A row with another `oid`**: `binding = tableChanged`
  (nothing is warmed on any instance, whatever the signature says). The console shows the two identities side by side (the table the policy was made for: oid and
  signature; the table now at the name: oid and signature, and "same columns: yes or no").
- **`tableChanged` is left only by an administrator**: `POST .../warm-policy/adopt` (role `kingres_admin`) re-binds the policy to the table now at the name, only if it is still the table the page showed (the request carries its identity; `adopt_stale` otherwise) and only if that table passes the same acceptance as a new policy (section 7); a policy in state `tableMissing` has nothing to adopt; or
  the administrator deletes the policy. There is **no automatic adoption**, also when the signature is equal: that is the case of a table that
  was dropped and made again by a tool, and the cost of one click is lower than warming the wrong table for hours.
- **Operations of the console that change the oid on purpose re-bind in the same operation** (ADR 0048, consequences): the tasks `table.alter`,
  `table.distribute`, `table.undistribute`, `table.setStorage` and the rename or drop operations of the console call `warmup.Rebind(database, schema, table)` at
  their last step (`bound_by = 'system'`), or remove the policy when the table was dropped. A `table.undistribute` or `table.distribute` keeps the name and moves
  the rows, so the policy stays and the next pass finds the table where it now is. The hook is one call at the end of each of these tasks; when the feature is
  off it reads the setting and returns. **The hook is best effort**: its error is logged and never fails the task it is in (an `ALTER` that succeeded is
  not reported failed because of the feature, rule 8); the next pass of the keeper then finds the policy `tableChanged` or `tableMissing`, and test 5.2 makes
  the hook fail on purpose. (A detach by `partition.maintain` makes a partition a table of its own: that is a new table, not this one.)
- A **database** that was dropped and created again has another `pg_database.oid`: `tableChanged` as well. The drop of a database by the console
  (`database.drop`) removes the policies of that database at its last step (best effort, as above); a database dropped by SQL leaves its policies
  `tableMissing`, and the keeper stops probing a database that answered `3D000` (section 12).
- **What the policy does not do:** it does not follow a rename made by SQL (that is `tableMissing`, and the new name has no policy).

The oid is the identity that the anchor can read without knowing anything of sharding. **[Needs verification]** (test 5.1): that a plain `ALTER TABLE` (add
column, set storage parameter, `VACUUM FULL`, `CLUSTER`, a rewrite) keeps the `pg_class.oid` of the root, and that the online operations of
`kingres_shard` change it only in the cases the console re-binds; if an operation changes it that is not listed, the test fails and the list grows.

**Retention.** The keeper job removes finished `warm_run` rows (and by cascade the items and relations) older than `runRetentionDays` (default 14) at the end of a
tick, and removes `warm_observed` rows of servers that left the cluster (a row whose `server_id` is not in `kingres_cp.server`).

## 6. Settings

All settings are in the document `warmup` of `cluster_setting` unless the column "where" says otherwise. **Every default is a starting value, marked
provisional until task 21 (section 24).** "Takes effect" is when the control plane uses the value; **no setting of these tables needs a restart of
PostgreSQL**; the things that do (the memory of an instance, the preload list, the WAL directory) are actions, not settings (sections 13 to 17).

### Switches (rules 1 and 2)

| Name | Type | Default | Level | Takes effect |
|---|---|---|---|---|
| `enabled` | bool | false | cluster | at once; off stops the reads of running runs and passes within one slice (normally at the next chunk) and makes the keeper dormant; it does not stop a submitted `memory.apply` or `wal.move` (section 9, point 5) |
| `manual.enabled` | bool | false | cluster | at once. Manual runs, the size report, the table list |
| `autoPrewarm.enabled` | bool | false | cluster | at once. Offers the preload change and the settings of the library on the page (section 14); it starts nothing |
| `keeper.enabled` | bool | false | cluster | at once. The policies and the keeper |
| `advice.enabled` | bool | false | cluster | at once. The advice and its apply |
| `profiles.enabled` | bool | false | cluster | at once. Offers the profile choice on the server page and in the setup form; a profile that is stored stays in force when this is switched off |
| `walMove.enabled` | bool | false | cluster | at once. The move of the WAL of an existing server (section 17). Separate from the master: switching `enabled` on never switches it on, and a move needs both. Switching either off refuses a new move; it does not stop a submitted one (section 9, point 5: a move that has stopped its instance is brought to its end or rolled back by the rules of section 17, never left half-done) |

A part works only when `enabled` and its own switch are true. The host report has no switch of its own: it is under `enabled` (section 3, rule 1, point 9;
design decision O2).

**Tested ranges.** M5 asks for every limit to be a setting, and rule 5 asks that the feature not disturb; the two meet in the ranges. Each limit below has
an allowed range and a narrower **tested range** (the one the tests of section 23 and the measurements of section 24 cover); a value outside the tested
range is accepted with a warning in the answer and on the page ("outside the tested range: rule 5 or 6 may not hold as stated"), and the page shows these
settings under "Advanced". The ceiling of a chunk cannot be set above 5 s at all.

### Limits of the chunk, the rate and the hours (rules 5 and 6)

| Name | Type, range (tested range) | Default | Level | Takes effect |
|---|---|---|---|---|
| `limits.readLimitMegabytesPerSecond` | int 1..1024 (1..256) | 64 | cluster, override per server (`warm_server_setting`) | at the next slice |
| `limits.chunkBlocks` | int 32..8192 (32..2048) | 1024 | cluster | next chunk (upper bound of the adaptive chunk) |
| `limits.chunkTargetMillis` | int 20..1000 (20..150) | 100 | cluster | next chunk (new, not in the architecture table: the adaptive chunk of rule 5; below the 200 ms with which the product's own online operations ask for their locks, section 10) |
| `limits.chunkStatementTimeoutMs` | int 100..5000 (100..1000) | 1000 | cluster | next chunk (new: the ceiling of rule 5; at least `chunkTargetMillis`) |
| `limits.lockTimeoutMs` | int 10..1000 (10..200) | 100 | cluster | next chunk |
| `limits.sliceMillis` | int 200..5000 (200..1000) | 1000 | cluster | next slice (new: how long a slice runs before the leader evaluates giving way again; the window of rule 6) |
| `limits.maxStandbyLagBytes` | int64 >= 0, or null | null = follow `rebalance.maxStandbyLagBytes` (64 MiB, K14) | cluster | next slice |
| `limits.maxReplayDelayMillis` | int 50..60000 (50..1000) | 200 | cluster | next slice (new: give way when the replay of a standby of the group is behind by more than this, section 12) |
| `limits.maxRelationsPerPolicy` | int 1000..200000 (1000..50000) | 20000 | cluster | at the next plan (new: a policy with more relations on one instance is refused, section 12) |
| `limits.hours` | list of up to 4 `{from, to, timeZone}` (the type `RebalanceWindow`, K14); empty means always | empty | cluster | next slice; outside the hours a step waits (`waiting: outside the hours`) |
| `limits.maxWaitMinutes` | int 1..1440 | 30 | cluster | next wait (new: how long a step waits for a reason to give way before it skips) |
| `limits.maxPauseMinutes` | int 5..1440 | 240 | cluster | next check (new: a paused run ends canceled after this, section 9) |

### Budget (rule 7)

| Name | Type, range | Default | Level | Takes effect |
|---|---|---|---|---|
| `budget.budgetPercent` | int 5..90 (5..60) | 50 | cluster, override per server | at the next plan; a policy that no longer fits becomes `overBudget`; the budget is always of the **running** pool, a staged value is not counted |
| `budget.serverMemoryCeilingPercent` | int 10..60 (10..50) | 50 | cluster, override per server (`warm_server_setting.ceiling_percent`) | at the next calculation: **the memory ceiling of M15**, the largest share of a server's physical memory that the shared buffers of all its instances together may take (section 13, "The memory calculator"); it cannot be set above 60 at all; an administrator may lower it freely; provisional until task 21. It replaces the earlier `maxSharedFractionOfPhysical` |
| `budget.osReservePercent` | int 5..50 | 10 | cluster | at the next calculation: the part of the physical memory kept for the operating system and `kingresd` (the "reserve" of the calculator; at least 1 GiB whatever the percentage) |
| `budget.backendWorkMemFactor` | int 1..8 | 2 | cluster | at the next calculation: how many `work_mem` one connection is counted for in the calculator's worst case (a statement with a sort and a hash); provisional |
| `budget.backendBaseMegabytes` | int 1..64 | 8 | cluster | at the next calculation: the private memory counted for each connection besides its `work_mem`; provisional |

### Keeper (tasks 12 to 17)

| Name | Type, range | Default | Level | Takes effect |
|---|---|---|---|---|
| `keeper.intervalSeconds` | int 60..86400 | 300 | cluster | after the pass that is running |
| `keeper.probeSeconds` | int 10..600 | 30 | cluster | the period of the keeper's job, the time between two light probes for events (new, section 12). The scheduler fixes `Every` when a job loop starts (K10), so a change takes effect when `Reconcile` stops and starts the loop, which the handler of the change calls |
| `keeper.maxPassMinutes` | int 5..720 | 60 | cluster | at the next pass: the longest one warming pass of an instance runs (new, section 12) |
| `keeper.afterStartDelaySeconds` | int 0..3600 | 60 | cluster | the keeper does not look at an instance for this long after its start, and while an autoprewarm worker runs there (new, section 14) |
| `keeper.bufferReadIntervalSeconds` | int 60..86400 | 300 | cluster | the shortest time between two exact readings of `pg_buffercache` of one instance (task 7), together with the floor below; a reading is also made on request, never more often than the floor |
| `keeper.bufferReadSecondsPerGiB` | int 0..3600 | 60 | cluster | next reading (new: the floor of the interval grows with the pool, `seconds x GiB of shared_buffers`; once an hour at 64 GiB; section 12) |
| `keeper.lossCheckSeconds` | int 60..3600, or 0 | 300 | cluster | next tick (new, M32): how often R7 reads the block-read counters of the warm tables of an instance; 0 switches the trigger off (the exact reading keeps its interval); provisional until task 21 (E12) |
| `keeper.lossTriggerPercent` | int 1..50 | 5 | cluster | next tick (new, M32): the blocks of a policy read from disk since the baseline, as a share of the policy's expected blocks on the instance, that bring the next exact reading forward; provisional until task 21 (E12) |
| `keeper.maxRewarmMegabytesPerHour` | int 0..1048576 | 4096 | cluster, per instance | next pass (new: what the keeper may read in an hour for policies that were already at their target once; 0 means no re-warming; section 12) |
| `keeper.warmSyncApplyStandbys` | bool | false | cluster | next plan (new: warm the standbys of a group that holds a database with durability `syncApply`, whose commits wait for the replay that a chunk can delay) |
| `keeper.bufferReadTimeoutSeconds` | int 5..600 | 60 | cluster | next reading: the `statement_timeout` of the reading session (section 10), which runs R5 and the sizes; a reading cut by it is reported as not made, never as a figure (new) |
| `keeper.events.start`, `.promotion`, `.moveEnd`, `.newPartition` | bool | true each | cluster | at the next tick |
| `keeper.warmStandbys` | bool | true | cluster; override per policy (`warm_standbys`) | at the next plan |
| `keeper.hysteresisPercent` | int 0..20 | 5 | cluster | a policy is warmed again when its share is below `targetPercent - hysteresis` (new: no pass for a lost page) |
| `keeper.maxFailureBackoffMinutes` | int 5..1440 | 360 | cluster | at the next failure |
| `runRetentionDays` | int 1..365 | 14 | cluster | at the end of the next tick |
| `alerts.belowTargetMinutes` | int 1..1440 | 15 | cluster | at the next evaluation |

Per policy: `enabled` (true), `indexes` (true), `toast` (false), `newestPartitions` (null = all), `priority` (100), `targetPercent` (95), `standbys` (null = follow
the cluster). They take effect at the next plan.

### The automatic prewarm (task 9)

| Name | Type, range | Default | Where | Takes effect |
|---|---|---|---|---|
| `pg_prewarm.autoprewarm_interval` | int seconds, 0..2147483 | 300 (PostgreSQL's; provisional until E8 measures the cost of a dump) | the Configuration push of phase 13, cluster level (**not** stored in `warmup`) | by a reload of the Configuration push (`PGC_SIGHUP`, P6), an action of the administrator on that page, no restart; 0 means a dump only at shutdown (a crash then loads an old list or none). Each dump takes the header lock of every buffer and writes about 25 bytes per used buffer (P6); the page shows the figure |
| `pg_prewarm.autoprewarm` | bool | true when the library is loaded | the same push | **a restart** (`PGC_POSTMASTER`); the page offers it only together with the restart. The master switch and `autoPrewarm.enabled` do not stop a running automatic prewarm; the stop action of M25 ends a load that is running, and only taking the library out of the list and restarting stops the automatic prewarm for good (section 14) |
| `autoPrewarm.stopWaitSeconds` | int 1..60 | 10 | cluster (the `warmup` document) | at once; how long the stop action of M25 waits for the leader and the workers of an instance to be gone before it answers `failed` for that instance (section 14) |

### Memory (tasks 5 and 18; sections 13 and 15)

| Name | Type, range | Default | Where | Takes effect |
|---|---|---|---|---|
| Memory quota of a server | int MiB 512..16777216 | as set at the setup | the managed settings of the server's instances (K3); `PATCH /this-server/settings` (as today) and `applyMemoryAdvice` (staged) | `applyMemoryAdvice`: staged, taken up at the next restart that an administrator starts (section 13); `PATCH /this-server/settings`: as today (K3) |
| Memory share of an instance | int MiB or none | none | the managed settings of that instance (new field `MemoryShareMB`); never copied to an instance made later (section 13) | staged, as above; written only by `applyMemoryAdvice` |
| Memory profile of a server | `balanced`, `cache`, `analytic`, `custom` | `balanced` | the managed settings of each instance of the server (new field `Profile`) | staged, as above, by `applyMemoryAdvice` or by `PATCH /this-server/settings` with `profile` (which stages it for every instance of the server) |
| Custom ratios | `sharedBuffers` 0.05..0.40, `effectiveCacheSize` 0.10..0.90, `maintenanceWorkMem` 0.01..0.25 of the share, `maintenanceWorkMemMaxMB` 64..8192, `workMemMB` 1..1024 or none | the values of `balanced` | the same | the same |

### The WAL (task 20)

| Name | Type | Default | Where | Takes effect |
|---|---|---|---|---|
| `dataPaths.walDirectory` | `/var/lib/kingres/wal` (the one accepted value, M14; a device must be mounted there), or null | null | at the setup and the join (a contract field that exists); later the task `wal.move` | at the creation of the instance; for an existing server by the task |
| `walMove.stopWaitMinutes` | int 5..240 | 30 | cluster (`warmup`) | next move: how long the stop step waits for a requested shutdown to end before the task pauses (section 17; a shutdown is never reported as "not stopped" while it runs) |
| `walMove.orphanMinutes` | int 2..120 | 10 | cluster (`warmup`), copied into the state file of a move at its start | next move: how long a server waits for the leader's next call after a phase of a move before it brings the move to a safe end by itself, and how long the leader's step waits for a server that does not answer before it pauses the move (section 17) |

## 7. REST contract draft

To be moved into `kingres/api/openapi.yaml` as the first build step (section 25) as **one additive revision 0.x.0 (taken at merge)**: no existing path, schema, enum member
or response changes meaning; new optional properties are added to `MemoryQuota`, `LocalSettings` and `DataPaths` (a description only); the closed enums
`TaskKind`, `AlertKind` and `AuditAction` get new members. Tag: `Warm-up` (new). Conventions of the existing contract (K17): base path `/api/v1`; lists are objects
with `items` and `nextCursor`; errors are `application/problem+json` with `Problem` and a `code`; an operation that starts a task answers 202 with `Location` and a
`Task`; every operation lists 401, 403, 405, 422 and 503, 400 when it has a body or query and 409 when it can conflict; every operation has `operationId`,
`summary`, `description`, `tags` and `x-required-role`, which the script `check-contract.mjs` enforces.

### Operations

| Method and path | operationId | Role | Answer | Notes |
|---|---|---|---|---|
| `GET /warmup` | `getWarmup` | readonly | 200 `WarmupOverview` | Works while off: `{enabled: false, parts, unfinished: {walMoves, memoryApplies, stagedMemory}}` and nothing is read from a server (the unfinished operations come from the system database, so that the page can show them while off) |
| `GET /warmup/settings` | `getWarmupSettings` | readonly | 200 `WarmupSettings` | The document of section 6 with the per-server overrides |
| `PATCH /warmup/settings` | `updateWarmupSettings` | admin | 200 `WarmupSettings` | Partial; nested objects merge; 400 `validation_failed` with the pointer; 422 `warmup_setting_conflict` (for example `chunkStatementTimeoutMs` below `chunkTargetMillis`); switching a part or the master off cancels the running runs and stops the keeper's passes of that part (their `detail` says "switched off"), closes the open alerts of that part with the reason "switched off" (except `walMoveIncomplete` and `walDirectoryUnrecognised`, section 20), and reconciles the scheduler; it does not touch a submitted `memory.apply` or `wal.move` (section 9, point 5); a value outside the tested range is accepted with a warning (section 6) |
| `POST /warmup/pause-all` | `pauseAllWarming` | ops | 200 `WarmupOverview` | Body `{minutes}` (at most `limits.maxPauseMinutes`): stops every read of the feature at its next slice (the keeper's passes and every run) for that time, and nothing else: the page, the figures, the alerts and an unfinished WAL move or apply stay visible and reachable; `{minutes: 0}` ends it. The operator's "stop reading now", which the master switch is not |
| `PUT /warmup/servers/{serverId}/settings` | `setServerWarmupSettings` | admin | 200 `ServerWarmupSettings` | `budgetPercent`, `readLimitMegabytesPerSecond`, `memoryCeilingPercent` (the ceiling of M15 for this server, 10..60); `null` removes an override; 404 `not_found` |
| `GET /warmup/report` | `getWarmupReport` | readonly | 200 `WarmupReport` | The last stored report, per server, per instance (section 13), with its time; **a `GET` never reads a server** |
| `POST /warmup/report` | `refreshWarmupReport` | ops | 200 `WarmupReport` | Reads the servers now (the inspect call of section 8), with an exact reading of `pg_buffercache` when `exact` is true (default false); single flight (a second request while one runs gets its result); bounded by `timeoutSeconds` (default 30, at most 120) and by the session cap of section 10 (503 `warmup_busy` with `Retry-After`); an unreachable server is listed with `reachable: false`; part `manual` |
| `GET /warmup/databases` | `listWarmupDatabases` | readonly | 200 `WarmupDatabasePage` | Per database: the switch, its state (`installing`, `on`, `off`, `failed` with the reason), and **what was installed**: per instance the extension, its schema and version, and whether this switch created it (M12); from the system database, no server is read |
| `PUT /warmup/databases/{databaseName}` | `setWarmupDatabase` | admin | 202 `Task` or 200 `WarmupDatabase` | Body `{enabled}`. `true`: the task `warmup.install` (section 14), which installs the two extensions on every node where they are missing (**automatic, M12**: the switch is the administrator's consent) and switches the database on only when every node succeeded; 409 `extension_untrusted` (an existing installation fails the trust check: it is not taken over), 409 `operation_in_progress` (an extension task of the database runs); part `manual` or `keeper`. `false`: 200; the database is off for the phase, **nothing is removed**; reachable while the feature is off |
| `GET /warmup/tables` | `listWarmTables` | readonly | 200 `WarmTablePage` | All policies with their state per instance; filters `database`, `state`, `binding`; `Limit`, `Cursor` |
| `GET /databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/warm-policy` | `getWarmPolicy` | readonly | 200 `WarmPolicy` | 404 `not_found` when the table has no policy (and when the table does not exist: the `detail` says which) |
| `PUT .../warm-policy` | `putWarmPolicy` | admin | 200 `WarmPolicy` | Creates or replaces; `revision` in the body for a replace (409 `revision_conflict`); 409 `warm_budget_exceeded` with `instances` (the figures) when the policy does not fit; 409 `table_not_warmable`; 409 `newest_not_supported` (the table is not range-partitioned on one column); 409 `warmup_database_off` (Warm-up is not switched on for the database: the page offers the switch); 404 `not_found`; part `keeper` |
| `DELETE .../warm-policy` | `deleteWarmPolicy` | admin | 204 | Nothing is evicted; 404 `not_found` |
| `POST .../warm-policy/preview` | `previewWarmPolicy` | admin | 200 `WarmPolicyPreview` | The relations (counts) and sizes per instance, the budget check, the room the budget leaves; writes nothing; reads the servers (inspect, no exact reading), single flight per table, under the session cap (503 `warmup_busy`); `kingres_admin` because it makes every server work and only an administrator can save a policy; part `keeper` |
| `POST .../warm-policy/adopt` | `adoptWarmPolicy` | admin | 200 `WarmPolicy` | Re-binds a policy in state `tableChanged` to the table now at the name. Body `{expectedTableOid, expectedDatabaseOid}`: the identity of the table that the page showed; 409 `adopt_stale` when the table at the name has another identity now (the page shows the new one and asks again). The handler runs the same acceptance as `putWarmPolicy` on that table with the policy's options (`table_not_warmable`, an unlogged table included, `newest_not_supported` when "newest N" no longer fits, a schema that is refused); 409 `policy_binding_ok` when there is nothing to adopt; 409 `table_not_found` for a policy in state `tableMissing` (no table at the name: nothing to adopt); 404 `not_found`. Audited with the old and the new identity |
| `POST /warmup/runs` | `startWarmupRun` | ops | 202 `Task` | Body `WarmupRunRequest`; the task `memory.run`; 409 `warmup_run_in_progress` (the `detail` names it); 409 `warmup_no_target`; 409 `warmup_database_off` (a database in the scope does not have Warm-up switched on); 409 `extension_missing` (an extension was removed by hand after the switch: the `reasons` name the database and node, and switching the database off and on again reinstalls it); 409 `extension_untrusted` (the extension or its schema fails the trust check of K18: the `reasons` name the database, the extension and the failed check); part `manual` |
| `GET /warmup/runs` | `listWarmupRuns` | readonly | 200 `WarmupRunPage` | Newest first; filter `state` |
| `GET /warmup/runs/{runId}` | `getWarmupRun` | readonly | 200 `WarmupRun` | With the items per instance and the first relations of the run (at most 2000); 404 |
| `POST /warmup/runs/{runId}/pause` | `pauseWarmupRun` | ops | 200 `WarmupRun` | Sets `paused`; every instance waits at its next slice; the run ends canceled after `limits.maxPauseMinutes`; 409 `warmup_run_finished` |
| `POST /warmup/runs/{runId}/resume` | `resumeWarmupRun` | ops | 200 `WarmupRun` | Clears `paused`; for a run whose task paused itself after the poll loop claimed it (`pauseReason: claimedByLoop`, M13) it resumes the task and runs it in a goroutine of the handler, and resumes it again up to three times if the loop takes it once more (section 9, point 3) |
| (cancel) | existing `POST /tasks/{taskId}/cancel` | as now | | The kind's `Cancellable` accepts it and the step is `Interruptible`, so the run ends within one slice; nothing new is needed |
| `POST /warmup/advice` | `computeMemoryAdvice` | ops | 200 `MemoryAdvice` | Body `MemoryAdviceRequest` (`profile`, `budgetPercent`, `servers`, `reset`: propose the removal of the instance shares and keep the quota); a read: it asks every server and changes nothing; single flight, under the session cap (503 `warmup_busy`); part `advice` |
| `POST /warmup/memory/calculate` | `calculateMemory` | readonly; ops with `fresh` | 200 `MemoryCalculation` | **The memory calculator (M15)**: body `{servers|null, changes: {quotaMegabytes|null, profile|null, custom|null, shares|null, policies: [{database, schema, table, options}]|null}, fresh: bool}`; computes, per server and instance, `taken`, `backends`, `reserve`, `left` against the ceiling and the physical memory, and what would be refused and why (section 13), **from the figures already collected** (the last report; nothing is read from a server and nothing is written). With no stored report (a cluster that never switched the feature on) it uses what the control plane holds without a session (the physical memory, the quota and the profile that the servers report to the system database; the rest is shown as unknown and the figures are marked so). `fresh: true` first refreshes the report (the same single-flight read as `refreshWarmupReport`, which opens sessions), so it needs `kingres_ops` **and the parts `enabled` and `manual` on** (409 `warmup_disabled` otherwise; 503 `warmup_busy` under the cap). Without `fresh` it is reachable while the feature is off (it opens no session and starts nothing) |
| `POST /warmup/advice/apply` | `applyMemoryAdvice` | admin | 202 `Task` | Body `{adviceId, servers, acknowledgeLowering}`; 409 `memory_lowering_not_acknowledged` when the advice lowers the shared buffers of an instance (the first advice of a server without shares, section 13) and `acknowledgeLowering` is not true; the task `memory.apply`, which **stages** the values (section 13: nothing in a running instance changes, no reload) after the calculator of M15 accepted them for every server concerned (409 `memory_ceiling_exceeded` or `memory_overcommitted` with the figures of every server); 409 `advice_stale` when an input changed since the advice (the advice carries a `revision` of every input); 409 `advice_cannot_fit` for a server the advice marked `cannotFit`; 409 `memory_override_present` (the Configuration page holds an override of `shared_buffers`, `effective_cache_size`, `maintenance_work_mem` or `work_mem`: `reasons` lists them); 422 with a field error of code `exceeds_memory` per server (the check of K3, run on the server) before anything is written |
| `POST /warmup/memory/revert` | `revertStagedMemory` | admin | 202 `Task` | Body `{servers}` (null: every server); the task `memory.apply` in its revert mode: removes the staged record of each instance, so the instance keeps the values it runs; it **does not pass the calculator** (it returns to the values in force, which the calculator never refuses); 409 `nothing_staged`; an instance that was restarted meanwhile has no staged record (its values were taken up) and is listed as such |
| `GET /warmup/autoprewarm` | `getAutoPrewarm` | readonly | 200 `AutoPrewarmState` | `libraryInList`, `loaded` per server, the worker slots needed and available, the two settings and their values per server, the cost of a dump, `restartPending`, and per instance the state of the load (`loading` with the database being loaded, or `idle`: whether an "autoprewarm worker" was seen; M25); from what the last light probe and report stored, with its time (no server is read); part `autoPrewarm` |
| `POST /warmup/autoprewarm/stop` | `stopAutoPrewarm` | ops | 200 `AutoPrewarmStopResult` | **M25.** Body `{instances: [{serverId, instanceId}] \| null (all), reason (1..500 characters, required), confirm (must be true)}`; a short, synchronous action, not a task (nothing to resume; it is idempotent and ends in seconds, bounded by `autoPrewarm.stopWaitSeconds`); the leader fans out the internal call `POST /warmup/autoprewarm/stop` to the servers in parallel; the result is one line per instance: `stopped` (the leader and `workersEnded` workers ended), `noLoadRunning` (no worker of the load was seen in two probes: nothing was signalled), `notLoaded` (the library is not loaded there), `unreachable`, `failed` with the reason; 400 `validation_failed` (no reason, `confirm` not true), 409 `autoprewarm_not_available` when the library is in no instance's list. The stop is the signal of M30 (section 14). Part `autoPrewarm`, behind the master switch like every other action (409 `warmup_disabled`, M31). A leader change during the call makes it fail with 503; repeating it is safe (it ends only what exists). Audited as `warmup.autoprewarm.stop` with `leaderSignalled` |
| `GET /warmup/hosts` | `getHostReport` | readonly | 200 `HostReport` | Per server: huge pages and host memory settings (section 16); the stored report with its time (no server is read) |
| `POST /warmup/hosts` | `refreshHostReport` | ops | 200 `HostReport` | Reads now; single flight; the planned figures start a scratch `postgres -C` on each server (section 16) |
| `POST /servers/{serverId}/wal-directory/move` | `moveWalDirectory` | admin | 202 `Task` | Body `{directory, acknowledgeDowntime, acknowledgePrimaryOutage}` (`directory` must be `/var/lib/kingres/wal`, M14; the last flag is required only for a primary without a ready standby, section 17); task `wal.move`, subject `walmove/<serverId>` (not `server/<id>`, which is the subject of a failover of the server); parts `enabled` and `walMove` (409 `warmup_disabled` naming the part); 400 `validation_failed` (`acknowledgeDowntime` false); 409 `operation_in_progress` (also the exclusions of section 5); 409 `wal_directory_unusable` (the checks of section 17, with `reasons`: `outside_wal_root`, `not_a_mount_point`, `same_device_as_data`, `filesystem_not_supported`, `not_owned`, `not_empty`, `wal_device_too_small`, `not_writable`, `selinux_context`, `wal_link_unknown`, `container` (a server that runs in a container: no WAL root in this release, section 18); the answer carries the mount source and the mount point; the slot risk is measured by the step `Check the plan` and is a failure of the task with the code `wal_move_slot_risk`, not an answer of this call); 409 `wal_move_system_database` (M17: an instance of the server holds the system database of the control plane; it is never moved in place; hand that role over first; a cluster of one server, or whose map group has no standby, cannot move that WAL and gets a separate WAL only at the setup); 409 `wal_move_switchover_required` (M18: an instance of the server is the primary of a group that has a ready standby: switch over first); 422 `unsupported_operation` on a server that has no instance |
| `POST /setup/memory-check` | `checkSetupMemory` | setup token (as `checkSetupToken`; lists 429) | 200 `SetupMemoryCheck` | Body `{memoryQuota, walDirectory}`: the WAL check of section 17 (`reasons`, `warnings`) and the huge-page figures of section 16 for this machine; local, reads only, no cluster needed |
| `GET /servers/{serverId}/wal-directory` | `getWalDirectory` | readonly | 200 `WalDirectoryState` | The WAL directory of each instance of the server, its file system type and marker state, free space against the computed need, size of the WAL, the state of an unfinished move. The one `GET` that asks a server: that one server, file metadata only (no session), single flight per server and cached 10 s. **Reachable while the feature is off** (no part required), like the resume and the cancel of a move |

Changed operations (additive): `updateThisServerSettings` accepts `memoryQuota.profile` and `memoryQuota.custom` (staged for every instance of the server,
section 13; a request that carries a profile is staged **whole**, its quota included, so that no start takes half of it; a request with a quota alone
on a server that the phase has not touched behaves as in 0.2.0; on a server with shares, a staged change, or a profile in force or staged other than
`balanced`, a quota change is staged whole and passes the calculator, section 13); `getThisServerSettings` returns them, the staged values with `restartRequired` per setting, and `dataPaths.walDirectory`; the two setup
operations accept `memoryQuota.profile` and `dataPaths.walDirectory` (no longer 422 `unsupported`). The description of `MemoryQuota.totalMegabytes`,
which says "divided among its instances", is corrected: today every instance of the server derives its memory from the whole quota (K2), and the division
is made only by the shares of section 13.

### Schemas (in brief)

- `WarmupSettings`: `{enabled, generation (read-only), manual: {enabled}, autoPrewarm: {enabled}, keeper: {enabled, intervalSeconds, probeSeconds, maxPassMinutes, afterStartDelaySeconds, bufferReadIntervalSeconds, bufferReadSecondsPerGiB, bufferReadTimeoutSeconds, maxRewarmMegabytesPerHour, events: {start, promotion, moveEnd, newPartition}, warmStandbys, warmSyncApplyStandbys, hysteresisPercent, maxFailureBackoffMinutes}, advice: {enabled}, profiles: {enabled}, walMove: {enabled, stopWaitMinutes, orphanMinutes}, limits: {readLimitMegabytesPerSecond, chunkBlocks, chunkTargetMillis, chunkStatementTimeoutMs, lockTimeoutMs, sliceMillis, maxStandbyLagBytes|null, maxReplayDelayMillis, maxRelationsPerPolicy, hours: [RebalanceWindow], maxWaitMinutes, maxPauseMinutes}, budget: {budgetPercent, serverMemoryCeilingPercent, osReservePercent, backendWorkMemFactor, backendBaseMegabytes}, alerts: {belowTargetMinutes}, runRetentionDays, pausedUntil|null (read-only, `pauseAllWarming`), servers: [ServerWarmupSettings]}`; every member has the range of section 6; the update schema has every member optional and `additionalProperties: false`; an answer lists `warnings` for values outside the tested ranges.
- `WarmPolicy`: `{id, database, schema, table, options: {enabled, indexes, toast, newestPartitions|null, priority, targetPercent, standbys|null}, binding: {state: ok|tableMissing|tableChanged, boundOid, boundSignature, nowOid|null, nowSignature|null, sameColumns|null, checkedAt}, state (the worst over the instances), instances: [WarmInstanceState], revision, createdAt, createdBy, updatedAt, updatedBy}`.
- `WarmInstanceState`: `{serverId, instanceId, role, state: unknown|off|absent|warming|warm|belowTarget|overBudget|waiting|tableMissing|tableChanged|failed, reason|null, relations, expectedBytes, expectedExact, residentBytes|null (always read from the buffers), observedAt|null, stale (true when the keeper is dormant, paused or giving way and the reading is older than its interval), targetPercent, lastPassAt|null, lastPassReason|null, nextPassNotBefore|null}`. `state` is `warm` when the share is at least `targetPercent`, `belowTarget` below it.
- `WarmupRunRequest`: `{policyIds: [int]|null, tables: [{database, schema, table}]|null, serverIds: [string]|null, force: bool}`; both lists null means every enabled policy; `tables` without a policy warms that table once with the default options (a one-off run), **after the same checks as a policy**: the refused kinds of tables (`table_not_warmable`), the relation cap, and the budget arithmetic of section 13 with the one-off table counted as a policy of the lowest priority on every instance (`D_i + size <= Budget_i` of the running pool, the same 409 `warm_budget_exceeded` with the figures); `force` only skips the hours window and the hysteresis, never a safety rule.
- `WarmupRun`: `{id, taskId, state, paused, pauseReason|null, startedBy, startedAt, finishedAt|null, totals: {relations, blocksRead, secondsReading, chunks, chunksLocked, chunksTimeout, secondsGaveWay}, items: [{serverId, instanceId, role, state, relations, blocksRead, millis, skippedLocked, waitingReason|null, errorCode|null}], relations: [{serverId, instanceId, relation, kind, blocksTotal, blocksRead, millis, outcome}]|null}`.
- `WarmupReport`: `{generatedAt, exact, servers: [{serverId, name, reachable, physicalMemoryMegabytes, quotaMegabytes, profile, memoryOverrides: [string], restartPending, adviceStale, instances: [InstanceMemory], hugePages: HugePagesInfo}], warmSet: {bytes, fits}}`; `InstanceMemory`: `{instanceId, role, shardGroupId, sharedBuffersBytes, effectiveCacheSizeBytes, maintenanceWorkMemBytes, workMemBytes, shareMegabytes|null, staged: [{setting, current, staged, restartRequired: true}]|null, budgetBytes, warmSetBytes, warmSetExact, fits, buffers: {used, unused, dirty, pinned, averageUsage}|null, residentWarmBytes|null, observedAt|null, postmasterStartedAt, autoPrewarm: {loaded, workerRunning}}`.
- `MemoryAdvice`: `{adviceId, revision, generatedAt, assumptions: {budgetPercent, serverMemoryCeilingPercent, profile}, servers: [{serverId, current: {quotaMegabytes, profile}, proposed: {quotaMegabytes, profile, instances: [{instanceId, shareMegabytes, sharedBuffersBytes, effectiveCacheSizeBytes, maintenanceWorkMemBytes, workMemBytes}]}, calculation: ServerMemoryCalculation, canFit, cannotFit: [{reason, detail}], needsRestart, changes}], summary}`. `cannotFit.reason` is one of `exceeds_physical_memory`, `exceeds_ceiling`, `overcommitted`, `single_instance_too_large`, `unreachable`, `override_present`, `quota_range`.
- `MemoryCalculation`: `{generatedAt, figuresObservedAt, servers: [ServerMemoryCalculation]}`; `ServerMemoryCalculation`: `{serverId, physicalBytes, ceilingPercent, ceilingBytes, now: MemoryFigures, after: MemoryFigures, aboveCeilingNow, refused: [{reason: memory_ceiling_exceeded|memory_overcommitted, detail}], instances: [{instanceId, role, sharedBuffersBytes, backendsBytes, workMemBytes, maxConnections, after: {sharedBuffersBytes, backendsBytes}}]}`; `MemoryFigures`: `{takenBytes, backendsBytes, reserveBytes, leftBytes}`.
- `WarmupDatabase`: `{database, enabled, state, reason|null, installed: [{serverId, instanceId, extension, schema, version, createdBySwitch}], changedAt, changedBy, taskId|null}`.
- `HugePagesInfo`: `{hugePagesSetting, status: on|off|unknown, instances: [{instanceId, neededPages|null, plannedPages|null, plannedSource: scratch|none}], host: {pageSizeKiB, total, free, reserved, surplus}|null, thp: {enabled, defrag}|null, swappiness|null, overcommitMemory|null, overcommitRatio|null, recommendations: [{key, current, recommended, text}], script: {present}}`.
- `ServerWarmupSettings`: `{serverId, budgetPercent|null, readLimitMegabytesPerSecond|null, memoryCeilingPercent|null, updatedAt, updatedBy}`.
- `WalDirectoryState`: `{serverId, walRoot: "/var/lib/kingres/wal", mounted, mountSource|null, filesystemType|null, owner|null, deviceChanged (a warning: the device number differs from the one recorded, which can happen at a reboot and refuses nothing), instances: [{instanceId, walPath, walBytes, linkTarget|null, marker: ok|missing|mismatch|null}], freeBytes|null, neededBytes|null, sameDeviceAsData|null, move: {taskId, phase, instanceId|null, state, pointOfNoReturnPassed}|null}`.

### Problem codes added (all additive)

`warmup_disabled` (409), `warmup_setting_conflict` (422), `warm_budget_exceeded` (409), `table_not_warmable` (409), `newest_not_supported` (409),
`policy_binding_ok` (409), `adopt_stale` (409), `table_not_found` (409, an adopt of a policy whose table is missing), `revision_conflict` (409), `warmup_run_in_progress` (409), `warmup_run_finished` (409), `warmup_no_target` (409),
`extension_untrusted` (409), `warmup_busy` (503 with `Retry-After`: the session cap of an instance or a single-flight reading), `advice_stale` (409), `advice_cannot_fit` (409), `memory_lowering_not_acknowledged` (409), `memory_override_present` (409), `memory_shares_present` (409, from
`updateThisServerSettings`), `memory_change_staged` (409, from `updateThisServerSettings` when a quota change meets a staged change: revert or restart
first), `nothing_staged` (409), `preload_worker_slots` (409, from `setPreloadLibraries` and `checkPreloadLibraries`), `wal_directory_unusable` (409),
`wal_move_system_database` (409), `wal_move_switchover_required` (409), `wal_move_in_progress` (409, from the instance operations of a server whose instance is under a move, section 17), `warmup_database_off` (409), `memory_ceiling_exceeded` (409: the change would
raise the shared buffers of a server above its ceiling; with the figures), `memory_overcommitted` (409: after the change, taken + backends + reserve would
exceed the physical memory of a server and the change raises that sum; with the figures). Existing codes reused: `not_found`, `operation_in_progress`,
`extension_missing`, `validation_failed`, `unsupported_operation`, `server_requirement_missing`. `exceeds_memory` stays what it is, the code of a field
error inside a 422 (K17). Codes of a task's result (`Task.error.code` or a warning of the task, not problem codes): `wal_move_slot_risk`,
`wal_move_rolled_back`, `memory_change_rolled_back` (section 13, step 5), `warmup_install_failed` (with the node).

New members. `TaskKind`: `memory.run`, `memory.apply`, `warmup.install`, `wal.move`. `AlertKind`: `warmTableBelowTarget`, `warmBudgetExceeded`,
`warmupFailing`, `walMoveIncomplete`, `walDirectoryUnrecognised` (section 20). `AuditAction`: the operation ids above that change or run something
(`updateWarmupSettings`, `setServerWarmupSettings`, `setWarmupDatabase`, `putWarmPolicy`, `deleteWarmPolicy`, `adoptWarmPolicy`, `startWarmupRun`,
`pauseWarmupRun`, `resumeWarmupRun`, `applyMemoryAdvice`, `revertStagedMemory`, `pauseAllWarming`, `moveWalDirectory`, `refreshWarmupReport`,
`refreshHostReport`) and the non-operation events `warmupKeeperPass`, `walMoveLocalRecovery` (a server ended a move by itself, section 17),
`warmupExtensionInstalled` and `warmupExtensionRemoved` (one per extension and node that `warmup.install` created or undid, with the database, the schema
and the instance, M12); the audit event of `moveWalDirectory` and of the setup carries the mount source and the mount point of the WAL root (the setup's is
written when the system database exists, at the end of the setup). `AlertSubject` is unchanged: the subjects of section 20 use
its existing segments and put the instance in `aspect`.

**Which tables a policy refuses (`table_not_warmable`).** A view, a foreign table, a sequence, a temporary table, a table of the schemas `kingres`, `kingres_cp`,
`pg_catalog` and `information_schema`, a partition on its own (the parent is warmed), a table whose access method is neither `heap` nor `kingres_columnar`
(the table rule of phase 15, `KE005`), and an unlogged table (`kingres_shard` refuses it as a distributed or reference table; a plain local one has storage, but a crash empties
it and the policy would warm nothing: decided, M21). The rule holds also later: `ALTER TABLE ... SET UNLOGGED` keeps the oid, so the binding stays `ok`, but R1 reads `relpersistence`, and a root or leaf with `relpersistence = 'u'` makes the policy `failed` with `table_not_warmable` at every pass and in the console until the table is logged again (as a change of access method does, section 11). A distributed table, a reference table, a table of a distributed schema, a time-partitioned table
(local, or distributed with user partitions), a columnar table and a ledger table (heap) are accepted.

## 8. Internal API

**Why not only `ApplyLocal`.** `POST /apply` (K8) carries a kind and returns an error and nothing else, which suits writes (a list, a file) and not the
reads that this phase is mostly made of (what exists on the instance, how much of it is in the buffers, what a slice read). The calls below are new entries of
the call table with policy `LeaderOnly`, their own request and response types in `internal/wire`, `strictJSON` input, and no field that carries SQL text or a program
name, and no path except the WAL root of section 17 (which must be `/var/lib/kingres/wal`). The internal protocol version stays 1 (new calls only, as
phase 13 did). The set stays closed because each call has a fixed purpose and a fixed list of statements inside `warmup/local` (the allowed statements of rule 4, a
constant checked by `sqlcheck`); an instance is named by its port and checked against the instances of the server; a table is named by a policy id and its name, the relations are resolved by the server itself, and the server
verifies each relation with R3 before it uses it. `memory.apply` is not a new kind of `ApplyLocal` because it has to return what it staged.

Each call is an entry of `Calls` and of `handled` (K20). **The list of relations never travels over the wire**: the server resolves and keeps it (section 10,
point 1), the leader sends policy ids, options and a cursor, and receives counts, sizes, plan signatures and cursors. So the request bodies stay far below the
limit of 1 MiB whatever the number of leaves, and the leader's `kingresd`, which also renews the lease of the primary beside it, holds no per-relation data.
At most one `inspect` per server runs at a time (single flight on the leader). The leader calls `inspect`, `host/report` and `wal/check` with a `peerclient`
of its own whose `Timeout` is the request's bound plus 10 s (at most 130 s), because the default 30 s is shorter than an exact reading may take (K20);
`slice`, `stop`, `memory/stage` and every `wal/move` call are short (a slice ends by its deadline; a WAL phase is started and then polled, below).

| Call | Policy | Input | Output | Idempotent |
|---|---|---|---|---|
| `POST /warmup/inspect` | `LeaderOnly` | `{databases: [{name, policies: [{policyId, schema, table, options}]}], exact, readBuffers}` | per instance of the server: `{instanceId, port, role, group, inRecovery, postmasterStartedAt, settings: {shared_buffers, effective_cache_size, maintenance_work_mem, work_mem, max_connections, max_worker_processes, huge_pages, huge_pages_status, shared_memory_size_in_huge_pages, block_size} (from pg_settings: setting and unit, never the text of SHOW), staged, extensions: [{database, name, state: installed\|absent\|untrusted, schema\|null, reason\|null, publicExecute}], buffers: summary or null, autoPrewarm: {loaded, workerRunning}, policies: [{policyId, root: {oid, dboid, relkind, signature}\|null, relations, bytes, bytesExact, planSignature, residentBytes\|null, refused: code\|null}]}` | Yes: reads only |
| `POST /warmup/slice` | `LeaderOnly` | `{runId or passId (a pass of the keeper is named by a random 64-bit id that the leader makes when it starts the pass and keeps in memory; it lives only as long as the pass), instanceId, port, deadlineMillis (at most 5000), limits: {readLimit, chunkBlocks, chunkTargetMillis, statementTimeoutMs, lockTimeoutMs}, policies: [{policyId, database, schema, table, options}] (in the order of priority, only those in budget), cursor: {policyId, planSignature, ordinal, block}\|null}` | `{cursor\|null (null: the plan is done), blocksRead, millis, chunks, chunksLocked, chunksTimeout, parked: [policyId], outcomes: [{policyId, ordinal, relation, kind, blocksTotal, blocksRead, outcome}] (at most 64, for the display of a run), stop: reason or null}` | Yes: a slice that is repeated reads the same blocks again (a cost, no harm) |
| `POST /warmup/stop` | `LeaderOnly` | `{runId or passId, or all: true}` | `{}` | Yes: sets a flag that the slice reads before each chunk; the flag is forgotten when the slice ends (`all` is used by `pauseAllWarming` and by a switch going off) |
| `POST /warmup/autoprewarm/stop` | `LeaderOnly` | `{instanceId, port, waitSeconds}` | `{instanceId, outcome: stopped\|noLoadRunning\|notLoaded\|failed, leaderSignalled, workersEnded, detail}` | Yes: it acts only when a worker of the load is seen (two probes), signals the leader that it found and pinned itself and ends the worker by the statement of section 14 (M30), and reads again until none is left or `waitSeconds` pass; a second call finds nothing and answers `noLoadRunning`. It carries no pid and no SQL text from the caller (M25); it uses the reserved third session of the instance |
| `POST /memory/stage` | `LeaderOnly` | `{mode: stage\|revert, adviceRevision (stage only), instances: [{instanceId, port, quotaMegabytes, shareMegabytes or null, profile, custom or null, expectedFingerprint (stage only: of the managed settings and the staged record as the check saw them)}]}` | `{instances: [{instanceId, staged: [{setting, current, staged}], restartRequired}]}`; errors: 422 with a field error `exceeds_memory` and the memory of the machine (K3), `invalid_value`; 409 `advice_stale` when an instance, its settings or its staged record changed since the check (nothing written) | Yes: writes the same staged record (or removes it); **writes no configuration file and sends no signal to the instance** |
| `POST /host/report` | `LeaderOnly` | `{plannedSharedBuffers: [{instanceId, bytes}]}` | the server's part of `HugePagesInfo` (reads `/proc` and `/sys`; `pg_settings` of the running instances; `postgres -C` only on a scratch data directory for the planned numbers, section 16) | Yes: reads only (the scratch directory is its own and is removed) |
| `POST /warmup/install` | `LeaderOnly`, and in `fenceRequired` | `{database, phase: check\|create\|undo, extensions: [pg_prewarm\|pg_buffercache], instanceId, port}` | `{installed: [{extension, schema, version, created}], reason\|null}` | Yes: `check` reads only; `create` creates only what is missing (the schema, the extension, the revoke and grant) and reports what it created; `undo` drops only what this install created (section 14) |
| `POST /wal/check` | `LeaderOnly` | `{directory}` (must be `/var/lib/kingres/wal`) | `{ok, reasons: [{code, text}], warnings, mounted, mountSource, mountPoint, freeBytes, neededBytes, sameDevice, filesystemType, owner}` | Yes: reads only (it opens the root without following links, lists it and probes it with one test file it removes; it changes nothing else) |
| `POST /wal/prepare` | `LeaderOnly`, and in `fenceRequired`; sent only by the step of a `wal.move`, or run locally by the setup or join task of the server | `{}` (the root is fixed) | `{ok, reasons, mountSource, mountPoint, filesystemType, rootMarker}` | Yes: runs the checks of `wal/check` again on its own handle and writes the root marker; a second call finds it prepared and changes nothing. It changes no owner: the package's ownership rule does that (section 17) |
| `POST /wal/move` | `LeaderOnly`, and in `fenceRequired` (every phase that changes something carries the fence header of the task run, as the failover calls do) | `{phase: prepare, stop, copy, swap, start, verify, cleanup, rollback or status; instanceId, port, run}`; **only `prepare` carries `directory`**: every later phase reads the target from the state file and accepts no path | `{phase, state, detail, pointOfNoReturnPassed}` at once; a phase that takes time (stop, copy, start) runs in a goroutine of the server's `kingresd` and the leader polls with `status` every 2 s | Yes, by the state file of section 17: every phase inspects what exists and does only what the state says is missing |

The tasks and the keeper use these calls through `peerclient.Do` from the leader. The leader reaches its own server in-process, as `ApplyLocal` does for the
leader's own part.

## 9. Tasks

Four new members of `TaskKind`: `memory.run` (a run that an administrator or an operator starts), `memory.apply`, `warmup.install` (the install of
the two extensions when Warm-up is switched on for a database, M12, section 14) and `wal.move`. **A pass of the keeper is not a task** (section 12): it
is work of the keeper's scheduler job on the leader, bounded by the leader's term, with its progress in `warm_observed`. That keeps the task list and the
audit free of a row per pass, keeps the keeper independent of a paused or running manual run, and keeps the engine's poll loop out of it. `memory.run`
and `warmup.install` take part in no exclusion trigger; `wal.move` and `memory.apply` do (section 5, K21). No existing task kind is changed except that
the `ActiveFor` lists of `preload.update`, `config.apply` and `config.restart` (`ext_preload.go` `PreparePreloadUpdate`) gain `memory.apply`, and
`preloadHazardKinds` gains `wal.move`. **The engine is not changed (M13).**

**How the tasks run, and why they cannot hold up the cluster (K9).** The leader's engine has one poll loop that runs one claimed task to its end before it
claims the next, and it claims any `pending` task. So:

1. **Every task of the phase is started by `SubmitHeld`** (which creates the task and claims it under the engine's `claimMu`, so the poll loop cannot take
   it in between, K9) and run with the returned function in a goroutine of its own, never through the poll loop. A run of an hour does not hold any other
   task, and a start never races the loop.
2. **A task that the poll loop claims must not run long there.** The phase's goroutine passes a marker in the context it gives to the run function
   (`warmup.detached`; the step's context is derived from it, K9). A long step that finds no marker was claimed by the poll loop (after a change of the
   leader, after a restart of the leader's `kingresd`, or by the race of point 3) and does only a short thing, within one second:
   - **`memory.run` pauses itself** (M13): `task.Pause` with the note "taken over by the task engine's poll loop; resume to continue" (it does not claim a
     change of the leader, which may not be the cause), `warm_run.pause_reason = claimedByLoop`, and every item that was `running` becomes `interrupted`
     (so the keeper does not skip those instances, section 12). The work on the servers stops by itself (a slice ends by its deadline). The run stays
     paused until an operator clicks **Resume** (`resumeWarmupRun`), and continues at the cursor of each instance (`warm_run_item.cursor`); a paused run
     ends canceled after `limits.maxPauseMinutes`, ended by the keeper's tick or, when the keeper is dormant, by the term hook below.
   - **`wal.move` is not left waiting for a person**, because a move that waits is an instance that may be down (M13 is about the manual run only; the
     move is settled by what is safe). Its step, claimed by the loop, pauses itself with `pause_reason = claimedByLoop` exactly as above, and the phase's
     **term hook** (a goroutine that the warm-up wiring starts at every term of the leader, not a scheduler job and not gated by a switch, because it only
     finishes what an administrator started) resumes every move paused for that reason or for `serverUnreachable` once its server answers (the reason is
     kept in the move's state file and in the task's note, section 17): `Resume`, then `RunNowID` in a goroutine with the marker, every 10 seconds until
     the move runs in a goroutine of its own. A move paused for another reason waits for an operator. Meanwhile the server keeps its instance safe by itself (section 17: a phase ends at its
     boundary, and after `orphanMinutes` without a call the server brings the move to a safe end), and a paused move does not hold a failover (section 5).
   - `memory.apply` and `warmup.install` have only short steps and run to their end wherever they are claimed.
   **[Needs verification]** by a unit test of the engine (T-E1): a value in the context given to the run function of `SubmitHeld` and to `RunNow`
   reaches `Step.Run`, and a task claimed by `RunOnce` has none.
3. **The resume races the poll loop, and the engine has no held resume.** `Resume` makes the task `pending`; between that commit and the `ClaimID` of
   `RunNowID` the loop can take it (K9). The window is one round trip to the system database against a loop that claims every 2 seconds, so it is rare,
   but it is real, and nothing in the engine closes it without a change: the guard of a task (`GuardKey`) keeps every claimer away, `ClaimID` included.
   **Decided (M16): the engine stays unchanged and the resume is retried automatically.** The step that the loop took pauses again (point 2) with the
   note above; `resumeWarmupRun` checks the task ten seconds after its resume and, when it was paused again for that reason, resumes it once more (at
   most three times, then the page says so); the term hook does the same for a move. The extra pause is shown on the page. **The cost:** an occasional
   delay of some seconds before a resumed run or move goes on. (The alternative that was not chosen: a held resume in the engine, `Resume` and `ClaimID`
   under `claimMu`.)
4. **Cancel works inside a step.** Each kind has a `Cancellable` (without it the engine ignores `Interruptible`, K9): `memory.run` always; `memory.apply`
   before its first stage step; `warmup.install` before its first create step; `wal.move` until the stop of its first instance has been requested. Every
   waiting or slicing step is `Interruptible`.
5. **A switch stops starting, never finishing** (rules 1 and 2). `memory.run` reads the switch at its start and in every slice and ends canceled when it
   reads off (a run only reads; ending it leaves nothing half-done); a read that fails makes it give way and wait. `memory.apply`, `warmup.install` and
   `wal.move` read the switch **only in their `Prepare*`**; once submitted, no step of theirs tests it, and switching off neither cancels nor pauses them:
   `memory.apply` finishes staging (or is reverted by an administrator), `warmup.install` finishes or is undone (never half on), and `wal.move` is brought
   to its end or to its rollback by the rules of section 17. Their pages, their resume and their cancel stay reachable while the feature is off (section
   18).

| Kind | Subject (type, id) | Started by | Steps | Interruptible | Cancel | Claimed by the poll loop |
|---|---|---|---|---|---|---|
| `memory.run` (one run) | `warmup`, `run` | `startWarmupRun` | `Plan the run`; `Warm` (one step: every server of the scope at once, each in a goroutine of the step, and inside a server its instances one after the other in the order standbys first, then primaries, the map group last; the progress of each instance is its `warm_run_item` with a cursor); `Record the run` | `Warm` | accepted at any time; ends within one slice; nothing to undo | pauses itself; resumed by one click (M13) |
| `memory.apply` | `memory`, `apply` | `applyMemoryAdvice`, `revertStagedMemory` | `Check the plan on server <id>` per server (with the calculator, section 13); `Stage the memory settings on server <id>` per server (`POST /memory/stage`); `Record` | the check steps | accepted before the first stage step; after it the task rolls forward (a stage is idempotent) | runs to its end (short steps) |
| `warmup.install` | `warmup`, `database:<name>` | `setWarmupDatabase` with `enabled: true` | section 14, "Switching Warm-up on for a database" | the check steps | accepted before the first create step; after it a failure or a cancel undoes what this task created (`OnFail`) and the database stays off | runs to its end (short steps) |
| `wal.move` | `walmove`, `<serverId>` (not `server`, which a failover of the server uses, K21) | `moveWalDirectory` | section 17 | the waits | accepted until the stop of the first instance is requested; after it the task is `Committed` (a cancel pauses it and the move is brought to a safe end, section 17; the cancel of a paused move of a server that is gone ends it, section 17) | pauses itself; resumed by the term hook, no click needed |

**The subjects.** A subject of type `warmup` is used by no operation of an administrator (they use `server`, `cluster`, `database`, `table`, `config`,
`extension`, ...), so a run never makes an operation of an administrator wait or be refused with `ErrSubjectBusy`. The subject `warmup/run` allows one
manual run at a time; a second start is refused with `warmup_run_in_progress`. A manual run and the keeper do not meet: the keeper does not start a pass on
an instance that has a `running` item of an unfinished run (an `interrupted` item does not hold it), and a run that starts stops the keeper's passes on the
instances of its scope at their next slice (an in-memory signal on the leader). A paused run holds no instance, and lasts at most
`limits.maxPauseMinutes` (default 240): after that it ends `canceled` with the detail "paused for too long", and the Overview shows every paused run with
its age. `memory.apply` has its own subject and is refused beside `preload.update`, `config.apply` and `config.restart`, which write the same local
settings. `warmup.install` is refused beside an `extension.*` task of the same database (`ActiveFor`). `wal.move` uses the subject `walmove/<serverId>`, a type
of its own: the subject `server/<id>` is the one of a failover of the server, and the unique index of the engine counts a paused task, so a move with
that subject would refuse every failover of its server while it exists (K21); with its own type the subject only keeps two moves of one server apart. What keeps a move apart from a failover, a rebalance, an instance operation, a removal of the server
and a preload change is the exclusion triggers of section 5 (the database's own check, under `lock_operations`), the guard of the instances under a move
(section 17) and, in Go, `preloadHazardKinds`.

**What the steps do when a reason to give way holds** (rule 6, detail text for the operator): the step does not fail and does not pause the task; the
goroutine of that server sets the `waiting_reason` of its item and sleeps one second at a time (the step is `Interruptible`, so a cancel ends it); after
`limits.maxWaitMinutes` of continuous waiting the item is `skipped` and that server's goroutine goes on with its next instance. A run is not skipped
silently: it records `partial` and the page says which instances were skipped and why.

**What a failed step leaves behind.** Warming has no effect to undo: pages that were read stay in the buffers and are evicted by the normal rules. A failed
instance leaves its item `failed` with the error code (a fixed key, never the text of PostgreSQL: the rule of `api/README.md` for texts), and nothing else.
`memory.apply` after a failed stage step leaves the servers it did stage with the staged records (each is valid on its own and changes nothing until a
restart) and the others without; the page shows both, and the task can be run again (idempotent) or the staged records reverted. `warmup.install` undoes
what it created. `wal.move` is the only task with a state that needs recovery (section 17).

## 10. The chunk: how a relation is warmed on an instance

The server-side loop (`warmup/local`, answering `POST /warmup/slice`) is deliberately small; it decides nothing about what to warm, only how.

1. **Slice and plan.** A slice is a call of at most `deadlineMillis` (`limits.sliceMillis`, default 1000 ms, at most 5000). The leader sends the ids of
   the policies that are in budget on the instance, their options and the **cursor** of the instance (`{policyId, planSignature, ordinal, block}`); the
   **server** resolves the relations (R1, R2, R2b), orders them (point 7) and works from the cursor until the deadline, a stop flag (`POST /warmup/stop`,
   read before every chunk) or the end of the plan. It returns the new cursor and the counters, not the list of relations: the plan never travels over
   the wire, so neither the body limit of an internal call nor the memory of the leader's `kingresd` grows with the number of leaves (K20). When the plan
   signature of a policy differs from the cursor's (a partition came or went), the server starts that policy again from its first relation (the cost is a
   read of what is already resident, no harm). The server keeps the resolved plan of an instance for the length of a slice sequence only. The leader loops,
   so after a leader's death a server stops by itself within one slice (no orphan worker, no lease to expire).
2. **Sessions.** Two kinds, both with `search_path = pg_catalog` forced in the startup parameters (K11, K18), `default_transaction_read_only = on`,
   `idle_in_transaction_session_timeout = 5s` and `lock_timeout = <lockTimeoutMs>`:
   - the **chunk session** (`application_name = kingres-warmup`, `statement_timeout = <chunkStatementTimeoutMs>`); only one relation of an instance is
     warmed at a time, so one chunk session per instance is enough: it is closed and opened in the next database when the plan moves to another
     database, after 1000 relations (so its relation cache stays small), and after 10 seconds without a chunk;
   - the **reading session** (`application_name = kingres-warmup-read`, `statement_timeout = <keeper.bufferReadTimeoutSeconds>`), opened for one inspect
     and closed after it; it runs R1, R2, R2b, the batched sizes of R4, R5 and R6. A reading that can take seconds (R5 on a large pool, the sizes of many
     leaves) therefore has its own limit and never shares the one-second ceiling of a chunk; it takes no relation lock that a user could wait for beyond
     `lock_timeout` (the sizes) or none at all (R5, R6).
   **At most two sessions of the phase per instance at any time**, one of each kind, enforced by a semaphore in `warmup/local` that every call shares
   (slice, inspect, report, preview, advice, the light probe); a call that cannot get its session within its own deadline answers `warmup_busy` and the
   leader retries at the next tick or tells the caller (503 with `Retry-After`). **One more session is reserved for the stop of M25** (section 14), outside that semaphore and used by nothing else, so the stop is never answered `warmup_busy` because an inspect or a report holds the other two (test T-A8). The sessions therefore take at most three of the instance's
   `max_connections`; a dedicated role, which M26 did not choose, could not take the slots reserved for superusers either (with the service role, which is
   a superuser, they can, and the cap is what bounds it). An idle session in a database makes a `DROP DATABASE` by SQL (without `FORCE`) fail; the
   10-second idle close keeps that window short, and the console's own drop uses `FORCE` (it is not affected).
   This needs one small addition to `cluster.Service`: a variant `ServiceConnAtApp` of `ServiceConnAt` that takes the application name, the role and extra
   startup parameters (the existing function fixes `application_name = kingresd`) and keeps `SafeSession`.
2a. **The trust check of the two extensions, before anything of them is used** (K18; the project's protection of its own extensions, applied to these
   two). At the start of each inspect and each slice, per database, the session runs `extguard.Verify(ctx, conn, "pg_prewarm")` and, in the reading
   database, `extguard.Verify(ctx, conn, "pg_buffercache")` with a `Guard` for that inspect or slice (never cached longer). `Absent` is
   `extension_missing`; `Untrusted` is `extension_untrusted` (the reason names the failed check) and **nothing of that extension is read or called** in
   that database: the table is `failed` with that code for the pass and the page says what the administrator can do. `Installed` gives the schema, which
   is the only schema the statements of the phase name for that extension. The rule that follows: an installation in a schema that users can write (for
   example `public`, which the database owner owns) is refused by the check; the automatic install when Warm-up is switched on for a database (M12,
   section 14) creates them in the schema `kingres_warmup`, which passes it, and revokes from PUBLIC the functions that a user could otherwise call.
   Every statement of the phase names every object with its schema (`pg_catalog.` for the catalogs and functions of PostgreSQL, the verified schema for the
   two extensions) and casts every argument to its type, so it runs the same under the forced search path; the temporary schema is never searched for a
   function, and the sessions are read-only and create no temporary table, so it holds no relation either.
3. **Before a relation.** R3 (the relation is still attached under the root and the root is still the table of the policy); the size R4
   (`pg_catalog.pg_relation_size`, which takes the `AccessShareLock` of P1 for the moment it needs and honours `lock_timeout`, so a size that cannot be read
   is `locked` like a chunk); `endBlock = min(plan.endBlock, size - 1)`. A relation of size 0 is `done`.
4. **A chunk.** The statement of rule 5 for `[block, min(block + n - 1, endBlock)]` with `n` from the slice controller (the target of a chunk is
   `limits.chunkTargetMillis`, default 100 ms: below the 200 ms with which the product's own online operations ask for their locks and retry,
   `kingres_shard.rebuild_lock_timeout` and the storage task, so that one of their tries that meets a chunk usually still gets its lock). After it the
   token bucket sleeps until `bytesSinceStart <= readLimit x elapsed` (the limit counts bytes of blocks asked, which is an upper bound of the bytes read
   from disk: blocks that were already resident cost nothing but are counted, so the limit is safe and the run is slower than the disk when the table is
   mostly warm: a deliberate choice, **[Recommendation]** O9).
5. **Outcomes of a chunk.** `ok` (the number returned by `pg_prewarm` is the blocks it passed; it is not the blocks it read from disk: a resident block is
   passed too); `locked` (55P03): **the whole table is parked** on that instance, every relation of the policy, for the back-off of rule 5 point 4, and
   the loop goes on with another policy only, so a DDL statement that walks the leaves of a partitioned table (it takes `ACCESS EXCLUSIVE` on the root and
   then on each leaf) meets at most the one chunk it found and not one chunk per leaf; `timeout` (57014 by `statement_timeout`): the chunk overran the
   ceiling, which means the storage is slow at that moment (a read or the write of a dirty victim, below), so **the pass of the instance stops** with
   `waiting: storage slow` until the next slice sequence, with the chunk halved; `conflict` (a recovery conflict: 40001, 40P01, or 57014 together with a
   standby); `changed` (R3 fails, or 22023 on the first or last block and a new R4 shows the relation shrank: the plan is made again); `failed` (anything
   else: the connection is dropped and re-opened once; a second failure ends the instance's part of the run or pass); `gaveWay` (the stop flag).
6. **What does not happen.** No retry loop on `locked` inside the slice, no second chunk session, no `pg_terminate_backend` or `pg_cancel_backend` (the stop action of M25, section 14, is the one exception) of
   anyone, no `SET` of a session parameter that a user session could see, no statement outside the allowed list (rule 4).
7. **Order inside an instance.** The server orders the plan the same way every time for the same catalog (so the cursor stays valid): policies by
   priority (highest first, then `id`); inside a policy, **indexes first, then the heap, then the TOAST relation** (an index is read by every probe and is
   usually the smaller; **[Recommendation]** O10), and inside each group the leaves **newest partition first** when the table is range-partitioned and the
   rest by OID; blocks inside a relation in ascending order.

**What the ceiling of a chunk is, exactly.** `statement_timeout` ends a chunk at the next check for interrupts. A wait for a read is such a check, so a
slow read does not hold the lock beyond the ceiling. But a chunk that reads into a full pool must take victim buffers, and when a victim is dirty the
warming backend writes it out itself, after flushing the WAL up to that page; those writes are not interrupted. So the bound of rule 5 is **the ceiling
plus the write that is in flight when it is reached**, and on a storage device that stalls it is the device's time. Warming therefore also makes its
backend write other relations' dirty pages (rule 4). E7 runs on a throttled device with a dirty pool to measure it, and the `timeout` outcome above stops
the pass instead of going on.

## 11. Resolving the relations of a table on an instance

Done **now**, on each instance, at the start of every pass and every run, never from a stored list of relations. It needs no knowledge of sharding: on every node a distributed table
is an ordinary partitioned table whose attached partitions are exactly the buckets the node owns (K12), so the node's own `pg_inherits` is the truth and a bucket that arrived or left is
found without a hook of its own. The sessions have `search_path = pg_catalog` forced (K18); every name is compared as text, nothing is resolved through a path, and every object a statement
uses is named with its schema and every parameter cast to its type, as written below (section 10, point 2a). R1 to R2b, the batched R4, R5 and R6 run in the reading session; R3, the single
R4 and the chunks in the chunk session. The relations are resolved **on the server**, which keeps the list; the leader receives counts, sizes and a plan
signature per policy (section 10, point 1).

**R1 (the root)**, in the database of the policy:

```sql
SELECT c.oid, d.oid AS dboid, c.relkind,
       (SELECT pg_catalog.md5(pg_catalog.string_agg(a.attname::pg_catalog.text || ':' || a.atttypid::pg_catalog.regtype::pg_catalog.text,
                                                    ','::pg_catalog.text ORDER BY a.attnum))
          FROM pg_catalog.pg_attribute a
         WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped) AS signature
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
JOIN pg_catalog.pg_database d ON d.datname = pg_catalog.current_database()
WHERE n.nspname = $1::pg_catalog.name AND c.relname = $2::pg_catalog.name
  AND c.relkind IN ('r'::pg_catalog."char", 'p'::pg_catalog."char") AND NOT c.relispartition
```

The operators are written plainly: every operand has a type of `pg_catalog` and the search path is forced to `pg_catalog` (K18), which is the only schema
searched for an operator, so they resolve to the built-in ones; `sqlcheck` (rule 4) refuses a statement of the phase that names a function, a relation or
a type without its schema. No row: the table does not exist on this instance. On the anchor that is `tableMissing`; on any other instance it is `absent` (a plain table of a sharded database, a table of a distributed schema
that lives on another group: the state is not an error and the instance has nothing to warm for it).

**R2 (the tree)**: a recursive query on `pg_inherits` from the root. It takes **no relation lock**: `pg_partition_tree` would lock every partition and is never
used (P10); `to_regclass` is not used, because the name is compared in SQL; and the bound of a partition is deparsed with `pg_get_expr(..., 0)`, which opens no
relation, and only when the policy has `newestPartitions` and the parent is range-partitioned (P15). A partition whose detach is pending is left out
(`inhdetachpending`, P15):

```sql
WITH RECURSIVE tree(oid, parent, depth) AS (
    SELECT $1::pg_catalog.oid, NULL::pg_catalog.oid, 0
  UNION ALL
    SELECT i.inhrelid, i.inhparent, t.depth + 1
    FROM pg_catalog.pg_inherits i JOIN tree t ON i.inhparent = t.oid
    JOIN pg_catalog.pg_class pc ON pc.oid = i.inhrelid AND pc.relispartition
    WHERE NOT i.inhdetachpending)
SELECT t.oid, t.parent, t.depth, c.relname, n.nspname, c.relkind, c.relpersistence, c.relpages,
       c.reltoastrelid, pg_catalog.pg_relation_filenode(c.oid::pg_catalog.regclass) AS filenode,
       COALESCE(NULLIF(c.reltablespace, 0::pg_catalog.oid), d.dattablespace) AS tablespace, am.amname,
       CASE WHEN $2::pg_catalog.bool AND pp.partstrat = 'r'::pg_catalog."char"
            THEN pg_catalog.pg_get_expr(c.relpartbound, 0::pg_catalog.oid) END AS bound,
       pp.partstrat AS parent_strategy
FROM tree t
JOIN pg_catalog.pg_class c ON c.oid = t.oid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
JOIN pg_catalog.pg_database d ON d.datname = pg_catalog.current_database()
LEFT JOIN pg_catalog.pg_am am ON am.oid = c.relam
LEFT JOIN pg_catalog.pg_partitioned_table pp ON pp.partrelid = t.parent
```

(`$2` is true when the policy has `newestPartitions`.) The **leaves** are the rows with `relkind IN ('r', 'm')` that have no child in the result (`relkind = 'p'` rows are intermediate and are never passed to
`pg_prewarm`, P5). A leaf of another access method than `heap` or `kingres_columnar` makes the policy `failed` with `table_not_warmable`, and so does a root or leaf with `relpersistence = 'u'` (an unlogged table, M21, also one made unlogged after the policy) (phase 15 refuses them
at distribution; a table can still be given one afterwards by SQL, and the pass says so instead of warming it). **[Needs verification]** (test R-2), on both
majors: that the query takes no relation lock (the `pg_locks` of the session during the query list only the locks of the catalogs it reads), and that
`pg_get_expr(c.relpartbound, 0)` gives the same text as `pg_get_expr(c.relpartbound, c.oid)` for the range bounds of the key types of section 11
("Newest N"). If the second fails, the bound is read as `pg_catalog.pg_get_expr(c.relpartbound, c.oid)` for the range leaves only, in the reading session under
its `lock_timeout`, one statement per parent, and a leaf whose lock is not granted is planned without its order for that pass.

**R2b (indexes and TOAST of the leaves)**, when the options ask for them:

```sql
SELECT i.indrelid, i.indexrelid, ci.relname, ci.relpages, pg_catalog.pg_relation_filenode(ci.oid::pg_catalog.regclass) AS filenode
FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class ci ON ci.oid = i.indexrelid
WHERE i.indrelid = ANY ($1::pg_catalog.oid[]) AND i.indisvalid AND ci.relkind = 'i'::pg_catalog."char"
```

with `$1` the leaves and, for TOAST, the `reltoastrelid` of the leaves (the toast table is warmed as a heap and its own index through the same query). A partitioned index (`relkind = 'I'`) has no storage and is
excluded by `ci.relkind = 'i'`; an invalid or half-built index (`CREATE INDEX CONCURRENTLY` in progress) is left out.

**R3 (is this relation still attached)**, before each relation and every 10 seconds inside one:

```sql
WITH RECURSIVE up(oid) AS (
    SELECT $1::pg_catalog.oid
  UNION ALL
    SELECT i.inhparent FROM pg_catalog.pg_inherits i JOIN up ON i.inhrelid = up.oid WHERE NOT i.inhdetachpending)
SELECT EXISTS (SELECT 1 FROM up WHERE oid = $2::pg_catalog.oid)
   AND EXISTS (SELECT 1 FROM pg_catalog.pg_class WHERE oid = $1::pg_catalog.oid) AS attached
```

for a leaf (`$2` the root), and for an index or a TOAST relation the same on its `indrelid` / owner, plus a comparison of the root's `oid` with R1. A
partition whose `DETACH ... CONCURRENTLY` has begun is no longer attached for the phase.

**R4 (size)**: `SELECT pg_catalog.pg_relation_size($1::pg_catalog.oid::pg_catalog.regclass, 'main'::pg_catalog.text) / $2::pg_catalog.int8` with `$2` the block
size read once from `pg_catalog.pg_settings` (null when the relation is gone). `pg_relation_size` opens each relation under `ACCESS SHARE` for a moment,
so the sizes are not read for every relation at every pass: a size read within the last `bufferReadIntervalSeconds` is reused, the others are read in
batches of 100 OIDs per statement in the reading session (its `lock_timeout` for each relation's moment of `ACCESS SHARE`, its longer `statement_timeout` for the
statement); a batch that times out falls back to `relpages * block_size` for that batch and the report marks it `expectedExact: false` (a table that was never
analysed has `relpages = 0`, so an estimate is shown as an estimate and is never used to refuse a policy by itself: a refusal needs `expectedExact` or an estimate above the budget by more than 20 percent).

**R5 (residency, exact)**, once per instance for all the databases of the policies, in the reading session of the **reading database** of the instance, the
one database where `pg_buffercache` is installed for the phase (section 14, "Who may call what"; it must pass the trust check of section 10; `<bc>` is its
verified schema, quoted):

```sql
SELECT reldatabase, reltablespace, relfilenode, pg_catalog.count(*) AS buffers,
       pg_catalog.count(*) FILTER (WHERE isdirty) AS dirty
FROM <bc>.pg_buffercache
WHERE reldatabase = ANY ($1::pg_catalog.oid[]) AND relforknumber = 0::pg_catalog.int2
GROUP BY reldatabase, reltablespace, relfilenode
```

The result is one row per relation that has buffers; the leader (or `warmup/local`) joins it to the filenodes of R2 and sums per policy. `resident_bytes = buffers * block_size`. The cost is P8: one pass over all
buffer headers with a header lock each, a private allocation of `NBuffers x 40 bytes` in 18, **and a temporary file**: the view is a function scan, and
the executor puts every row of the function into a tuplestore of `work_mem` and writes the rest to a temporary file (about 8 million rows at 64 GiB of
shared buffers, of the order of half a gigabyte, computed and not measured; in 19 the private array is gone and the spill stays). The reading session sets
nothing that would hide it: `temp_file_limit` is reported with the reading, and E4 measures the temporary bytes. It runs under
`keeper.bufferReadTimeoutSeconds` (default 60 s), and a reading that is cut is reported as not made (the figures keep their older `observedAt`), never as a
partial figure. How often it runs is section 12 (an interval with a floor per GiB of shared buffers, single flight per instance and one instance per
server at a time); the measurement of task 21 sets the real figure (section 24).
**R6 (totals, cheap)**: `SELECT * FROM <bc>.pg_buffercache_summary()` and `SELECT * FROM <bc>.pg_buffercache_usage_counts()` (P8: no header lock) are read
with every light probe and shown on the server page; they say how full and how hot the pool is, not what is in it.

**R7 (the trigger of a reading, M32)**, in the database of the policies, as the service role in the session kind of the report (within the cap of two;
when the cap is taken, R7 is skipped for that round and nothing is lost): R1 for the policies of that database (no relation lock, R-2) joined on its
leaves with `pg_catalog.pg_statio_all_tables`, giving per policy the sum of `heap_blks_read + coalesce(idx_blks_read, 0) + coalesce(toast_blks_read, 0) +
coalesce(tidx_blks_read, 0)` (the blocks read from outside the shared buffers, by any session; the `_all_` view, because the `_user_` one leaves out TOAST,
P14). The server keeps one number per policy and instance in memory, the **baseline**, taken right after each exact reading and at the end of each pass
of the keeper on that instance (so the keeper's own reads never count, whatever P14 shows), and taken again when a sum is smaller than the baseline (a
crash or `pg_stat_reset` reset the counters) or the server restarted. **What it is used for, and nothing else:** when, for a policy that the last exact
reading found at its target, the blocks read since the baseline exceed `keeper.lossTriggerPercent` of the policy's expected blocks on that instance,
the next exact reading of that instance (R5) becomes due now, still under the floor of its interval and single flight (section 12). The sum is never
shown, stored, sent to the console or used as a share: the console shows only what R5 read (rule 9). The statement is in the closed list (rule 4).

**Budget figures** use `pg_catalog.pg_settings.setting` with its `unit` (`shared_buffers` is in blocks of `block_size`), never the text of `SHOW`.

**What is chosen per kind of table** (all by R1 to R2b, the differences are in the options and the order only):

| Kind | What R1 and R2 find on an instance | Note |
|---|---|---|
| Hash-distributed table | The root (partitioned by hash) and a leaf `<table>_bNNNN` per bucket the node's group owns | The expected size differs per instance and changes at a bucket move |
| User-partitioned distributed table | The root, bucket partitions (partitioned) and leaves `<partition>_bNNNN` | "Newest N" counts user partitions, section 12 |
| Reference table | The root as an ordinary table, whole | Warmed on every instance |
| Table of a distributed schema | The whole table on the group that holds the schema, an empty shell elsewhere | The shells are tiny; the instance shows `warm` with a tiny expected size, and the console shows the instance that holds the data |
| Plain local table | On the map group primary and its standbys; `absent` elsewhere | |
| Time-partitioned table | The root and the partitions that exist now; a new partition is found at the next pass (event `newPartition`) | "Newest N" |
| Columnar table | The leaf with access method `kingres_columnar`; the main fork holds every column, so the size counted is the whole table | **[Needs verification]** T-C1 (K13): the columnar scan reads through the buffer manager and finds the warmed stripes as `shared hit` |
| Ledger table and its history table | Ordinary heap tables | |
| Shadows (`kingres_shadow_<oid>`) and orphans (`kingres.orphan_*`) | Not under the root: never found | Excluded by construction, not by a filter on names; a test lists them in the instance and asserts none is planned |

**"Newest N partitions".** Among the leaves whose parent has `partstrat = 'r'` (range), the order is by the lower bound, taken from the text of `bound` (`FOR VALUES FROM ('2026-11-01') TO (...)`),
parsed in Go for the key types `date`, `timestamp`, `timestamptz`, `int2`, `int4` and `int8` (the type comes from `pg_partitioned_table`/`pg_attribute` of the parent); the N leaves with the highest lower bounds are
kept **per distinct bound** (so in a distributed table the same user partition on every bucket counts as one), the default partition is always kept, and the others are not planned. A table whose range key has more than
one column, another type, or a list/hash partitioning at the user level is refused with `newest_not_supported` when `newestPartitions` is set (**[Recommendation]** O11: refusing is safer than guessing an order).
When a new partition arrives the N newest move: the old ones are no longer planned and are not evicted (rule 7).

## 12. The keeper

**The job.** `warmup.keeper` is a job of the manager leader's scheduler (K10), dormant unless `enabled && keeper.enabled` (rule 1, point 2), with
`Every = keeper.probeSeconds` (10..600, default 30, provisional). A run of the job is one **tick**; a tick is cheap and returns within seconds. A **pass of
an instance** is what a tick starts: a goroutine of the leader, bounded by the term's context (so it ends when this server stops being the leader) and by
`keeper.maxPassMinutes`, that works through the instance's policies in slices (section 10) and keeps its cursor and its result in `warm_observed`. It is
not a task (section 9). At most one pass per server runs at a time, and a server's passes go through its instances one after the other. The tick passes
its context to every call it makes and returns `ErrDeposed` only from the term's `Guard` (a job that returns it ends every job of the term, K10).

**A tick** (in the order of cost):

1. Read the settings (fresh, rule 1: when they say off the tick returns, calls `Reconcile`, and the passes of the term are stopped; when they cannot be
   read the tick does nothing else and the loop, the passes and the alerts stay), the policies, the databases that have Warm-up switched on (M12) and
   `warm_observed` from the system database (one statement each). With no enabled policy the tick returns. The tick also ends the manual runs whose pause
   is older than `limits.maxPauseMinutes` (section 9), so that a run that paused itself is not left for ever.
2. **Events.** For each instance of a policy's scope, the **light probe** (`POST /warmup/inspect` with `readBuffers: false` and no tables:
   `pg_catalog.pg_is_in_recovery()`, `pg_catalog.pg_postmaster_start_time()`, R6 where `pg_buffercache` passed the trust check, and the autoprewarm worker
   test) is compared with the last probe kept in memory of the leader:
   - **start**: the postmaster start time is newer than the last one seen (an instance that restarted or started);
   - **promotion**: `inRecovery` went from true to false;
   - **moveEnd**: a task of the kinds `rebalance` (which also carries the drain of a server: there is no drain kind, K17), `bucket.split`, `schema.move`,
     `server.remove`, `table.distribute`, `table.undistribute` or `table.alter` ended since the last tick (read from `kingres_cp.task`) for a database that
     has a policy;
   - **newPartition**: a task `partition.maintain` ended since the last tick with a created partition for a table of a policy, or the plan signature that
     the server returns for the table (section 10) differs at the next pass (so a partition made by SQL is found within one `intervalSeconds`).
   Each event is a switch (`keeper.events.*`); an event that is off is not looked for. A new instance (first seen) counts as a start. A database that
   answers `3D000` (it does not exist) is not probed again until its policies change; the drop of a database by the console removes its policies (section 5).
3. **Is a pass due?** An instance is due when `now >= next_pass_not_before` **and** one of: an event happened and `afterStartDelaySeconds` has passed since
   the start; or `intervalSeconds` passed since its last pass; or the last exact reading (below) showed a policy below `targetPercent - hysteresisPercent`.
   The instance is not due while the hours window is closed, while the autoprewarm worker runs on it (section 14), while it is not reachable, while a
   manual run works on it (section 9), or while its re-warm allowance of the hour is spent (below). An event pass may pre-empt an interval pass of the same
   server: the interval pass stops at its next slice and keeps its cursor.
4. **Start.** Each due instance gets a pass goroutine (one per server at a time). The tick does not wait for the passes.

**What a pass does on an instance:**

1. **Sizes and plan signature** (`inspect` with the tables of the policies): per policy, the server resolves the relations (R1, R2, R2b), counts them and
   sums their sizes (R4 for the relations whose size was not read in the last `bufferReadIntervalSeconds`, `relpages` for the others, marked so), and returns
   per policy `{relations, bytes, bytesExact, planSignature}`, not the list (the plan stays on the server, section 10). A policy with more relations
   on the instance than `limits.maxRelationsPerPolicy` (default 20 000) is `failed` with `table_not_warmable` and the figure. The binding check on the
   anchor (`tableMissing`, `tableChanged`: no plan, state written). A policy is **applicable** when its `binding` is `ok` and the table is found here; a
   standby only when the policy or the cluster says `standbys`, and the standby of a group that holds a database with durability `syncApply` only when
   `keeper.warmSyncApplyStandbys` is on (default off: a chunk on such a standby delays replay, and replay is what the commits of that database wait for).
2. **Budget** (section 13): the policies in the order of priority (highest first, then `id`); each takes its whole size from the remaining budget of the
   **running** pool, or is `overBudget` and is not planned. **No call evicts a page**: a policy that does not fit is not warmed, whatever fits behind it is,
   and the state with the figures is written (what reading into a full pool displaces is rule 7).
3. **Residency.** When an exact reading is due (below) R5 runs once for the instance. The share of a policy is `resident / expected`; below
   `targetPercent - hysteresisPercent` it needs warming and **only the relations below their own target are planned** (a relation whose share is at least
   the policy's target is skipped, which also avoids the usage-count increase of P3 for what is already warm).
4. **Warm** in slices (section 10): the leader sends the ids of the policies in budget, their options and the cursor; the server plans and works from the
   cursor; the leader gives way (rule 6) before every slice, until the plan is done, the budget of the pass is spent, or the re-warm allowance is spent.
5. **Record.** An exact reading after the pass when one is due (so that the page shows the result, not the intention), `warm_observed` rewritten (the
   cursor cleared or kept), `consecutive_failures` reset or raised, `next_pass_not_before` set, and the audit event `warmupKeeperPass` when the pass read
   at least one block.

**The budget of one pass.** A pass reads at most `readLimit x passSeconds` where `passSeconds` is a cap of `keeper.maxPassMinutes` (5..720, default 60);
the rest waits for the next pass, which starts at the cursor. This keeps one cold table of terabytes from holding the server's passes for a day; the state
`warming` with the progress is shown.

**The re-warm allowance (rule 7: the keeper must not fight the workload without end).** When the other tables need more than the rest of the pool, pages of
a warm table fall out, the keeper reads them back, and they fall out again. Each instance has an allowance of bytes that the keeper may read for policies
that were already at their target once (`keeper.maxRewarmMegabytesPerHour`, default 4096, provisional, 0 means no re-warming); when it is spent, the
policies that needed it are `belowTarget` with the reason `evictedFasterThanWarmed`, the instance is not due until the hour is over, and the page says that
the pool is too small for the warm set and the workload together. Re-warming also raises the usage count of the resident pages of a relation it reads
again (P3), which makes the warm set harder to evict than pages a user read once; the rule's wording says so, and E5 measures the usage counts after N
passes.

**How the share is known: only by the exact reading.** The share shown and used is always read from the buffers (R5); nothing is estimated from
statistics counters. **The counters only bring a reading forward (M32):** every `keeper.lossCheckSeconds` (default 300 s) the keeper runs R7 on each
instance of a policy's scope, and a policy at its target whose blocks read from disk since the baseline pass `keeper.lossTriggerPercent` (default 5) of its
expected blocks makes the next reading of that instance due at once, within the floor below; so a table pushed out by a large scan is noticed within
minutes instead of up to an hour at a 64 GiB pool, and its re-warm follows the reading. The trigger reads disk reads by any session, so on a busy
instance it can fire when nothing of the warm set was evicted: the reading then finds the policy at its target and costs one reading, never more often
than the floor. R7 is the keeper's: it runs only while the part `keeper` is on (rule 1). A reading is due when
`max(bufferReadIntervalSeconds, keeper.bufferReadSecondsPerGiB x the GiB of shared buffers)` has passed since the last one (default 300 s and 60 s per
GiB: once an hour at 64 GiB; E4 sets the real figure), after a pass that read blocks, at an event, or on an administrator's request; never more often
than the floor. **One reading per instance at a time and one instance per server at a time**: a request that finds a reading running waits for it and
gets its result (single flight). A figure carries its `observedAt`; the page shows its age and "stale" when the keeper is dormant, paused or giving way.

**Order of priority across servers.** Servers are independent (a pass goroutine each); inside a server instances go standbys first then primaries then
the map group, which makes a failover less likely to land on a cold cache before the primaries (the standby's cache matters at the moment of a failover,
the primary's at every moment: the order is a tie-break and not a statement of value, **[Recommendation]** O12).

**Back-off after failures.** An instance whose pass failed `n` times in a row waits `min(intervalSeconds x 2^n, keeper.maxFailureBackoffMinutes)` before it
is due again; a success clears `n`. An instance that is unreachable is not a failure of the pass (the monitor already raises `serverDown`): it is
`waiting: unreachable` and is looked at at the next tick.

**The interaction with a restart of an instance** (an administrator's restart, a preload restart, a failover): the tick sees the new start time (event
`start`); the pass starts after `afterStartDelaySeconds` and not while an autoprewarm worker is running (section 14); a pass that is running when the
instance goes down sets `waiting: instance restarting` and continues from its cursor when the connection is back, up to `maxWaitMinutes`.

**The give-way function** (rule 6), evaluated **before every slice**, uncached: the leader reads `kingres_cp.task` for the unfinished tasks of the kinds
below (one indexed read of the system database); the server, inside the slice call and in **its own chunk session** of that database (so within the cap
of two sessions, with `application_name = kingres-warmup`, after `extguard.Verify` of `kingres_shard`), reads `kingres.bucket_move_status` and
`kingres.table_operation` for the tables of the slice before its first chunk, so that a bucket move or an online table operation started by SQL, which
has no task, is seen too, and answers `stop` with the reason. A read that fails is a reason to give way (fail closed). Returns the first of

1. the switch, read at most two seconds ago (a part or the master off: the run ends canceled, the pass ends; the read failed: the instance gives way, as
   for any state that cannot be read, rule 1 "three answers");
2. the manual pause (`warm_run.paused`);
3. the hours window is closed;
4. an unfinished task of a kind in `giveWayKinds` whose scope covers the instance's group or the table of the plan: `rebalance` and `bucket.split`
   (cluster-wide), `schema.move`, `schema.distribute`, `schema.undistribute`, `table.distribute`, `table.undistribute`, `table.alter`,
   `table.setStorage`, `table.partition`, `table.export`, `table.import`, `database.export`, `database.import`, `partition.maintain`, `server.failover`,
   `server.add`, `server.remove`, `server.leave`, `replication.restorePreferredPrimaries`, `standby.reconcile`, `preload.update`, `config.restart`,
   `instance.stop`, `instance.restart`, `instance.start`, `wal.move`, `memory.apply`, `ledger.upgrade`, and `cluster.upgrade` of phase 19 (cluster-wide, also while it is `paused`: a paused upgrade leaves a mixed cluster, and nothing is warmed in it), and the other kinds of phase 19 and of release 0.4.0 when they are merged (each placed here or in the list of kinds known not to matter);
   the unit test of rule 6 makes the list exhaustive over the registered kinds;
5. an unfinished bucket move or online table operation of the table in the catalog of `kingres_shard` (started by a task or by SQL);
6. a standby of the instance's group lags by more than `limits.maxStandbyLagBytes` (the byte lag that the monitor's sampler reads, `monitor/runner.go`,
   so up to one sampling period old); or, when the instance being warmed is a standby, its own replay is behind by more than
   `limits.maxReplayDelayMillis` (default 200 ms), read by the server at the start of each slice (WAL received and not replayed, and the age of the last
   replayed commit); a lag that cannot be read counts as lagging, so a group whose only standby is down is not warmed (the state says
   `waiting: standby lag unknown`);
7. the instance is in recovery after a promotion has begun but not finished (the group's failover state, `GET /failover/state`), or is not reachable.

What this bounds: a task of a listed kind that starts while a slice runs meets at most the rest of that slice (`limits.sliceMillis`, default 1000 ms) and
one chunk; an operation started by SQL that is not in the catalog of `kingres_shard` (a plain DDL statement) is met only by rule 5's bound.

## 13. Size report and memory advice

### What the report reads, per server and per instance

`POST /warmup/inspect` on each server (in parallel, bounded by the timeout of the request). For **each instance** the server reads, from `pg_catalog.pg_settings` (`setting` and `unit`, not the text of `SHOW`), `shared_buffers`, `effective_cache_size`, `maintenance_work_mem`, `work_mem`, `max_connections`,
`max_worker_processes`, `autovacuum_max_workers`, `autovacuum_work_mem`, `huge_pages`, `huge_pages_status`, `shared_memory_size_in_huge_pages`, `block_size`; the role and the group (the role file of the instance, `instance.Role`); the staged record (section "The apply"); R6; and for the tables of the policies R1 to R4 and, when `exact`,
R5. A server also reports its physical memory (`serverinfo`, K16), its quota (the managed settings of its own instance), the profile, the overrides of the four memory settings (`shared_buffers`, `effective_cache_size`, `maintenance_work_mem`, `work_mem`) found in the override file, `adviceStale` (below), and `restartPending` (the
`pending_restart` count and the staged settings). Instances are the server's own primary instance, the standby instances it runs and a standby that was promoted (the primary of another group): **the report treats every running instance alike**.

### Arithmetic per instance

Let `block = block_size` (8192), `SB_i` the `shared_buffers` of instance `i` in bytes (from `pg_settings`, `setting x block`, so what runs now; a staged value is shown beside it and is not used for the budget until the instance runs it).

- `budgetPercent_s` = the override of the server, else `budget.budgetPercent`; `Budget_i = floor(SB_i x budgetPercent_s / 100)`.
- The policies that apply to `i` are `P_i` (section 12, step 1). `size(p, i)` is the sum of the sizes of the relations selected by the options of `p` on `i` (R2, R2b, R4; the main fork only; TOAST only when asked). `W_i = sum of size(p, i)` over the
  policies that are **in budget**; the **demand** `D_i` is the same sum over all `P_i`.
- **Selection by priority**: sort `P_i` by (`priority` descending, `id` ascending); walk it and take a policy if `size(p, i) <= Budget_i - taken`, else mark it `overBudget` on `i` and go on (so a small policy behind a large one that does not fit
  is still warmed). A policy is in or out as a whole.
- The instance **fits** when `D_i <= Budget_i`. A policy **fits** when it fits on every instance it applies to.

### The refusal of a selection (rule 7)

`putWarmPolicy` and `previewWarmPolicy` compute `D_i + size(new, i) - size(old, i)` for every instance of every server; if one is above `Budget_i` the answer is 409 `warm_budget_exceeded` with, **for every instance**
(not only for the ones that fail), `{serverId, instanceId, role, sharedBuffersBytes, budgetBytes, demandBytes, withPolicyBytes, overByBytes|null}`, sorted by `overByBytes`. The same figures are the answer of the preview with 200.
A replace that only changes the options and does not make a bigger demand is not refused for an instance that is already over budget for other reasons (the refusal is about the change).

### When the set grows later

The keeper computes the same arithmetic at every pass. A policy that no longer fits on an instance becomes `overBudget` there, is not warmed, is shown with the figures, and raises the alert `warmBudgetExceeded` (subject `server:<serverId>|instance:<id>`, section 20)
after one pass and clears it when the instance fits again. A bucket that arrives on a full node therefore costs a state and an alert, never an eviction.

### The memory advice (task 5)

**What the advice is.** For each server, the values of the quota, the profile and the memory of each of its instances with which `D_i` fits `Budget_i` for **every instance on that server**, never more than the machine can hold, or the plain statement that it
cannot be done. It is a read (`computeMemoryAdvice`) that changes nothing; `applyMemoryAdvice` stages it.

**How a server with several instances shares its memory (K2).** Today every instance of a server gets the whole quota's derived values, so the server's shared buffers are `k x quota/4` for `k` instances. The advice makes the division
explicit and keeps `balanced` unchanged for a server that is not given an advice:

- A new field `MemoryShareMB` in the managed settings of an instance (section 6). **When it is empty (every instance of every existing server) the instance uses the quota as its share `m_i`, and the derived values are those of 0.2.0 byte for byte.**
  When it is set, the instance derives its values from `m_i = MemoryShareMB` instead. The quota `Q_s` stays the number of the server: the memory that KingresDB may use on that server in total, the same on every instance of the server.
- The ratios are those of the **profile** `pi` of the server (`r_sb`, `r_ecs`, `r_mwm` of section 15).

**The computation for server `s` with instances `I_s`**, `f = budgetPercent_s / 100`, `P_s` the physical memory, `rho = osReservePercent / 100` (`budget.osReservePercent`, default 10: memory kept for the operating system and `kingresd`), `c` the memory ceiling of the server (M15, `budget.serverMemoryCeilingPercent` or its override, default 50 percent):

1. `Need_i = ceil(D_i / f)`: the `shared_buffers` with which the demand is `budgetPercent` of the pool.
2. **A server that already has shares:** `Base_i = r_sb(pi) x m_i(current)` (what the profile gives the instance now), and `Target_i = max(Base_i, Need_i)`:
   an advice for such a server never lowers a value. When the profile changes, `Base_i` is the new profile's value and `Target_i = max(Base_i, Need_i)`
   too (a change of profile does what the profile says).
   **A server without shares (the first advice divides it).** Each of its `k` instances runs today with the whole quota as its share (K2), so keeping
   every value would need `k x Q_s` of memory, which a server above the ceiling can never have. The first advice therefore **divides**: the instances
   whose need is larger than an equal division get `ceil(Need_i / r_sb(pi))`, and the others divide what remains of `P_s x (1 - rho)` equally (a water
   filling: the equal division is computed again after each instance that needs more is set aside), each never above the quota it has now and never
   below 512 MiB. `Target_i = r_sb(pi) x m_i*`. **This can lower the shared buffers of an instance** (a server with three instances and a quota equal
   to its memory goes from 16 GiB per instance to less): every lowered instance is listed in the advice with the value in force and the advised value,
   and the apply needs `acknowledgeLowering: true` (409 `memory_lowering_not_acknowledged` otherwise, section 7). A later advice for that server, which
   now has shares, follows the first rule and never lowers.
3. `m_i* = ceil(Target_i / r_sb(pi))` in MiB (rounded up to a whole MiB) for a server that has shares; the share of the division above for a server that
   has none.
4. `M_s = sum over i of m_i*`; `S_s = sum over i of Target_i`.
5. **Fits** iff `M_s <= P_s x (1 - rho)` **and** the calculator of M15 accepts the planned values of every instance of the server (below: `S_s <= c x P_s`, the
   ceiling, unless the server is already above it and the advice does not raise it; and taken + backends + reserve `<= P_s`) **and** `M_s` is within the quota range (512..16777216). The proposed quota is `Q_s' = max(M_s, 512)` (a quota is never lowered below what the instances' shares need).
6. A server that does not fit is reported with `cannotFit` reasons and the figures (`needed`, `available`): `exceeds_physical_memory` (`M_s` over `P_s (1 - rho)`: the cases "more memory on this server"), `exceeds_ceiling`
   (`S_s` over `c P_s`: choose another profile or fewer tables, or raise the ceiling of the server up to its hard limit), `overcommitted` (the backends of
   the planned values do not fit beside the pools: a smaller `work_mem` or fewer connections), `single_instance_too_large` (`Target_i` of one instance over `c P_s`: **no profile helps; fewer tables, more memory, or more servers and a rebalance**), `unreachable`,
   `override_present` (an override of one of the four settings wins over the derived value, K5: the advice would change nothing; the page links to the parameter), `quota_range`.
7. For **the cluster** the summary says how much demand cannot fit in total and, when it is a matter of balance (some servers have room), that a rebalance would help (the existing `rebalance` plan is not computed here).

**Cases that cannot fit, said plainly.** (a) One instance's demand is larger than `c x P_s`: no profile or quota helps. (b) A hash-distributed table on few servers: the advice says that adding servers and rebalancing divides the demand. (c) A reference table is
whole on every instance: the demand is the full size on each, so it is the first thing to remove. (d) The standbys are counted: a table that fits on the primary's server may not fit on the server that holds its standby, and the figure shows it.
(e) A demand above the budget by estimate only (`expectedExact: false`) is shown with the estimate flagged and does not by itself make `cannotFit`.

**The apply (`memory.apply`): staged, never applied to a running instance.** Nothing that the apply writes changes a running instance: it writes no
configuration file, sends no reload and no signal. The values wait in a staged record and are taken up by the instance manager only at a restart that an
administrator asked for.

1. `PrepareMemoryApply` checks that `adviceId` is current (the `revision` is the md5 of the inputs: instances, sizes, settings, overrides, staged records; a
   different one is `advice_stale`), that no server is `cannotFit` among the chosen, that no override is present (of `shared_buffers`,
   `effective_cache_size`, `maintenance_work_mem` or `work_mem`), and that no task of `preload.update`, `config.apply`, `config.restart` is unfinished.
2. **Per server, `Check the plan on server <id>`**: the server compares `Q_s'` with its machine (`exceeds_memory`, the check of K3), renders the settings of
   every instance with `RenderManaged` from the planned values to prove they are valid, and computes the shared memory the planned values need on a scratch
   data directory (`postgres -C shared_memory_size`, section 16) to compare it with the memory of the machine and with the huge pages reserved; **before
   anything is written anywhere**. A refusal on one server ends the task before any stage step, so a quota the host cannot honour is refused before any
   restart (task 23). What this check cannot prove is that the instance will allocate the memory at its start; the safety net for that is the fallback of
   step 5.
3. **Per server, `Stage the memory settings on server <id>`** (`POST /memory/stage`): for each instance the server writes, in its local settings, a staged
   record `Staged{MemoryMegabytes = Q_s', MemoryShareMB, Profile, Custom, Previous{the same fields as they are now}, StagedAt, TaskID}`. The managed
   settings in force, `kingres-managed.conf` and the override file are not touched, and the instance is not signalled. A second stage replaces the record;
   `revertStagedMemory` removes it. The call carries the advice's `revision` and, per instance, the fingerprint of the managed settings and of the staged
   record that the check of step 2 saw; the server refuses (409 `advice_stale`, nothing written on that server) when its instances, their settings or
   their staged records changed since, so the stage never trusts a check made earlier by another step.
4. **What the console shows.** For every instance the settings that the staged record changes (`shared_buffers`, `effective_cache_size`,
   `maintenance_work_mem`, `work_mem`): the value in force, the staged value and "restart required"; the state of the configuration of the instance
   (`POST /config/state`, phase 13) lists them as pending with the source `staged`, so `config.restart` finds the instance (this is the change to phase
   13's code: a second source of pending settings beside `pg_settings.pending_restart`, K4). The banner offers the existing restart dialog with its order
   and `acknowledgeDowntime` (rule 3), and **Revert the staged change**.
5. **The restart that takes the values up.** The restarts that an administrator starts (`config.restart`, the restart of an instance, the restart of a
   preload change) pass `adoptStaged: true` in their call to the server's manager; the manager, with the instance stopped and under its lifecycle lock
   (K22), folds the staged record into the managed settings (deleting from `Extra` the keys that the setup wrote, `shared_buffers`, `effective_cache_size`,
   `maintenance_work_mem`, as `localsettings.Update` does, K3), renders `kingres-managed.conf` and starts. **If the instance does not start with the new
   values** the manager restores `Previous`, renders again and starts once more, and the restart task reports `memory_change_rolled_back` for that
   instance (the pattern of the rollback of a preload restart, K7). Every other start (a reboot, `kingresd`'s own start of its instances, a crash
   restart of the postmaster, the rebuild of a standby, a failover, the start step of a WAL move) starts with the values in force and leaves the staged
   record pending, so an instance never takes up half of a change or a change nobody restarted for. **[Needs verification]** (test 13.1) the list of the
   paths that start an instance, and that only the three named pass `adoptStaged`. **When a preload restart also adopts a staged memory change and the
   instance does not start**, the memory change is rolled back first (it is the newer change and the likelier cause): the manager restores `Previous`
   and starts with the new preload list; only if that start fails too does the existing rollback of the preload list run (K7), and the task reports both.

**Instances created or rebuilt after an advice.** A standby instance is a copy of the settings of the server's own instance (K2), which would copy the
whole quota `Q_s' = M_s` as the share of the new instance. So:

- **A rebuild keeps the share of that instance.** A standby that is rebuilt (after a lost slot, a repair after a failover, a `pg_rewind` that failed)
  keeps the `MemoryShareMB`, `Profile` and staged record of the instance it replaces; it is the same instance id. **[Needs verification]** (13.3) which
  paths of a rebuild go through the clone of the own instance's settings; each of them keeps the instance's own memory fields.
- **A new instance on a server that the phase has touched** (one with shares, a staged change, **or a profile in force or staged other than
  `balanced`**; a `server.add` that places a standby there, the repair of a group) gets a share computed by the calculator of M15: the smallest share of
  that server's instances (or, on a server without shares, `P_s x (1 - rho)` divided by the number of its instances with the new one), lowered until the
  server stays under its ceiling, the sum `taken + backends + reserve` stays within the physical memory, and the sum of the shares stays at most
  `P_s x (1 - rho)`, never below 512 MiB; it never gets the quota. Without that rule a standby made on a server set up with `cache` would clone the
  whole quota (K2), and two instances at `0.4 x Q` each are 80 percent of a server whose quota equals its memory. The creation is never refused for
  memory (it is an operation of availability); when even 512 MiB would break one of the three bounds, the instance gets 512 MiB, the server is shown
  "above the ceiling" (or "overcommitted") and `adviceStale`, and the page offers the advice again. A new instance on a plain server (no shares, no
  staged change, `balanced`) is made as in 0.2.0.
- The arithmetic of the report always uses what each instance runs, never the assumption of the advice. Rule 3 holds: a rebuilt standby starts with the
  values of the instance it replaces, and a new instance with its own computed share, never with a value an administrator did not apply.

**A change of the quota alone on This server (`PATCH /this-server/settings`)** keeps working as today for a server that has no shares and no staged change
(K3). For a server whose instances have shares it is answered 409 `memory_shares_present` ("set by the advice of the Warm-up page") and the page offers the
request `{reset: true}` of `computeMemoryAdvice`, which proposes the removal of the shares and keeps the quota; for a server with a staged change it is
answered 409 `memory_change_staged` (revert or restart first). **A change of the profile** through the same operation (local, never forwarded, K3) stages
the profile for **every** instance of the server in their local settings (the same staged record as above, written by the server itself), because the
profile is the server's; **a request that carries a profile is staged whole, its quota included** (so a start that nobody asked for takes neither half);
it passes the calculator of M15 first; it is refused for a server with shares as above. **A quota alone on a server whose profile in force or staged is
not `balanced`** is handled the same way: it passes the calculator and is staged whole (with the profile it multiplies), never written as in 0.2.0, so
a start nobody asked for cannot take up a larger pool unchecked. **Where the local operation reads its bounds:** the ceiling of the server, the reserve
and the factors of the calculator are read from the system database through the leader, by the same three-answer read as the switch (section 3); a read
that fails or a setting that cannot be read refuses the request (503, nothing staged), as the switch does; it never falls back to a default.

### The memory calculator and the ceiling (M15)

**One piece of arithmetic**, `instance.MemoryCalc(server, planned)`, in the same package as `MemoryPlan` (section 15), used by every path of the phase that
sets memory and by the what-if tool of the console. It computes for one server, from its physical memory `M` and the **planned values of every instance
on it** (not only the one being changed: the staged value where one is staged, else the value in force, with the change applied).

**Where `M` comes from.** `M` is `memory.totalBytes` of `serverinfo.Resources`, read through `PhysicalMemoryMB` of the local settings (K16; today
`localsettings.physicalMemoryMB` calls `serverinfo.Resources` and nothing else). The calculator, the ceiling, the advice, the setup check and the host
report use that one function and never read `/proc/meminfo` themselves (the root script of section 16 is the one exception: huge pages are a setting of the
host). This phase relies on phase 21's change K21-C2, which makes that function report the smaller of `MemTotal` and the memory limit of the process's
cgroup and its ancestors (with `memory.limitBytes` and `memory.source`), so that in a container, a pod or a `docker run -m` the ceiling is a share of the
container's memory and not of the node's. K21-C2 is merged before step 3 of the build order; if this phase is ready first, step 3 waits for it. In a
container the figure **left** is memory inside the limit (the page cache charged to the cgroup and `/dev/shm`), not memory of the host, and the page says
"of the container's memory" when `memory.source` is `cgroup`. The calculator plans only the managed instances: phase 22's scratch restore instance (release 0.4.0) is not one of them, and this phase relies on phase 22 placing it only on a server whose **left** holds its memory (`restore.scratchMemoryMegabytes`); the private memory of `kingresd` itself, phase 24's spool included, is inside the **reserve**. The figures:

| Figure | How it is computed | Notes |
|---|---|---|
| **taken** | the sum over the instances of `shared_buffers` | what the ceiling bounds; what holds warm tables, and what the advice and the profiles enlarge |
| **backends** | the sum over the instances of `max_connections x (backendBaseMegabytes + backendWorkMemFactor x work_mem) + autovacuum_max_workers x (autovacuum_work_mem, or maintenance_work_mem when it is -1)` | a stated **nominal case**, not a worst case and not a measurement: every connection running one statement with `backendWorkMemFactor` (default 2) sort or hash nodes. It can be exceeded: a hash node may use `work_mem x hash_mem_multiplier` (2 by default), parallel workers and several nodes of one plan multiply it, and each WAL sender of logical decoding adds `logical_decoding_work_mem` (`wal_level` is `logical` on every instance); defaults provisional until task 21 (E11 measures it) |
| **reserve** | `max(osReservePercent x M, 1 GiB)` | the operating system and `kingresd` |
| **left** | `M - taken - backends - reserve` | what remains for the file cache of the operating system; shown, never refused |

**What it refuses**, each with its own reason and the full table of figures for every server concerned, all computed before anything is staged (a
refusal changes nothing):

- `memory_ceiling_exceeded`: the change would make `taken` of a server greater than `ceiling x M` **and** greater than `taken` now;
- `memory_overcommitted`: after the change `taken + backends + reserve > M` **and** that sum is greater than now.

**"Now"** is the same planned state without the change: per instance the staged value where one is staged, else the value in force. A revert
(`revertStagedMemory`) **does not pass the calculator** at all: measured against a staged baseline a revert can raise `taken`, but it returns to the
values that the instances run, which the calculator never refuses.

**It never refuses the existing state.** A cluster can already be above the ceiling (today each instance takes a quarter of the quota, K2, so a server
with three instances and a quota equal to its memory takes 75 percent). Such a server is shown "above the ceiling"; nothing about it is changed and no
upgrade is blocked; a change that lowers `taken` (or the overcommitted sum) is always allowed, and a change that raises it is refused. While the feature is
off nothing of this runs except as a figure on the page (rule 1).

**The ceiling and the other two numbers, made consistent.** Three numbers bound the memory of a server, all provisional until task 21:

1. **The ratio of a profile**: `shared_buffers` of an instance is at most 40 percent of its share (`cache`, and the bound of `custom`; `balanced` 25), the
   figure of the PostgreSQL documentation beyond which more shared buffers are unlikely to help (section 15).
2. **The reserve**: `osReservePercent` (default 10 percent, at least 1 GiB) of the physical memory, and the advice keeps the sum of the shares at most
   `M x (1 - rho)`.
3. **The ceiling**: `taken <= ceiling x M`, default **50 percent**, which an administrator may lower freely and **cannot set above 60 percent at all**.
   Why 60: with the reserve of at least 10 percent, a ceiling of 60 leaves at least 30 percent of the memory for the backends and the file cache, which
   the PostgreSQL documentation's 40 percent guidance already treats as the region where a larger pool stops paying; above it the backends' worst case
   of an ordinary server (a hundred connections) has no room. For an advised server the profile ratio already keeps `taken <= 0.4 x 0.9 M = 0.36 M`, so
   the ceiling binds there only when the administrator lowers it; it binds mostly on servers without shares (the quota per instance, K2), on `custom`
   ratios, and on later-created instances.

**How the two limits combine.** The ceiling is the **outer** limit (on the physical memory: how large the pools of a server may be together); the warm
budget is the **inner** limit (on each pool: how much of it warm tables may claim). So the warm set of an instance is at most
`budgetPercent x shared_buffers_i`, and the warm sets of a server **that is within its ceiling** together at most `budgetPercent x ceiling x M`. A server
above the ceiling (which the calculator never changes by itself) has warm sets of up to `budgetPercent x taken`, more than that bound: 48 GiB of pools
give 24 GiB, not 16. Worked examples, 64 GiB of physical memory, ceiling 50 percent (32 GiB), budget 50 percent, `osReservePercent` 10:

- **One instance**, quota 64 GiB, `balanced`, no shares: `shared_buffers` 16 GiB, taken 16 GiB (under the ceiling), warm budget 8 GiB. The first advice
  divides (section above): the share is at most `min(64, 0.9 x 64) = 57.6` GiB. A warm set of 14 GiB needs 28 GiB of pool, so a share of
  28 / 0.25 = 112 GiB with `balanced` or 70 GiB with `cache`, both above 57.6 GiB: it does not fit (`exceeds_physical_memory`). The most this server can
  give is `0.4 x 57.6 = 23.04` GiB of pool (`cache`), a warm set of 11.52 GiB; an advice for a warm set of up to that size fits, with the share 57.6 GiB
  (the quota becomes 57.6 GiB, which the advice lists; the pool grows, so nothing is lowered and no acknowledgement is asked).
- **Three instances** (its own primary and two standbys of other groups), today, quota 64 GiB each: `shared_buffers` 16 GiB each, taken 48 GiB, **above
  the ceiling of 32 GiB**: shown so, not refused, not changed. The first advice divides: with no instance needing more than an equal division, each gets
  `57.6 / 3 = 19.2` GiB, so with `cache` a pool of 7.68 GiB each and taken 23.04 GiB, under the ceiling; each instance's pool is **lowered** from 16 to
  7.68 GiB (listed per instance; the apply needs `acknowledgeLowering`), and each instance's warm budget is half of its own pool, 3.84 GiB. If one
  instance needs a pool of 10 GiB (a share of 25 GiB with `cache`), the other two divide 32.6 GiB (16.3 GiB each, pools of 6.52 GiB). A later change
  that would raise taken (a `custom` ratio, a fourth instance with a large share) is refused or bounded; one that lowers it is allowed.

**Where it applies.** Every path of the phase that sets memory: the advice (`cannotFit`) and its apply (refused before staging), a profile chosen at the
setup or the join (the setup check `checkSetupMemory` shows the figures; a profile other than `balanced` that would put the new server above its ceiling
or overcommit it is refused there, while `balanced` and the quota alone are accepted as in 0.2.0), a profile changed later and a `custom` profile, the
selection of warm tables (the preview shows what memory the selection would need through the advice; the policy itself is bounded by the inner budget),
and the staged values of a later-created instance (above). **One condition everywhere** decides whether the calculator guards a request or a creation:
the server has shares, a staged change, **or a profile in force or staged other than `balanced`**. **The existing operation it also guards** is
`PATCH /this-server/settings`, but only for a request that carries a profile or touches a server that meets that condition; a quota alone on a plain
server is answered as in 0.2.0, with the calculator's figures shown as a warning (rule 1, "Not behind the switch"), computed from what the server holds
without a session (its physical memory and the managed and override files of its instances). The setup check counts the one instance the setup
creates; the standbys placed on the server later get a computed share (above), so a profile chosen at the setup cannot be multiplied by them.
**`analytic` at the setup, said on the form:** by its own formula (`0.25 + 0.375 + 3 x 0.125` of the share: the pool, the `work_mem` of every
connection counted `backendWorkMemFactor` times, and three autovacuum workers each with the maintenance memory) it takes about the whole share in the calculator's terms before the backends, so with a quota near the physical memory
it is refused (`memory_overcommitted`) on a server whose quota equals its memory, and the smaller the server the larger the part the backends and the
1 GiB minimum of the reserve take; the form says so before the request and shows the largest quota that `analytic` fits with on this machine.

**The what-if tool** is the "Memory calculator" of the console (section 18) and `POST /warmup/memory/calculate` (section 7, `calculateMemory`) and
`warmup memory-calc` (section 19): the administrator chooses tables, a profile, a quota or shares, and sees, per server and instance, the four figures
against the ceiling, as numbers and as a bar, and what would be refused and why, before applying anything. It computes from the figures of the last report
and reads no server; `fresh: true` refreshes the report first (single flight, `kingres_ops`), which is the only costly part.

**Tests** (unit and cluster): the ceiling refuses at the boundary plus one megabyte and accepts at the boundary; a server with several instances (the
sum counts); an existing server above the ceiling is not refused and not changed, a lowering change is allowed, a raising one refused; the `analytic`
and `custom` cases (a large `work_mem` refused by `memory_overcommitted`); the figures of the calculator equal what is then staged; with the feature off
no existing operation changes its answer (test 3.21 covers the quota alone); a standby placed on a server set up with `cache` gets a computed share,
not the quota; a quota alone on a server with `cache` is checked and staged whole; the first advice of a server without shares divides it, lists every
lowered instance and is refused without `acknowledgeLowering`; a revert is never refused; a stage whose instances changed since the check is refused
with `advice_stale`; a local profile change whose bounds cannot be read is refused.

## 14. Automatic prewarm (part 2, M2)

### The registry entry

`kingres/extensions/extensions.yaml`, entry `pg_prewarm` (K6), changes as follows; the entry keeps `status: supported`, `bundled`, `contrib`, `placement: perNode` and its versions.

```yaml
  - name: pg_prewarm
    summary: Loads relation data into the buffers of a node, and restores the buffers after a restart.
    ...
    classes: [pureTypes, preload, workers]
    placement: perNode
    preload: [pg_prewarm]
    preloadRank: 40
    needsPreload: false
    workerSlots: 2
    limits:
      - "The function acts on the node it runs on. With the library in the preload list each instance writes the list of its buffers (autoprewarm.blocks in its data directory) and loads it again after a start, on a standby too; it uses two slots of max_worker_processes."
      - "The automatic prewarm has no budget, no priority and no rate limit: after a start it reads the blocks of the list in the order of the relation files. On PostgreSQL 18 it stops when the buffer pool has no free buffer; on 19 it reads the whole list (at most as many blocks as the pool has buffers) and displaces pages that were read since the start."
      - "While it loads a relation it holds a lock on that relation until every listed block of it is read: a DDL statement on that relation waits for it, and on a standby the replay of such a statement waits for it up to max_standby_streaming_delay."
      - "Every pg_prewarm.autoprewarm_interval seconds it takes the header lock of every buffer and writes the list (about 25 bytes per used buffer). It is switched off only by taking the library out of the preload list or by pg_prewarm.autoprewarm = off, and both need a restart."
      - "Once the extension is in a database, PostgreSQL lets every role call pg_prewarm() on a table it may read (one call, one lock, no limit) and call autoprewarm_start_worker() and autoprewarm_dump_now(); the install of the console revokes these from PUBLIC."
```

The limit text of `pg_buffercache` gains: "A role that may read the view sees which relations of every database of the instance are in the buffers, and every
reading takes the header lock of every buffer and writes a temporary file; the console installs it in one database of each instance that tenants are not
given."

`preloadRank: 40` is the next free rank (the existing ranks are 10, 20 and 30 and must be unique, `registry.go` 400-410); the library is last in the list. `needsPreload` is false because `CREATE EXTENSION pg_prewarm` and the
function work without the library being preloaded (the library is loaded by the first call); `settings` is empty (the library works with its defaults). There is no `files` list (contrib). The text "the library is not preloaded" is removed.
**[Needs verification]** (test 14.1): the registry validation (`registry.go` 378-410) accepts a preload entry with `needsPreload: false` (nothing in the code read forbids it) and `RemovalBlockers` (which looks at `needsPreload` entries only) never blocks the removal.

### The generated files and the rule of one line of work

`go generate ./internal/extregistry` rewrites `internal/extregistry/registry_gen.go` and `contrib/kingres_shard/src/ext_registry.h` (line 234 today: the class mask, the preload field `"pg_prewarm"`, `worker_slots` 2). The header is compiled into
`kingres_shard`, so **this is a change of that extension's source** (ADR 0047). It changes no behaviour of the extension (the fields are data for its checks of `CREATE EXTENSION`), but it needs the extension rebuilt and its tests that read the registry
(`t/` tests of the extension list) run on both majors, and it takes its turn with any other line of work on `contrib/kingres_shard` (section 25). The existing test that fails when a generated file differs from the YAML is the guard.

### Who may call what, once the extensions are in a database

What PostgreSQL grants by itself (read in this tree): `pg_prewarm()` is executable by PUBLIC and checks only `SELECT` on the relation
(`pg_prewarm.c:149`), so any role that may read a table can read all of it into the pool in one call, with one lock for its whole length and no limit,
which is what rule 5 forbids the feature itself; `autoprewarm_start_worker()` and `autoprewarm_dump_now()` are created by `pg_prewarm--1.1--1.2.sql` with
no `REVOKE` and test no privilege (`autoprewarm.c:825`), so a role can start the autoprewarm leader and force a dump (a header lock on every buffer and a
file write) whenever it likes; **[Needs verification]** (T-A6) that the start works on an instance whose preload list does not hold the library (the
variable `autoprewarm` is true by default when the library is loaded by a session). `pg_buffercache` grants its view and functions to `pg_monitor`, and a
member sees which relations of every database of the instance are hot. Today these are installs that an administrator makes by hand (phase 15). By
M12 the phase installs them **automatically when an administrator switches Warm-up on for a database**, so the install does more than the registry's:

- **`pg_prewarm`** is installed in the database, on the primary of every group that holds it (a standby receives it from its primary), in the schema
  `kingres_warmup`: created by the install, owned by the service role, with no `CREATE` and no `USAGE` for anyone else (so it passes the trust check of
  section 10, and a user cannot even reach the functions). In the same transaction:
  `REVOKE EXECUTE ON FUNCTION kingres_warmup.pg_prewarm(regclass, text, text, bigint, bigint), kingres_warmup.autoprewarm_start_worker(),
  kingres_warmup.autoprewarm_dump_now() FROM PUBLIC` (a second guard behind the schema). The sessions of the phase are the service role (decision M26),
  which needs no grant.
- **`pg_buffercache`** is installed in **one database per instance**, the **reading database**, which is the maintenance database `postgres` of the
  instance (on the primary of each group; a standby receives it), in a schema `kingres_warmup` of that database made the same way (owned by the service
  role, no `USAGE` for anyone else). A tenant who can connect to `postgres` (PostgreSQL grants `CONNECT` to PUBLIC by default, and KingresDB hardens only
  its system database, `cluster/init.go` `HardenSystemDatabase`) cannot reach the view or the functions, `pg_monitor` included, because the schema gives no
  `USAGE`. It is never installed in a user database; R5 and R6 read every database of the instance from there (P8). It is installed once, by the first
  switch of any database, and stays.
- **An existing installation is not taken over.** When `pg_prewarm` already exists in the database (made by hand through the registry, in any schema): if
  it passes the trust check it is used as it is, and a warning on the page says whether PUBLIC still has `EXECUTE` (with a one-click revoke, an action of
  the administrator, audited); if it fails the check, the switch is refused with `extension_untrusted` and nothing is created. The same for
  `pg_buffercache` in `postgres`.

### Switching Warm-up on for a database (M12)

The switch is `PUT /warmup/databases/{databaseName}` with `enabled: true` (role `kingres_admin`; part `manual` or `keeper` on). Because the owner chose
no separate confirmation, the switch is the consent, and the result is made visible:

1. The task `warmup.install` (subject `warmup/database:<name>`, started with `SubmitHeld`, section 9) runs per group primary that holds the database:
   `check` (`extguard.PreInstall` for the schema `kingres_warmup` and the trust check of an existing extension; the version of the extension available on
   that node), then `create` (the schema, the extension, the revoke; in the reading database the same for `pg_buffercache` when it is missing), each node
   in its own transaction. `create` repeats `extguard.PreInstall` **inside its own transaction** and creates the schema with plain `CREATE SCHEMA`
   (never `IF NOT EXISTS`), so a schema made between the check and the create fails the step instead of being used. In the same transaction it marks
   what it created with the task id (`COMMENT ON SCHEMA kingres_warmup IS 'kingres warmup.install <taskId>'`), so a `create` whose answer was lost is
   recognised: a repeated `create` that finds its own mark succeeds without creating again, and the undo drops only a schema that carries this task's
   mark. **[Needs verification]** (T-X3) that `CREATE EXTENSION ... SCHEMA kingres_warmup` by the service
   role passes the utility hook of `kingres_shard` in a user database (the registry's own path, `kingres.switch_extension_on` with a schema, is used where
   the hook requires it) and in `postgres`, which has no `kingres_shard`.
2. **Never half on.** The database is switched on (`warm_database.state = on`) only when every node succeeded. A node that fails (unreachable, the trust
   check, a missing package) ends the task: `OnFail` drops on every node what this task created in the user database (and only that, by its mark), the
   state is `failed` with the reason and the node, and the database stays off. **`pg_buffercache` in the reading database `postgres` is never undone**:
   it is shared by every database of the instance, so two installs of two databases that run at once cannot drop it under each other; once created it
   stays (as M12 says). A cancel before the first create step changes nothing; after it, it undoes the same way. **A repeated switch on a database that
   is already `on`** (a new group after a rebalance, item 5) that fails on one node leaves the database `on`, records the failure of that node
   (`extension_missing` stays shown for it) and undoes only what that run created.
3. **What the page shows after the switch:** per database, per instance: the extension, its schema and version, and whether this switch created it
   (`listWarmupDatabases`, `GET /warmup/databases`). The audit log has one event `warmupExtensionInstalled` per extension and node that was created, and
   `warmupExtensionRemoved` for each one an undo dropped.
4. **Switching off does not remove them.** `enabled: false`, or switching the feature off, leaves the extensions and the schema where they are (an
   operator may use them). The guide says how to remove them: switch the database off, then `DROP EXTENSION pg_prewarm; DROP SCHEMA kingres_warmup;` on
   the primary of each group that holds the database, as a superuser (the schema and the extension are owned by the service role, so a database owner
   cannot drop them), or the registry's removal (`extension.remove`); `pg_buffercache` in the database `postgres` of each instance is removed the same
   way, by a superuser, only when no database of the instance has Warm-up on (the page lists it per instance); a removal by hand is
   seen by the next pass (`extension_missing`), and switching the database on again reinstalls it.
5. A database created later, a group added later: the switch covers the nodes that hold the database at the time; the keeper finds a node without the
   extension (a new group after a rebalance) as `extension_missing` and the page offers the switch again, which installs only what is missing.

### Adding the library to the cluster

The Warm-up page, card "Automatic prewarm", shows `getAutoPrewarm`: whether `pg_prewarm` is in the extra list, whether each server has it loaded, the slots, the two settings and their values per server.

0. **What the administrator is told before switching it on** (the confirmation of the dialog, and the guide page): the automatic prewarm is
   PostgreSQL's own worker, so **none of the rules of the keeper apply to it**: no budget (it can fill the pool with relations of no policy), no priority,
   no rate limit (it reads as fast as the disk gives at every start of every instance: restarts, crash restarts, failovers, new standbys, which copy the
   list of their primary, P7), no giving way (rule 6), and a lock held for a whole relation (P6), so a DDL statement on a large relation can wait minutes for
   it right after a start, and on a standby the replay of such a statement waits for it up to `max_standby_streaming_delay` (30 s by default), which delays
   the commits of a database with durability `syncApply` for that time. On **19** it also displaces pages that clients read since the start (P6b); on
   **18** it stops when the pool is full (P6a). Every `pg_prewarm.autoprewarm_interval` seconds it takes the header lock of every buffer and writes the
   list (P6; E8 measures it). **It cannot be switched off without a restart**: the master switch and `autoPrewarm.enabled` do not stop it (section
   "Switching off"); a load that is running can be ended from the console (M25, M30, while Warm-up is on, M31; section 14), and the automatic
   prewarm itself starts again at the next start. The dialog names each of these and the major of the cluster, and asks for an explicit confirmation besides `acknowledgeDowntime`.
1. **Before anything: the slots.** The library needs two slots, and PostgreSQL does not stop a server that cannot register a background worker (it logs and starts without it), so a scratch start (`preload.check`) cannot catch it.
   **The registry records `workerSlots` but no code counts it today** (K6; `pg_cron` has 5 and nothing checks them; this corrects a sentence of the architecture section). The phase adds the count to `preload.check` and `PreparePreloadUpdate`:
   `max_worker_processes` of every instance (from `pg_settings`, and from the override when it is pending) must be at least `8 + sum of workerSlots` of the libraries in the new list (`8` is the floor of `Floor("max_worker_processes")`, K5). The rule
   is a refusal (409, code `preload_worker_slots` with the figures and the remedy) **only when the change adds `pg_prewarm`**; for every other library, added
   or already in the list, it is a warning in the plan and nothing else, so the preload check answers for a cluster that does not use the feature exactly
   as in 0.2.0 (adding `pg_cron` on the default of 8 still works, as it does today; rule 1, "Not behind the switch"). The `8` is the floor of the
   Configuration page, not a count of what the product itself uses (logical replication workers of a bucket move, parallel workers), so the check can say
   "enough" for a server that is in fact short; the warning says so. The remedy is the Configuration page: raise `max_worker_processes` (a restart parameter: a standby is restarted before its primary when the value goes up, K7 and the five-settings rule). **Decided (M19):** because the library change restarts every instance anyway, the page
   offers the two in order, in one restart: first the push of `max_worker_processes` (pending), then `setPreloadLibraries` with `restart: true`.
2. `checkPreloadLibraries` and `setPreloadLibraries` with the list `extra + pg_prewarm` run as they do for `pgaudit` and `pg_cron` (K7): the check on every server, the write, the record, and with `restart: true` and `acknowledgeDowntime` the restart in the order of
   `RestartOrder(add)` (every standby first, then every primary, the map group last, one server at a time per group), and the rollback to the previous list for an instance that does not come back. With `restart: false` the lists are written and the instances show
   `restart pending` for the preload; the administrator starts the restart from the same page (a dialog that shows the order and asks for `acknowledgeDowntime`). The page never hides the restart (rule 3): the button says what it will restart.
3. **Nothing else changes.** Adding the library starts nothing by itself: no extension is created, no table is chosen, no run is made. After the restart each instance starts its autoprewarm leader (P6).

### The two settings

`pg_prewarm.autoprewarm_interval` (reload) and `pg_prewarm.autoprewarm` (restart) are pushed through the Configuration push of phase 13 (`PUT /config/changes`, cluster level) from the card, after the library is loaded (the parameter must exist in the
leader's `pg_settings`, K5; before the restart the card shows them disabled with the reason). The push is the existing action of the Configuration page with its own confirmation; the phase writes neither setting by itself. `pg_prewarm.autoprewarm_interval = 0` means "only at shutdown" (no dump cost while the instance runs; a crash then loads the list of the last clean stop, or none). The default of `pg_prewarm.autoprewarm` is true, so the normal path needs no push at all. The card shows the cost of a dump for each instance (the number of used buffers from R6 times about 25 bytes, and the header lock of every buffer) next to the interval; the starting value stays PostgreSQL's 300 s until E8 has measured the dump (section 24).

### The order with the keeper after a restart

The keeper does not look at an instance for `keeper.afterStartDelaySeconds` after its start, and not while an "autoprewarm worker" backend exists on it (`pg_catalog.pg_stat_activity.backend_type = 'autoprewarm worker'`, an exact match; one per database loaded, never at the same time as another, P6; the
leader process, `backend_type = 'autoprewarm leader'`, stays resident and is **not** the signal). Between two per-database workers there can be a moment with none; the delay covers it, and the keeper also waits until no worker was seen in two light probes in a row. Without the library, or with `pg_prewarm.autoprewarm = off`, only the delay applies. This avoids two readers of the same blocks; if the test of the worker's type name fails the delay alone is the guard and a double read is harmless.
**[Needs verification]** T-A5: that the per-database worker appears in `pg_stat_activity` with `backend_type` exactly `autoprewarm worker`, on both majors.

### Standbys, base backups, promotion (task 10; every item is a test on both majors)

- A standby instance starts its autoprewarm at `BgWorkerStart_ConsistentState` (P6) and loads the list it has. A new standby is made by `pg_basebackup`, which copies `autoprewarm.blocks` of its primary (P7), so a standby starts with the primary's list of that moment (test T-P7).
- After a promotion the worker keeps running: it dumps every interval and does **not** load again (`first_time` is only the creation of the shared state); the keeper's event `promotion` is what warms the new primary (test 14.2).
- A restart after a crash loads the last dump (at most `autoprewarm_interval` old). A clean stop writes a last dump.
- **When the pool is full, per major** (test 14.3, two variants):
  - **18** (P6a): the load stops when the buffer pool has no free buffer (`have_free_buffer`). The test makes a list larger than the pool (the pool made
    smaller between two starts), starts the instance, and checks that the load ends with the count of loaded blocks below the list's, that it displaced
    nothing (the blocks read by a session started before the load are still in the pool: their buffers, read from `pg_buffercache`, are unchanged), and
    that the keeper then works on the remainder under its budget.
  - **19** (P6b): the load does not stop when the pool is full. The test makes the same larger list, checks the log line "autoprewarm capping prewarmed
    blocks to N", that the workers read N blocks, and, with a session that reads a table of no policy right after the start, that the load displaces
    pages of that table (its share read from `pg_buffercache` falls while the workers run); and that the keeper waits until the workers ended.
  After a start the pool is empty on both majors, so with a list no larger than the pool and no other reader the two behave alike.
- The list is sorted by relation file number, not by heat, so with a pool smaller than the list the first relations in that order win (on 18 by the
  free-buffer stop, on 19 by the cut to `NBuffers` records): the keeper brings the policies' relations back afterwards and the normal replacement does the
  rest. This is a limit and it is in `guide/limitations.md`, with the difference of the majors.

### Switching off

`autoPrewarm.enabled = false` changes nothing in PostgreSQL (rule 2): it only hides the actions of the card that add or change the library. **The only way to
stop the automatic prewarm for good is a restart**, and the card and the guide say so: the administrator takes `pg_prewarm` out of the list
(`setPreloadLibraries`, removal order: primaries first, then standbys; never blocked, K6) or sets `pg_prewarm.autoprewarm = off`, and restarts. A load that is
running at the moment can be ended by the console (M25, below) while Warm-up is on, which does not switch the automatic prewarm off: it starts again at the next start of the
instance. The file `autoprewarm.blocks` stays (a stale list is harmless: relations that no longer exist are skipped by `try_relation_open`).

### Stopping the automatic prewarm from the console (M25)

**Decided by the owner on 2026-11-30 (O23), against the recommendation, which was a documented manual stop only.** The reason for the button is the emergency
of point 0 of "Adding the library to the cluster": after a restart the load reads without a rate limit and holds a lock for a whole relation, and on a busy
server it competes with users for the disk; on **19** the load also runs to the end of its list when the pool is full and displaces pages that clients read
since the start (P6b), so the button matters more there.

**Decided by the owner a second time on 2026-11-30:** the stop is made by an operating-system signal from `kingresd` to the leader of the load (M30,
below), and it works **only while Warm-up is on**, behind the master switch and the part `autoPrewarm` like every other action of the phase (M31, rule
1). The console also shows the state of the load per instance (loading, which database, or idle), so that an operator sees what slows a server before
deciding to stop it.

**Why SQL alone cannot stop the load (read in the source of 18.7; the structure of 19 is the same).** The load is made by the "autoprewarm leader", a
background worker that PostgreSQL registers at the start when the library is preloaded and `pg_prewarm.autoprewarm` is on. The leader reads
`autoprewarm.blocks` **once** (when it creates its shared state) and launches one "autoprewarm worker" per database, one at a time, waiting for each to end
(`apw_load_buffers`, `apw_start_database_worker`, P6). The two differ in what SQL can see:

- The **worker** connects to its database (`BackgroundWorkerInitializeConnectionByOid`, `autoprewarm.c:519`), so it is in `pg_stat_activity` with
  `backend_type = 'autoprewarm worker'` and a superuser's `pg_terminate_backend` ends it (FATAL, exit status 1, not a crash; it is `BGW_NEVER_RESTART`).
- The **leader** never connects to a database (its flags are `BGWORKER_SHMEM_ACCESS` only, `autoprewarm.c:926`; `StartBackgroundWorker` calls
  `InitProcess` and not `InitPostgres`, `bgworker.c:812-837`), so it is **not** in `pg_stat_activity` (the backend status is set up only by `InitPostgres`
  and by auxiliary processes) and **not** in the process array (`ProcArrayAdd` is reached only from `InitPostgres`, `proc.c:587`).
  `pg_terminate_backend` finds a pid only in the process array (`signalfuncs.c:52`), so for the leader it warns "not a PostgreSQL backend process" and
  returns false.
- Ending the worker alone does not end the load: the leader sees no shutdown request, its wait for the worker returns, and it launches the worker of the
  next database (`autoprewarm.c:420-431`). A button that ended only workers would report "stopped" while the load goes on, and the leader, which keeps
  running, would later dump the partly loaded pool over the old list at its interval, so the blocks of the databases not yet loaded would be lost from the
  list. **This form is rejected**: it cannot tell the truth about what it did.

**The deterministic form (decided, M30).** `kingresd` of the server that holds the instance stops the leader with an operating-system signal, then ends the
worker by SQL:

1. **Only while a load runs.** A light probe reads `pg_stat_activity` for a backend of type `autoprewarm worker`. If none is there, it probes once more
   after one second (the moment between two per-database workers); if still none, the answer is `noLoadRunning` and nothing is signalled. A leader that is
   not loading waits for its next periodic dump, and a shutdown request then makes it write a full dump (a header lock on every buffer) and end, after which
   no periodic dump is written until the next start (`autoprewarm.c:230-285`); so an idle leader is never signalled.
2. **The leader is found outside SQL, and pinned.** `kingresd` reads the postmaster's pid from the first line of `postmaster.pid` in the instance's data
   directory (which it owns) and checks that this process is alive and is the postmaster of that data directory. It then lists the processes whose parent
   is that postmaster (`/proc/<pid>/stat`) and keeps the one whose process title is the leader's (`postgres: autoprewarm leader`, or
   `postgres: <cluster_name>: autoprewarm leader` when `cluster_name` is set, `ps_status.c:313-323`; PostgreSQL sets this title for a background worker whatever `update_process_title` says), whose owner is the
   service user, and of which there is exactly one. It opens a process handle on it (`pidfd_open`), checks the parent, the title and the owner again
   through that handle's process, and sends `SIGTERM` through the handle (`pidfd_send_signal`), so the checks and the signal refer to the same process even
   if a pid were reused meanwhile. Anything unexpected (no postmaster, no leader, two candidates, a different owner, a check that changed) ends the action
   with `failed` and its reason, and nothing is signalled.
3. **Then the worker.** `SIGTERM` makes the leader record a shutdown request (its handler only sets a flag); it is waiting for the current worker, so it
   ends only after that worker ends. `kingresd` then ends the worker by `SELECT pid, pg_catalog.pg_terminate_backend(pid) FROM pg_catalog.pg_stat_activity
   WHERE backend_type OPERATOR(pg_catalog.=) 'autoprewarm worker'`. The leader then launches no further worker, returns, and exits with status 0, which the
   postmaster does not restart (`postmaster.c:2662-2671`); because it was stopped during the load it writes **no** last dump (`final_dump_allowed` is false,
   `autoprewarm.c:224-225, 283`), so `autoprewarm.blocks` is untouched (it is only ever replaced whole, by a rename after a complete dump).
4. **Until none is left.** The probe repeats until neither the worker nor the leader (by the handle) is left, or `autoPrewarm.stopWaitSeconds` have passed.

**What `kingresd` may do, and what a mistake would cost.** In every packaging the instances run as the same operating-system user as `kingresd`: the
Debian unit and the RPM, which ships the same unit, run `kingresd` as `kingres`, the image runs as `kingres`, and `kingresd` starts `pg_ctl` and the
postmaster as its own children without changing the user (`internal/instance/manager.go`). So the signal needs no capability and no new privilege in the
operating system; the unit has no `ProtectProc`, and the two system calls belong to the group `@process`, which the unit's `@system-service` filter
includes (**[Needs verification]**, T-A7, on the targets). It is still a new kind of act, a signal to a PostgreSQL process from outside `pg_ctl`, which the
owner accepted with its risk (M30). **What can go wrong, said plainly.** A signal to the wrong process
would end that process: another child of the postmaster (a client session ends; some background processes, when they end, make the postmaster restart
every session of the instance; the checkpointer ignores `SIGTERM`), the postmaster itself (a shutdown of the whole instance, an outage until it is
started again), or another program of the user `kingres` (for example `kingresd` itself). The checks of step 2 and the process handle are what make that
not happen; the trial tests each refusal. The other things that can go wrong, and what the action does: no worker seen (the load ended, or it is between
two workers longer than one second): `noLoadRunning`, nothing signalled; a check of step 2 that does not hold: `failed` with the reason, nothing
signalled; the leader signalled but the worker statement fails (the session is lost): the leader ends after the current worker ends by itself, and the
answer is `failed` with "the current database finishes its load"; the instance restarts during the action: `unreachable` or `noLoadRunning`, and the
load of the new start runs (a stop applies to one start only); a load that is still there after `autoPrewarm.stopWaitSeconds`: `failed`, and nothing
else is tried.

**Which worker it ends, matched by type.** The worker is matched by its type inside the statement that signals, never by a pid from an earlier statement.
`pg_stat_activity` is read as a snapshot when the statement starts and `pg_terminate_backend` checks again only that the pid is a backend that a superuser
may signal (`signalfuncs.c:52-101`), so a reused pid is **practically never** signalled: it would need another PostgreSQL backend to take the same pid
within one statement. The type cannot match another process of a normal installation: a client session's type is `client backend`, and a background
worker's type is its registered type, which only a library loaded by a superuser sets; only a library that registers exactly `autoprewarm worker` would
be matched. The caller sends no pid and no SQL text (section 8). The statement and the probe are added to the closed list of statements (rule 4) and are
used only by this action; `sqlcheck` refuses any variant. They run as the service role over the local socket in `postgres` (`application_name =
kingres-warmup`, decision M26), a superuser, which `pg_terminate_backend` of a background worker needs, in **a third session reserved for this action**
beside the cap of two (rule 8; the emergency is an instance under I/O pressure, where an inspect or a report can hold both of the other sessions).

**What the trial T-A7 settles, on both majors, at the start of step 11 of the build order**: (a) that the
leader is absent from `pg_stat_activity` and that `pg_terminate_backend` of its pid returns false; (b) the deterministic form end to end: the leader found
by step 2 under the real unit, the refusals of step 2 each provoked (no leader, two candidates, a changed title), the leader ends after its worker and is
not restarted, no further worker appears; (c) that a load that was ended is not repeated; (d) that `autoprewarm.blocks` is byte for byte what it was
(checksum before and after); (e) that a probe without a worker answers `noLoadRunning` and signals nothing, also between two workers; (f) the same on a
standby and on an instance whose library is not loaded; (g) the log lines of the end; (h) that `pidfd_open` and `pidfd_send_signal` are allowed under the unit's system-call filter on the Debian and the RPM
targets. If (h) fails on a target, the action answers `failed` with that reason there and the owner is told; nothing else is changed in the unit
without the owner.

**What happens to the buffers already loaded.** They stay. The stop only prevents more reading; it unloads nothing, and the pages already read age out like
any others. Ending a worker inside a relation leaves nothing locked (its transaction aborts and its locks are released); that relation and the ones the load
had not reached are simply cold; the keeper (which waits while a worker exists, "The order with the keeper") warms the relations of the policies as it
would after a normal end of the load.

**What it costs, and the card says it.** With the leader gone, no periodic dump of the list is written and no last dump at a clean stop until the instance is
started again, so a crash or a restart meanwhile loads the list written before the stop; the file is not touched. The feature never calls
`autoprewarm_start_worker()` (revoked from PUBLIC, "Who may call what"): a leader started again would not load again but would overwrite the saved list with
the partial content of the pool.

**The guide's manual stop.** For a server whose Warm-up is off, or whose `kingresd` cannot reach the instance, the guide gives the same steps by hand, for an operator with a shell on the server: find the
postmaster's pid in `postmaster.pid` of the instance, list its children with their titles (`ps -o pid,args --ppid <pid>`), check that a process titled
`autoprewarm worker` is there (otherwise no load runs: stop here), send `SIGTERM` to the one titled `autoprewarm leader` as the service user, then end the
worker with `pg_terminate_backend` in a superuser session. It warns that a signal to any other pid ends that process instead (the costs above). The sure way
that needs no signal is to take the library out of the preload list and restart the instance, which is downtime of that instance.

**It starts again.** PostgreSQL starts the leader again at the next start of the instance (a restart, a crash restart, a reboot, a new standby made from a
base backup), and the load runs again, unless the library is taken out of the preload list (or `pg_prewarm.autoprewarm` is off) and the instance is
restarted. The confirmation of the action says this and links to the existing action that takes the library out; nothing is done by itself (rule 3).

**Roles and audit.** `kingres_ops` and `kingres_admin` (it is a stop, like stopping a run); `kingres_readonly` sees the state and no button. The body needs a
`reason` and `confirm: true`. The audit action `warmup.autoprewarm.stop` records the instances, the outcome of each, the number of workers ended, whether a
leader was signalled (`leaderSignalled`) and the reason; no pid or text of PostgreSQL beyond that. It answers 409 `warmup_disabled` while the master
switch or the part `autoPrewarm` is off (M31, rule 1). The cost, accepted by the owner: a cluster that has `pg_prewarm` in its list without using Warm-up,
or whose Warm-up was switched off, must switch the master switch and the part on before the button works (switching on starts nothing by itself, but
parts that were left on, such as the keeper, start again with it), or use the guide's manual stop.

## 15. Memory profiles (part 4, task 18)

### The one place of the formula

`internal/instance/memory.go`:

```go
type MemoryInput struct {
    ShareMB        int      // m: the instance's share, or the server quota when no share is set
    Profile        Profile  // "", balanced, cache, analytic, custom ("" is balanced)
    Custom         *CustomRatios
    MaxConnections int      // for work_mem of analytic
}
type MemoryValues struct { SharedBuffersMB, EffectiveCacheSizeMB, MaintenanceWorkMemMB int; WorkMemMB *int }
func MemoryPlan(in MemoryInput) (MemoryValues, error)
func (v MemoryValues) Settings() map[string]string   // "shared_buffers": "<n>MB", ...
```

`MemorySettings(mb)` becomes `MemoryPlan({ShareMB: mb}).Settings()`; `RenderManaged` calls `MemoryPlan` with the instance's `MemoryShareMB` (or `MemoryMegabytes`) and `Profile`; `cluster/init.go` and `cluster/member.go` stop writing the three literal lines into `Extra` and
call `instance.MemoryExtra(mb, profile)`, which is the only other caller. A test (15.2) fails when the expression `mb/4`, `mb/2` or `mb/16` appears in `internal/cluster` or `internal/localsettings`.

### The formulas (integer arithmetic, MiB; `m` the share, `c` the connection count; all ratios provisional)

| Profile | `shared_buffers` | `effective_cache_size` | `maintenance_work_mem` | `work_mem` |
|---|---|---|---|---|
| `balanced` (default) | `m / 4` | `m / 2` | `min(m / 16, 2048)` | not set (PostgreSQL's 4 MB) |
| `cache` | `m x 2 / 5` (40 percent) | `m x 3 / 5` | `min(m / 16, 2048)` | not set |
| `analytic` | `m / 4` | `m x 3 / 5` | `min(m / 8, 4096)` | `clamp((m - sb) / 4 / c, 4, 256)` |
| `custom` | `m x sharedBuffers` | `m x effectiveCacheSize` | `min(m x maintenanceWorkMem, maintenanceWorkMemMaxMB)` | `workMemMB` or not set |

`balanced` is **today's values byte for byte**: the same three expressions as `MemorySettings` (K1), the same `MB` strings, nothing else set. The 40 percent of `cache` is the most the PostgreSQL documentation expects to be useful for `shared_buffers`
(architecture section, task 18); the other ratios are proposals. The ranges of `custom` are in section 6; the rules: `sharedBuffers <= 0.40` (a value above `0.25` gives a warning that names the double buffering), `sharedBuffers + maintenanceWorkMem <= 0.9`, `effectiveCacheSize >= sharedBuffers`.
**Why they are provisional (task 21, open decision M-d):** a page that is read into the shared buffers is usually also in the cache of the operating system, so a larger pool is not free (it holds a second copy of the hot pages, and `effective_cache_size` is only a planner
hint); whether `cache` helps a read-heavy cluster, and by how much, is a measurement. The profile table is data in one file, so changing a ratio after the measurements is a one-line change and a test.

### Existing clusters and how a change is applied

- A server without a stored profile is `balanced` and renders exactly as before (test 15.1: for every `mb` from 512 to 2^24 in steps that include every power of two and its neighbours, `MemoryPlan(balanced).Settings()` equals a copy of the 0.2.0 expressions that the test keeps as `legacyMemorySettings`).
  The `Extra` entries that setup wrote stay and keep winning over the derived values (K1); a profile change deletes them when it is taken up at a restart (section 13, step 5, as `localsettings.Update` does).
- **`work_mem` is added to `DerivedDefaults`** (K1, K5), so a `work_mem` that a profile derives is written before the include of the override file and an
  override of the Configuration page wins over it, as for the other three; the override check of the advice and `memoryOverrides` cover it.
- **At the setup and the join:** the form (section 18) offers the profile (when `profiles.enabled` is not yet known at setup: the form shows it under "Advanced" and stores `balanced` by default); the request field is `memoryQuota.profile` and `memoryQuota.custom`. This is an installation option and is not behind the switch (rule 1, "Not behind the switch").
- **Later, one server:** `PATCH /this-server/settings` with `memoryQuota.profile` (local, never forwarded, K3): the server reads the `warmup` setting through the leader first (`profiles` must be on; a read that fails is a refusal, 503), passes the calculator of M15, and **stages** the whole request (the profile, and the quota when the request carries one) for every instance of the server (section 13); the instance takes it up at a restart that an administrator starts, and `restartRequired` says so per setting. For a server with shares (section 13) it is refused with `memory_shares_present`.
- **Later, the cluster or several servers:** `computeMemoryAdvice` with `profile`, then `applyMemoryAdvice` (section 13): the leader stages every instance, nothing changes in a running instance, and the restart is the administrator's.
- A profile never changes a value of the Configuration page's override file; an override of one of the four settings wins and is reported (`memoryOverrides`).
- **All four profiles are offered in 0.3.0 (M11).** `balanced` stays the default and byte for byte today's values. `cache`, `analytic` and `custom` carry
  the label **"provisional until measured"** in the console (the select and the server card), in the output of `kingres-cli` (a column and a note) and in
  the guide, until the owner's M-d after task 21. **The cost, said plainly:** `analytic` puts a large `work_mem` (up to 256 MB per sort or hash node of
  every connection) and a `maintenance_work_mem` up to 4 GiB in the hands of an administrator before any measurement, and `custom` any ratio in its
  ranges; what bounds them is the calculator of M15 (section 13), which refuses a profile whose backends, with the pools and the reserve, would exceed
  the physical memory of a server (`memory_overcommitted`), and the ceiling, which refuses pools above it.

## 16. Huge pages and host checks (part 4, task 19)

**What is reported** (`refreshHostReport` reads; `getHostReport` returns the stored report with its time and never reads a server; the card on the server
page, the step of the setup): per server and per instance, without root.

| Item | How it is read | Notes |
|---|---|---|
| `huge_pages` and `huge_pages_status` of each running instance | `pg_catalog.pg_settings` through the reading session (P12) | `off` with `huge_pages = try` means "the host had no pages; PostgreSQL fell back and the server runs": shown as a warning, not an error |
| Pages the instance needs | `shared_memory_size_in_huge_pages` from `pg_settings` of a running instance. For a **planned** value: never `-C` on the instance's own data directory (P12: the parameter is runtime-computed, so `-C` takes the lock file, fails beside a running instance and would make a start fail beside a stopped one). Instead the server makes a **scratch data directory** (`initdb` into a temporary directory under its data root, as the scratch instance of `preload.check` does), runs `postgres -D <scratch> -C shared_memory_size_in_huge_pages` with the instance's memory-relevant settings passed as `-c` (`shared_buffers=<planned>`, `max_connections`, `max_worker_processes`, `max_wal_senders`, `max_prepared_transactions`, `max_locks_per_transaction`, `wal_buffers`, `shared_preload_libraries`), and removes the directory. Single flight per server; on request only | `-1` means the platform has no huge pages. **[Needs verification]** T-P12: the scratch figure equals the figure of the instance after a restart with the planned value, within one page, on both majors |
| What the host has | `/proc/meminfo` (`HugePages_Total`, `_Free`, `_Rsvd`, `_Surp`, `Hugepagesize`) and `/sys/kernel/mm/hugepages/hugepages-<size>kB/nr_hugepages` | World-readable on Linux; **[Needs verification]** on the packaged distributions and in a container (where `/proc/sys` can be read-only) |
| Need over all instances of the server | the sum of the pages of the running instances; a restart needs no more, because an instance stops before it starts again | The recommended reservation is that sum plus one page per instance as slack (the documentation says that a larger value is appropriate when other programs use huge pages) |
| Transparent huge pages | `/sys/kernel/mm/transparent_hugepage/enabled`, `defrag` | Reported with the value the guide recommends. The PostgreSQL documentation of this tree does not give a recommendation for them, so the recommended value is **[Needs verification]** by task 21 (the guide's wording is settled with the measurements) |
| Swappiness | `/proc/sys/vm/swappiness` | the same |
| Overcommit | `/proc/sys/vm/overcommit_memory`, `overcommit_ratio` | the documentation does say `vm.overcommit_memory = 2` for a server that must not meet the OOM killer (`runtime.sgml:1388`); shown with that value as the recommended one and the reason |

The page lists for each item `current`, `recommended` and a sentence; nothing here is changed by `kingresd`.

**The root script of the package** (`kingres-memory-host.sh`; run by an operator as root, never by `kingresd`). Because root runs it, it is installed
**owned by root, mode 0755, in a root-owned directory** that the `kingres` user cannot write (the package's library directory under `/usr`, never under
`/var/lib/kingres`, which the service may write); **[Needs verification]** the exact path with the deb and rpm layouts, and the page shows that absolute
path. The command the page offers to copy is built from the integer of the report (`pages`), never from a text that came over the API.

- `check`: prints the same report as text (it needs no root).
- `reserve --pages N [--dry-run] [--force]`: writes `/etc/sysctl.d/90-kingres-hugepages.conf` with `vm.nr_hugepages = N` and applies it with `sysctl -p`
  of that file, then **reads `nr_hugepages` back** and reports a shortfall (a fragmented host can give fewer pages than asked, and reserving can take long
  and reclaim the page cache under the running instances; the script says so before it starts). **It refuses**: not root; `N` below the pages in use now
  (`HugePages_Total - HugePages_Free + HugePages_Rsvd`: pages reserved by a mapping and not yet touched belong to it); `N` above the need it reads itself
  (`shared_memory_size_in_huge_pages` of the running postmasters it finds, plus one page each) times 1.25, unless `--force`; and, even with `--force`,
  `N x Hugepagesize` above 60 percent of `MemTotal`, the hard limit of the ceiling of M15 (huge pages are not swappable and serve neither the page cache
  nor the private memory of a backend; a server whose pools are above that, which the calculator shows as "above the ceiling", runs as today with
  `huge_pages = try` and no reservation, and the script says so; a share of pools between the default ceiling of 50 percent and 60 percent is reserved
  only after a warning); a kernel without `nr_hugepages`; `/proc/sys` read-only (a container: it prints that the
  reservation belongs to the host); a second run with the same value does nothing (idempotent). It prints the exact commands it runs.
- `release`: removes the file and sets the value to what is in use, never below.
- The script has nothing to do with the WAL directory: by M14 `kingresd` prepares it itself (section 17). The script is for huge pages only.
- It never touches PostgreSQL, the configuration or the data, never restarts anything, and prints that the instances must be restarted to use the new
  pages (`huge_pages = try` then maps them). A reservation that is short after a reboot is lost silently by `try`; the host report shows it.

**Why the parameter stays refused on the Configuration page.** `huge_pages = on` stops a server that cannot map the pages from starting (P12, `sysv_shmem.c` 639-730) and a pushed value is applied by a restart of every instance; the page already refuses
it (`startRisk`, K5). With the default `try` nothing needs to be set: what is missing is the reservation in the operating system. A cluster whose operator wants `on` sets it on each server by hand after `reserve`, knowing the consequence.
**Why the helper of phase 19 is not used:** it is root-owned and installs signed packages and nothing else ([ADR 0036](../adr/0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md)); widening it would put a second purpose into the one program that has root, for a
host setting that an operator makes once.

**The step of the setup** (M4, "a checked step"): the setup form shows the report of this machine for the chosen quota: how much memory it has, the huge pages that the chosen quota and profile would need (the scratch-directory figure of the table above, made with the settings that the setup will write; **[Needs verification]** T-P12b, that it matches the first instance), what the host has reserved, and the
command to run as root. It is informational: nothing blocks the setup, because with `try` a missing reservation is not an error. After the first instance exists the exact figure appears on the server page.

## 17. The WAL directory (part 4, task 20, M8, M10, M14, M17, M18)

### One fixed WAL root, and no new access for the service (M14)

The owner decided (M14 as now decided, [ADR 0051](../adr/0051-the-wal-of-a-server-lives-below-one-fixed-root-and-the-service-gets-no-new-access.md),
which supersedes ADR 0050) that the WAL of the instances of a server lives below **one fixed root, `/var/lib/kingres/wal`**, which is below the path the
packaged service may already write. **The unit keeps `ProtectSystem=strict`, its `ReadWritePaths` are not widened, its capability sets stay empty, and no
helper is added: `kingresd` gets nothing new.** (The first form of M14, a capability `CAP_CHOWN` below a list of mount roots, was replaced the same day,
after a check showed that the capability reached further than the owner had been told; ADR 0051 tells the history.)

- **What an operator does.** Only this: mount the device at `/var/lib/kingres/wal` (for example a line in `/etc/fstab`). Attaching and mounting a disk is
  a job of the operating system.
- **What the package does.** It creates `/var/lib/kingres/wal` and puts its ownership right, also after a file system was mounted there (the root
  directory of a new file system belongs to root), by **one fixed rule, `/usr/lib/tmpfiles.d/kingres-wal.conf`**:
  `d /var/lib/kingres/wal 0700 kingres kingres -` (`d` creates the directory and sets the mode and the owner of an existing one). systemd applies it
  at boot (`systemd-tmpfiles-setup.service`, after the local file systems are mounted), and the unit applies it again at every start of the service by
  `ExecStartPre=+/usr/bin/systemd-tmpfiles --create /usr/lib/tmpfiles.d/kingres-wal.conf` (the `+` runs this one constant command with privilege). The
  boot run covers a device mounted from `/etc/fstab`; the start run covers a device mounted after the boot and before the next start of the service
  (also a manager-only restart: `systemctl kill --kill-whom=main --signal=SIGTERM kingres`, which keeps the instances running, packaging README). The
  command and the path are constants: they take no input from `kingresd`, from the console or from any file `kingresd` can write, so they give
  `kingresd` nothing.
- **The unit names the WAL root in `RequiresMountsFor=/var/lib/kingres/wal`**, next to the data path, so that after a reboot the service starts only
  when a configured device is mounted. When no device is configured (no mount unit for the path exists) the directive adds only the dependencies on the
  mounts of its parents, which the data path already has: harmless. **When a configured device fails to mount, the service does not start** on that
  server: `kingresd` is down there and none of its instances run (the cost, said plainly; the other servers' monitors raise `serverDown`). The operator
  recovers by fixing the mount, or by commenting out its line in `/etc/fstab` and running `systemctl daemon-reload` and `systemctl start kingres`; the
  instances whose WAL is on the missing device then stay down with `walDirectoryUnrecognised` until it is back, and the others start.
- **What `kingresd` does.** Everything else, by itself: it offers the WAL root (the only path accepted) in the console and at the setup and the join;
  it checks it (below); it creates `<root>/<instance>/pg_wal` with the markers beside it; it runs `initdb --waldir`, `pg_basebackup --waldir` and the
  move. The confirmation shows the mount source and the mount point. A WAL directory anywhere else is refused with `outside_wal_root`, and the text
  names `/var/lib/kingres/wal` and says to mount the device there.
- **A cost to state:** every instance of a server shares the one WAL device; a server cannot give its instances different WAL devices.
- **[Needs verification]** by a packaging test under the real unit on the Debian and the RPM targets (W-M1): that a file system mounted at
  `/var/lib/kingres/wal` is writable inside the service's mount namespace with `ProtectSystem=strict` and `ReadWritePaths=/var/lib/kingres`, when it
  is mounted before the service starts and when it is mounted while the service runs; that the ownership rule works at boot and at a service start; and
  what an operator must do after mounting a device while the service runs. **The design's expectation, until the test says otherwise:** a mount made
  while the service runs needs a start of the service for the ownership rule to run (and, if the mount does not reach the running namespace, for a new
  namespace); the manager-only restart above is enough and keeps the instances running; a full `systemctl restart kingres` restarts the instances of
  that server and is not needed. Nothing restarts by itself: the console says which command to run.
- **SELinux on the RPM targets.** The package ships no policy module and no file context; `kingresd`, `pg_ctl` and `postgres` run in
  `unconfined_service_t`, an unconfined domain, and `/var/lib(/.*)?` is `var_lib_t` (`kingres/packaging/rpm/README.md`, "SELinux"). A file system
  mounted at `/var/lib/kingres/wal` keeps the labels of its own files (or the type its mount options give); an unconfined domain is not held to a file
  type, so no label is required, and the check does not compare labels. It **probes** instead: after the ownership rule, it creates, syncs and removes a
  file through the handle of the directory (as `checkDirectory` does), and reports `selinux_context` only when that probe is denied on an enforcing host.
  **[Needs verification]** (T-W9): the rules read by `kingres/packaging/test/test-rpm-selinux.sh` with `sesearch` for `unconfined_service_t` on
  `var_lib_t`, `unlabeled_t`, `default_t` and `file_t` (`dir { setattr add_name remove_name write }`, `file { create write unlink }`), on the four
  targets (the test machine has no SELinux, so the service is not run enforcing).
- **Documents that change when this is built** (not changed now; they are true today): the comments of `kingres/packaging/deb/kingres.service` and of
  the RPM unit (the new `ExecStartPre=+` and `RequiresMountsFor` lines), the package's file list (the `tmpfiles.d` file), `kingres/packaging/README.md`
  and `kingres/packaging/rpm/README.md` (the WAL root and its label), `README.Debian` and `README.rpm`, and the image notes of `kingres/packaging/docker`
  (a volume for the WAL root), and the packaging tests `kingres/packaging/test/test-deb.sh`, `test-rpm.sh` and `test-image.sh` (W-M1 and the
  checks of the new unit lines). The sandbox, the capability sets and ADR 0036 are not changed.

### The checks of the WAL root (setup, join, move)

`walcheck.Check`, the body of `POST /wal/check`, opens `/var/lib/kingres` with `O_DIRECTORY | O_NOFOLLOW` and then `wal` below that handle with
`O_DIRECTORY | O_NOFOLLOW`, and examines the directory **only through that handle**:

0. the server does not run in a container (`KINGRES_PACKAGING=image` or the setting `orchestrator`, phase 21); in a container the answer is `container` before anything is opened, because this release has no WAL volume there;
1. the path named is exactly `/var/lib/kingres/wal`; anything else is `outside_wal_root` (the text names the root and says to mount the device there);
   the root and `/var/lib/kingres` are not symbolic links;
2. **a file system is really mounted there**: the root is a mount point (its device, `fstat` of the handle, differs from the device of
   `/var/lib/kingres`, and `/proc/self/mountinfo` has an entry whose mount point is the root); a directory where nothing is mounted is
   `not_a_mount_point`, **whatever device the data is on**. The check returns the mount source and the mount point from `mountinfo`, which the
   confirmation and the audit event of the operation show;
3. it is another device than the data directory (a bind mount of the data's own file system is `same_device_as_data`);
4. the file system type (`fstatfs` of the handle) is on the allowlist: `ext4` (and `ext2`/`ext3`, the same magic), `xfs`, `btrfs`, `zfs`; anything else
   is `filesystem_not_supported` with the type named (in particular `tmpfs` and `ramfs`, where the WAL is lost at a power loss with every acknowledged
   commit, `nfs`, `cifs`/`smb`, `fuse` and `overlay`); decision M27;
5. it is owned by `kingres` with mode 0700; else `not_owned`, with the sentence that the package's ownership rule runs at the next start of the service
   (the manager-only restart is enough);
6. it holds nothing but `lost+found`, the root marker `.kingres-wal-root` of **this** cluster and server, and instance directories whose markers name
   this cluster and server; anything else is `not_empty`, so `kingresd` never uses a directory with somebody else's data; a root marker of another
   cluster (a reset server) is accepted only when no instance directory is left beside it, and is then rewritten;
7. the size, computed (below); else `wal_device_too_small`;
8. the write probe (create, sync and remove a file through the handle); a denial is `selinux_context` on an enforcing host, else `not_writable`.

### At the setup and at the join

The two refusals (`cluster/init.go` ~82, `cluster/join.go` ~74, K15) are replaced by the checks above and, when they pass, by the preparation of the
root (`POST /wal/prepare`, run locally by the setup or join task of that server: it repeats the checks on its own handle and writes the root marker), plus:

- **the size, computed and not fixed.** Every instance of the server writes into the same device, so the need is the sum over the instances of the
  server of `max_wal_size + wal_keep_size + (the number of standbys of its group) x SlotLimitBytes` (a physical slot may retain up to `SlotLimitBytes`,
  4 GiB, before the agent drops it, K22, and PostgreSQL itself has no bound because `max_slot_wal_keep_size` is refused on the Configuration page), plus
  one `max_wal_size` as the margin for the logical slot of a bucket move (`wal_level = logical` is fixed), **plus the WAL allowance of other features**
  per instance. Below that: a refusal with the figures. At the
  setup the figures are those that the setup will write (one instance, the replica count of the cluster). The check runs again when an instance is added
  to the server (a standby of another group), and the Configuration push of `max_wal_size` and `wal_keep_size` gets a warning per server whose WAL device
  would then be too small.
- **The WAL allowance of other features** is one input of the size, `walAllowanceBytes(instance)`, a function with one term per feature that keeps WAL
  on the instance beyond the terms above; in 0.3.0 it is zero. Release 0.4.0 fills it, and this phase relies on each of those phases to bound its own term
  and to refuse to switch itself on when the term does not fit the WAL device of a server that has a WAL root: **phase 22** (backup) for the archive
  backlog of `archive_mode = always` on every instance during an outage of the repository (a bound in bytes or segments per instance, beyond which its own
  rule gives up the backlog loudly, so that one repository outage cannot fill the shared device of every instance of a server at once), and **phase 24**
  (live transfer) for `liveTransfer.maxRetainedWalBytes` per active transfer slot of an instance. The size check above, the warning of the Configuration
  push and the alerts below all use the same function, so when a later phase adds its term an existing device that becomes too small is shown at once
  (an alert, not a refusal of what runs).
- **M17:** a cluster of one server, or one whose map group has no standby, gets a separate WAL for the instance that holds the system database **only
  at the setup**: a move of that instance is refused later (below).

**The layout below the root** keeps every file of `kingresd` out of the directory that PostgreSQL's tools see (K26: `pg_rewind` copies or removes any
file of `pg_wal`, and `--waldir` refuses a directory that is not empty):

```
/var/lib/kingres/wal/.kingres-wal-root          the root marker (cluster id, server id)
/var/lib/kingres/wal/<instance>/                one per instance (the name of Manager.Dir(id)), mode 0700
/var/lib/kingres/wal/<instance>/.kingres-wal    the instance marker (cluster id, instance id, a random token)
/var/lib/kingres/wal/<instance>/pg_wal/         the WAL itself: the target of the link <data directory>/pg_wal
```

`Manager.Init` and `Manager.InitStandby` first verify the root marker (a device that is not mounted at that moment has none: the creation is refused with
`walDirectoryUnrecognised`, nothing is created on the empty mount point), then create the instance directory with its marker, and pass
`--waldir=<root>/<instance>/pg_wal` to `initdb` or `pg_basebackup` (the directory is absent, so the tool creates it with mode 0700; P13, both majors).
A leftover instance directory of this cluster and instance is reused only when its `pg_wal` is empty; a leftover of another instance is refused (never
deleted). The standby inherits `WalRoot` from the settings of the server's own instance like the other settings (K2). `ManagedSettings` gets `WalRoot`,
`WalToken` and `WalDevice` (the mount source and the file system type recorded when the root was accepted, for the report), and the instance marker gets
`WalPath`. The contract field `dataPaths.walDirectory` (setup init and join, `LocalSettings`) becomes real, with `/var/lib/kingres/wal` as its only
accepted value; the join request reaches the new server through the field `walDirectory` of `wire.CreateInstanceRequest` (omitted when empty, so a
mixed-version pair does not see it). The internal protocol version stays 1.

**The WAL directory is recognised again at every start, by its marker.** The condition is one: **the instance has a `WalRoot` in its local settings,
or a move's state file** (never "its `pg_wal` is a link": an instance of 0.2.0 whose `pg_wal` an operator linked by hand, by PostgreSQL's documented
procedure, has no `WalRoot` and is started as before, rule 1). For such an instance `Manager.Start` (every start, whoever asks) and
`Manager.InitStandby` check: the link target exists and is a directory named `pg_wal` inside an instance directory whose marker holds this cluster,
this instance and the expected token, and the file system type is on the allowlist. **The expected token** is the one of the local settings; while a
state file exists, it is the token of `target` for a link into `target` and the previous token (kept in the state file) for a link into `source` (a
rollback). If a condition fails the instance is **not started**: `kingresd` retries it every 30 seconds and raises `walDirectoryUnrecognised`; when the
device is mounted the next try starts it and the alert clears by itself (for a primary the retry is the lease manager's start, below). The device
number is not a condition (it can change at a reboot); a change is shown as `deviceChanged`. This is a change of `Manager.Start` for every instance
that has a `WalRoot`; an instance without one is not affected (rule 1, "Not behind the switch").

**There is no way back into the data directory in this release.** A WAL directory chosen at the setup or by a move cannot be moved back into the data
directory; the confirmation of the setup field and of the move says so (decision M23).

### What else must follow the directory (task 20: backup, the standby base backup, the removal of a server, the reports)

| Place | What it does today | What changes |
|---|---|---|
| Base backup of a new standby (`InitStandby`) | `pg_basebackup` without `--waldir`, so the WAL of the standby is inside its data directory | `--waldir=<WalRoot>/<id>/pg_wal` after the root marker was verified (above). When the creation fails, its cleanup removes the instance's `pg_wal` below the WAL root as well as the instance directory it made, after the instance marker's cluster, instance and token matched, so that a second try is not refused by a non-empty `--waldir` |
| Rebuild of a standby (`RebaseStandby`) | `os.RemoveAll` of the data directory, then `pg_basebackup -D data` (`instance/standby.go:360-368`): the link `pg_wal` goes, the WAL directory it pointed at stays full | Before the base backup, `RebaseStandby` also empties `<WalRoot>/<id>/pg_wal` (that directory only, after the instance marker's cluster, instance and token matched) and keeps the marker; then `pg_basebackup --waldir` finds it empty. Without this the automatic repair of a standby would fail every time |
| `pg_rewind` of an old primary | reads `pg_wal` through the link | No change: the markers are beside `pg_wal`, never in it, so the rewind never sees them (test T-W6 starts the instance through the guard afterwards) |
| Base backup from an instance under a move | | Not taken from an instance that has a `wal-move.json` (the old directory of a move would be copied with it); the creation waits or is refused with the reason, and a standby creation removes a directory named `pg_wal.kingres-moved-*` from what it received |
| Removal of an instance and of a server (`Manager.Remove`, `node/reset`, `leave-cluster`) | Removes the instance directory | Also removes `<WalRoot>/<id>` after checking that `pg_wal` of the instance is a link into it and that the marker's token matches; never the root itself; when the last instance directory of this server is gone it removes the root marker too, so that a new setup on the same device is accepted; a leftover is reported, not deleted |
| Disk reports and `diskSpaceLow` | `serverinfo.Resources(disks, quota)` takes the purposes and paths the caller names (K16) | The caller adds the purpose `wal` for `WalRoot` when it is set; for that purpose the alert compares the bytes left with the computed need of the size check (the WAL allowance of other features included), not the percentage of a data disk, and it is the parent alert of a full WAL device: the alerts of the later phases about the same device (an archive backlog, a retained transfer slot) name it as their cause. **[Needs verification]** the caller of `Resources` (not read in this task) |
| File-level backup | In 0.3.0 KingresDB has none of its own (the logical export is the project's; physical backup is the operator's); release 0.4.0 adds the managed backup of phase 22 | The guide of 0.3.0 says that a file-level backup made by the operator must include the WAL root, and that a `pg_basebackup` follows `pg_wal` as PostgreSQL does. From 0.4.0 the managed backup follows `pg_wal` through the link and restores the markers that this phase keeps beside it; this phase relies on phase 22 for that, and the guide sentence is replaced in that release |
| The monitor | Reads `pg_wal_lsn_diff` and the like, never the path | Its runner on every server raises `walMoveIncomplete` from the local state file of a move and `walDirectoryUnrecognised` from the refused starts (section 20) |

The guide says that the instances of a server share the WAL device, so that one lagging standby instance can fill it for the primary beside it; that the
size of the device is to be chosen with the figure of the size check; and that an `umount` of the device on the host while the service runs can succeed
outside the service's mount namespace while the instances still write to it (general knowledge of mount namespaces, part of W-M1), so the device is
unmounted only with the service stopped. It says (M17) that the WAL of the instance that holds the system database is never moved in place: a
cluster of one server, or one whose map group has no standby, gives that instance a separate WAL only at the setup, and a larger cluster moves it
after a switchover of the map group; and (M18) that the WAL of a primary with a ready standby is moved after a switchover of its group.

### Moving the WAL of an existing server: the task `wal.move` (the last task of the build, M8; ships with 0.3.0 without a condition, M10)

This is the most conservative part of the phase, because it is the one task that stops an instance and changes its files. By M10 it ships with 0.3.0
whatever happens, and a fault test of it that fails holds the release back (section 25). The target is always the WAL root `/var/lib/kingres/wal`
(M14): a move takes the WAL of an instance from its data directory into the root and in no other direction.

**Decided by recommendation on 2026-12-02 (owner may overrule): no move between two directories below the root.** The question this design left open was
whether the task should also move the WAL "from one instance directory to a new one below the same root" when the device of the root was replaced.
Options: (a) build it (a second direction of the state machine, with its own fault points and cluster tests); (b) do not build it: a replaced device is a
mount, the root path does not change, and the operator copies the root with its markers while the service is stopped (a procedure in the operator
guide); (c) build only the check that tells a root whose device was replaced from an unrecognised one. Recommendation and decision: (b). Reasons: the root is
one fixed path (M14), so "another directory below the root" is never a new place for a device, only the same device under another instance directory, which
nobody asks for; a move that stops an instance and changes its files is the riskiest part of the phase (M10 makes its fault tests a gate of the
release), so a second direction doubles that gate for a case that a copy of one root already solves; and the markers (root, instance and token) are the
identity of the WAL, so a copy that keeps them is recognised at the next start without any code. What follows in the code: an instance that already has its
WAL below the root is skipped (`alreadyBelowRoot`), and a `pg_wal` that is a link without a `WalRoot` is refused with `wal_link_unknown`; the sentence on
the `swapping` phase about an old link below the root describes a case that the task does not reach and is kept only as the description of what the
recovery would do with a link it finds. The operator guide has the procedure; the limitations page says that it is not exercised by a test.

**Its own switch.** `walMove.enabled` (default off) is separate from the master switch: switching the master on never switches it on. A move is started
only when `enabled` and `walMove.enabled` are both on (`PrepareWalMove` reads them). Once a move is submitted, **no step tests the switches**: switching
either off neither cancels nor pauses it (section 9, point 5), because a move that has stopped its instance must end, not wait. The WAL card, the state
of a move, its resume and its cancel stay reachable while the feature is off (section 18).

**Its subject.** The subject of `wal.move` is of its own type, `walmove`, `<serverId>`, not `server`: a failover of the server has the subject
`server/<id>` (`failover/service.go:26`), and the rule "one unfinished task per subject" counts a paused task (the unique index of `0001_init.sql`), so a
move with that subject would refuse every failover of its server for as long as it exists, paused or not. With its own type, the subject only keeps two
moves of one server apart; what keeps a move apart from a failover and the operations on its instances is the triggers of section 5 and the guard below.

**What is refused** (by `PrepareWalMove`, and again by the step `Check the plan` and right before each stop, because roles change):

- **the instance that holds the system database of the control plane** (the primary of the map group, ADR 0018): 409 `wal_move_system_database`, **M17:
  it is never moved in place.** Hand the role over first (a switchover of the map group); its standby instances can then be moved like any other. The
  task's own store, and the leader that runs it, must never depend on the instance it stops. **A cluster of one server, or one whose map group has no
  standby, therefore cannot move that WAL; it gets a separate WAL only at the setup.** The text of the refusal says exactly this, and the guide says it.
- **the primary of a group that has a ready standby** (M18): 409 `wal_move_switchover_required`. The task does not switch over by itself; the
  administrator runs the switchover (`POST /servers/{id}/failover`, which exists) and starts the move when it has **completed**, and the task checks the
  role itself at `Check the plan` and before the stop. (An automatic failover acts on a dead server, not on a stopped instance, so the stop of a primary is
  an outage of its group for the stop, the copy and the start, however many standbys it has.)
- the primary of a group **without** a ready standby (replica count 0, or the standby is down): allowed only with `acknowledgePrimaryOutage: true`
  besides `acknowledgeDowntime`, and the confirmation names the group and the figure of the downtime.
- **an instance whose `pg_wal` is a link that `kingresd` did not make** (no `WalRoot` and no marker, for example a link made by hand on 0.2.0):
  `wal_link_unknown`, with the sentence that the operator moves it back by PostgreSQL's procedure first; the move never touches a directory it did not
  create.
- a server whose instances' `pg_wal` is larger than the root allows, or a root that fails any check above (same reasons).
- the slot risk (decision M29), measured by the step `Check the plan`: the WAL rate of the primary (two readings of `pg_current_wal_lsn()` a minute
  apart) times the estimated stop time (the size of `pg_wal` divided by the measured copy rate of a test file on the root, plus a minute), plus the
  slot's present retention, above half of `SlotLimitBytes`: the task fails with `wal_move_slot_risk` and the figures, before any stop. While a standby is
  stopped for the copy, the server watches its slot's retention on the primary at every status poll; when it passes three quarters of `SlotLimitBytes`
  before the point of no return, the move rolls back and the standby is started to catch up (the agent would otherwise drop the slot and rebuild it).
- while a task of a kind that the exclusion triggers of section 5 name is pending or running (409 `operation_in_progress`).

**The order.** Per server, standby instances first, then the server's own instance, then a promoted standby (a primary of another group). The next
instance starts only after the previous is `done`.

**The synchronous copy.** A standby of a group with durability `sync` or `syncApply` that stops would make every commit of those databases hang until the
primary stops waiting for it (`StandbySyncGrace`, 30 s by default, K22). So the step before the stop takes the standby out of the synchronous set by the
rule the agent already has (the same decision as after the grace, made at once and recorded as planned), and the step after the start waits until it is
back in it. For the time of the move the group has no synchronous copy; the confirmation says so. **[Needs verification]** (T-W5) that the agent's rule
can be asked for at once, and the commit latency of a `syncApply` database during the move.

**No pre-copy in this release.** A copy while the instance runs cannot be made safe by a file comparison (segments are recycled by a rename that keeps the
time, every segment has the same size, and the newest name in `pg_wal` is a recycled future segment, not the one being written). The whole copy is made
with the instance stopped; the downtime is the copy of `pg_wal` (E10 measures it, and the confirmation shows the estimate). Decision M23.

**The guard of the instances under a move.** While an instance has a `wal-move.json` in a phase before `done`, the operations of the manager and of the
standby agent on it are limited, except the move's own steps and the local recovery:

- **never refused:** the stop of the service's shutdown (`Manager.StopForShutdown`, `ExecStop` with `-stop-instances`) and the fence of the lease
  manager (`Manager.StopImmediate`, a primary that lost its lease): an instance that runs is stopped by them as always, and the local recovery handles a
  stopped instance in every phase at the next start;
- **before the point of no return:** every start, restart, stop by request, rebuild, rewind and removal is refused with `wal_move_in_progress`
  (including the standby agent's start of a standby that is not up and its removal of a standby that the plan no longer names);
- **after the point of no return** (`starting`, `started`, `cleanup`): only a rebuild, a rewind and a removal are refused; a start is allowed, and the
  start of a primary goes through the lease manager's path ("nothing but this path starts the primary", `lease/manager.go:519`), which the guard lets pass.

The task kinds that would reach the instance are refused by the triggers of section 5 while the move is pending or running (`KX-P20-A`: `instance.*`,
`server.remove`, `server.leave` of that server), and the plans of `config.restart` and `standby.reconcile` skip the instance and say so (a `config.restart`
then does not report a failed restart, and a staged memory change of that instance stays staged; it is taken up at a later restart).

**When the server of a move stops answering.** The leader's step polls the server; when the server does not answer for `walMove.orphanMinutes`, the step
pauses the task (it is committed after the first stop) with the reason `serverUnreachable`: from then on the server's own recovery owns the instance
(below), and a paused move holds no failover (its subject is its own, and KX005 counts `pending` and `running` only), so the automatic failover of a dead
server is not held. When the server answers again, the term hook resumes the move and the step reads the state file and goes on. **A move of a server
that is gone for good** is ended by its cancel, which on a paused committed task ends it as failed with the `CanceledNote` "the server did not come back;
nothing was undone from the leader; the server's local recovery brings its instance to a safe state if it returns", and then `server.remove` of the dead
server is accepted.

**The state file.** `<instance directory>/wal-move.json` (beside `pgdata`, not in it, so a base backup does not copy it) holds
`{task, cluster, instance, phase, source, target, token, previousToken, previousWalRoot, stopLsn, stopCheckpoint, orphanMinutes, startedAt, pauseReason}`.
Every change of the state is written **before** the action it announces (an intent), atomically and fsynced, and every step reads it first and does only
what the state says is missing, so a step run again (a change of leader, a crash of `kingresd`, a reboot) is safe.

**Every step that follows the stop re-checks that the instance is really stopped**: no live postmaster (`Manager.Running`, which also sees a postmaster
that is still shutting down) and `pg_controldata` says `shut down` (a standby: `shut down in recovery`); each step on the server holds the instance's
lifecycle lock (K22) for its length.

| Phase (per instance; the state written before the action) | What it does | Before or after the point of no return | If it fails or `kingresd` or the machine dies |
|---|---|---|---|
| `prepared` | `Check the plan` passed; the target `<root>/<id>/` is created (0700) with its marker and the new token (the root was prepared by `POST /wal/prepare`) | before | nothing changed but an empty instance directory with a marker; the recovery removes it |
| `stopping` | Takes the standby out of the synchronous set when it is one; then the manager's fast stop. The manager's stop today is `pg_ctl stop -m fast -w -t 60` (`stopTO`, K22); the move uses its own path: it requests the fast shutdown and then **waits for the postmaster to end without giving up while it runs**, up to `walMove.stopWaitMinutes`, extending its lease for the wait | before | the shutdown goes on by itself; a stop is never reported as "not stopped" while it runs. Past `stopWaitMinutes` the task pauses with the state; the server waits for the end of the shutdown and then follows the recovery of `stopped` |
| `stopped` | Records `stopLsn` and `stopCheckpoint` from `pg_controldata` | before | the recovery starts the instance from its own `pg_wal` (nothing was changed) |
| `copying` | Copies every file and directory of `pg_wal` (including `archive_status` and `summaries`) into `<root>/<id>/pg_wal/`, each to a temporary name, fsynced and renamed; then fsyncs the directories; then compares the segment of `stopCheckpoint`'s redo location byte for byte and every file's size | before | the old `pg_wal` is untouched; the recovery removes the partial copy and starts the instance from the old directory |
| `copied` | (the copy is complete) | before | the same |
| `swapping` | `rename pg_wal -> pg_wal.kingres-moved-<task>`, then `symlink <root>/<id>/pg_wal -> pg_wal`, then fsync of the data directory. When `pg_wal` was already a link made by `kingresd` (a move from one instance directory to a new one below the root), the old link is renamed the same way and the old instance directory is kept, to be removed in `cleanup` | before | the recovery **first** checks that `pg_controldata` still shows `stopCheckpoint` (no start has happened; if it does not, the recovery stops, leaves everything as it is and raises `walMoveIncomplete` with the reason for an operator, because something started the instance against the rules). Then it inspects the files: **only when `pg_wal.kingres-moved-<task>` exists** does it remove `pg_wal` (a link that points at `target` of the state file, or a directory that holds only empty `archive_status` and `summaries`, P16) and rename the old one back; when `pg_wal.kingres-moved-<task>` does not exist, the rename never happened and `pg_wal` (a directory or the original link) is left alone. It then starts the instance from the old directory (a standby by itself; a primary through the lease manager's path) |
| `swapped` | The link is made; the instance's local settings get the new `WalRoot` and `WalToken` (the previous ones are in the state file and are put back by a rollback) | before | the same as `swapping` |
| `starting` | **The point of no return**: written before the start is issued. From here the instance may write WAL into the new directory (a primary's end-of-recovery checkpoint, a standby's received WAL), so **nothing is ever renamed back**. The manager starts the instance (without adopting a staged memory change, section 13; a primary through the lease manager's path); the start check reads the token from the local settings written in `swapped` | after | the recovery starts the instance on the new directory (after the checks of "recognised again at every start"); if it does not start, it stays down with the alert `walMoveIncomplete` and the page shows the state and the manual procedure of the guide; the old directory is kept |
| `started` | Waits for connections, checks `SHOW data_directory` and that `pg_ls_waldir()` lists files; for a standby, that it streams again and is back in the synchronous set; for a primary, that its standbys stream. A check that does not pass in time is a **warning on the task**, never a rollback | after | the task is paused (committed) with the warning and the reason `startedWithWarning`; the instance runs; an operator resumes or cancels it (it holds no failover) |
| `cleanup` | Removes `pg_wal.kingres-moved-<task>`, and, when the move went from one instance directory to another, the old instance directory **only if its marker carries this instance and the previous token**; anything else is reported, not removed. Sets `WalDevice` and `Marker.WalPath` | after | a failure to remove leaves the directory and a warning in the task detail; the instance runs on the new directory |
| `done` | The state file is removed | | |

**Pauses and who resumes them.** The reason of a pause of a move is kept in the state file (`pauseReason`) and in the task's note. The term hook of
section 9 resumes, without a click, a move paused for `claimedByLoop` (the poll loop took it) or `serverUnreachable` (once the server answers). A move
paused for `stopWaitExceeded` or `startedWithWarning`, or by a cancel after the commit, waits for an operator; it holds no failover and no instance
operation outside the guard.

**The local recovery, without the system database.** At its start, before it starts any instance, `kingresd` reads every `wal-move.json` of its instances
and brings each move to a safe state **by itself**, with no leader, no task and no system database: before the point of no return it rolls back (as the
last column says); after it, it keeps the new directory. It then starts a standby itself; a primary is left to the lease manager's path, which starts it
when the lease allows (the guard lets that path pass once the state is rolled back or past the point of no return). The same runs during operation when a
phase has ended and no call of the leader has come for `orphanMinutes` (copied into the state file, default 10): a move whose leader is gone does not keep
an instance down. Each such end is written to the state file as `rolledBackLocally` or `finishedLocally`, and to the audit as `walMoveLocalRecovery`
when the system database can be reached again; the task, when a leader resumes it (the term hook, section 9), reads the state and ends `rolled back` or
goes on with `cleanup`. A move of the instance that holds the system database is refused (above), so the store of the task is never the stopped
instance. Test W-R1 covers the start of a primary through the lease manager's path after a recovery.

**What the exclusions do** (section 5): while a move is `pending` or `running`, a failover of a group that has an instance on the server of the move is
refused (KX005, narrowed; a paused move refuses nothing), and so are a rebalance, a bucket split, a schema move, the preload tasks, and the instance
operations and removal of that server (`KX-P20-A`). A failover of any other group is never held by a move. With replica count 2 a group can have its standby
on the server of the move and another standby elsewhere: its failover is held for the length of the move all the same, and the confirmation of the move
says so with the groups named.

**Disk space.** A move needs the size of `pg_wal` in the new directory and, until `cleanup`, in the old one too; `Check the plan` refuses when the root
lacks `1.25 x` the size of `pg_wal` plus the computed need of the size check.

## 18. Console

New page `WarmupPage.vue` at the route `warmup` (name `warmup`), in the navigation next to Configuration (both are operator pages; the entry is shown to every role, the actions by role with the existing `GateButton`). The components are in
`components/warmup/`; the data is read by `composables/useWarmup.ts` in the style of `useTask.ts` (a 202 is followed to the task). The page calls `getWarmup` first and, while the feature is off, nothing else **unless `getWarmup` lists an unfinished operation** of the phase (a WAL move, an apply, a staged memory change): then it shows that operation's card with its way out (rule 1, point 9).

### States common to the whole page

| State | What the page shows |
|---|---|
| **Off** (master switch false) | One panel: "Warm-up is off. While it is off KingresDB does nothing for it: no job, no task, no session, no change of a setting." and, for an administrator, **Switch on**. The confirmation says what switching on does (stores the switch and nothing else; every part still has its own switch; nothing restarts) and what it does not. Readers see the same panel without the button. Below the panel, when `getWarmup` lists them, the cards of the unfinished operations: a WAL move (its state, the instance that is down if one is, **Resume** and **Cancel and go back**), a memory apply or an install of extensions (its progress, **Resume**), staged memory (**Restart...** and **Revert the staged change**). No other request is made. |
| **Paused** (`pauseAllWarming`) | A banner on every tab: "All warming is paused until <time>" with **Resume now**; the figures show their age and "stale"; nothing else is hidden |
| **On, a part off** | The tab of the part shows the part's panel with its switch and a sentence on what it does; the actions of that part are not shown |
| **Loading** | Skeleton rows; a server that does not answer within the timeout is a row `unreachable` with the last known figures and their time |
| **Empty** | Tables: "No table is kept warm. Choose a table." with the **Add a table** button (administrator). Runs: "No run yet." |
| **Error** | The problem's `title` and `detail` in the banner of the page and the `code` in small type; a field error is shown at the field (a 409 `warm_budget_exceeded` opens the table of figures, not a message) |
| **Restart pending** | A banner, whenever any server has `restartPending`: the servers, why (quota, profile, preload, WAL), and **Restart...** which opens the existing restart dialog of the Configuration page (the order, `acknowledgeDowntime`). **The confirmation of every restart lists every change that the restart takes up on each instance, not only the one it was started for**: the staged memory of this phase, a pending setting of the Configuration page, a preload change, and the pending settings of other phases (for example phase 16's managed keytab); the list comes from the configuration state of the instance, which carries the source of each pending setting. A restart that does not adopt a staged memory change (any restart other than the three of section 13, step 5, such as a restart a later phase starts for its own setting) says "the staged memory change stays staged" |

### Tabs

1. **Overview.** The master switch; the six part switches each with one sentence ("Manual warm-up: reads the chosen tables into memory when you ask.", "Automatic prewarm: ...", "Warm tables: ...", "Memory advice: ...", "Memory profiles: ...", "Moving the WAL: ..."); **Pause all warming** (operator; a duration) next to them, with the sentence that it stops every read at once and hides nothing, which the master switch is not; the summary of what exists: policies, how many are warm, below target, over budget, waiting; every paused run with its age; the last run; open alerts of the feature; the restart banner. Per instance, the **effective values**: the read limit in force, the chunk size the controller chose, the lag limits in force (the byte limit follows the rebalance setting), the sessions of the phase, and the reason it gives way now.
2. **Tables.** The list (`listWarmTables`): table (link to its page), kind, priority, target, the state worst over the instances, and an expandable row per instance: server, role, a bar `resident / expected` with the numbers, the time of the reading and its age ("stale" when the keeper is dormant, paused or giving way, rule 9), the state chip (`warm`, `below target`, `over budget`, `waiting: <reason>`, `table missing`, `table changed`, `failed`), the last pass and why. Actions per table: **Edit**, **Warm now** (one-table run), **Pause** (`enabled` false), **Remove** (confirmation: "the table stays as it is; nothing is evicted"). **Add a table** is a dialog: a picker of database, schema and table (the existing table list), the options (indexes, TOAST, newest N partitions when the table is range-partitioned, priority, target, standbys), and **before it saves** the preview (`previewWarmPolicy`, administrator): the relation counts and the sizes per instance, the budget figures for every instance and the room that is left; a policy that does not fit shows the table of figures of the 409 and the suggestions, and cannot be saved. A `table changed` row shows the two identities side by side and **Adopt this table** or **Remove the policy**; `table missing` shows the old name and the same two choices.
3. **Servers.** One card per server: the quota, the profile, the physical memory, `restart pending`; under it one line per instance (server's own, standby instances, promoted ones): `shared_buffers`, budget, warm set, a bar `warm set / budget`, the state of the buffer pool (`pg_buffercache_summary`: used, dirty, pinned, average usage), the autoprewarm state; actions **Advise** and **Profile**; the cards **Huge pages and host** and **WAL directory** (below).
   - **Advise** opens the dialog of `computeMemoryAdvice`: a table with, per server, the current and the proposed quota, profile and per-instance memory, a green "fits" or a red "cannot fit" with the reasons in plain words and the figures ("this server needs 41 GiB and has 32 GiB: remove tables, add memory, or add servers and rebalance"), and a warning for a server that has an override on the Configuration page. **Apply** (for the servers that fit) shows the confirmation: "This stages the memory settings of N servers. **Nothing changes in a running instance and nothing restarts.** The new memory is used when you restart them; until then you can revert the change. An applied advice makes the quota of each server a total divided among its instances, and the local quota change of This server is then refused until the shares are removed." After it the banner lists, per instance and setting, the value in force, the staged value and "restart required", with **Restart...** and **Revert the staged change**.
   - **Profile**: a select (`balanced`; `cache`, `analytic` and `custom`, each with the label "provisional until measured", M11) with the formula table of section 15; **Preview** is an advice with the profile set, with the calculator's figures; the apply is the same dialog.
   - **Memory calculator** (M15; also reachable from the server page and the setup form): the administrator chooses tables, a profile, a quota or shares and sees, per server and per instance, `taken`, `backends`, `reserve` and `left` against the ceiling and the physical memory, as numbers and as a bar, the servers that are already above the ceiling (shown, never refused), and what would be refused and why, before applying anything; it computes from the last report and says its age, and **Refresh the figures** (operator) asks the servers.
   - **Huge pages and host**: the report of section 16 with `current`, `recommended` and the sentence of each item, and the command `<absolute path of the script> reserve --pages N` to copy, built from the integer of the report; "Refresh".
   - **WAL directory** (reachable while the feature is off): **on a server that runs in a container** (phase 21's fields `orchestrator` and `packaging: image`, K21-C5/C8) the card says "not available in a container in this release" and offers neither the setup field nor **Move the WAL...**, instead of the refusal codes `not_a_mount_point` or `same_device_as_data` that the checks would give there (a pod has one volume at `/var/lib/kingres`; a WAL volume is a later increment of phase 21), and the huge-pages card says the same of the root script (`/proc/sys` is read-only in a container; the reservation belongs to the host); the REST operations answer the same with 409 `wal_directory_unusable` and the reason `container`. Otherwise: the directory of each instance, its file system type, the marker state, the free space against the computed need, an unfinished move; **Move the WAL...** (administrator, `walMove` on) starts the wizard: the WAL root `/var/lib/kingres/wal` with the mount source and the mount point that `/wal/check` found (M14), the results of the check (errors in red, warnings in amber; `not_a_mount_point` says to mount the device at `/var/lib/kingres/wal`; `not_owned` names the manager-only restart that applies the package's ownership rule; `not_empty`; `selinux_context` only when the write probe was denied on an enforcing host), the order of the instances and what stops, the refusal for the instance that holds the system database (M17: "this WAL is never moved in place; hand the role of the system database over first; a cluster of one server, or whose map group has no standby, gets a separate WAL for it only at the setup") and for a primary with a ready standby (M18, with a link to the switchover), the groups whose failover is held while the move runs, the figure of the downtime (no pre-copy in this release), the loss of the synchronous copy for the time of a standby's move, that there is no way back into the data directory, the check box "I understand that every instance of this server stops while its WAL is copied" (and, for a primary without a ready standby, the second one for the outage of its group), **Start**; then the task's progress with the phases of section 17, whether the point of no return is passed, and, for a paused (committed) task, the state and **Resume** or **Cancel and go back** (a move paused by the poll loop is resumed by the term hook within seconds and needs no click).
   - **Databases** (also a tab of its own, below): per database the switch of Warm-up (M12) and, after it, **what was installed**: the extension, the schema and the version on each instance, and whether the switch created it; a failed switch shows the reason and the node; the sentence that switching off removes nothing and the guide's way to remove them.
4. **Runs.** The list (`listWarmupRuns`) with state, who, times, totals (the keeper's passes are shown on the Tables tab, per instance, not here); the detail (`getWarmupRun`) with the items per instance and the first relations with blocks and time; **Pause**, **Resume**, **Cancel** (the task cancel); **Start a run**: "all warm tables", "one table", "one server" with a sentence on the read limit, on what it gives way to, and that it never restarts anything.
5. **Automatic prewarm** (a card on the Overview and in Servers, and its own section in Settings): the state of `getAutoPrewarm` per server; **Add the library to the preload list...** which opens the dialog that first states the costs of section 14 (point 0: no budget, no rate, no chunk, a lock per whole relation, the behaviour of the major, no off without a restart: a running load can at most be ended, and it starts again at the next start) and asks for their confirmation, then runs `checkPreloadLibraries`, shows the worker-slot figures and the refusal if the slots are short (with the Configuration link), shows the restart order (standbys first, then primaries, the map group last), and has two buttons: **Write the list (restart later)** and **Write the list and restart in this order**, the second one behind the `acknowledgeDowntime` check box ("restarting a primary is downtime for its shard group unless it has a standby"). The two settings of the library are shown with their values; `pg_prewarm.autoprewarm` is shown as "changes with a restart". **Stop the automatic prewarm... (M25)**, for `kingres_ops` and `kingres_admin`: a dialog that lists the instances with their state from the last probe, asks for a reason, states what the stop does and does not do (the buffers already loaded stay; no list is written until the next start; it starts again at the next start unless the library is taken out, with the link to that action) and has one confirming check box; the result is shown per instance (`stopped`, `noLoadRunning`, `notLoaded`, `unreachable`, `failed`). On **19** the dialog adds that the load runs to the end of its list even when the pool is full. The card shows the state of the load per instance (loading, which database, or idle); **the button is shown only while the master switch and the part `autoPrewarm` are on** (M31); while they are off the card shows the state, says why there is no button, and links to the guide's manual stop.
6. **Settings.** Every setting of section 6 with its range, its tested range, its default marked "starting value", and the unit; the limits of rules 5 and 6 under "Advanced"; a value outside the tested range is shown with the warning of section 6; the per-server overrides in a table; **Save** (`updateWarmupSettings`); a change of a limit takes effect at the next slice and the page says so.
7. **What the next pass would do.** Per instance, the plan of the next pass without reading it (tables, relation counts, bytes, the time at the read limit), from the last inspect.
8. **The way back from each change**, listed next to it: revert a staged memory change before the restart; apply the previous profile; take the library out of the preload list (a restart); remove the extensions of a database by the guide's steps; there is no move of the WAL back into the data directory in this release.
9. **Databases.** The list of `listWarmupDatabases` with the switch per database (administrator; the confirmation says that switching on installs `pg_prewarm` in the schema `kingres_warmup` of that database on every group, and `pg_buffercache` in the reading database of each instance when it is missing, M12), the state (`installing`, `on`, `off`, `failed` with the reason), and what is installed where.

**Every action that leads to a restart**, and what the page does: (a) **Add or remove the library** with restart, (b) **Restart pending instances** (existing dialog), (c) **`pg_prewarm.autoprewarm` push** (offered only with the restart option), (d) **Move the WAL** (stops instances), (e) **Apply an advice or change a profile** (no restart by itself, the banner leads to (b)), (f) **This server: quota or profile** (the existing `restartRequired` text). Each confirmation names the instances that will restart or stop, the order, the effect on writes, and requires `acknowledgeDowntime` or the WAL check box; none is a default button.

### Additions to other pages

- **Table page** (`TableDetailPage.vue`): a card "Warm-up", shown only when `getWarmup` says enabled and the part is on: the state per instance as on the Tables tab, **Keep this table warm...** (the same dialog with the table fixed) or **Edit**; with the feature off the page shows nothing about it.
- **Server page** (`ServerDetailPage.vue`): a card "Memory": quota, profile, instances with `shared_buffers`, budget and warm set, the buffer state, huge pages status, the WAL directory, `restart pending`; a link to the Warm-up page. Shown when enabled.
- **This server** (`ThisServerPage.vue`, `LocalSettingsPanel.vue`): the profile select beside the quota; the WAL directory (read-only, with a link to the move wizard for an administrator); the text of the 409 `memory_shares_present`.
- **Setup form** (`SetupPage.vue`): the profile (under "Advanced", default `balanced`; the three others labelled "provisional until measured"), the WAL directory choice (accepted now: `/var/lib/kingres/wal`, offered when a device is mounted there, with its mount source and mount point; the sentence that every instance of the server shares it) with the check of `checkSetupMemory` (the reasons and warnings of section 17, the huge-page figures of section 16 and the calculator's figures of section 13), nothing blocking except an error of the WAL check or a refusal of the calculator for a profile other than `balanced`.
- **Router and navigation**: one new route and one navigation entry, appended; the page is lazy-loaded.
- **Mock** (`web/src/mocks`): fixtures for every new operation, so the page is built and tested before the backend exists.

## 19. kingres-cli

Every REST operation of the phase has a command (the project requires it, ADR 0047 consequences; `coverage.go` makes a command or an explicit reason mandatory). Names follow `commands_ext.go`; `Async` for a task; `Confirm` for what restarts or stops.

| Command | Operation | Notes |
|---|---|---|
| `warmup show` | `getWarmup` | |
| `warmup enable`, `warmup disable` | `updateWarmupSettings` (`enabled`) | `--part manual\|auto-prewarm\|keeper\|advice\|profiles\|wal-move` switches one part; `disable` confirms and prints what it does not stop (section 9, point 5) |
| `warmup pause-all MINUTES`, `warmup resume-all` | `pauseAllWarming` | |
| `warmup settings` | `getWarmupSettings` | |
| `warmup set KEY=VALUE...` | `updateWarmupSettings` | keys are the dotted names of section 6, `--server ID` for the per-server overrides (`setServerWarmupSettings`) |
| `warmup report [--refresh] [--exact]` | `getWarmupReport`, `refreshWarmupReport` | a table per server and instance |
| `warmup databases`, `warmup database on DB`, `warmup database off DB` | `listWarmupDatabases`, `setWarmupDatabase` | `on` is `Async`, prints what will be installed and, at the end, what was installed where; `off` prints that nothing is removed |
| `warmup memory-calc [--server ID]... [--profile P] [--quota MB] [--table DB/SCHEMA.TABLE]... [--fresh]` | `calculateMemory` | a table per server: taken, backends, reserve, left, ceiling, refused and why; the profiles other than `balanced` carry "provisional until measured" |
| `warmup tables [--state S]` | `listWarmTables` | paged |
| `warmup table add DB/SCHEMA.TABLE [--no-indexes] [--toast] [--newest N] [--priority P] [--target PCT] [--standbys on\|off]` | `putWarmPolicy` | `--preview` calls `previewWarmPolicy` and writes nothing |
| `warmup table show`, `warmup table remove`, `warmup table adopt` | `getWarmPolicy`, `deleteWarmPolicy`, `adoptWarmPolicy` | `remove` and `adopt` confirm |
| `warmup run [--table T]... [--server ID]...` | `startWarmupRun` | `Async`; follows the task |
| `warmup runs`, `warmup run-show ID`, `warmup run-pause ID`, `warmup run-resume ID` | `listWarmupRuns`, `getWarmupRun`, `pauseWarmupRun`, `resumeWarmupRun` | cancel is `task cancel` |
| `warmup advice [--profile P] [--budget PCT] [--reset]`, `warmup advice-apply ADVICE-ID [--server ID]...`, `warmup memory-revert [--server ID]...` | `computeMemoryAdvice`, `applyMemoryAdvice`, `revertStagedMemory` | the apply prints that the values are staged, that nothing in a running instance changes and that `config restart` takes them up |
| `warmup autoprewarm` | `getAutoPrewarm` | the library is added by `preload set` (existing); the command prints the exact `preload set` line and the state of the load per instance |
| `warmup autoprewarm stop [--server ID]... [--instance ID]... --reason TEXT` | `stopAutoPrewarm` | M25 and M30 (section 14), only while Warm-up is on (M31); `warmup autoprewarm` prints the state of the load per instance; confirms (`--yes` skips the prompt), prints the result per instance and what stays true after it (starts again at the next start unless the library is taken out) |
| `warmup hosts [--refresh]` | `getHostReport`, `refreshHostReport` | |
| `server wal show ID`, `server wal move ID DIR [--acknowledge-downtime] [--acknowledge-primary-outage]` | `getWalDirectory`, `moveWalDirectory` | `Async`; confirms |
| `this-server settings --profile P ...` | `updateThisServerSettings` | existing command gets the flags |

The setup commands that exist get the same new fields (`--wal-directory`, `--memory-profile`). Tests: the golden-output tests of `commands_test.go` for every command against the mock server, the coverage test, the error mapping of the new codes, and the packaging check that the manual page and the shell completion list the commands (`packaging/build/man-pages.sh`).

## 20. Alerts, metrics, audit, roles

### Alerts (new `AlertKind` members; one open alert per kind and subject)

The subjects use the segments that `parseSubject` knows (K19), with the names escaped by `api.SubjectEscape`; the instance is the `aspect`, written
`instance:<id>` (the only segment of a subject that `parseSubject` does not know, so it is the aspect and is not overwritten); `AlertSubject` of the contract
is unchanged (it has `aspect`).

| Kind | Severity | Subject | Raised and cleared by | Raised when | Cleared when |
|---|---|---|---|---|---|
| `warmTableBelowTarget` | warning | `database:<db>\|tableschema:<schema>\|tablename:<table>\|server:<serverId>\|instance:<id>` | the keeper job | an exact reading shows the share below `targetPercent` for longer than `alerts.belowTargetMinutes` while the policy is not `waiting`, `overBudget` or `off` | the share is at the target, or the policy is paused or removed |
| `warmBudgetExceeded` | warning | `server:<serverId>\|instance:<id>` | the keeper job | a policy is `overBudget` on the instance after a pass | every policy fits |
| `warmupFailing` | warning | `server:<serverId>\|instance:<id>` | the keeper job | three consecutive failed passes of the instance (a failed manual run is shown in the run, not alerted) | a pass succeeds |
| `walMoveIncomplete` | critical | `server:<serverId>\|instance:<id>` | **the monitor's runner on every server, from the local state file, independent of every switch** | a `wal-move.json` exists for an instance that is stopped, or a move is paused in a committed state | the instance runs on its final directory (or on the old one after a rollback) |
| `walDirectoryUnrecognised` | critical | `server:<serverId>\|instance:<id>` | the monitor's runner on every server, independent of every switch | `Manager.Start` refused an instance because its WAL directory failed the checks of section 17 | the instance runs |

When a part is switched off (or the keeper becomes dormant), the reconcile closes the open alerts of the keeper job's kinds with the reason "switched off";
the two critical kinds of the WAL are not closed by a switch. The existing `memoryPressure` is unchanged. A missing or untrusted extension is not an alert
but the state `failed` with `extension_missing` or `extension_untrusted` and the action of the page.

### Metrics (Prometheus text of `kingresd`, as `kingres_partition_actions_failed_total`; registered by `warmup.Service.Start`, so absent while off)

`kingres_warmup_policies{state}`, `kingres_warmup_resident_ratio{database,table,server,instance}`, `kingres_warmup_warm_set_bytes{server,instance}`, `kingres_warmup_budget_bytes{server,instance}`, `kingres_warmup_bytes_read_total{server,instance}`,
`kingres_warmup_chunks_total{outcome}`, `kingres_warmup_gave_way_seconds_total{reason}`, `kingres_warmup_pass_seconds` (summary), `kingres_warmup_buffercache_read_seconds{server,instance}`, `kingres_warmup_buffercache_temp_bytes{server,instance}`, `kingres_warmup_sessions{server,instance}`, `kingres_warmup_runs_total{state}`, `kingres_warmup_keeper_passes_total{reason}`. The cardinality is policies times instances, bounded by the budget of what an administrator chose.
The time series of the page of metrics (`/metrics/query`, the ring buffer of the monitor) are **not** fed by the keeper in this design: the Warm-up page reads `warm_observed` and the Prometheus text is the series. **[Needs verification]** whether the monitor has an ingest call that a job of the leader may use (not read in this task); if it has, `resident_ratio` is added to it at the exact readings only, never at the 10-second sampler.

### Audit

Each operation that changes or runs something is in `AuditAction` by its operation id (section 7; `stopAutoPrewarm` is written as `warmup.autoprewarm.stop`, with its reason); `warmupKeeperPass` is a non-operation event written once per pass that read at least one block, with `{reason, instances, blocksRead}`; it is never written by an idle keeper. The audit event of a task-started operation carries the task id. No audit event or task text contains a value, a row or a message of PostgreSQL (the rule of `api/README.md`).

### Roles (rule 10; **[Recommendation]** of the architecture section, adopted here)

| Role | Allowed |
|---|---|
| `kingres_readonly` (and `kingres_stats` as for the other tags) | `calculateMemory` on stored figures, every `GET` (none of which reads a server, except `getWalDirectory`, which reads file metadata of one server, single flight and cached), the Prometheus text where it is allowed |
| `kingres_ops` | the above, `calculateMemory` with `fresh`, `startWarmupRun`, `pauseWarmupRun`, `resumeWarmupRun`, `pauseAllWarming`, `refreshWarmupReport`, `refreshHostReport`, `computeMemoryAdvice`, `stopAutoPrewarm`, the task cancel |
| `kingres_admin` | the above, `updateWarmupSettings`, `setServerWarmupSettings`, `setWarmupDatabase`, `previewWarmPolicy`, `putWarmPolicy`, `deleteWarmPolicy`, `adoptWarmPolicy`, `applyMemoryAdvice`, `revertStagedMemory`, `moveWalDirectory`, and the existing preload and configuration operations |

## 21. Upgrade and compatibility

**A cluster upgraded from 0.2.0.** The migration adds tables and nothing else; there is no `warmup` key, so the feature is off; no instance's managed settings change (the new fields `Profile`, `MemoryShareMB`, `Staged`, `WalRoot`, `WalToken`, `WalDevice` are absent and mean `balanced`, no share, nothing staged, no root); the preload list is unchanged; the contract is additive, so the 0.2.0 console and `kingres-cli` keep working and show nothing of
the phase. The package of 0.3.0 installs the `tmpfiles.d` rule (which creates an empty `/var/lib/kingres/wal`) and the unit's two
new lines (M14), which take effect at the next start of the service (when that start happens is the upgrade procedure's, phase 19; this phase adds no
restart); with no device mounted at the WAL root they change nothing, and the instances run as before. **Said plainly for the release notes:** the unit lines take effect only at a full start of the service; the first upgrade to 0.3.0 is made by hand (the helper of phase 19 cannot install its own first release), and both packages restart a running service when they are upgraded (the Debian `postinst`, the RPM's `systemctl try-restart`), which restarts the instances of that server, not the manager-only restart. The release notes of 0.3.0 say that this first upgrade restarts the instances of each server, one server at a time. The
calculator of M15 shows the servers that are above the ceiling and refuses or changes nothing about them. Test 3.2 runs on a snapshot of 0.2.0.
**[Needs verification]** (test U-1): that a 0.2.0 `kingresd` reads the managed settings file (`saveSettings` JSON) written by the new code when it has the new optional fields, in case of a downgrade; if it rejects unknown fields, the release notes say that a downgrade after a profile, a share or a WAL move is not supported.

**Mixed versions during a rolling upgrade.** The leader decides: the keeper job and every action of the phase check the version of every server (`kingres_cp.server.version`, the `versionMismatch` alert's source). While a server has an older version the keeper is dormant with the state "servers on different versions", `startWarmupRun`, `applyMemoryAdvice` and `moveWalDirectory` are refused with the existing 409 `server_requirement_missing`
naming the server, and the new internal calls are never sent to it (an older server answers 404 to an unknown call; the check prevents the call). A REST request that a newer follower forwards to an older leader that does not know the path gets the older leader's 404 `not_found`; the page treats it as "the manager leader is not yet upgraded".

**PostgreSQL 18 and 19.** One source for both (ADR 0023). This phase has no C code except the regenerated header, so there is no compat-header case. Everything that touches PostgreSQL is SQL that was read in both trees: the same functions and columns of `pg_prewarm`, the view `pg_buffercache` and the two summary functions (P9), `pg_inherits`, `pg_class`, `pg_settings`, `postgres -C`, `initdb --waldir`, `pg_basebackup --waldir` (P13). The
differences that exist are 19's version 1.7 of `pg_buffercache` (not used beyond 1.6's surface) and the streaming of its view (cheaper in private memory, P8; the temporary file of the function scan stays), and **the automatic prewarm, which behaves differently** (P6a, P6b): on 18 it stops when the pool has no free buffer and displaces nothing; on 19 it reads the list (cut to the number of buffers) to its end and displaces pages read since the start. The console and the guide state the behaviour of the cluster's major; test 14.3 has a variant per major. Every cluster test of section 23 runs on both majors.

**The REST contract** is additive (section 7); no operation of the 0.35.0 contract changes meaning; the new members of closed enums are tolerated by clients ("clients must tolerate kinds they do not know" for alerts; the console and CLI of this release know them).

## 22. Failure modes

Each row names the test that shows it (section 23).

| What goes wrong | What the system does | Test |
|---|---|---|
| An instance is unreachable or restarting during a pass or run | The instance waits (`waiting: instance restarting` or `unreachable`) up to `maxWaitMinutes`, then is skipped; no failure count for a restart or a down server (the monitor alerts) | 3.16 |
| `lock_timeout` on a relation (an `ALTER` waits for it, or holds it) | Outcome `locked`: the whole table is parked on that instance with a growing delay; the loop goes on with another table; after five refusals the table is skipped for the pass | 3.4, 3.4b |
| `statement_timeout` ends a chunk | The storage is slow: the pass of the instance stops (`waiting: storage slow`), the next one starts with the chunk halved | 3.4c |
| The stop action of M25 meets a load that has just ended, a pid that was reused, or an instance that restarts | Nothing is signalled unless a worker of the load is seen (twice probed); the leader is pinned by a process handle after its parent, title and owner were checked, so a reused pid is not signalled; the worker is matched by type inside the statement, so a reused pid would need another backend to take it within one statement; the outcome is `noLoadRunning`, `failed` (a check of the leader did not hold) or `unreachable` for that instance and the others go on; a leader or worker that is still there after `autoPrewarm.stopWaitSeconds` is `failed` with the reason, and nothing else is tried. A leader change during the call makes the REST call fail with 503; repeating it is safe, because it ends only what exists | T-A7, T-A8 |
| The relation was dropped, detached, swapped or its file replaced | R3 or the error check says `changed`; the plan is made again on the server; no failure | 3.5 |
| The table was renamed, dropped and made again, or the database was re-created | `tableMissing` / `tableChanged`: nothing is warmed; the console shows both; an administrator adopts or removes (section 5) | 5.1 |
| A database with policies was dropped | By the console: its policies are removed; by SQL: `tableMissing`, and the keeper stops probing it after the first `3D000` | 5.3 |
| A table that is not warmable (an index method or access method that is refused, a view, too many relations) | The policy is refused at `put`; a table that became one later gives `failed` with `table_not_warmable` for it only | unit, 3.15 |
| `pg_prewarm` or `pg_buffercache` is not installed, or its schema fails the trust check | 409 `extension_missing` or `extension_untrusted` at the start with the database named; in a pass: state `failed` for that table with the code and the action of the page; nothing of that extension is called; other tables go on | X.1 |
| The install of a database's extensions fails on one node (M12) | `OnFail` drops on every node what this switch created; the database stays off with the reason and the node; never half on; the audit has the creations and the removals | X.4 |
| The buffer pool is full | Warming displaces pages by the normal clock sweep (rule 7); the budget limits how much of the pool the warm set can claim; the re-warm allowance limits how much the keeper reads again | 3.15 |
| A policy no longer fits after growth or a move | `overBudget` and `warmBudgetExceeded`; not warmed; nothing evicted by a call | 3.15 |
| A standby lags, or its replay is behind, or its lag cannot be read | Give way (rule 6): no chunk for that group until it is back, up to `maxWaitMinutes` | 3.13 |
| The task table or the catalog of `kingres_shard` cannot be read (a failover of the map group) | Give way (fail closed): no chunk | 3.12 |
| Failover or switchover of a group during a run | The group's instances give way (the failover task is in `giveWayKinds`); after it the event `promotion` or `start` plans again | 3.12 |
| The manager leader changes | The keeper's passes end with the old term; the new leader's keeper starts again from `warm_observed` after its margin. A run's task is claimed by the new leader's poll loop, pauses itself within a second (section 9) and is resumed by one click (M13); a move's task does the same and is resumed by the term hook without a click; a running slice at the old leader's server ends by its deadline; nothing repeats beyond one slice | Leader, 3.16d |
| The poll loop takes a task in the moment between its `Resume` and the `RunNowID` of the resume | The step finds no marker and pauses again; the resume of a run retries up to three times, the term hook retries a move every 10 s (section 9, point 3; M16: a delay of some seconds) | T-E2 |
| `kingresd` on a server dies during a slice | The slice call fails; the leader retries at the next slice and the server's work ends by itself (no orphan) | 3.16 |
| The system database is unavailable | The switch is unreadable, which is not off (rule 1, "three answers"): no pass or run starts and no session is opened, running runs and passes give way and wait, the keeper's loop and the alerts stay, and everything goes on when the read succeeds; nothing happens to users | 3.22, 3.20f |
| The sessions of an instance are at their cap | The call waits or answers 503 `warmup_busy`; users' connections are not touched | 3.16b |
| An advice is applied and then the quota is refused by a server (`exceeds_memory`) | Refused in the check steps before any stage step; nothing written anywhere | Advice |
| A memory change would raise a server above its ceiling or overcommit it (M15) | 409 `memory_ceiling_exceeded` or `memory_overcommitted` with the figures of every server concerned; nothing is staged; a change that lowers is always allowed; an existing server above the ceiling is not refused or changed | Calculator |
| The servers or the staged records changed between the check and the stage of an apply | The server refuses the stage (the advice revision it receives no longer matches); the task fails for that server before writing; compute again | Advice |
| An advice becomes stale between the compute and the apply | 409 `advice_stale`; compute again | Advice |
| An override of a memory setting exists on the Configuration page | The advice marks the server `override_present`; the apply refuses (`memory_override_present`) and names the parameter and the page | Advice |
| An instance does not start with the staged memory at the restart an administrator asked for | The manager puts the previous values back and starts again; the restart task reports `memory_change_rolled_back` | 13.2 |
| An instance is started for another reason (reboot, crash, rebuild, failover) while a memory change is staged | It starts with the values in force; the change stays staged and shown | 3.9 |
| `max_worker_processes` is too low for `pg_prewarm` | Refused at the check with the figures (`preload_worker_slots`); for another library a warning | Preload, 3.21 |
| A restart of the preload change does not bring an instance back | The existing rollback of `preload.update` puts the previous list back (`preload_rolled_back`) | Preload |
| The WAL root is wrong at the setup (another path, nothing mounted there, the device of the data, a refused type, too small, not owned by `kingres`, not empty) | Refused with the reasons (section 17); nothing is created | WAL setup |
| A device was mounted at the WAL root while the service runs | The ownership rule has not run yet: `not_owned` with the manager-only restart that applies it (the instances keep running); W-M1 settles whether the mount is visible in the running namespace | W-M1 |
| A configured WAL device fails to mount at boot | `RequiresMountsFor` keeps the service from starting on that server (`serverDown` from the others); the operator fixes the mount, or comments out its line and starts the service; the instances whose WAL is on that device stay down with `walDirectoryUnrecognised` | W-M1 |
| The WAL device is not mounted at a start (a reboot, no line in `/etc/fstab`) | `Manager.Start` refuses the instance (the marker is not found); `walDirectoryUnrecognised`; `kingresd` retries every 30 s and starts the instance when the device is there (a primary through the lease manager's path); the alert clears by itself | WAL reboot |
| An instance of 0.2.0 whose `pg_wal` an operator linked by hand | Started as before (no `WalRoot`, no check); a move of it is refused with `wal_link_unknown` | 3.21, WAL move |
| A standby with a WAL directory is rebuilt, or its creation failed | Its `pg_wal` below the root is emptied (after the marker matched) before the base backup, so the repair and a second try succeed | W-R2 |
| The device number of the WAL device changed at a reboot | Nothing is refused: the marker and its token are the identity; `deviceChanged` is shown as a warning | WAL reboot |
| An old primary is rewound after a failover | `pg_rewind` sees only `pg_wal`, which holds no marker (the markers are beside it), so the instance starts through the guard as a standby | T-W6 |
| An operation of the manager or of the standby agent meets an instance under a move | Before the point of no return: start, restart, stop by request, rebuild, rewind and remove refused with `wal_move_in_progress`; after it: rebuild, rewind and remove only; the shutdown stop and the lease fence never; a primary is started by the lease manager's path; `config.restart` and `standby.reconcile` skip it and say so | W-G1 |
| The server of a move stops answering, or is gone for good | The leader's step pauses the move after `orphanMinutes` (`serverUnreachable`); the server's own recovery owns the instance; no failover is held; the term hook resumes when the server answers; a server gone for good: the cancel ends the move and `server.remove` is accepted | WAL move |
| The disk of the new WAL directory fills during a move | Before the point of no return: the copy fails, the partial copy is removed, the instance is started from the old directory, the task ends `rolled back` | WAL move |
| `kingresd` or the machine dies during a move | The local recovery at the start of `kingresd`, without the system database: rolled back before the point of no return, started on the new directory after it (section 17) | WAL move fault points, WAL reboot |
| The leader is gone during a move | The server brings the move to a safe end by itself after `orphanMinutes` (section 17) | WAL move |
| The feature or `walMove` is switched off during a move | Nothing changes for the move: it goes on to its end or its rollback; its card and its way out stay reachable | 3.20e |
| A standby of a synchronous group is moved | It is taken out of the synchronous set before the stop and waits to be back after the start; the group has no synchronous copy meanwhile (said beforehand) | T-W5 |
| Autoprewarm worker cannot be started (slots) | It is refused beforehand; if it happens anyway (a value changed by hand) the report shows `loaded` with `workerRunning` never true and the card says so | Preload |
| The host report cannot read a file (a container) | The item is `unknown` with the reason; nothing else is affected | H.1 |
| The feature is switched off in the middle of a run | The run ends canceled within one slice; nothing else is changed (rule 2) | 3.7 |
| An older leader with a newer follower (rolling upgrade) | The follower forwards; the older leader answers 404 for the new paths; the page says "the manager leader is not yet upgraded" | Mixed versions |

*Rule 7 and a full pool, stated plainly.* Reading a relation into a full buffer pool takes buffers from other pages by the ordinary replacement; `pg_prewarm` cannot avoid it (P3, P6). The design's promise is the smaller one that can be kept: no function that evicts is called, the warm set of an instance is bounded by the budget of its running pool, a table that does not fit is not warmed at all, and what the keeper reads again in an hour is bounded. The pages of other tables that are displaced are the ones the clock sweep chose; re-warming raises the usage count of the warm pages (P3); the measurement of task 21 (E5, E6) says how much that costs. A long warm-up of a slow relation can also make an autovacuum truncation of it give up (the truncation gives way when another session waits for its lock), so the space at its end is returned later; `guide/limitations.md` says so.

## 23. Test plan

All cluster tests run on **both majors (18 and 19)**; unit tests run once. Tests are named by the section and number used in the text. "Rule n" tests are the tests of task 23.

**Unit (Go, no PostgreSQL).** The settings reader and ranges (every setting of section 6, each bound, the tested ranges and their warnings, the conflict of `chunkStatementTimeoutMs` below `chunkTargetMillis`); rule 1 (3.1) with the recording dialer, engine and scheduler; the scheduler additions (`Gate` evaluated at every term start, `Reconcile`, `Running`: dormant job never runs, becomes active on reconcile, stops on switch off, survives a change of term; `ErrDeposed` only from `Guard`); T-E1 (a value in the context given to the run function of `SubmitHeld` and to `RunNow` reaches `Step.Run`; a task claimed by `RunOnce` has none); T-E2 (a fault point between `Resume` and `RunNowID` lets the loop claim: the step pauses again with `claimedByLoop`, the resume of a run retries, the term hook retries a move); the three answers of a read of the switch (on, off, unreadable) at every entry point; the calculator of M15 (the cases of section 13: the boundary and one megabyte above, several instances, an existing server above the ceiling not refused, a lowering change allowed, `analytic` and `custom` refused by `memory_overcommitted`, the figures equal to what is staged, the share of a later-created instance on a server with shares and on a server with a profile other than `balanced` and no shares, a quota alone on such a server staged whole and checked, a revert that is not checked); a rebuild keeps the instance's memory fields (13.3); `giveWayKinds` exhaustive over `task.Definition` kinds (3.14); the budget arithmetic (selection by priority, whole policy in or out, the refusal figures, skip-and-continue, the one-off run, the running pool only); the re-warm allowance; the advice arithmetic (a table of cases: one instance, three instances, a server over physical memory, over the ceiling, a server without shares whose first advice divides and lowers (the two worked examples of section 13), a profile change, an override including `work_mem`, a reset, a server whose new instance has no share); the staged record (stage, revert, adopt at a requested restart, ignore at any other start, roll back when the start fails); the slice controller (halving and doubling, the floor of 32 blocks, the token bucket, the stop after a `timeout`); the cursor (the same order for the same catalog, a new signature restarts the policy); the "newest N" parser (dates, timestamps with time zone, integers, default partition, multi-column refused); the statement list of rule 4 (`sqlcheck`: refuses any other text and any name without its schema); `MemoryPlan` for the profiles and the byte-for-byte test of `balanced` (15.1) and the source test (15.2); `walcheck` on a table of cases (another path than the WAL root, the root or `/var/lib/kingres` a link, **an empty directory where nothing is mounted**, a bind mount of the data's file system, a directory holding a file, one holding only `lost+found`, a root marker of this server and of another cluster with and without instance directories, not owned by `kingres`, each file system type, too small for the computed need, a denied write probe), all through one handle, with the mount source and mount point returned; the WAL state machine and the local recovery (every phase and every crash point, driven by a fake file system, including a `pg_wal` that was already a link with a crash between the intent `swapping` and the rename, one that PostgreSQL left with only `archive_status` and `summaries`, and a `pg_controldata` that no longer shows `stopCheckpoint`); the start guard with a changed device number (no refusal), with a missing marker (refusal and retry), with a hand-made link and no `WalRoot` (no check), and with the token rule of a rollback; the guard of an instance under a move (the shutdown stop and the lease fence pass in every phase, the lease manager's start of a primary passes after the point of no return); the AST check of rule 3 (3.10); the role matrix of every operation and role (3.18); the audit rows (3.19); the problem codes of section 7; the alert subjects through `parseSubject` (the instance in `aspect`, names escaped); `ValidatePreload` with `pg_prewarm`, the rank uniqueness and the worker-slot rule (refusal for `pg_prewarm` only); the mapping of an error of a chunk to its outcome (55P03, 57014, 40001, 22023, XX000, connection loss).

**Against PostgreSQL (the pg tests of `internal/ops` and `internal/warmup`, one instance per major).** R1 to R6 on a plain table, a partitioned table, a hash-over-range tree built the way `kingres_shard` builds it, a columnar table, an index and TOAST relations, all under `search_path = pg_catalog`; R-2 (no relation lock taken by R2, and `pg_get_expr(bound, 0)` equals `pg_get_expr(bound, oid)`); a partition with a pending detach is not planned; X.1 (the trust check: an extension in `public` with a table of a user is `untrusted` and nothing of it is called; a function `pg_prewarm(oid, ...)` made by a user in the extension's schema is never chosen); X.2 (the install revokes `EXECUTE` from PUBLIC and the schema `kingres_warmup` gives no `USAGE`: a user role, `pg_monitor` included, cannot call `pg_prewarm`, `autoprewarm_start_worker`, `autoprewarm_dump_now` or read `pg_buffercache`); X.3 (T-X3: `CREATE EXTENSION ... SCHEMA kingres_warmup` by the service role in a user database with `kingres_shard` and in `postgres`); T-A6 (whether `autoprewarm_start_worker()` starts the leader on an instance whose preload list lacks the library); the chunk against a concurrent `ACCESS EXCLUSIVE` request (3.4) with timings; the outcomes `locked`, `timeout`, `changed` produced on purpose; T-P3 (usage counts), T-P14 (whether the reads of `pg_prewarm` count in `pg_statio_all_tables`, the delay of the counters, their reset by a crash and by `pg_stat_reset`, and R7's join with R1 taking no relation lock), T-C1 (columnar scan after a warm-up shows shared hits), T-P12 (the scratch-directory figure against the instance's after a restart), T-A5 (the worker's `backend_type`), T-A7 (the trial of M25 and M30, both majors: the leader absent from `pg_stat_activity` and not ended by `pg_terminate_backend`; the leader found by its parent, title and owner and signalled through a process handle, each refusal provoked, the leader ending after its worker and not restarted, no further worker appearing; `autoprewarm.blocks` unchanged by its checksum, the pages loaded staying by `pg_buffercache_summary`, nothing signalled without a worker (also between two workers), a standby, an instance without the library, and that the next start loads again), T-A8 (the action through REST and the CLI: roles, `reason` and `confirm` required, the audit row with `leaderSignalled`, the result per instance, 409 `warmup_disabled` with the master switch or the part off (M31), the reserved third session used while two others are held, `noLoadRunning` twice in a row), T-A9 (the closed list of statements holds exactly the probe and the worker statement of M25 and `sqlcheck` refuses any variant), the allowed statements seen in `log_statement = all` (3.11), the temporary bytes of R5 (E4).

**Cluster tests (`internal/clustertest`, three servers, replica count 1, both majors).**

| Test | What it shows |
|---|---|
| 3.2, 3.3, 3.21 | Rule 1: off means nothing, also after an upgrade from 0.2.0 and after switching on and off; the whole log compared with 0.2.0; what is not behind the switch |
| 3.20 | Rule 1 and the leader: switched off and the leader changed, nothing runs; off during a committed move and apply, they finish and their way out answers |
| 3.22 | The system database unreachable: no session is opened, nothing is stopped or closed, and the keeper and the runs go on when it is back |
| X.4 | Warm-up switched on for a database (M12): the extensions installed on every group primary in `kingres_warmup`, the page and `listWarmupDatabases` show what was installed where, one audit event per creation; a node made to fail: everything this switch created is dropped, the database stays off with the reason; switching off removes nothing |
| Calculator | The calculator's refusals through the advice, a profile at the setup and later, a `custom` profile and a later-created instance; a server with `cache` chosen at the setup and replica count 1 gets its standby with a computed share, not the whole quota; a quota alone on a server with `cache` is staged whole and checked; a cluster of 0.2.0 whose servers are above the ceiling is upgraded and nothing is refused or changed; with the feature off the quota alone is answered as in 0.2.0, and `calculateMemory` with `fresh` is refused while without it no session is opened |
| 3.4 to 3.6, 3.4b to 3.4d | Rule 5: an `ALTER`, a `DROP`, a detach, a bucket move, a shadow swap, a rename during a warm-up of a large table, on a primary and on a standby; a table with many leaves through the router; a throttled device; the online operations started by SQL; the commit latency of a `syncApply` database |
| 3.7, 3.8 | Rule 2: switching off ends a run within one slice and changes nothing else; each switch alone |
| 3.9 | Rule 3: apply an advice, ten minutes later nothing restarted and no running value changed, the restart list has the instances, `POST /config/restarts` restarts them in order with the new values; a reboot before that starts with the old values |
| 3.11 | Rule 4: statements and statistics unchanged; the writes and temporary bytes of the feature's backends measured |
| 3.12, 3.13 | Rule 6: the window from the start of an operation to the last chunk is at most one slice and one chunk; fail closed; lag and replay delay |
| 3.15 | Rule 7: the refusal with figures, also for a one-off run; a bucket arrives on a full node; a table at its target costs nothing; the re-warm allowance |
| 3.16, 3.16b to 3.16e | Rule 8: failures stay inside; an instance at `max_connections`; 50 000 relations; an administrator's task starts during a run; two readings asked at once |
| 3.17 | Rule 9: the figure equals a direct query; age and "stale"; no false alert after a `VACUUM FULL` |
| 3.17b | The trigger of M32: a large scan that pushes part of a warm table out makes the next exact reading come within `keeper.lossCheckSeconds` and the floor, and the re-warm follows; the keeper's own pass does not fire it (baseline after the pass); a `pg_stat_reset` and a crash restart fire nothing and retake the baseline; `keeper.lossCheckSeconds = 0` and the part `keeper` off run no R7 (the recording session opener sees none); no REST answer and no page carries a figure computed from the counters |
| 3.18, 3.18b, 3.19 | Rule 10: the role matrix; a reader's `GET` in a loop causes no server call; the audit |
| 14.2, 14.3 (per major), T-P7, T-P4 | The automatic prewarm: after a restart on a primary and on a standby; after a promotion; a new standby from a base backup loads its primary's list; a restart after a crash; when the pool is full, 18 stops and displaces nothing, 19 reads to the cut and displaces; the order with the keeper; a replay conflict on a standby is bounded |
| 5.1, 5.2, 5.3 | The oid of a table across `ALTER`, `VACUUM FULL`, `CLUSTER`, the online operations of `kingres_shard`; `tableChanged` after drop and create; adopt (the identity the page showed: `adopt_stale` when the table was made again meanwhile; the acceptance of a new policy re-run, an unlogged or a no longer range-partitioned table refused; `table_not_found` for a missing table; the audit of the old and new identity); `ALTER TABLE ... SET UNLOGGED` on a warm table gives `failed` with `table_not_warmable` at the next pass and nothing more is warmed; the re-bind after `table.alter`; `Rebind` made to fail does not fail the task; a dropped database |
| Run | A run brings each kind of table (hash, user-partitioned, reference, distributed schema, plain, time-partitioned with newest N, columnar, ledger) to its target on every instance, standby instances included (not those of a `syncApply` group unless switched on), and the share read from `pg_buffercache` equals the target within the hysteresis |
| Leader | A change of the manager leader during a run and during a keeper pass: the run pauses itself and resumes from its cursor after one click; the keeper starts again on the new leader; nothing is done twice beyond one slice; during a move: the move pauses itself and the term hook resumes it, and a failover of a group of another server is never refused meanwhile |
| Advice, 13.1, 13.2, 13.3 | A quota that the host cannot honour is refused before any write (a fake memory size); the `reset` path; the override path (also `work_mem`); the list of the paths that start an instance and which of them adopt; a start that fails with the staged values rolls back, and with a preload change the memory is rolled back first; a rebuilt standby keeps its share; a new instance on a server with shares gets the calculator's share |
| Profile | A new server with each of the four profiles (the three provisional ones labelled in the console and the CLI); a profile staged on a running cluster and restarted; `balanced` on an upgraded server unchanged; the local profile change refused when `profiles` is off; a request with a profile and a quota staged whole |
| Preload | `pg_prewarm` added, the order standbys first; the worker-slot refusal for it and the warning for another library; removal; the rollback of a restart that fails |
| WAL setup | A wrong root refused at the setup and at the join (each reason, the size computed; an empty `/var/lib/kingres/wal` with nothing mounted is refused); a good one: `pg_wal` is a link on the primary and on a standby made by base backup; a rebuild of a standby and a second try of a failed creation (W-R2); removal of a server removes the instance directory and, with the last one, the root marker; **under the packaged unit on the Debian and the RPM targets** (W-M1: a file system mounted at `/var/lib/kingres/wal` before the service starts and while it runs is writable in its namespace; the ownership rule at boot and at a service start, also the manager-only restart; `RequiresMountsFor` with no device configured is harmless, and with a device that fails to mount keeps the service down; the capability sets of the unit stay empty) |
| WAL reboot | A machine reboot at each phase of a move and with the device mounted late: the local recovery, the marker check, the retry of a refused start and the clearing of the alert, a changed device number that refuses nothing; W-R1: a primary after a local recovery is started by the lease manager's path |
| W-G1 | The guard of an instance under a move: before the point of no return the standby agent's start, rebuild and removal and the manager's operations by request are refused; after it only rebuild, rewind and removal; the service's shutdown stop and the lease fence pass in every phase; `config.restart` and `standby.reconcile` skip it |
| W-S1 | The subject of the move: a failover of the server is accepted while its move is paused, and a server killed during its move is failed over (the move pauses with `serverUnreachable`, the term hook resumes it when the server answers; a cancel ends it when the server is gone and `server.remove` is then accepted) |
| W-X1 | The exclusion rows of section 5: each row provoked both ways with the states it names (a paused move refuses no failover and no instance operation; a paused `cluster.upgrade` refuses a move, an apply and an install), each answered 409 with its code (so `KX-P20-A` is in `task.IsExclusionCode`), and the text of the shared functions `task_exclusion` and `task_exclusion_preload` unchanged by the migration of this phase |
| WAL move | The task on a server with two instances: the happy path with the cluster under a write load (the downtime measured); a kill of `kingresd` at every phase (the fault-injection points of the state machine); a leader killed during the copy (the server's own end after `orphanMinutes`); a full target disk; a wrong label (el9 image, T-W9); a failover of a group on that server requested while the move runs is refused, a failover of another group is not, and a paused move refuses none; a base backup from the instance is refused; the move refused for the instance of the system database (M17) and for a primary with a ready standby (M18); a lagging standby until the slot limit on a device of the minimum size; T-W5 (the synchronous set during the move); T-W6 (`pg_rewind` of an old primary and the rebuild through the link, then a start through the guard); an instance whose `pg_wal` is already a link made by `kingresd` (a move to a new instance directory, and `cleanup` removing only what carries this instance's marker); a 0.2.0 snapshot with a hand-made link (started as before; the move refused with `wal_link_unknown`) |
| Mixed versions | A cluster of the new and the previous build: the keeper dormant, the actions refused with `server_requirement_missing`; an older leader with a newer follower (the 404 path) |
| H.1 | The host report with a file it cannot read |

**Root script tests.** In a virtual machine, not a container (where `/proc/sys` is read-only and `reserve` refuses): `reserve`, its refusals (the need it reads, the 50 percent ceiling, `--force`), the read-back and a shortfall, `release`; the installed file is owned by root, mode 0755, in a root-owned directory.

**Console tests (Vitest and the mock server).** Every state of section 18 per tab (off with and without an unfinished operation, part off, paused, loading, empty, error, unreachable, restart pending); the role gating (a reader sees no button; a `kingres_ops` user sees the run buttons and not the settings); the add-a-table dialog with the preview, the over-budget table and the disabled save; the adopt dialog with both identities; the advice dialog with a "cannot fit" server and its sentences; the staged values and the revert; the memory calculator (above the ceiling shown, the refusals with their figures); the database switch with what was installed; the "provisional until measured" labels; every confirmation that restarts or stops requires its check box; the settings form ranges and the tested-range warnings; the table page and the server page cards appear only when enabled and make no request when off; the setup form with the WAL check. The router test for the new route. A visual check at phone width of the page.

**CLI tests.** Golden output of each command of section 19 against the mock server, in table and JSON forms; the coverage test (every operation has a command or a reason); the error codes; the confirmation prompts of the commands that restart or stop; `--help` text; the completion and manual-page generation lists them.

**Documentation checks.** The relative links of every changed file; the contract check (`check-contract.mjs`) and the lint; the generated files current (`go generate` leaves no diff).

## 24. Measurement plan (task 21)

**Order and place (decided 2026-11-30 with the phase 17 answers).** Phase 17 comes last of all phases, so the measurements of this phase are made first and are its own. This phase creates the folder `kingres/bench/` for its measurement scripts and documents it in `kingres/docs/dev/repository-layout.md` when it is built (that file is not changed by this design); phase 17 later extends the same folder.

The measurements come **before the defaults are fixed**; their results go into the work log and the settings table is updated in the same commit. They run on dedicated hardware with a recorded description (CPU, memory, disk type and its measured sequential and random read rate, kernel, huge pages state), on both majors, on a three-server cluster with replica count 1 unless stated. The workloads are written for this phase (a small harness of SQL scripts and a driver in `kingres/bench/`); they are shared in spirit with phase 17 (which measures the cluster as a whole, after 0.3.0) and the phase does not wait for it.

| # | Experiment | What is measured | What it settles |
|---|---|---|---|
| E1 | Reads of a cold and of a warm table: point reads by key and scans, a hash-distributed and a reference table, heap and columnar, tables of 0.25x, 0.5x and 1x of the pool | latency p50/p95/p99, throughput, `shared hit` ratio, disk reads | The benefit (the case for the feature) and which kinds gain least (columnar scans of few columns, T-C1) |
| E2 | Warm-up time and read rate at `readLimitMegabytesPerSecond` of 16, 64, 256, 1024 and unlimited, on the disk | seconds per GiB, disk utilisation, chunk duration distribution | `readLimit` default, `chunkBlocks` and `chunkTargetMillis` (the chunk at the limit takes about the target) |
| E3 | A running warm-up against a write load (`pgbench` write-heavy, durability `async`, `sync` and `syncApply`) and against the lag of the standbys | tps and p99 of the writes with and without warm-up, `replay_lag`, `flush_lag`, `wal` stalls | The default limit, the lag and replay-delay rules; whether `sync` needs a lower limit; `warmSyncApplyStandbys` |
| E4 | The cost of reading `pg_buffercache` at 1, 4, 16, 64 GiB of shared buffers: R5 and R6 | seconds, private memory and **temporary bytes** of the session (18 and 19), effect on a concurrent read load (p99) | `bufferReadIntervalSeconds`, `bufferReadSecondsPerGiB` and `bufferReadTimeoutSeconds`; whether R5 can be run in a window |
| E5 | How long a warm table stays warm under memory pressure with and without the keeper: a working set 1x, 1.5x, 3x of the pool | the share over time, passes, bytes re-read, **the distribution of usage counts after N passes** (T-P3) | The value of the keeper, the hysteresis, the interval, `maxRewarmMegabytesPerHour` |
| E6 | The profiles against each other: `balanced`, `cache`, `analytic`, a custom 50 percent, with the operating system cache cold and warm, on read-heavy, scan-heavy and mixed loads | throughput, p99, OS page cache size, double buffering | **The ratios of the profiles (decision M-d)**; whether `cache` pays; whether the "provisional until measured" label of `cache`, `analytic` and `custom` can be lifted (M11) |
| E7 | The delay a chunk causes: an `ALTER TABLE` and a `LOCK TABLE ... ACCESS EXCLUSIVE` while a warm-up runs, 1000 repetitions, on a plain table and on a table with many leaves; and on a throttled device (`dm-delay`) with a dirty, full pool | the wait of the `ALTER`, of the statement behind it, the overrun of the ceiling | The ceiling, `chunkTargetMillis` and `lockTimeoutMs` defaults; the tested ranges; the figure for the guide |
| E8 | Autoprewarm: load time for pools of 1 to 64 GiB, with a list of full size, on primary and standby; the lock time per relation; **the cost of a dump** (time, the header locks, the bytes written) at each size | seconds, locks, bytes | The guide's statement on restarts; `afterStartDelaySeconds`; the interval that the card recommends |
| E10 | A WAL move under a write load: the downtime per instance (no pre-copy), for `pg_wal` of 1, 4, 16 GiB; the WAL retained by the slot of the stopped standby | seconds stopped, bytes retained | The free-space rule, the slot-risk rule, the figure shown in the confirmation; whether a pre-copy is worth designing (O17) |
| E11 | The calculator of M15 against the real memory of a server under the loads of E6: the private memory of the backends and of the autovacuum workers (from `/proc`), with each profile | the worst case of the calculator against the measured peak | `backendWorkMemFactor`, `backendBaseMegabytes`, the reserve, and the ceiling of 50 percent and its hard limit of 60 (all provisional until then) |
| E12 | The trigger of M32 (R7) under the loads of E5 and E6: how often it fires, how often the reading it brings forward finds a policy below its target, and the delay from an eviction to the reading | fires per hour, share of useful readings, minutes to notice | `keeper.lossCheckSeconds`, `keeper.lossTriggerPercent` |

**How the results set the defaults.** The read limit is the highest value of E2 at which E3 shows a p99 rise of at most 5 percent and a standby lag below `maxStandbyLagBytes`; `chunkBlocks` is the number of blocks that take `chunkTargetMillis` at that limit; the exact-reading floor per GiB is the one at which E4's cost is under 0.1 percent of one core of the instance and causes no p99 rise; the re-warm allowance is the one at which E5's workload loses no more than 5 percent throughput; the profile ratios are the ones that E6 shows pay without loss in the other cases, and if `cache` does not pay it is removed or documented as such: **the owner decides M-d on these figures**. The defaults of this document stay marked "starting value" until then.

## 25. Build order

Each step ends with its tests passing on both majors (the "Test only what changed" rule: after a fix only what it touches is retested), a commit with documents updated, and the wiki after the push. **Steps that can be built side by side** are marked `||`.

| # | Step | Delivers | Verified by | Depends on |
|---|---|---|---|---|
| 1 | **The contract** (section 7) into `openapi.yaml` as one revision, the generated types of the console (`schema.d.ts`), the mock fixtures, the problem codes, the new enum members, the CLI commands as stubs for the coverage test | A reviewed contract and a console and CLI that can be built against the mock | `check-contract.mjs`, lint, `go build`, the console type check | the review of this document |
| 2 `||` | **System database and settings**: the migration (tables and its own exclusion function and trigger), the stores (memory and PG), the `warmup` settings document and its reader (no process-wide copy), the switches, `requirePart`, the scheduler's `Gate`/`Reconcile`/`Running`, the dialer that refuses when off | Rule 1 in code, with 3.1 | unit tests, the migration test of both stores, 3.20 (a) to (c) | 1 |
| 3 `||` | **Memory formula and calculator in one place** (`MemoryPlan`, the four profiles with their labels, `MemoryCalc` and the ceiling of M15, `work_mem` in `DerivedDefaults`, the new `ManagedSettings` fields, setup and join plumbing of `profile`) | `balanced` byte for byte; new servers can choose a profile; every memory path passes the calculator | 15.1, 15.2, the calculator's unit tests, the setup tests | 1; phase 21's change K21-C2 (the memory of `serverinfo.Resources` bounded by the cgroup limit), merged first; the two agree on the field names before either merges |
| 4 `||` | **The registry entries, the generated files, the worker-slot check** | `pg_prewarm` is a preload library; the slot rule; the limit texts of both entries | 14.1, the registry tests, the `kingres_shard` build and its registry tests on both majors | 1; the line of work on `contrib/kingres_shard` is free |
| 5 `||` | **The host report and the root script**; `checkSetupMemory`; the scratch-directory figure | Section 16 | the unit tests, the script's tests in a virtual machine, T-P12 | 1 |
| 6 | **`warmup/local`**: the trust check, the sessions and their cap, R1 to R6, the plan and the cursor on the server, the chunk, the slice, the stop flag, the internal calls; the switch of Warm-up per database and the task `warmup.install` (M12) | The server side of everything | the pg tests of section 23, 3.4 on one instance, 3.11, R-2, X.1 to X.4, T-A6, T-P3, T-P4, T-C1 | 2 |
| 7 | **Policies, binding, budget, report, preview** (REST) | Tasks 4, 7, 11, 16, 17 without a keeper | 5.1, 5.2, 3.15, 3.17 (manual reading) | 2, 6 |
| 8 | **The task `memory.run`, the supervisor, give-way, the manual run, pause and resume (`SubmitHeld`, the marker, the retried resume), `pauseAllWarming`** | Task 6 | 3.5 to 3.8, 3.12, 3.13, Run, Leader, T-E1, T-E2 | 6, 7 |
| 9 | **The keeper** (job, passes as goroutines of the term, events, back-off, re-warm allowance, alerts, metrics) | Tasks 12 to 15, 17 | Run, Leader, 3.16, 3.3, 3.20, 3.22 | 8 |
| 10 | **Advice, staging and revert** (`memory.apply`, `POST /memory/stage`, overrides, the staged record, its adoption at a requested restart and its rollback, the second source of pending settings in phase 13's configuration state, `memory_shares_present`) | Task 5 and 18's apply | Advice, 13.1 to 13.3, Calculator, Profile, 3.9 | 3, 6, 7 |
| 11 | **Automatic prewarm in the page and the order with the keeper** (after the measurements E8), and **the state of the load per instance** with the guide's manual stop; **the stop action of M25** by the signal of M30, only while Warm-up is on (M31), which starts with the trial T-A7 | Part 2 end to end, with the stop button | 14.2, 14.3 per major, T-P7, T-A5, T-A7, T-A8, T-A9, Preload | 4, 9, 14 (E8) |
| 12 `||` | **The console and the CLI**, each tab as its backend lands (they start at step 1 against the mock) | Task 22 | the console and CLI tests | 1, then each step |
| 13 | **The WAL root at the setup and the join** (M14): the `tmpfiles.d` rule, the unit's `ExecStartPre=+` and `RequiresMountsFor`, `walcheck` (the checks through one handle, the mount point and source), the layout with the markers beside `pg_wal`, the marker check and the retry in `Manager.Start`, `--waldir` for `initdb` and `pg_basebackup`, the emptying of a standby's WAL directory at a rebuild, removal, the disk report, the packaging tests under the unit on both targets | Task 20 without the move | WAL setup, WAL reboot (setup part), W-M1, W-R2 | 1, 3, 5 |
| 14 | **Measurements** (E1 to E12) and the defaults; the owner's M-d | Task 21; the table of section 6 updated | the work log with the figures | 8, 9, 10 |
| 15 | **Documentation**: the guide page on memory, `limitations.md`, the release notes, the wiki; `docs/dev/testing.md` for the new tests | Task 24 | the link check | all |
| 16 | **The WAL move (`wal.move`)**, **last** (M8): the state machine, the local recovery, the term hook, the guard of the instances, the exclusions (KX005 narrowed, `KX-P20-A`), the synchronous set, the slot rule | Task 20's move | WAL move (including every fault point), WAL reboot, W-G1, W-S1, W-R1, 3.20 (e) | 13 and a stable rest |

Step 14 (the measurements) creates `kingres/bench/` with the scripts of section 24 and adds it to `docs/dev/repository-layout.md`; phase 17 extends that folder later. Steps 2, 3, 4 and 5 are independent and can be built at the same time by different writers; 6 follows 2; 7 and 8 are sequential; 10 can run beside 8 and 9; 12 runs through the whole.

**The WAL move and the release (M10).** The move ships with 0.3.0 without a condition, and **a fault test of it that fails holds the release back
until it is fixed**. The cost, said plainly: the riskiest task of the phase, the one that stops instances and changes their files, is now on the critical
path of the release; it is built last (step 16, M8), so it has the least time under test, and a failing test of it delays everything else of 0.3.0,
phase 19 included. Nothing of its safety is relaxed for the date: its own switch, off by default; the refusals; the point of no return; the local
recovery. To shorten the critical path the state machine and the local recovery (driven by the fake file system of section 23) are written and tested
in step 13, beside the setup part, and only the cluster tests wait for step 16.

### Taking turns with phase 19

Phase 19 is built by another session for the same release 0.3.0 and touches the same parts. The shared, serial resources and the rule for each:

| Resource | Rule |
|---|---|
| REST contract revision | One revision per merge. The number is taken at the merge from the allocation table of the integration plan of the releases (other phases and releases merge before and after this one, so no number is written here); a rebase only renames. Each side adds only its own paths and schemas, and appends to the enums (`TaskKind`, `AlertKind`, `AuditAction`) at the end. The generated `schema.d.ts` is regenerated after each rebase, never merged by hand |
| System database migration | The same: the number is taken at the merge from the allocation table; a migration is rebased by renaming its file and nothing else. This phase does not edit the shared trigger functions (`task_exclusion`, `task_exclusion_preload`): its rules are in a function and trigger of its own (section 5), so another phase that adds rules cannot drop them, and the exclusion code `KX-P20-A` is taken from the same table |
| `internal/internalapi/internalapi.go` and `internal-api.md` | Each adds its own block of calls at the end of the table; no existing line is edited |
| `internal/ops/fanout.go` (`ApplyLocal`) | This phase adds **no** kind (section 8), so there is no conflict to resolve there |
| `internal/ops/ext_preload.go` | This phase adds `memory.apply` to the `ActiveFor` list and `wal.move` to `preloadHazardKinds`, one line each, and the worker-slot check; phase 19's package-install kinds go to the same lists: the two lines are merged by hand at the rebase |
| `kingres/extensions/extensions.yaml` and the generated files | This phase edits the `pg_prewarm` and `pg_buffercache` entries only; the generated files are regenerated (never merged) after each rebase |
| `internal/instance/manager.go` (`Start`) | This phase adds the WAL marker check and the guard of a move's state file; phase 19 may touch the start path for upgrades: the second to merge keeps both checks and runs the test of each |
| `kingres/packaging` (the unit, the root script, `tmpfiles.d`) | This phase adds the root script (huge pages), the `tmpfiles.d` rule of the WAL root and two lines of the unit (`ExecStartPre=+` of that rule, `RequiresMountsFor=` of the WAL root; M14); the packaging of 0.3.0 changes in four places that take turns, in this order: phase 19's helper and its units, phase 16's split into several packages (ADR 0046: no package ships before the helper takes a set), then these two unit lines and the `tmpfiles.d` file inside the new package set (the file goes in the package that carries the unit), then phase 21's image; each later one keeps the earlier changes and runs the packaging tests of each. The image needs no unit line (the WAL root is not offered in a container in this release, section 18) |
| `web/src/router/index.ts`, the navigation component, `ServerDetailPage.vue`, `ExtensionsPage.vue` | New route and navigation entry appended; both phases edit `ServerDetailPage.vue` (a new card each), so the cards are separate components and the page gets one line each |
| `internal/cli/commands*.go` | Each phase has its own new file of commands; the registry that lists them gets one line each |
| `contrib/kingres_shard` | The header of the generated registry (step 4) is the only change of this phase; it takes its turn with any other line of work on the extension (the rule of ADR 0047) |
| `giveWayKinds` | `cluster.upgrade` is in it from the start (a paused upgrade counts); the other kinds of phase 19, and later of phases 22, 23 and 24, are added to it or to the list of kinds known not to matter when each merges; the exhaustive test fails until then, which is the intent |
| The work log and the wiki | Each session adds its own entry; the entries are merged in date order |

Each side announces in the work log the revision and migration numbers it takes before it merges, and after a merge the other runs only the tests that the rebase touched.

## 26. Open points

### Settled by the owner on 2026-11-29 (M10 to M18) and removed from this list

O3 (the apply without a reload) was settled by the design. O5 is settled by M13 (the engine is not changed; a manual run that loses its leader stays
paused until one click). O14 and O21 are settled by M12 (the automatic install when Warm-up is switched on for a database, in the schema
`kingres_warmup`, `pg_buffercache` in the reading database `postgres` of each instance). O22 is settled by M10 (the WAL move ships with 0.3.0 without a
condition). O25 is settled by M11 (all four profiles, three labelled provisional). O20 (the failover exclusion of a move) is settled by the design, by
what is safe: narrowed to the groups of the server and to `pending` and `running` (section 5). The memory ceiling is M15. The WAL directory is M14 as
now decided: one fixed root `/var/lib/kingres/wal`, no new access for the service (ADR 0051, which supersedes ADR 0050); with it the list of mount roots
(O32) is moot. O26 is settled by M16 (the engine stays unchanged; a resume that the poll loop takes is retried automatically). O27 is settled by M17
(the WAL of the instance that holds the system database is never moved in place). O28 is settled by M18 (a switchover is required before the WAL of a
primary with a ready standby is moved).

### Settled by the owner on 2026-11-30 (M19 to M29) and removed from this list

O4 is M19, O7 is M20, O8 is M21, O13 is M22, O17 is M23, O19 is M24, O23 is M25 (a stop button; it differs from the recommendation), O24 is M26, O29 is M27, O30 is M28 and O31 is M29. Their text is in the section "Owner decisions of 2026-11-30" and in the sections it names.

### Settled by the design, as recommended, without asking the owner

These are **decisions of this design, not of the owner**. Each stands as written; the owner may overrule any of them, and a reviewer should read them as the design's own choices. The column "The alternative not taken" is what the owner would choose instead.

| # | Point | The decision of the design | The alternative not taken |
|---|---|---|---|
| O1 | How the keeper is "no job" while off (rule 1) | A dormant job: the scheduler gains `Gate` (evaluated at every term start), `Reconcile`, `Running`; no goroutine and no timer while off | Register the job always and let it return at once when off (no code change in the scheduler; one timer and a read of the setting per tick, **which is a job running**, so rule 1 would hold in spirit only) |
| O2 | Whether the host report is under the master switch | Yes: while off it answers 409 `warmup_disabled`; the WAL move has its own switch besides the master, and the way out of an unfinished move, install or apply is always reachable | Always available (it starts nothing by itself), at the price of a weaker reading of rule 1 |
| O6 | A manual run and the keeper | The run stops the keeper's passes on its instances; the keeper does not start a pass where a run works | The keeper's pass finishes first and the run waits |
| O9 | The read limit counts the blocks asked, not the blocks read from disk | Yes (safe, simple; a mostly warm table is re-read slower than the disk could) | Count the reads from the statistics (faster re-warm; depends on P14) |
| O10 | The order inside a policy: indexes, then heap, then TOAST; newest partition first | Yes | Heap first |
| O11 | "Newest N" only for a range partitioning on one column of a date, timestamp or integer type | Yes, refuse otherwise (`newest_not_supported`) | Order by the name or by the oid of the partition (wrong for a table that is not created in order) |
| O12 | The order of instances on a server: standbys first | Yes (tie-break; section 12) | Primaries first |
| O15 | New settings beyond the architecture table (those marked "new" in section 6) | Accept, with the tested ranges and the "Advanced" section (rule 5 and 6 need them, M5 asks for every limit to be a setting) | Fix them as constants (fewer combinations to test) |
| O16 | The five new alert kinds and the audit events of section 7 | Accept | Fewer kinds |
| O18 | The contract and migration numbers (section 25) | The next free at the merge | Reserve numbers now |

### Needs the owner's decision

None. The three questions that the review of 2026-11-30 raised were answered by the owner the same day (M30 to M32, section "Owner decisions of
2026-11-30"): the stop of M25 by a signal from `kingresd`, only while Warm-up is on, and the cheap detection of a loss (O9b) as a trigger of an exact
reading only.

**M-d**, the ratios of the memory profiles, is not a question yet: it is taken after the measurements of task 21, and the three profiles other than
`balanced` stay labelled "provisional until measured" until then.

### Needs verification (each names the test that settles it; none is presented as fact above)

P3 the usage count of an already resident block under `pg_prewarm` (T-P3); P14 the block-read counters that R7 reads (whether the reads of `pg_prewarm` count, their delay and their reset, T-P14), and how often the trigger of M32 is useful (E12); P4 the replay conflict on a standby (T-P4); P7 the base backup copies `autoprewarm.blocks` (T-P7); P12 the scratch-directory figure against the instance's (T-P12), and the setup estimate (T-P12b); P15 `pg_get_expr(bound, 0)` gives the text of the bound, and R2 takes no relation lock (R-2); K13 the columnar scan after a warm-up (T-C1); the oid kept by plain `ALTER`/rewrites and changed only by the listed online operations (5.1); the registry accepts a preload entry with `needsPreload: false` (14.1); the autoprewarm worker's `backend_type` (T-A5); `autoprewarm_start_worker()` on an instance without the preloaded library (T-A6); that the autoprewarm leader is absent from `pg_stat_activity` and is not ended by `pg_terminate_backend` (read in the source of 18.7; T-A7 shows it on both majors), and, for the stop of M30, the leader found by its parent, title and owner and signalled through a process handle, `pidfd_open` and `pidfd_send_signal` allowed by the unit's system-call filter, and that the postmaster does not restart a leader that exits after its worker (T-A7, M25); the context value through `SubmitHeld` and `RunNow` (T-E1) and the retried resume (T-E2); the paths that start an instance and which adopt a staged change (13.1); which paths of a rebuild clone the own instance's settings (13.3); `CREATE EXTENSION ... SCHEMA kingres_warmup` under the hook of `kingres_shard` and in `postgres` (T-X3); a file system mounted at `/var/lib/kingres/wal` being writable inside the service's mount namespace under `ProtectSystem=strict`, mounted before the start and while the service runs, the ownership rule at boot and at a service start, and what an operator must do after a mount while the service runs (W-M1, on the Debian and the RPM targets); the local recovery's start of a primary under the lease's start gate (W-R1); the emptying of a rebuilt standby's `pg_wal` below the root (W-R2); a 0.2.0 `kingresd` reading new optional fields of the managed settings (U-1); the packaged path of the root script and the readability of `/proc`/`/sys` on the distributions; the caller of `serverinfo.Resources` for the `wal` purpose; whether the monitor has an ingest call for series; that `unconfined_service_t` may write a file system mounted at the WAL root whatever its labels (T-W9, by the `sesearch` rules of the RPM targets); that the agent's rule takes a standby out of the synchronous set at once, and the commit latency meanwhile (T-W5); `pg_rewind` and a standby rebuild through the link (T-W6); the thresholds of the host report (transparent huge pages, swappiness) by task 21; every figure marked "computed, not measured" (the temporary file of R5, the leaves of a plan, the backends of the calculator).

### In the requirements, said plainly

1. **Rule 5 cannot be met in the literal words.** A statement can wait behind one chunk on each node (a ceiling of one second by default, typically 100 ms, plus a write to storage in flight); a pure "never" would need warming without a lock, which PostgreSQL does not offer. The rule's wording is now the true one (architecture section; ADR 0047 note of 2026-11-29; section 3).
2. **Rule 7, "never evicts anything on purpose",** holds for the functions called, not for the effect: reading into a full pool displaces other pages, and re-warming makes warm pages harder to evict. The wording is now the true one.
3. **Rule 1 and the scheduler:** the scheduler as it is cannot start a job after `Run`, so "starts no job" needs the small scheduler change of O1. And "behaves exactly as before" holds for what the feature does, with the list of what is not behind the switch (section 3), which now includes the packaging of M14 (the `tmpfiles.d` rule of `/var/lib/kingres/wal`, its `ExecStartPre=+` line and `RequiresMountsFor` are there on every server of 0.3.0; they give the service no new access).
4. **Rule 2 and the switch:** a switch stops starting and reading; it never stops finishing (a submitted apply, install or WAL move), it does not remove what was installed (M12), and the switches cannot stop the automatic prewarm; the stop action of M25 ends a load that is running, and only taking the library out of the list and restarting stops it for good.
5. **Rule 3 and "restart pending":** the existing restart task sees only instances that PostgreSQL itself marks pending, which needs a reload; the design does not reload (nothing it writes changes a running instance) and adds a second source of pending settings to phase 13's configuration state instead.
6. **Rule 6 and "stops at the next chunk":** giving way is decided before each slice, so the bound is one slice (1 s by default) and one chunk; an operation started by SQL that `kingres_shard` does not record is met by rule 5's bound only; the byte lag of the standbys is up to one sampling period of the monitor old.
7. **Rule 8:** the feature uses connections, I/O and memory of the instances and of `kingresd`; the design states caps for each instead of claiming none.
8. **Rule 9:** "the measured share" is read at an interval that grows with the pool (once an hour at 64 GiB by default), brought forward by the trigger of M32 when the disk reads of a warm table rise, so the figure has an age, which the page shows; the expected size can be an estimate from `relpages` for relations whose size was not read in the interval, and it is marked so.
9. **The memory quota is per instance today (K2)**, not per server, so "a server divides its memory among its instances" is not what the product does now; the design adds the division and keeps today's values for servers that do not use it. Many existing servers are above the ceiling of M15; the calculator shows them and never refuses or changes them.
10. **The architecture section's remark that the registry counts worker slots is not true of the code** (K6): no code reads `workerSlots`.
11. **The WAL directory under the packaged unit (M14):** the WAL can live only below `/var/lib/kingres/wal`; the operator mounts the device there, the package's fixed rule sets the ownership, and `kingresd` does the rest without any new access. Every instance of a server shares that one WAL device, and a configured device that fails to mount keeps the service of that server from starting.
12. **The WAL move and the release (M10):** a failing fault test of the move holds back all of 0.3.0, phase 19 included.
13. **The WAL of the instance that holds the system database (M17)** is never moved in place: a cluster of one server, or one whose map group has no standby, gets a separate WAL for that instance only at the setup. **The WAL of a primary with a ready standby (M18)** is moved only after a switchover.
14. **The engine is unchanged (M16):** a resume that the poll loop takes first is retried automatically, which costs an occasional delay of some seconds.

## 27. Differences from the architecture section

Corrections made in `architecture.md` (the reading of the code showed the sentence to be wrong), and decisions of this design that go beyond or differ from the section. The section was brought into agreement with M10 to M18 on 2026-11-29.

| Where | What the section said | What the code says | What was done |
|---|---|---|---|
| "What exists today", first bullet | The memory quota of a server sets `shared_buffers` to a quarter of the quota | Every instance of the server, standby instances included, gets that quarter (K2); the quota is per instance in effect | corrected in the section, with the design linked |
| Task 9 | The check counts the worker slots "as the registry does for `pg_cron`" | The registry records `workerSlots` and no code counts it (K6) | corrected; the design adds the check (section 14) |
| Task 20 | The checks of the log directory include "empty" | `validateDirectoryPath` and `checkDirectory` test an absolute clean path, existence, directory and writability (K15); "empty" is new, and is `initdb`'s rule (P13) | corrected; with M14 the task now names the one WAL root `/var/lib/kingres/wal` and the checks of a mounted file system |
| Task 10 | "that the automatic prewarm stops when the shared buffers are full" is to be shown by a test | True on 18 only; on 19 the load is cut to the number of buffers and does not stop when the pool is full (P6a, P6b) | corrected in the section; test 14.3 per major |
| Rules 1 to 9 | The wordings of the rules | What the design can deliver (section 3) | the rules are reworded in the section to what is true; ADR 0047 has a dated note for the words of its decision that the rules changed (rules 1, 3, 5 and 7) |
| Task 3 | `pg_buffercache` is needed in each database; the extensions are switched on when the feature is switched on for a database | M12 | the task now says what M12 decided: automatic at the switch of a database, `pg_prewarm` in `kingres_warmup`, `pg_buffercache` in one database per instance |
| Task 6 | "one durable task with a step per server, which ... survives a change of the manager leader" | The engine runs one claimed task at a time in its poll loop (K9) | the task now says what M13 decided: one task per run, its servers in goroutines of one step; after a change of the leader it pauses itself and continues where it stopped after one click |
| Task 12 | "a job of the scheduler ... that starts a warm-up task per server when a pass is due" | Tasks resumed by a new leader would hold the engine's loop (K9) | the task now says that a pass is work of the keeper's job on the leader, not a task |
| Task 7 | Between two readings the keeper uses the `pg_statio_*` counters | An estimate cannot be shown as a measured figure (rule 9); P14 unsettled | decided by the owner (M32): the counters only bring the next exact reading forward (R7, section 12) and are never shown; the reading interval grows with the pool |
| Task 13 | The events start a pass | There is no event hook in the control plane; the events are found by a probe at each tick (section 12) | design decision; the delay is the probe interval |
| Part 2, rule 2 ("cannot stop the automatic prewarm") | The switches do not stop it; only a restart does | The owner decided (O23, M25) on a console button that ends a running load | designed in section 14: a signal from `kingresd` to the leader (M30), only while Warm-up is on (M31); the switches still do not stop it, and it starts again at the next start; the rule and the architecture section say so |
| Task 14 | Standbys warm by default | A chunk on a standby delays replay, which the commits of a `syncApply` database wait for | on by default except for groups with a `syncApply` database (M28) |
| Task 16 | "warms by the order of priority up to the budget" | Whole policies | M24 (the owner's decision O19: whole tables) |
| Task 15 | "Ledger tables and their history tables are ordinary tables" | Confirmed (K13) | no change |
| Task 18 | Four profiles, a recommendation | M11 | all four offered, three labelled "provisional until measured", bounded by the calculator of M15 |
| Task 20 | The WAL move with the instance stopped, standby instances first | A primary's stop is an outage of its group; the service may write only below `/var/lib/kingres` today | M14 (one fixed root below that path, no new access), M17, M18 and the narrowings M27 and M29; the move is the simple one (M23); it ships unconditionally (M10) |
| Task 5 and the settings table | The advice "never above the physical memory" | M15 | the ceiling and the calculator are a decision of their own (ADR 0049) |
| Settings table | 16 settings | The design adds those marked "new" in section 6 (O15), the switch of the WAL move, the switch of Warm-up per database and the memory ceiling | the table of the section names the ones decided by the owner; the rest are listed for the owner |
