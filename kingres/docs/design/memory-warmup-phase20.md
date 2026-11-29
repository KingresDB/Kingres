<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Memory warm-up of tables from the console: design of phase 20

Status: written 2026-11-29, **awaiting the owner's review**; nothing of it is built. It implements the decisions M1 to M9 of
[architecture.md](../architecture.md) ("Phase 20: memory warm-up of tables from the console"), [ADR 0047](../adr/0047-tables-are-kept-in-memory-by-warming-them-and-the-feature-is-off-until-an-administrator-switches-it-on.md)
and [ADR 0048](../adr/0048-the-mark-of-a-warm-table-is-a-policy-in-the-system-database-of-the-control-plane.md). The whole phase ships with
release 0.3.0 (M6), all four parts, after phase 19, which another session builds for the same release. The contract revision is written here as
**0.NN.0** and the migration as **00NN**: the numbers are taken at the merge (section "Build order", "Taking turns with phase 19"). What is marked
**[Recommendation]** is a proposal of this document that needs the owner's decision (collected in "Open points"); what is marked
**[Needs verification]** was not settled by reading and names the test that settles it. Every number of a default is provisional until the
measurements of task 21 (section "Measurement plan").

The phase builds on the configuration of phase 13 ([config-phase13.md](config-phase13.md): the managed list, the override file, the restart order),
on the extension registry and the preload list of phase 15 ([extension-management-phase15.md](extension-management-phase15.md)), on the task engine
and the scheduler of the manager leader, and on the sharding layout of [`contrib/kingres_shard/README.md`](../../../contrib/kingres_shard/README.md).

## Sources read

| Source | What it settled |
|---|---|
| `kingres/docs/architecture.md` "Phase 20", ADR 0047, ADR 0048 | The decisions M1 to M9, the ten rules, the 24 tasks and the table of settings that this design must cover without contradicting |
| `contrib/pg_prewarm/pg_prewarm.c`, `autoprewarm.c`, `pg_prewarm--*.sql` (and the 19 variant by `git show origin/kingres-19:...`) | The lock and its length, the arguments and modes, the usage count, recovery, the autoprewarm workers, file, contexts and stop conditions |
| `contrib/pg_buffercache/pg_buffercache_pages.c`, `pg_buffercache--*.sql`, `pg_buffercache.control` (18 and 19) | What reading the view costs, the lock-free summary functions, what differs between the majors |
| `src/backend/storage/buffer/bufmgr.c` (`PinBuffer`), `freelist.c` (`have_free_buffer`), `src/backend/utils/adt/partitionfuncs.c`, `regproc.c`, `src/backend/storage/lmgr/proc.c` | Usage count on a hit, the free-list test of the autoprewarm, that `pg_partition_tree` takes a lock on every partition, that `to_regclass` takes none, that `lock_timeout` covers a lock taken inside a function |
| `src/backend/port/sysv_shmem.c`, `src/backend/storage/ipc/ipci.c`, `src/backend/postmaster/postmaster.c`, `src/backend/utils/misc/guc_tables.c`, `doc/src/sgml/runtime.sgml`, `wal.sgml` | `huge_pages`, `huge_pages_status`, `shared_memory_size_in_huge_pages`; moving `pg_wal` |
| `src/bin/initdb/initdb.c`, `src/bin/pg_basebackup/pg_basebackup.c`, `src/backend/backup/basebackup.c` | `--waldir` of both tools, what a base backup copies |
| `kingres/control-plane/internal/instance/localsettings.go`, `render.go`, `managed.go`, `manager.go`, `standby.go`, `internal/standby/agent_ops.go`, `internal/cluster/init.go`, `member.go`, `join.go`, `instances.go`, `internal/localsettings/localsettings.go` | The memory formula in three places, that a standby instance is a copy of the settings of the server's own instance, the quota PATCH, the restart token, `ServiceConnAt` |
| `internal/extregistry/preload.go`, `registry.go`, `kingres/extensions/extensions.yaml`, `internal/ops/ext_preload.go`, `internal/instance/preload.go`, `contrib/kingres_shard/src/ext_registry.h` | The preload entries, the restart order, the task `preload.update`, the closed `ApplyLocal` set |
| `internal/pgconfig/policy.go`, `restart.go`, `agent.go` | `startRisk` refuses `huge_pages`; `config.restart` finds its instances by `pg_settings.pending_restart`; the floors of worker processes |
| `internal/task/task.go`, `internal/scheduler/scheduler.go`, `internal/partsched/partsched.go`, `cmd/kingresd/partition_sched.go`, `internal/sysdb/migrations/` | Steps, subjects, pause and skip, `Dynamic`; jobs are registered before `Run`; the last migration is 0046; the partition policy is kept in the user database, not in the system database |
| `internal/internalapi/internalapi.go`, `internal/ops/fanout.go`, `internal/peerclient/peerclient.go` | The call table with its policies, `POST /apply` returns an error and no result, `peerclient.Do` can return a body |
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
26. Open points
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

**What the phase does not do** (ADR 0047, repeated only as far as the design depends on it). No unlogged table, no tablespace on a memory file
system, no in-memory access method, no core patch; "warm" is a tendency and not a guarantee (a page can be evicted whenever another page needs the
buffer, `src/backend/storage/buffer/bufmgr.c`); writes still reach the disk through the WAL and the durability level of the database is not changed;
no function of `pg_buffercache` that evicts or dirties a buffer is ever called (rule 7: it never evicts on purpose); no new SQL object in any user
database beyond the two approved extensions `pg_prewarm` and `pg_buffercache`; `huge_pages` stays refused on the Configuration page and the helper of
phase 19 is not widened. The documents and the console say "warm" and never "pinned" or "in-memory table".

## 2. Facts checked in this repository

### PostgreSQL (18.7 in this tree; the variant of 19 read with `git show origin/kingres-19:<path>`)

| # | Fact | Where it was read |
|---|---|---|
| P1 | `pg_prewarm()` takes `AccessShareLock` on the relation with `relation_open` and releases it at the end of the same call with `relation_close`; for an index it first takes `AccessShareLock` on the table, then on the index. The call is one lock for its whole length: a call over a large relation is one long lock. Same in 19. | `contrib/pg_prewarm/pg_prewarm.c`, `pg_prewarm()` (lock taken before the `RELKIND_HAS_STORAGE` check, released after the loop) |
| P2 | Arguments: `pg_prewarm(regclass, mode text default 'buffer', fork text default 'main', first_block int8 default null, last_block int8 default null)`. Null means 0 and `nblocks - 1`. A `first_block` or `last_block` outside `0..nblocks-1` raises `ERRCODE_INVALID_PARAMETER_VALUE` (22023), checked against the size at the moment of the call. Modes: `prefetch` (only `PrefetchBuffer` hints, does not wait), `read` (`smgrread` into a private buffer: the operating system cache, **not** the shared buffers), `buffer` (a read stream into the shared buffers). Only `buffer` serves the goal. Every loop calls `CHECK_FOR_INTERRUPTS()`, so a cancel or a `statement_timeout` ends it. | `pg_prewarm.c`; `pg_prewarm--1.1--1.2.sql` and `pg_prewarm--1.1.sql` (the declaration) |
| P3 | `buffer` mode opens the stream with `READ_STREAM_MAINTENANCE \| READ_STREAM_FULL \| READ_STREAM_USE_BATCHING` and a null strategy, so a block already in the shared buffers is pinned with `PinBuffer(buf, NULL)`, which raises its usage count by one up to `BM_MAX_USAGE_COUNT` (5). A second warm-up of a resident relation therefore makes its pages harder to evict. **[Needs verification]** by test T-P3 (usage counts of a resident relation before and after a call, read from `pg_buffercache_usage_counts()` and the view); the stream-to-`PinBuffer` link was not followed to the end. | `pg_prewarm.c` (the stream arguments); `src/backend/storage/buffer/bufmgr.c` `PinBuffer` lines 3119-3123 (18), 3337-3341 (19) |
| P4 | `pg_prewarm.c` has no `RecoveryInProgress()` test and writes nothing (no WAL, no transaction id), so it can run in a hot standby. An `AccessShareLock` held on a standby conflicts with the replay of an `ACCESS EXCLUSIVE` lock of the primary (`DROP`, `TRUNCATE`, a vacuum truncation, most `ALTER TABLE`): replay waits for the holder, up to `max_standby_streaming_delay`, and then cancels the holder. **[Needs verification]** by test T-P4 on both majors (a chunk on a standby, a `DROP TABLE` on the primary: the replay is delayed by at most the chunk). | `pg_prewarm.c` (absence of the test); the recovery conflict rule is PostgreSQL's documented behaviour, not read in this task |
| P5 | A partitioned table or partitioned index has no storage: the function raises `ERRCODE_WRONG_OBJECT_TYPE` (42809, "does not have storage") after it took the lock. Only leaves (and plain tables, indexes, TOAST tables, materialized views) can be warmed. | `pg_prewarm.c`, the `RELKIND_HAS_STORAGE` check |
| P6 | **Automatic prewarm.** The leader is a background worker "autoprewarm leader" registered in `_PG_init()` only when the library is loaded by `shared_preload_libraries` and `pg_prewarm.autoprewarm` is true (`PGC_POSTMASTER`, default true, **defined only in that case**); `bgw_start_time = BgWorkerStart_ConsistentState`, so it also starts in a hot standby. It dumps `autoprewarm.blocks` (relative path, so the data directory; written as `autoprewarm.blocks.tmp` and renamed with `durable_rename`) every `pg_prewarm.autoprewarm_interval` seconds (`PGC_SIGHUP`, default 300, 0 means only at shutdown; this one is defined also when the library is loaded by a session) and once more at shutdown, and it loads the file **once**, when it creates its shared state (`first_time`), by launching one dynamic worker "autoprewarm worker" per database, one at a time (`BGW_NEVER_RESTART`). So it needs two slots of `max_worker_processes`. A worker stops (quietly) as soon as `have_free_buffer()` is false (the free list of the buffer pool is empty; `freelist.c`). It does not load again after a promotion. The blocks are sorted by database, tablespace, relation file and block, not by how hot they were: with a pool smaller than the file the first relations by file number win. A worker opens each relation with `try_relation_open(..., AccessShareLock)` inside a transaction and keeps the lock until every recorded block of that relation is read: the lock is held for the whole relation, not per chunk. | `contrib/pg_prewarm/autoprewarm.c` (`_PG_init`, `autoprewarm_main`, `apw_load_buffers`, `autoprewarm_database_main`, `apw_dump_now`, `apw_start_*_worker`); the 19 variant differs by 44 lines and not in these points |
| P7 | The list file is **not** in the exclusion list of a base backup, so `pg_basebackup` copies the primary's `autoprewarm.blocks` and a new standby loads it at its first start. **[Needs verification]** by test T-P7 (the standby log line "autoprewarm successfully prewarmed N of M previously-loaded blocks"). | `src/backend/backup/basebackup.c` `excludeFiles[]` |
| P8 | **`pg_buffercache`.** The view `pg_buffercache` is `pg_buffercache_pages()`: a loop over all `NBuffers` buffers that takes and releases the buffer header lock (`LockBufHdr`/`UnlockBufHdr`) of each, takes no partition lock (the result is not one snapshot) and calls `CHECK_FOR_INTERRUPTS()` per buffer. In 18 (version 1.6) it first allocates one record per buffer (about 40 bytes each, `MemoryContextAllocHuge`: 8 million buffers, that is 64 GiB of shared buffers, are about 320 MB of private memory of the session); in 19 (version 1.7) it streams into a tuplestore. `pg_buffercache_summary()` (since 1.4) and `pg_buffercache_usage_counts()` read the `state` word of each header with `pg_atomic_read_u32` **without** the header lock (the source says so), so they are cheap and instance-wide only. Access is revoked from PUBLIC and granted to `pg_monitor`; the service role is a superuser. | `contrib/pg_buffercache/pg_buffercache_pages.c` (18: `pg_buffercache_pages`, `pg_buffercache_summary`, `pg_buffercache_usage_counts`; 19: lines 120-175), `pg_buffercache--1.2.sql`, `--1.2--1.3.sql`, `--1.3--1.4.sql` |
| P9 | Between the majors: 19 has version 1.7 (the script `pg_buffercache--1.6--1.7.sql` adds `pg_buffercache_os_pages(bool)` and the view `pg_buffercache_os_pages`, redefines `pg_buffercache_numa`, adds `pg_buffercache_mark_dirty`, `_mark_dirty_relation`, `_mark_dirty_all`); 18 has 1.6. The view `pg_buffercache` and the two summary functions are not touched by the script, so the statements of this design are the same on both majors. The functions that evict or dirty (`pg_buffercache_evict*`, `pg_buffercache_mark_dirty*`) exist and are never called. | `pg_buffercache.control` (18: 1.6; 19: 1.7), `pg_buffercache--1.6--1.7.sql` |
| P10 | `pg_partition_tree()` calls `find_all_inheritors(rootrelid, AccessShareLock, NULL)`: it **locks every partition** of the table for the statement. The keeper must not use it (rule 5: with 8192 leaves this is 8192 locks, each of which can queue behind an `ACCESS EXCLUSIVE` request). `to_regclass(text)` resolves through `regclassin`, whose `RangeVarGetRelid(..., NoLock, ...)` takes no relation lock. The tree is read from `pg_inherits` instead. | `src/backend/utils/adt/partitionfuncs.c:85-88`; `src/backend/utils/adt/regproc.c:908` |
| P11 | `lock_timeout` covers a lock taken inside a function such as `relation_open` in `pg_prewarm()`: the wait is armed in `ProcSleep` (`LockTimeout`, `proc.c`) and the statement ends with "canceling statement due to lock timeout" (SQLSTATE 55P03) after `lock_timeout`. | `src/backend/storage/lmgr/proc.c` (lines 1382-1399, 1708); `src/backend/tcop/postgres.c:3443` |
| P12 | `huge_pages` is `PGC_POSTMASTER`, values `try` (default), `on`, `off`; with `try` a failed huge mapping falls back to ordinary pages, with `on` the server does not start (`sysv_shmem.c` lines 636-640, 722-730). `huge_pages_status` is `PGC_INTERNAL` (`on`, `off`, `unknown`), set when the shared memory is created. `shared_memory_size_in_huge_pages` is `PGC_INTERNAL` with `GUC_RUNTIME_COMPUTED`, computed in `ipci.c` as `size / huge page size + 1`, `-1` when huge pages are not supported; it can be read before the server starts with `postgres -D <dir> -C shared_memory_size_in_huge_pages`, which prints and exits before the data directory lock is made (`postmaster.c` 787-830). The same present in 19. **[Needs verification]** that `-C` also works for a data directory whose instance runs, with `-c shared_buffers=<planned>` appended (test T-P12). | `src/backend/port/sysv_shmem.c`, `src/backend/storage/ipc/ipci.c:365-385`, `src/backend/utils/misc/guc_tables.c:2420-2430, 5350-5358`, `doc/src/sgml/runtime.sgml:1441-1465`; 19: `guc_parameters.dat` |
| P13 | `initdb --waldir=DIR` (`-X`) requires an absolute path; a missing directory is created, an existing one must be empty (`pg_check_dir`), and `pg_wal` of the new cluster becomes a symbolic link to it. `pg_basebackup --waldir=DIR` exists in both majors with the same rules. Moving `pg_wal` of an existing cluster is the documented procedure "move the directory while the server is shut down and make a symbolic link at the old place". | `src/bin/initdb/initdb.c:2955-3014`; `src/bin/pg_basebackup/pg_basebackup.c:2386, 2753-2790`; `doc/src/sgml/wal.sgml:893-899` |
| P14 | `pg_stat_user_tables.heap_blks_read` / `pg_stat_user_indexes.idx_blks_read` and the per-instance statistics are kept per instance, reset by a crash and by `pg_stat_reset`, and flushed with a delay of about a second. **[Needs verification]** whether the reads of `pg_prewarm` itself are counted in them (test T-P14); if they are, the keeper subtracts its own reads. | not read in this task; PostgreSQL's documented statistics views |

### KingresDB (this tree)

| # | Fact | Where it was read |
|---|---|---|
| K1 | `MemorySettings(mb)` returns `shared_buffers = mb/4`, `effective_cache_size = mb/2`, `maintenance_work_mem = min(mb/16, 2048)`, each as a string with `MB`. The same three lines are written again in `cluster/init.go` (~250) and `cluster/member.go` (~397) into `ManagedSettings.Extra` when the instance is made; `RenderManaged` derives them from `MemoryMegabytes` first and lets `Extra` and the override file win (`render.go` 318-345; `managed.go` `DerivedDefaults`). `work_mem` is not derived. | `internal/instance/localsettings.go:16`, `render.go`, `managed.go:96`, `internal/cluster/init.go`, `member.go` |
| K2 | **A standby instance is a copy of the settings of the server's own instance.** `createLocked` reads `Settings(AccessSourceID())`, clones it (so also `MemoryMegabytes` and `Extra["shared_buffers"]`) and gives it to `InitStandby`. So every instance of a server (its own primary and each standby it runs for another group) gets the **same** `shared_buffers = quota/4`: the quota is the size of each instance and not the sum of them. A server that runs two instances uses `2 x quota/4` for the shared buffers. A change of the quota through `PATCH /this-server/settings` writes the managed settings of one instance (`InstanceID`, the server's own) only: the settings of the standby instances stay as they were made. | `internal/standby/agent_ops.go:44-96`; `internal/localsettings/localsettings.go:307-380` |
| K3 | `PATCH /this-server/settings` is local and never forwarded; the quota range is 512 to 2^24 MiB (`MinMemoryMB`, `MaxMemoryMB`); a quota above the machine's memory is 422 `exceeds_memory`; the change is written to the managed file and **not reloaded** ("kingresd does not reload it, so an instance never runs half of a change"); the postmaster token of the running instance is kept in `local-settings.json` as the restart token, so `restartRequired` stays true until the instance has been restarted. The cluster setting `memory.quotaMegabytes` (written at `cluster init`, `init.go:407`) is the quota given to a server that joins. | `internal/localsettings/localsettings.go`; `internal/membership/store.go:164` |
| K4 | `config.restart` (`POST /config/restarts`, `restartPendingInstances`) finds its instances by `pg_settings.pending_restart` (`pgconfig/agent.go:178, 1046`), which PostgreSQL sets at a **reload** when a `PGC_POSTMASTER` parameter in the file differs from the running value (`instance/configfile.go:172`; `ops/ext_state.go:97` does the same for `shared_preload_libraries`). A change of the managed file that was not followed by a reload is therefore **not seen** by `config.restart`. | `internal/pgconfig/restart.go`, `agent.go` |
| K5 | `shared_buffers`, `effective_cache_size` and `maintenance_work_mem` are `DerivedDefaults`: not managed, written before the include of the override file, so an override of the Configuration page wins over them. `huge_pages`, `huge_page_size`, `shared_memory_type`, `dynamic_shared_memory_type` are `startRisk`: refused on the page (`code config_parameter_refused`). `Floor("max_worker_processes")` is 8. | `internal/instance/managed.go:96-100`; `internal/pgconfig/policy.go:167-225, 289` |
| K6 | The registry entry `pg_prewarm` is `supported`, `bundled`, `contrib`, class `pureTypes`, placement `perNode`, no `preload`; its limit text says "(the library is not preloaded)". The models of preload entries are `pgaudit` (rank 20, class `[preload, hooks]`, `needsPreload`, a required setting) and `pg_cron` (rank 30, `[preload, workers]`, `workerSlots: 5`); ranks must be unique and at least 1; `needsPreload` is optional (`registry.go` 378-410). The generator writes `internal/extregistry/registry_gen.go` and `contrib/kingres_shard/src/ext_registry.h` (the entry is line 234 there) and a test fails when they differ from the YAML. | `kingres/extensions/extensions.yaml`; `internal/extregistry/registry.go`; `ext_registry.h` |
| K7 | The preload task: `PUT /cluster/preload` starts `preload.update` (subject `cluster/preload`): per-server check (the file, a scratch instance), per-server write, record, then with `restart: true` and `acknowledgeDowntime` the restarts in the order of `RestartOrder` (standbys first, then primaries, the map group last when a library is added), then a read back; a server that does not come back gets the previous list (`preload_rolled_back`). `restart: false` writes the lists and leaves the restart to `config.restart`. Hazard kinds: `server.failover`, `replication.restorePreferredPrimaries`, `instance.stop`, `instance.restart`. | `internal/ops/ext_preload.go`; `internal/extregistry/preload.go`; `openapi.yaml` `setPreloadLibraries` |
| K8 | `POST /apply` carries `kind` and a structured body; `ApplyLocal` (`ops/fanout.go:90`) is a closed `switch` of kinds, each with `strictJSON` input; the peer call `Apply(ctx, server, kind, params) error` returns **an error and no result**. Calls that return data have their own entries in the call table (for example `POST /config/state`, `GET /time`), each with a policy (`LeaderOnly`, `AnyPeer`, ...); the internal protocol version stays 1 when a call is added. | `internal/ops/fanout.go`; `internal/internalapi/internalapi.go:95-260` |
| K9 | Tasks: a step is idempotent; `Dynamic` builds the steps of a task from its input and must give the same answer each time; `Interruptible` lets a cancel end a running step; `PauseError`/`Pause()` pauses, `Skip()` skips; at most one unfinished task per `(subject type, subject id)` (`ErrSubjectBusy`); `Engine.ActiveFor(kind, type, id)` asks whether one is active; `Committed`/`Cancellable`/`OnFail`/`CanceledNote` exist; the sysdb has exclusion triggers `KX001`-`KX009` between some kinds (migrations 0009, 0041, 0045, 0046). A task survives a change of the leader: the next leader claims it by lease and runs the step again. | `internal/task/task.go` |
| K10 | The scheduler runs on the manager leader only. `Job{Name, Every, Jitter, Run}`; `Add` "must be called before `Run`" (a job is registered at the start of `kingresd`); `lead1` copies the job list when a term starts and starts one loop per job. A pass that returns an error is logged and tried again at the next time. The per-table precedent `partsched` registers its jobs at start, keeps its policy in the user database (`kingres_timepart`), and starts a task per due run. | `internal/scheduler/scheduler.go:57, 141-160, 197-255`; `cmd/kingresd/partition_sched.go` |
| K11 | A service session to a local instance is `Service.ServiceConnAt(ctx, id, port, db)`: the unix socket of that instance (peer authentication for a copy, the service password for the server's own), `application_name = kingresd`, `search_path = pg_catalog` forced in the startup parameters (`safeServiceSession`). A standby instance is reached the same way. The leader reaches other servers with `peerclient.Do(ctx, server, method, path, in, out)`. | `internal/cluster/instances.go`; `cluster.go:447` |
| K12 | A distributed table is, on every node, a table partitioned by hash with one partition `<table>_bNNNN` per bucket the node's group owns; a user-partitioned one has below each of these a leaf `<partition>_bNNNN` per user partition; a reference table is whole on every node; a distributed schema holds rows on one group and empty shells elsewhere; a move builds the target as an unattached copy and the source becomes `kingres.orphan_*`; an online table operation builds `kingres_shadow_<oid>` and swaps by rename. All of these are ordinary PostgreSQL tables and partitions on the node, so the node's own `pg_inherits` says what is attached **now**. | `contrib/kingres_shard/README.md` ("Tables of the schema", "User-partitioned tables", "Moving a bucket", online operations) |
| K13 | `kingres_columnar` stores a table in the main fork only ("One main fork, no other fork") and reads and writes it through the buffer manager (`ReadBuffer` in `kc_storage.c`). **[Needs verification]** by test T-C1 that a columnar scan after `pg_prewarm` shows `Buffers: shared hit` for the stripes (the scan code was not read to the end). Ledger tables and their history tables are ordinary heap tables. | `contrib/kingres_columnar/src/kc_storage.c`, `README.md` |
| K14 | `rebalance.maxStandbyLagBytes` (default 67108864) is a setting of the cluster; `RebalanceWindow {from, to, timeZone}` is the existing type of a daily window (`from` later than `to` wraps over midnight). | `openapi.yaml` `RebalanceSettings`, `RebalanceWindow` |
| K15 | The WAL directory is refused today: `req.DataPaths.WalDirectory != nil` gives 422 `unsupported` in `cluster/init.go` (~82) and `join.go` (~74); `initdb` is called without `--waldir` (`instance/manager.go` ~257) and `pg_basebackup` without `--waldir` (`standby.go` ~159); the contract has `DataPaths.walDirectory` and `LocalSettings.dataPaths.walDirectory`; the setup page has the field. The check that exists for the log directory is `validateDirectoryPath` (absolute, clean, at most 1024 bytes) plus `checkDirectory` (exists, is a directory, a file can be created and removed); it does **not** test that the directory is empty. | `internal/cluster/init.go`, `join.go`, `internal/instance/manager.go`, `standby.go`, `internal/localsettings/localsettings.go:403-440`, `web/src/pages/SetupPage.vue:54,135,445` |
| K16 | `serverinfo.Resources(disks map[purpose]path, quota)` reports the disks by purpose with `statfs`; `PhysicalMemoryMB` is known to the local settings; the alert `memoryPressure` and `diskSpaceLow` exist. | `internal/serverinfo/res_linux.go:49-102` |
| K17 | Contract conventions: problem details with a code, 202 with `Location` and a `Task` for every operation that starts one, `x-required-role` of `kingres_readonly`, `kingres_ops`, `kingres_admin`, the closed enums `AuditAction` (operation ids plus a closed list of non-operation events), `TaskKind` and `AlertKind`, a mechanical check (`scripts/check-contract.mjs`). The contract is 0.35.0. | `kingres/api/openapi.yaml`, `kingres/api/README.md` |

## 3. The ten rules: mechanism and test

Each rule has the code that enforces it and the test that shows it (section 23 lists the tests by number). The two that need the most care, 1 and 5,
come first in detail.

### Rule 1: off means nothing

**What "off" is.** The master switch is `enabled` in the cluster setting `warmup` (section 6). It is false in a new cluster and absent in a cluster
upgraded from 0.2.0, which reads as false. Every part has its own switch (`manual`, `autoPrewarm`, `keeper`, `advice`, `profiles`), each false.

**The exact code paths that test the switch.** The switch is read from one place, `warmup.Settings.Snapshot()`, which returns an immutable value with a
generation number; it is loaded from `kingres_cp.cluster_setting` when `kingresd` starts and after every change of `/warmup/settings`, and it adds
**no statement** to a server that is off (the read of the settings table is the one the control plane already makes for the other cluster settings).

1. **REST.** Every handler of the new operations except `getWarmup`, `getWarmupSettings` and `updateWarmupSettings` calls `requirePart(snapshot, part)` as its
   first line and answers 409 `warmup_disabled` (problem code, section 7) before it reads a table, resolves a name or opens a session. The three exceptions
   read the settings only. `updateWarmupSettings` is the only way to switch something on.
2. **The scheduler.** The job `warmup.keeper` is **dormant** while `enabled && keeper.enabled` is false: the scheduler gets one small addition, a job with
   `Gate func() bool` that is not started by `lead1` when the gate is false and is started or stopped by `Scheduler.Reconcile()` when a setting changes
   (the handler of `updateWarmupSettings` calls it on the leader). A dormant job has no goroutine, no timer and no pass. The test reads the list of running
   loops (a method `Scheduler.Running() []string`, also used by the test of rule 8).
3. **Task preparation.** `PrepareWarmupRun`, `PrepareMemoryApply`, `PrepareWalMove` and the keeper's own submit refuse a switch that is off with the same
   code, so a task of the kinds `memory.run`, `memory.warm`, `memory.apply`, `wal.move` is never created. Each step function tests the snapshot again at its
   start and in every slice (rule 2).
4. **The internal API.** The new calls (section 8) are answered by a server only for the leader's term (policy `LeaderOnly`); a server never starts work by
   itself. With the feature off the leader makes none of these calls: there is no code path from a timer or an event to them that does not pass 1 to 3.
5. **Sessions.** The only function that opens a session for the phase is `warmup.Dialer.Dial(ctx, instance)`, and it takes the snapshot first and returns
   `ErrOff` when the part is off. There is no other `ServiceConnAt` call in the package. The test replaces the dialer with a counting one.
6. **Settings and preload.** Nothing in the phase writes `kingres-managed.conf`, the override file or the preload list except the tasks `memory.apply` and
   `preload.update` that an administrator starts (rule 3). The profile function (`instance.MemoryPlan`, section 15) is pure and runs at instance
   creation and rendering only, as `MemorySettings` does today; for a server whose stored profile is `balanced` (every server of an upgraded cluster) it
   returns today's bytes (test 15.1).
7. **Metrics and alerts.** The warm-up counters and the alert checks are registered by `warmup.Service.Start()`, which `kingresd` calls only when the
   snapshot says enabled and which is called again, or `Stop()` is called, by the same reconcile. The existing sampler of the monitor is not changed and
   never reads `pg_buffercache`.
8. **What stays reachable while off, and why.** `GET /warmup` (one object: `enabled: false` and the switches), `GET /warmup/settings`, the setup field
   `dataPaths.walDirectory` (there is no cluster yet; it is an installation option and does nothing unless the administrator fills it), and the read-only
   fields that already exist. Everything else, including the host report and the WAL move, answers 409 `warmup_disabled` **[Recommendation, open point
   O2]**.

**What switching on does at once:** nothing but storing the switch and reconciling the scheduler. The first session, the first task and the first change of a
setting happen when an administrator uses a part (an action) or when a keeper pass is due.

**Tests.** 3.1 (unit): a recording dialer, engine and scheduler are given to every entry point of the package with the snapshot off; nothing is dialled,
submitted or started, each REST handler answers 409. 3.2 (cluster, both majors, a fresh cluster and a snapshot of 0.2.0 upgraded to the new build): run ten
minutes with `log_statement = 'all'` and `log_connections` on every instance; no session with `application_name = 'kingres-warmup'`, no row of kind
`memory.*` or `wal.move` in `kingres_cp.task`, no row in the `warm_*` tables, `kingres_cp.cluster_setting` has no key `warmup` or one with `enabled: false`, the
files `kingres-managed.conf`, the override file and the preload list are byte-identical before and after, `Scheduler.Running()` has no `warmup.*`. 3.3: the
same after switching on and off again: what the administrator did stays (rule 2), nothing runs.

### Rule 5: it never waits in front of another statement

**What a chunk is.** One statement in one short transaction on a session that the phase owns:

```sql
SELECT <schema>.pg_prewarm($1::oid::regclass, 'buffer', 'main', $2::int8, $3::int8)
```

`<schema>` is the schema of the extension, read once per session from `pg_extension`/`pg_namespace` and quoted (the session has `search_path = pg_catalog`, K11);
`$1` is the identifier (OID) of a relation that the keeper resolved moments earlier, never a name typed by a user; `$2` and `$3` are the first and last
block. The session is opened with these start-up parameters: `application_name = kingres-warmup`, `lock_timeout = <lockTimeoutMs>` (default 100 ms),
`statement_timeout = <chunkStatementTimeoutMs>` (default 1000 ms), `default_transaction_read_only = on` (rule 4 as a guard: nothing that writes can run),
`idle_in_transaction_session_timeout = 5s`, `search_path = pg_catalog`. The statement is sent alone (extended protocol), so it is its own transaction: no
snapshot and no lock is held between two chunks, and nothing keeps `xmin` back for the vacuum.

**What a chunk delays, exactly.** The lock of P1 is held for the whole chunk, so a statement that needs a conflicting lock on that relation, in practice
`ACCESS EXCLUSIVE` (DDL, `TRUNCATE`, `VACUUM FULL`, a plain `DROP`), waits for **at most the time of one chunk**, and every statement that queues behind that
one waits with it. The design therefore bounds the chunk and does not pretend that the wait is zero:

1. **The chunk is short.** `chunkBlocks` is an upper bound (default 1024 blocks, 8 MB); the slice controller keeps each chunk near `chunkTargetMillis` (default 250 ms) by
   halving the block count when a chunk took longer than twice the target and doubling it (up to the bound) when it took less than a quarter; the smallest chunk is
   32 blocks.
2. **The chunk has a hard ceiling.** `statement_timeout` ends it (P2: the loop checks for interrupts at every block), which releases the lock. The delay of
   another statement is therefore at most `chunkStatementTimeoutMs` (default 1 s) and normally about `chunkTargetMillis`. A chunk that ends by the ceiling is
   counted, the count is halved, and the relation is tried again.
3. **We never queue.** Our own wait for the lock is `lock_timeout` (P11, default 100 ms): when an `ACCESS EXCLUSIVE` request is already waiting or granted, our
   `ACCESS SHARE` request waits at most that long and then fails with 55P03. A request of ours that waits behind another does not block anyone (a waiting
   share request blocks nothing).
4. **A lock that is not granted** ends the chunk with outcome `locked`: the relation goes to the back of the instance's queue with a delay
   (`min(1 s x 2^n, 60 s)` for its n-th consecutive refusal); the loop goes on with the next relation, so one busy relation does not stop the instance; after
   five consecutive refusals in one pass the relation is `skipped_locked` for the rest of the pass and counted in the run.
5. **No pre-check of `pg_locks`.** Reading `pg_locks` takes every lock-manager partition lock for the time of the scan; on a busy node this would be a cost
   to everybody, so the design relies on `lock_timeout` and does not look.
6. **A standby** (P4): the chunk on a standby holds an `ACCESS SHARE` lock that the replay of an `ACCESS EXCLUSIVE` record waits for. The same ceiling applies
   (replay is delayed by at most one chunk, far below `max_standby_streaming_delay`); a chunk that is cancelled by a recovery conflict (SQLSTATE 40001, 40P01
   or 57014) is `conflict`, not a failure. The lag of the standbys is also a reason to give way (rule 6).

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
that was dropped. 3.6: the same on a standby (a `DROP` on the primary during a chunk on the standby: `pg_stat_replication.replay_lag` rises by at most the ceiling).

### Rules 2, 3, 4, 6 to 10

| Rule | Mechanism | Test |
|---|---|---|
| **2. Every part has its own switch.** | Five switches in the setting `warmup` (section 6). `updateWarmupSettings` with a part switched off, or the master switched off: (a) sets a generation flag in the snapshot that every slice of every running task reads (the tasks end `canceled` with the detail "switched off" at the next chunk), (b) reconciles the scheduler (the keeper loop stops), (c) writes nothing else: no setting of PostgreSQL, no preload change, no policy, no row is removed. Taking the library off the preload list and changing a quota back are separate actions of the administrator (REST `setPreloadLibraries`, `applyMemoryAdvice`). | 3.7: switch off during a run: the run ends within one chunk (measured), the policies and the settings are unchanged, `preload` and the managed files are byte-identical. 3.8: each switch alone: a part that is off refuses its actions and leaves the others working. |
| **3. Nothing restarts by itself.** | No code of the phase calls the restart function of an instance. `memory.apply` writes the managed file and asks for a reload only (K4); the restart is `POST /config/restarts` or `PUT /cluster/preload` with `restart: true`, both of which need `acknowledgeDowntime` and keep their order; the move of the WAL stops instances and is an explicit task with its own acknowledgement. A CI check (a Go test with `go/ast`) fails when a package of the phase imports the restart methods of `instance.Manager` or the task kinds `instance.restart`/`config.restart` other than through the tasks of those names. The console shows "restart pending" with the list of servers and a button that opens the existing restart dialog. | 3.9: apply an advice, wait 10 minutes: every instance has the same postmaster start time; the pending list has the instances; nothing restarted. 3.10: the AST check. |
| **4. Warming only reads.** | The session is `default_transaction_read_only = on` (a write would be refused by PostgreSQL itself); the only functions called are `pg_prewarm` with mode `'buffer'`, the catalog reads of section 11, `pg_buffercache` (view and the two summary functions), `pg_relation_size`, `pg_stat_*` views, `pg_is_in_recovery`, `SHOW`; no `ANALYZE`, `VACUUM`, `CREATE` and no function of `pg_buffercache` that evicts or dirties; a list of the allowed statements is a constant and the dialer refuses any other text (`sqlcheck`). | 3.11: with `log_statement = 'all'` a run issues only statements of the allowed list; `pg_stat_user_tables.n_tup_*`, `last_analyze`, `last_autovacuum` and the planner statistics (`pg_stats`) of the warmed table are unchanged; the plan of a fixed query is identical before and after. |
| **6. It gives way.** | One relation at a time per instance and one instance at a time per server (the instances of a server are steps of one task, section 9); a token bucket limits the bytes per second (`readLimitMegabytesPerSecond`, default 64). Before each slice the supervisor evaluates `GiveWay(scope)` (section 12): an unfinished task whose kind is in `giveWayKinds` and that touches the table (or any table, for the kinds that are cluster-wide) or the group, an unfinished failover or switchover of the group, a standby of the group that lags by more than `maxStandbyLagBytes`, a bucket move in `kingres.bucket_move_status` (for the table), the hours window, the manual pause. While one holds, the step waits (detail text names it) and sends no chunk; after `maxWaitMinutes` (default 30) the step ends with `Skip`. The warm-up tasks have subjects `warmup/...` (section 9), which no operation of an administrator uses. A unit test makes `giveWayKinds` exhaustive: it fails when a task kind is registered that is in neither the list nor the list of kinds that are known not to matter. | 3.12: start a bucket move, a rebalance, a failover, a table operation, an export and an import in turn while a run is going: no chunk is sent while each is unfinished (the counter of chunks does not advance), the operation is not delayed beyond its own time, the run continues afterwards. 3.13: a standby made to lag stops the chunks of its group. 3.14: the exhaustive-kinds test. |
| **7. A budget.** | Section 13: the budget of an instance, the refusal of a policy that does not fit with the figures of every instance (409 `warm_budget_exceeded`), the state `overBudget` for a policy that no longer fits after a growth, the alert `warmBudgetExceeded`; warming never evicts on purpose (no call of an evicting function; a policy over budget is not warmed at all, a whole policy is in or out). **What the rule does not promise:** reading into a full pool displaces other pages by the ordinary replacement (section 22). | 3.15: a selection above the budget is refused with the figures; a bucket that arrives on a full node gives `overBudget` and the alert and no warming of the part that does not fit; the sum of warmed bytes of an instance never exceeds the budget (measured through `pg_buffercache` by relation). |
| **8. A failure stays inside the feature.** | A step of a warm-up task that fails on an instance ends that instance's step with a recorded failure and goes on with the next instance (a task-level failure is only an exhausted retry of the same step); it sends nothing to a user session, changes nothing, raises `warmupFailing` after three consecutive failed passes of an instance, and the keeper waits `min(interval x 2^n, 6 h)` after n consecutive failures of that instance. | 3.16: a refused connection, a killed session, an instance that restarts during a pass, a table with a broken index: user sessions are unaffected, the alert is raised, the back-off grows, a later success clears both. |
| **9. Honest figures.** | The console shows `residentBytes / expectedBytes` from `pg_buffercache`, with `observedAt` and `source` (`exact`, or `estimated` when only the statistics counters were read since the last exact reading); the intention (`targetPercent`) is shown next to it, never in its place; a policy below its target for longer than `alertBelowTargetMinutes` raises `warmTableBelowTarget`. No figure is computed from what the keeper did (blocks it read): the share is always read. | 3.17: evict a table by reading a larger one, the page shows the new share within one reading interval, `below target` and the alert follow; the figure of the page equals a direct query of the view. |
| **10. Roles and audit.** | `kingres_admin`: switches, settings, policies, advice apply, WAL move; `kingres_ops`: start, pause, resume and stop a run, refresh the report; `kingres_readonly`: everything that reads. Every changing or running operation is in the audit log by its operation id (the closed enum `AuditAction`); the runs started by the keeper are audited by the non-operation event `warmupKeeperPass` once per pass that read at least one block (so an idle keeper writes nothing). | 3.18: a role matrix over every operation (a table-driven test of the REST layer, as for the other tags); 3.19: every operation leaves one audit row with the actor, and a keeper pass leaves one row only when it worked. |

## 4. Pieces and where they live

New code is kept in new packages and new files; edits to files that phase 19 also edits are small and listed in section 25.

| Piece | Where | What it does |
|---|---|---|
| `internal/warmup` | new package | Settings snapshot, policy store (system database), the planner (queries R1 to R5), the supervisor (`GiveWay`, token bucket, slice controller), the keeper job, the report and the advice arithmetic, the dialer, alert checks, metrics |
| `internal/warmup/local` | new package, runs on every server | The server side of the internal calls: opens sessions to its own instances through `Service.ServiceConnAt`, runs the catalog queries and the chunks, reads host files, never decides anything |
| `internal/ops/memory.go`, `memory_tasks.go`, `walmove.go` | new files | The task definitions `memory.run`, `memory.warm`, `memory.apply`, `wal.move`, the `Prepare*` functions, the REST-facing methods |
| `internal/instance/memory.go` | new file; `localsettings.go` edited | `MemoryPlan(share, profile, maxConnections)` (the one formula), `Profile` and `MemoryShare` fields of `ManagedSettings`; `MemorySettings` becomes a wrapper for `balanced` |
| `internal/hostcheck` | new package | Reads `/proc/meminfo`, `/proc/sys/vm/*`, `/sys/kernel/mm/transparent_hugepage/*` and runs `postgres -C` for the planned huge page count |
| `internal/internalapi`, `internal/wire` | edited | New calls in the call table and their types (section 8) |
| `internal/sysdb/migrations/00NN_warmup.sql` | new file | Tables of section 5 |
| `internal/scheduler` | edited | `Job.Gate`, `Reconcile()`, `Running()` |
| `internal/extregistry`, `kingres/extensions/extensions.yaml`, generated files | edited | The `pg_prewarm` entry |
| `cmd/kingresd` | edited | Wiring (a new file `warmup_wiring.go`), the keeper job |
| `kingres/api/openapi.yaml`, `internal/api` | edited | The contract of section 7 |
| `web/src/pages/WarmupPage.vue`, `web/src/components/warmup/*`, `web/src/composables/useWarmup.ts` | new files | The page of section 18; edits to `TableDetailPage`, `ServerDetailPage`, `ThisServerPage`, `SetupPage`, the router and the navigation |
| `internal/cli/commands_warmup.go` | new file | The commands of section 19 |
| `kingres/packaging/host/kingres-memory-host.sh` | new file | The root script of section 16 |

## 5. Data model (system database)

One migration of `kingres_cp`, written here as `00NN_warmup.sql` (the last one on this branch is 0046; the number is the next free one at the merge, see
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
    resident_bytes   bigint,                                 -- null until read
    resident_source  text    CHECK (resident_source IN ('exact', 'estimated')),
    observed_at      timestamptz,                            -- time of the reading of resident_bytes
    last_pass_at     timestamptz,
    last_pass_reason text,                                   -- interval, start, promotion, moveEnd, newPartition, manual
    consecutive_failures integer NOT NULL DEFAULT 0,
    next_pass_not_before timestamptz,                        -- the back-off
    plan_signature   text,                                   -- md5 of the sorted OIDs of the plan: a change is a new plan
    stats_baseline   jsonb,                                  -- counters of pg_statio_* at the last exact reading, for the cheap detection
    PRIMARY KEY (policy_id, server_id, instance_id)
);

-- Per-server overrides (budget, read limit). A row exists only for a server that has an override.
CREATE TABLE kingres_cp.warm_server_setting (
    server_id        text    PRIMARY KEY,
    budget_percent   integer CHECK (budget_percent IS NULL OR budget_percent BETWEEN 5 AND 90),
    read_limit_mb_s  integer CHECK (read_limit_mb_s IS NULL OR read_limit_mb_s BETWEEN 1 AND 1024),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    updated_by       text    NOT NULL
);

-- A run: what an administrator or the keeper asked for, and what came of it. The parent task is task_id.
CREATE TABLE kingres_cp.warm_run (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    task_id          bigint,                                 -- kingres_cp.task.id of the parent task memory.run
    trigger          text    NOT NULL CHECK (trigger IN ('manual', 'keeper')),
    reason           text    NOT NULL,                       -- manual, interval, start, promotion, moveEnd, newPartition
    scope            jsonb   NOT NULL,                       -- {"policies":[ids]|null,"servers":[ids]|null,"tables":[{database,schema,table}]|null}
    state            text    NOT NULL CHECK (state IN ('pending', 'running', 'paused', 'succeeded', 'partial', 'failed', 'canceled')),
    paused           boolean NOT NULL DEFAULT false,         -- the manual pause (not the task state)
    started_by       text    NOT NULL,                       -- a role, or 'system'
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

-- The part of a run on one instance (the child task memory.warm).
CREATE TABLE kingres_cp.warm_run_item (
    run_id           bigint  NOT NULL REFERENCES kingres_cp.warm_run (id) ON DELETE CASCADE,
    server_id        text    NOT NULL,
    instance_id      integer NOT NULL,
    task_id          bigint,
    state            text    NOT NULL CHECK (state IN ('pending', 'running', 'succeeded', 'skipped', 'failed', 'canceled')),
    relations        integer NOT NULL DEFAULT 0,
    blocks_read      bigint  NOT NULL DEFAULT 0,
    millis           bigint  NOT NULL DEFAULT 0,
    skipped_locked   integer NOT NULL DEFAULT 0,
    waiting_reason   text,                                   -- the give-way reason now, or the last one
    error_code       text,
    PRIMARY KEY (run_id, server_id, instance_id)
);

-- Per relation, for a run that an administrator started (at most 2000 rows per run; a keeper run keeps the totals only).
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

None of the new task kinds takes part in the exclusion triggers `KX001` to `KX009` (K9); the table of the engine needs no change (section 9 explains why that is
on purpose).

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
- **`tableChanged` is left only by an administrator**: `POST .../warm-policy/adopt` (role `kingres_admin`) re-binds the policy to the table now at the
  name, or the administrator deletes the policy. There is **no automatic adoption**, also when the signature is equal: that is the case of a table that
  was dropped and made again by a tool, and the cost of one click is lower than warming the wrong table for hours.
- **Operations of the console that change the oid on purpose re-bind in the same operation** (ADR 0048, consequences): the tasks `table.alter`,
  `table.distribute`, `table.undistribute`, `table.setStorage` and the rename or drop operations of the console call `warmup.Rebind(database, schema, table)` at
  their last step (`bound_by = 'system'`), or remove the policy when the table was dropped. A `table.undistribute` or `table.distribute` keeps the name and moves
  the rows, so the policy stays and the next pass finds the table where it now is. The hook is one call at the end of each of these tasks; when the feature is
  off it tests the snapshot and returns. (A detach by `partition.maintain` makes a partition a table of its own: that is a new table, not this one.)
- A **database** that was dropped and created again has another `pg_database.oid`: `tableChanged` as well.
- **What the policy does not do:** it does not follow a rename made by SQL (that is `tableMissing`, and the new name has no policy).

The oid is the identity that the anchor can read without knowing anything of sharding. **[Needs verification]** (test 5.1): that a plain `ALTER TABLE` (add
column, set storage parameter, `VACUUM FULL`, `CLUSTER`, a rewrite) keeps the `pg_class.oid` of the root, and that the online operations of
`kingres_shard` change it only in the cases the console re-binds; if an operation changes it that is not listed, the test fails and the list grows.

**Retention.** The keeper job removes finished `warm_run` rows (and by cascade the items and relations) older than `runRetentionDays` (default 14) at the end of a
pass, and removes `warm_observed` rows of servers that left the cluster (a row whose `server_id` is not in `kingres_cp.server`).

## 6. Settings

All settings are in the document `warmup` of `cluster_setting` unless the column "where" says otherwise. **Every default is a starting value, marked
provisional until task 21 (section 24).** "Takes effect" is when the control plane uses the value; **no setting of these tables needs a restart of
PostgreSQL**; the things that do (the memory of an instance, the preload list, the WAL directory) are actions, not settings (sections 13 to 17).

### Switches (rules 1 and 2)

| Name | Type | Default | Level | Takes effect |
|---|---|---|---|---|
| `enabled` | bool | false | cluster | at once; off stops running work at the next chunk and makes the keeper dormant |
| `manual.enabled` | bool | false | cluster | at once. Manual runs, the size report, the table list |
| `autoPrewarm.enabled` | bool | false | cluster | at once. Offers the preload change and the settings of the library on the page (section 14); it starts nothing |
| `keeper.enabled` | bool | false | cluster | at once. The policies and the keeper |
| `advice.enabled` | bool | false | cluster | at once. The advice and its apply |
| `profiles.enabled` | bool | false | cluster | at once. Offers the profile choice on the server page and in the setup form; a profile that is stored stays in force when this is switched off |

A part works only when `enabled` and its own switch are true. The host report and the WAL move have no switch of their own: they are under `enabled`
(section 3, rule 1, point 8; open point O2).

### Limits of the chunk, the rate and the hours (rules 5 and 6)

| Name | Type, range | Default | Level | Takes effect |
|---|---|---|---|---|
| `limits.readLimitMegabytesPerSecond` | int 1..1024 | 64 | cluster, override per server (`warm_server_setting`) | at the next slice |
| `limits.chunkBlocks` | int 32..8192 | 1024 | cluster | next chunk (upper bound of the adaptive chunk) |
| `limits.chunkTargetMillis` | int 20..5000 | 250 | cluster | next chunk (new, not in the architecture table: the adaptive chunk of rule 5) |
| `limits.chunkStatementTimeoutMs` | int 100..30000 | 1000 | cluster | next chunk (new: the ceiling of rule 5; at least `chunkTargetMillis`) |
| `limits.lockTimeoutMs` | int 10..5000 | 100 | cluster | next chunk |
| `limits.maxStandbyLagBytes` | int64 >= 0, or null | null = follow `rebalance.maxStandbyLagBytes` (64 MiB, K14) | cluster | next slice |
| `limits.hours` | list of up to 4 `{from, to, timeZone}` (the type `RebalanceWindow`, K14); empty means always | empty | cluster | next slice; outside the hours a step waits (`waiting: outside the hours`) |
| `limits.maxWaitMinutes` | int 1..1440 | 30 | cluster | next wait (new: how long a step waits for a reason to give way before it skips) |

### Budget (rule 7)

| Name | Type, range | Default | Level | Takes effect |
|---|---|---|---|---|
| `budget.budgetPercent` | int 5..90 | 50 | cluster, override per server | at the next plan; a policy that no longer fits becomes `overBudget` |
| `budget.maxSharedFractionOfPhysical` | int 10..90 percent | 40 | cluster | at the next advice (the guidance of the PostgreSQL documentation, section 13; new) |
| `budget.osReservePercent` | int 0..50 | 10 | cluster | at the next advice: the part of the physical memory left to the operating system and the connections (new) |

### Keeper (tasks 12 to 17)

| Name | Type, range | Default | Level | Takes effect |
|---|---|---|---|---|
| `keeper.intervalSeconds` | int 60..86400 | 300 | cluster | after the pass that is running |
| `keeper.probeSeconds` | int 10..600 | 30 | cluster | after the tick that is running: the period of the keeper's job, the time between two light probes for events (new, section 12) |
| `keeper.maxPassMinutes` | int 5..720 | 60 | cluster | at the next pass: the longest one warming pass of an instance runs (new, section 12) |
| `keeper.afterStartDelaySeconds` | int 0..3600 | 60 | cluster | the keeper does not look at an instance for this long after its start, and while an autoprewarm worker runs there (new, section 14) |
| `keeper.bufferReadIntervalSeconds` | int 60..86400 | 300 | cluster | the time between two exact readings of `pg_buffercache` of one instance (task 7); a reading is also made on request |
| `keeper.events.start`, `.promotion`, `.moveEnd`, `.newPartition` | bool | true each | cluster | at the next tick |
| `keeper.warmStandbys` | bool | true | cluster; override per policy (`warm_standbys`) | at the next plan |
| `keeper.hysteresisPercent` | int 0..20 | 5 | cluster | a policy is warmed again when its share is below `targetPercent - hysteresis` (new: no pass for a lost page) |
| `keeper.maxFailureBackoffMinutes` | int 5..1440 | 360 | cluster | at the next failure |
| `runRetentionDays` | int 1..365 | 14 | cluster | at the end of the next pass |
| `alerts.belowTargetMinutes` | int 1..1440 | 15 | cluster | at the next evaluation |

Per policy: `enabled` (true), `indexes` (true), `toast` (false), `newestPartitions` (null = all), `priority` (100), `targetPercent` (95), `standbys` (null = follow
the cluster). They take effect at the next plan.

### The automatic prewarm (task 9)

| Name | Type, range | Default | Where | Takes effect |
|---|---|---|---|---|
| `pg_prewarm.autoprewarm_interval` | int seconds, 0..2147483 | 300 | the Configuration push of phase 13, cluster level (**not** stored in `warmup`) | by a reload (`PGC_SIGHUP`, P6), no restart; 0 means a dump only at shutdown |
| `pg_prewarm.autoprewarm` | bool | true when the library is loaded | the same push | **a restart** (`PGC_POSTMASTER`); the page offers it only together with the restart, and the usual way to stop the worker is to take the library off the preload list |

### Memory (tasks 5 and 18; sections 13 and 15)

| Name | Type, range | Default | Where | Takes effect |
|---|---|---|---|---|
| Memory quota of a server | int MiB 512..16777216 | as set at the setup | the managed settings of the server's instances (K3); `PATCH /this-server/settings` and `applyMemoryAdvice` | at the restart of the instance (written, then reloaded so that it is pending, section 13) |
| Memory share of an instance | int MiB or none | none | the managed settings of that instance (new field `MemoryShareMB`) | the same; written only by `applyMemoryAdvice` |
| Memory profile of a server | `balanced`, `cache`, `analytic`, `custom` | `balanced` | the managed settings of each instance of the server (new field `Profile`) | the same |
| Custom ratios | `sharedBuffers` 0.05..0.40, `effectiveCacheSize` 0.10..0.90, `maintenanceWorkMem` 0.01..0.25 of the share, `maintenanceWorkMemMaxMB` 64..8192, `workMemMB` 1..1024 or none | the values of `balanced` | the same | the same |

### The WAL (task 20)

| Name | Type | Default | Where | Takes effect |
|---|---|---|---|---|
| `dataPaths.walDirectory` | absolute path or null | null | at the setup and the join (a contract field that exists); later the task `wal.move` | at the creation of the instance; for an existing server by the task |

## 7. REST contract draft

To be moved into `kingres/api/openapi.yaml` as the first build step (section 25) as **one additive revision 0.NN.0**: no existing path, schema, enum member
or response changes meaning; new optional properties are added to `MemoryQuota`, `LocalSettings` and `DataPaths` (a description only); the closed enums
`TaskKind`, `AlertKind` and `AuditAction` get new members. Tag: `Warm-up` (new). Conventions of the existing contract (K17): base path `/api/v1`; lists are objects
with `items` and `nextCursor`; errors are `application/problem+json` with `Problem` and a `code`; an operation that starts a task answers 202 with `Location` and a
`Task`; every operation lists 401, 403, 405, 422 and 503, 400 when it has a body or query and 409 when it can conflict; every operation has `operationId`,
`summary`, `description`, `tags` and `x-required-role`, which the script `check-contract.mjs` enforces.

### Operations

| Method and path | operationId | Role | Answer | Notes |
|---|---|---|---|---|
| `GET /warmup` | `getWarmup` | readonly | 200 `WarmupOverview` | Works while off: `{enabled: false, parts}` and nothing else is read from a server |
| `GET /warmup/settings` | `getWarmupSettings` | readonly | 200 `WarmupSettings` | The document of section 6 with the per-server overrides |
| `PATCH /warmup/settings` | `updateWarmupSettings` | admin | 200 `WarmupSettings` | Partial; nested objects merge; 400 `validation_failed` with the pointer; 422 `warmup_setting_conflict` (for example `chunkStatementTimeoutMs` below `chunkTargetMillis`); switching a part or the master off cancels the running tasks of that part (their `detail` says "switched off") and reconciles the scheduler |
| `PUT /warmup/servers/{serverId}/settings` | `setServerWarmupSettings` | admin | 200 `ServerWarmupSettings` | `budgetPercent`, `readLimitMegabytesPerSecond`; `null` removes an override; 404 `not_found` |
| `GET /warmup/report` | `getWarmupReport` | readonly | 200 `WarmupReport` | The last report: per server, per instance (section 13); cached at most 60 s |
| `POST /warmup/report` | `refreshWarmupReport` | ops | 200 `WarmupReport` | Reads the servers now (the inspect call of section 8), with an exact reading of `pg_buffercache` when `exact` is true (default false); bounded by `timeoutSeconds` (default 30, at most 120); an unreachable server is listed with `reachable: false`; part `manual` |
| `GET /warmup/tables` | `listWarmTables` | readonly | 200 `WarmTablePage` | All policies with their state per instance; filters `database`, `state`, `binding`; `Limit`, `Cursor` |
| `GET /databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/warm-policy` | `getWarmPolicy` | readonly | 200 `WarmPolicy` | 404 `not_found` when the table has no policy (and when the table does not exist: the `detail` says which) |
| `PUT .../warm-policy` | `putWarmPolicy` | admin | 200 `WarmPolicy` | Creates or replaces; `revision` in the body for a replace (409 `revision_conflict`); 409 `warm_budget_exceeded` with `instances` (the figures) when the policy does not fit; 409 `table_not_warmable`; 409 `newest_not_supported` (the table is not range-partitioned on one column); 404 `not_found`; part `keeper` |
| `DELETE .../warm-policy` | `deleteWarmPolicy` | admin | 204 | Nothing is evicted; 404 `not_found` |
| `POST .../warm-policy/preview` | `previewWarmPolicy` | readonly | 200 `WarmPolicyPreview` | The relations and sizes per instance, the budget check, the room the budget leaves; writes nothing; reads the servers (inspect, no exact reading); part `keeper` |
| `POST .../warm-policy/adopt` | `adoptWarmPolicy` | admin | 200 `WarmPolicy` | Re-binds a policy in state `tableChanged` or `tableMissing` to the table now at the name; 409 `policy_binding_ok` when there is nothing to adopt; 404 `not_found` |
| `POST /warmup/runs` | `startWarmupRun` | ops | 202 `Task` | Body `WarmupRunRequest`; the parent task `memory.run`; 409 `warmup_run_in_progress` (the `detail` names it); 409 `warmup_no_target`; 409 `extension_missing` (a database in the scope lacks `pg_prewarm` or `pg_buffercache`: the `reasons` name the database and the operation of the registry that installs it); part `manual` |
| `GET /warmup/runs` | `listWarmupRuns` | readonly | 200 `WarmupRunPage` | Newest first; filters `trigger`, `state` |
| `GET /warmup/runs/{runId}` | `getWarmupRun` | readonly | 200 `WarmupRun` | With the items per instance and the relations of a manual run (at most 2000); 404 |
| `POST /warmup/runs/{runId}/pause` | `pauseWarmupRun` | ops | 200 `WarmupRun` | Sets `paused`; every instance step waits at its next slice; 409 `warmup_run_finished` |
| `POST /warmup/runs/{runId}/resume` | `resumeWarmupRun` | ops | 200 `WarmupRun` | Clears `paused` |
| (cancel) | existing `POST /tasks/{taskId}/cancel` | as now | | The parent's hook cancels the children; nothing new is needed |
| `POST /warmup/advice` | `computeMemoryAdvice` | ops | 200 `MemoryAdvice` | Body `MemoryAdviceRequest` (`profile`, `budgetPercent`, `servers`, `reset`: propose the removal of the instance shares and keep the quota); a read: it asks every server and changes nothing; part `advice` |
| `POST /warmup/advice/apply` | `applyMemoryAdvice` | admin | 202 `Task` | Body `{adviceId, servers}`; the task `memory.apply`; 409 `advice_stale` when an input changed since the advice (the advice carries a `revision` of every input); 409 `advice_cannot_fit` for a server the advice marked `cannotFit`; 409 `memory_override_present` (the Configuration page holds an override of `shared_buffers`, `effective_cache_size` or `maintenance_work_mem`: `reasons` lists them); 422 `exceeds_memory` per server (the check of K3, run on the server) before anything is written |
| `GET /warmup/autoprewarm` | `getAutoPrewarm` | readonly | 200 `AutoPrewarmState` | `libraryInList`, `loaded` per server, the worker slots needed and available, the two settings and their values per server, `restartPending`; part `autoPrewarm` |
| `GET /warmup/hosts` | `getHostReport` | readonly | 200 `HostReport` | Per server: huge pages and host memory settings (section 16); cached 60 s |
| `POST /warmup/hosts` | `refreshHostReport` | ops | 200 `HostReport` | Reads now |
| `POST /servers/{serverId}/wal-directory/move` | `moveWalDirectory` | admin | 202 `Task` | Body `{directory, acknowledgeDowntime, precopy}`; task `wal.move`, subject `server/<id>`; 400 `validation_failed` (a path, `acknowledgeDowntime` false); 409 `operation_in_progress`; 409 `wal_directory_unusable` (the checks of section 17, with `reasons`); 422 `unsupported_operation` on a server that has no instance |
| `POST /setup/memory-check` | `checkSetupMemory` | setup token (as `checkSetupToken`; lists 429) | 200 `SetupMemoryCheck` | Body `{memoryQuota, walDirectory}`: the WAL check of section 17 (`reasons`, `warnings`) and the huge-page figures of section 16 for this machine; local, reads only, no cluster needed |
| `GET /servers/{serverId}/wal-directory` | `getWalDirectory` | readonly | 200 `WalDirectoryState` | The WAL directory of each instance of the server, free space, size of the WAL, the state of an unfinished move |

Changed operations (additive): `updateThisServerSettings` accepts `memoryQuota.profile` and `memoryQuota.custom`; `getThisServerSettings` returns them and
`dataPaths.walDirectory`; the two setup operations accept `memoryQuota.profile` and `dataPaths.walDirectory` (no longer 422 `unsupported`).

### Schemas (in brief)

- `WarmupSettings`: `{enabled, manual: {enabled}, autoPrewarm: {enabled}, keeper: {enabled, intervalSeconds, afterStartDelaySeconds, bufferReadIntervalSeconds, events: {start, promotion, moveEnd, newPartition}, warmStandbys, hysteresisPercent, maxFailureBackoffMinutes}, advice: {enabled}, profiles: {enabled}, limits: {readLimitMegabytesPerSecond, chunkBlocks, chunkTargetMillis, chunkStatementTimeoutMs, lockTimeoutMs, maxStandbyLagBytes|null, hours: [RebalanceWindow], maxWaitMinutes}, budget: {budgetPercent, maxSharedFractionOfPhysical}, alerts: {belowTargetMinutes}, runRetentionDays, servers: [ServerWarmupSettings]}`; every member has the range of section 6; the update schema has every member optional and `additionalProperties: false`.
- `WarmPolicy`: `{id, database, schema, table, options: {enabled, indexes, toast, newestPartitions|null, priority, targetPercent, standbys|null}, binding: {state: ok|tableMissing|tableChanged, boundOid, boundSignature, nowOid|null, nowSignature|null, sameColumns|null, checkedAt}, state (the worst over the instances), instances: [WarmInstanceState], revision, createdAt, createdBy, updatedAt, updatedBy}`.
- `WarmInstanceState`: `{serverId, instanceId, role, state: unknown|off|absent|warming|warm|belowTarget|overBudget|waiting|tableMissing|tableChanged|failed, reason|null, relations, expectedBytes, expectedExact, residentBytes|null, residentSource|null, observedAt|null, targetPercent, lastPassAt|null, lastPassReason|null, nextPassNotBefore|null}`. `state` is `warm` when the share is at least `targetPercent`, `belowTarget` below it.
- `WarmupRunRequest`: `{policyIds: [int]|null, tables: [{database, schema, table}]|null, serverIds: [string]|null, force: bool}`; both lists null means every enabled policy; `tables` without a policy warms that table once with the default options (a one-off run); `force` only skips the hours window and the hysteresis, never a safety rule.
- `WarmupRun`: `{id, taskId, trigger, reason, state, paused, startedBy, startedAt, finishedAt|null, totals: {relations, blocksRead, secondsReading, chunks, chunksLocked, chunksTimeout, secondsGaveWay}, items: [{serverId, instanceId, role, state, relations, blocksRead, millis, skippedLocked, waitingReason|null, errorCode|null}], relations: [{serverId, instanceId, relation, kind, blocksTotal, blocksRead, millis, outcome}]|null}`.
- `WarmupReport`: `{generatedAt, exact, servers: [{serverId, name, reachable, physicalMemoryMegabytes, quotaMegabytes, profile, memoryOverrides: [string], restartPending, instances: [InstanceMemory], hugePages: HugePagesInfo}], warmSet: {bytes, fits}}`; `InstanceMemory`: `{instanceId, role, shardGroupId, sharedBuffersBytes, effectiveCacheSizeBytes, maintenanceWorkMemBytes, workMemBytes, shareMegabytes|null, budgetBytes, warmSetBytes, warmSetExact, fits, buffers: {used, unused, dirty, pinned, averageUsage}|null, residentWarmBytes|null, observedAt|null, postmasterStartedAt, autoPrewarm: {loaded, workerRunning}}`.
- `MemoryAdvice`: `{adviceId, revision, generatedAt, assumptions: {budgetPercent, maxSharedFractionOfPhysical, profile}, servers: [{serverId, current: {quotaMegabytes, profile}, proposed: {quotaMegabytes, profile, instances: [{instanceId, shareMegabytes, sharedBuffersBytes, effectiveCacheSizeBytes, maintenanceWorkMemBytes}]}, canFit, cannotFit: [{reason, detail}], needsRestart, changes}], summary}`. `cannotFit.reason` is one of `exceeds_physical_memory`, `exceeds_shared_fraction`, `single_instance_too_large`, `unreachable`, `override_present`, `quota_range`.
- `HugePagesInfo`: `{hugePagesSetting, status: on|off|unknown, instances: [{instanceId, neededPages|null, plannedPages|null}], host: {pageSizeKiB, total, free, reserved, surplus}|null, thp: {enabled, defrag}|null, swappiness|null, overcommitMemory|null, overcommitRatio|null, recommendations: [{key, current, recommended, text}], script: {present}}`.
- `WalDirectoryState`: `{serverId, directory|null, instances: [{instanceId, walPath, walBytes, linkTarget|null}], freeBytes|null, sameDeviceAsData|null, move: {taskId, phase, instanceId|null, state}|null}`.

### Problem codes added (all additive)

`warmup_disabled` (409), `warmup_setting_conflict` (422), `warm_budget_exceeded` (409), `table_not_warmable` (409), `newest_not_supported` (409),
`policy_binding_ok` (409), `revision_conflict` (409), `warmup_run_in_progress` (409), `warmup_run_finished` (409), `warmup_no_target` (409),
`advice_stale` (409), `advice_cannot_fit` (409), `memory_override_present` (409), `memory_shares_present` (409, from `updateThisServerSettings`), `preload_worker_slots` (409, from `setPreloadLibraries` and `checkPreloadLibraries`), `wal_directory_unusable` (409). Existing codes reused: `not_found`,
`operation_in_progress`, `extension_missing`, `validation_failed`, `exceeds_memory`, `unsupported_operation`, `server_requirement_missing`.

New members. `TaskKind`: `memory.run`, `memory.warm`, `memory.apply`, `wal.move`. `AlertKind`: `warmTableBelowTarget`, `warmBudgetExceeded`, `warmupFailing`,
`walMoveIncomplete` (section 20). `AuditAction`: the operation ids above that change or run something (`updateWarmupSettings`, `setServerWarmupSettings`,
`putWarmPolicy`, `deleteWarmPolicy`, `adoptWarmPolicy`, `startWarmupRun`, `pauseWarmupRun`, `resumeWarmupRun`, `applyMemoryAdvice`, `moveWalDirectory`,
`refreshWarmupReport`, `refreshHostReport`) and the non-operation event `warmupKeeperPass`.

**Which tables a policy refuses (`table_not_warmable`).** A view, a foreign table, a sequence, a temporary table, a table of the schemas `kingres`, `kingres_cp`,
`pg_catalog` and `information_schema`, a partition on its own (the parent is warmed), a table whose access method is neither `heap` nor `kingres_columnar`
(the table rule of phase 15, `KE005`), and an unlogged table (`kingres_shard` refuses it as a distributed or reference table; a plain local one has storage, but a crash empties
it and the policy would warm nothing: **[Recommendation]** O8). A distributed table, a reference table, a table of a distributed schema, a time-partitioned table
(local, or distributed with user partitions), a columnar table and a ledger table (heap) are accepted.

## 8. Internal API

**Why not only `ApplyLocal`.** `POST /apply` (K8) carries a kind and returns an error and nothing else, which suits writes (a list, a file) and not the
reads that this phase is mostly made of (what exists on the instance, how much of it is in the buffers, what a slice read). The calls below are new entries of
the call table with policy `LeaderOnly`, their own request and response types in `internal/wire`, `strictJSON` input, and no field that carries SQL text or a program
name, and no path except the WAL directory of section 17 (checked by `validateDirectoryPath`). The internal protocol version stays 1 (new calls only, as
phase 13 did). The set stays closed because each call has a fixed purpose and a fixed list of statements inside `warmup/local` (the allowed statements of rule 4, a
constant checked by `sqlcheck`); an instance is named by its port and checked against the instances of the server; a relation is named by an OID that the plan
contains, and the server verifies each OID with R3 before it uses it. `memory.apply` is not a new kind of `ApplyLocal` because it has to return what it wrote.

| Call | Policy | Input | Output | Idempotent |
|---|---|---|---|---|
| `POST /warmup/inspect` | `LeaderOnly` | `{databases: [{name, tables: [{schema, table, options}]}], exact, readBuffers}` | per instance of the server: `{instanceId, port, role, group, inRecovery, postmasterStartedAt, settings: {shared_buffers, effective_cache_size, maintenance_work_mem, work_mem, max_connections, max_worker_processes, huge_pages, huge_pages_status, shared_memory_size_in_huge_pages, block_size}, extensions, buffers: summary or null, autoPrewarm: {loaded, workerRunning}, tables: [{database, schema, table, root: {oid, dboid, relkind, signature}\|null, relations: [RelationInfo], resident: [{oid, bytes}]\|null, statio: [{oid, read, hit}]}]}` | Yes: reads only |
| `POST /warmup/slice` | `LeaderOnly` | `{runId, instanceId, port, deadlineMillis (at most 5000), limits: {readLimit, chunkBlocks, chunkTargetMillis, statementTimeoutMs, lockTimeoutMs}, plan: [{database, rootOid, oid, kind, block, endBlock}]}` | `{results: [{oid, outcome, nextBlock, blocksRead, millis}], blocksRead, millis, stop: reason or null}` | Yes: a slice that is repeated reads the same blocks again (a cost, no harm) |
| `POST /warmup/stop` | `LeaderOnly` | `{runId}` | `{}` | Yes: sets a flag that the slice of that run reads before each chunk; the flag is forgotten when the slice ends |
| `POST /memory/apply` | `LeaderOnly` | `{instances: [{instanceId, port, quotaMegabytes, shareMegabytes or null, profile, custom or null}], reload: true}` | `{instances: [{instanceId, written, pendingRestart}]}`; errors: 422 `exceeds_memory` with the memory of the machine (K3), `invalid_value` | Yes: writes the same file; also sets the restart token of K3 |
| `POST /host/report` | `LeaderOnly` | `{plannedSharedBuffers: [{instanceId, bytes}]}` | the server's part of `HugePagesInfo` (reads `/proc` and `/sys`, runs `postgres -C` for the planned numbers) | Yes: reads only |
| `POST /wal/check` | `LeaderOnly` | `{directory}` | `{ok, reasons: [{code, text}], freeBytes, sameDevice, existsEmpty}` | Yes: reads only (creates and removes one test file in an existing directory, as `checkDirectory` does) |
| `POST /wal/move` | `LeaderOnly`, and in `fenceRequired` (the destructive phases carry the fence header of a task run, as the failover calls do) | `{phase: precopy, stop, copy, swap, start, verify, cleanup or rollback; instanceId, port, directory, run}` | `{phase, state, detail}` | Yes, by the state file of section 17: every phase inspects what exists |

`RelationInfo`: `{oid, name, schema, kind: heap|index|toast|columnar, parentOid, depth, relpages, sizeBytes, sizeExact, bound (the text of the partition bound, for the order of
"newest N"), partStrategy}`.

The tasks use these calls through `peerclient.Do` from the leader. The leader reaches its own server in-process, as `ApplyLocal` does for the leader's own part.

## 9. Tasks

All four kinds are new members of `TaskKind`. None takes part in the exclusion triggers of the system database (K9: migrations 0009, 0041, 0045 and 0046
exclude kinds that must never run together because one would corrupt the other; a warm-up only reads, and it gives way by its own rule 6 instead, which is
checked per table and per group and not per kind). No existing task kind is changed except that the `ActiveFor` lists of `preload.update`, `config.apply` and
`config.restart` (`ext_preload.go` `PreparePreloadUpdate`) gain `memory.apply`, so that the writes of the managed files do not overlap.

| Kind | Subject (type, id) | Started by | Steps | Interruptible | Cancel | After a change of the leader |
|---|---|---|---|---|---|---|
| `memory.run` (the parent of a run) | `warmup`, `cluster` | `startWarmupRun`; the keeper (`createdBy = system`) | `Plan the run`; one `Warm on server <id>` per server of the scope; `Record the run` | the wait steps; not `Plan` | accepted; the hook cancels the children | the next leader claims it by lease and runs the step again: `Plan` finds its rows (`warm_run.task_id`) and does not submit twice; a wait step finds its child by `warm_run_item.task_id` |
| `memory.warm` (the part of a run on one server) | `warmup`, `server:<serverId>` | the step `Plan the run` | one `Warm instance <id> (<role>, group <g>)` per instance of the server, in the order standbys first (they matter less to users) then primaries, the map group last | every one | accepted; nothing to undo | the step runs again from its start and continues at the first relation of its plan that has no `done` row (`warm_run_relation`, or the item's counters for a keeper run) |
| `memory.apply` | `memory`, `apply` | `applyMemoryAdvice` | `Check the plan on server <id>` (the quota against the machine, the overrides) per server; `Write the memory settings on server <id>` per server; `Record` | the check steps | accepted before the first write step; after it the task rolls forward (a write is idempotent) and a cancel pauses it with a note | the write steps are idempotent (the same file is written) and are repeated |
| `wal.move` | `server`, `<serverId>` | `moveWalDirectory` | section 17 | the copy steps before the stop | before the first stop only; after it the task is committed (`Committed`) and a cancel pauses it and says what state it is in | the steps inspect the state file and continue |

**The subjects.** A subject of type `warmup` is used by no operation of an administrator (they use `server`, `cluster`, `database`, `table`, `config`,
`extension`, ...), so a warm-up never makes an operation of an administrator wait or be refused with `ErrSubjectBusy`. The parent's subject
`warmup/cluster` allows one run at a time. A manual start while a **keeper** run is unfinished cancels that run (it is disposable: the next pass redoes
what it did not finish) and starts; a manual start while a **manual** run is unfinished is refused with `warmup_run_in_progress`. `memory.apply` has its
own subject and is refused beside `preload.update`, `config.apply` and `config.restart`, which rewrite the same files. `wal.move` uses the subject
`server/<id>` because it **is** an operation on that server: it must exclude a failover, a drain and an instance start or stop of the server, and it does
(the unfinished-task test of the engine, and the hazard list of `unfinishedHazard`, which gains `wal.move`).

**What the steps do when a reason to give way holds** (rule 6, detail text for the operator): the step does not fail and does not pause the task; it sets the
`waiting_reason` of its item and sleeps two seconds at a time (it is `Interruptible`, so a cancel ends it); after `limits.maxWaitMinutes` of continuous
waiting it ends with `task.Skip("gave way for too long")`, the item is `skipped`, and the parent goes on. A manual run is not skipped silently: its parent
records `partial` and the page says which instances were skipped and why.

**What a failed step leaves behind.** Warming has no effect to undo: pages that were read stay in the buffers and are evicted by the normal rules. A failed
instance step leaves its item `failed` with the error code (a fixed key, never the text of PostgreSQL: the rule of `api/README.md` for texts), the
`consecutive_failures` of `warm_observed` raised, and nothing else. `memory.apply` after a failed write step leaves the servers it did write with the new
files (they are valid on their own) and the others with the old ones; the page shows both and the task can be run again (idempotent). `wal.move` is the only
task with a state that needs recovery (section 17).

**The keeper's and the administrator's run are the same task.** `trigger` and `createdBy` tell them apart. The parent is the one 202 of
`startWarmupRun`; the children are visible in `GET /tasks` and through `GET /warmup/runs/{id}`.

## 10. The chunk: how a relation is warmed on an instance

The server-side loop (`warmup/local`, answering `POST /warmup/slice`) is deliberately small; it decides nothing about what to warm, only how.

1. **Slice.** A slice is a call of at most `deadlineMillis` (at most 5 s). The server takes the plan (a list of `{database, rootOid, oid, kind, block, endBlock}` that the
   leader built) and works through it until the deadline, a stop flag (`POST /warmup/stop`, read before every chunk) or the end of the plan. It returns the new position of each
   relation it touched. The leader loops, so after a leader's death a server stops by itself within one slice (no orphan worker, no lease to expire).
2. **Session.** One session per instance and database, kept open for the slice and closed after ten minutes without use, opened with the startup parameters of rule 5
   (K11 plus `application_name = kingres-warmup`, `lock_timeout`, `statement_timeout`, `default_transaction_read_only`). This needs one small addition to `cluster.Service`: a variant
   `ServiceConnAtApp` of `ServiceConnAt` that takes the application name and extra startup parameters (the existing function fixes `application_name = kingresd`).
3. **Before a relation.** R3 (the relation is still attached under the root and the root is still the table of the policy); the size R4 (`pg_relation_size`, which takes the
   `AccessShareLock` of P1 for the moment it needs and honours `lock_timeout`, so a size that cannot be read is `locked` like a chunk); `endBlock = min(plan.endBlock, size - 1)`.
   A relation of size 0 is `done`.
4. **A chunk.** The statement of rule 5 for `[block, min(block + n - 1, endBlock)]` with `n` from the slice controller. After it the token bucket sleeps until
   `bytesSinceStart <= readLimit x elapsed` (the limit counts bytes of blocks asked, which is an upper bound of the bytes read from disk: blocks that were already resident cost nothing but
   are counted, so the limit is safe and the run is slower than the disk when the table is mostly warm: a deliberate choice, **[Recommendation]** O9).
5. **Outcomes of a chunk.** `ok` (the number returned by `pg_prewarm` is the blocks it passed; it is not the blocks it read from disk: a resident block is passed too);
   `locked` (55P03); `timeout` (57014 by `statement_timeout`: the chunk is halved and tried again once, then `timeout` is recorded and the relation goes to the back of the
   queue); `conflict` (a recovery conflict: 40001, 40P01, or 57014 together with a standby); `changed` (R3 fails, or 22023 on the first or last block and a new R4 shows the relation shrank:
   the plan is dropped and the leader makes a new one); `failed` (anything else: the connection is dropped and re-opened once; a second failure ends the instance step); `gaveWay`
   (the stop flag).
6. **What does not happen.** No retry loop on `locked` inside the slice, no second session, no `pg_terminate_backend` or `pg_cancel_backend` of anyone, no `SET` of a session parameter
   that a user session could see, no statement outside the allowed list (rule 4).
7. **Order inside an instance.** The plan is ordered by the leader: policies by priority (highest first); inside a policy, **indexes first, then the heap, then the TOAST relation**
   (an index is read by every probe and is usually the smaller; **[Recommendation]** O10), and inside each group the leaves **newest partition first** when the table is range-partitioned and the
   rest by size ascending; blocks inside a relation in ascending order.

## 11. Resolving the relations of a table on an instance

Done **now**, on each instance, at the start of every pass and every run, never from a stored list of relations. It needs no knowledge of sharding: on every node a distributed table
is an ordinary partitioned table whose attached partitions are exactly the buckets the node owns (K12), so the node's own `pg_inherits` is the truth and a bucket that arrived or left is
found without a hook of its own. The session has `search_path = pg_catalog`; every name is compared as text, nothing is resolved through a path.

**R1 (the root)**, in the database of the policy:

```sql
SELECT c.oid, d.oid AS dboid, c.relkind,
       (SELECT md5(string_agg(a.attname || ':' || a.atttypid::regtype::text, ',' ORDER BY a.attnum))
          FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped) AS signature
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_database d ON d.datname = current_database()
WHERE n.nspname = $1 AND c.relname = $2 AND c.relkind IN ('r', 'p') AND NOT c.relispartition
```

No row: the table does not exist on this instance. On the anchor that is `tableMissing`; on any other instance it is `absent` (a plain table of a sharded database, a table of a distributed schema
that lives on another group: the state is not an error and the instance has nothing to warm for it).

**R2 (the tree)**: a recursive query on `pg_inherits` from the root. It takes **no relation lock** (P10: `pg_partition_tree` would lock every partition and is never used; `to_regclass` is not used either, because the name is compared in SQL):

```sql
WITH RECURSIVE tree(oid, parent, depth) AS (
    SELECT $1::oid, NULL::oid, 0
  UNION ALL
    SELECT i.inhrelid, i.inhparent, t.depth + 1
    FROM pg_inherits i JOIN tree t ON i.inhparent = t.oid
    JOIN pg_class pc ON pc.oid = i.inhrelid AND pc.relispartition)
SELECT t.oid, t.parent, t.depth, c.relname, n.nspname, c.relkind, c.relpersistence, c.relpages,
       c.reltoastrelid, pg_relation_filenode(c.oid) AS filenode,
       COALESCE(NULLIF(c.reltablespace, 0), d.dattablespace) AS tablespace, am.amname,
       pg_get_expr(c.relpartbound, c.oid) AS bound, pp.partstrat AS parent_strategy
FROM tree t
JOIN pg_class c ON c.oid = t.oid
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_database d ON d.datname = current_database()
LEFT JOIN pg_am am ON am.oid = c.relam
LEFT JOIN pg_partitioned_table pp ON pp.partrelid = t.parent
```

The **leaves** are the rows with `relkind IN ('r', 'm')` that have no child in the result (`relkind = 'p'` rows are intermediate and are never passed to `pg_prewarm`, P5). A leaf of another access
method than `heap` or `kingres_columnar` makes the policy `failed` with `table_not_warmable` (phase 15 refuses them at distribution; a table can still be given one afterwards by SQL, and the pass says so
instead of warming it). **[Needs verification]** (test R-2): that `pg_get_expr` and the query take no relation lock (the `pg_locks` of the session during the query list only catalog locks), on both majors.

**R2b (indexes and TOAST of the leaves)**, when the options ask for them:

```sql
SELECT i.indrelid, i.indexrelid, ci.relname, ci.relpages, pg_relation_filenode(ci.oid) AS filenode
FROM pg_index i JOIN pg_class ci ON ci.oid = i.indexrelid
WHERE i.indrelid = ANY($1::oid[]) AND i.indisvalid AND ci.relkind = 'i'
```

with `$1` the leaves and, for TOAST, the `reltoastrelid` of the leaves (the toast table is warmed as a heap and its own index through the same query). A partitioned index (`relkind = 'I'`) has no storage and is
excluded by `ci.relkind = 'i'`; an invalid or half-built index (`CREATE INDEX CONCURRENTLY` in progress) is left out.

**R3 (is this relation still attached)**, before each relation and every 10 seconds inside one:

```sql
WITH RECURSIVE up(oid) AS (SELECT $1::oid UNION ALL SELECT i.inhparent FROM pg_inherits i JOIN up ON i.inhrelid = up.oid)
SELECT EXISTS (SELECT 1 FROM up WHERE oid = $2::oid) AND EXISTS (SELECT 1 FROM pg_class WHERE oid = $1::oid) AS attached
```

for a leaf (`$2` the root), and for an index or a TOAST relation the same on its `indrelid` / owner, plus a comparison of the root's `oid` with R1.

**R4 (size)**: `SELECT pg_relation_size($1::oid, 'main') / current_setting('block_size')::int` (null when the relation is gone). For the report and the budget the sizes of the relations are read in batches
of 100 OIDs per statement under the same `lock_timeout`; a batch that times out falls back to `relpages * block_size` for that batch and the report marks it `expectedExact: false` (a table that was never
analysed has `relpages = 0`, so an estimate is shown as an estimate and is never used to refuse a policy by itself: a refusal needs `expectedExact` or an estimate above the budget by more than 20 percent).

**R5 (residency, exact)**, once per instance for all the databases of the policies, from a database that has `pg_buffercache`:

```sql
SELECT reldatabase, reltablespace, relfilenode, count(*) AS buffers, count(*) FILTER (WHERE isdirty) AS dirty
FROM pg_buffercache
WHERE reldatabase = ANY($1::oid[]) AND relforknumber = 0
GROUP BY reldatabase, reltablespace, relfilenode
```

The result is one row per relation that has buffers; the leader (or `warmup/local`) joins it to the filenodes of R2 and sums per policy. `resident_bytes = buffers * block_size`. The cost is P8: one pass over all
buffer headers with a header lock each, a private allocation of `NBuffers x 40 bytes` in 18, and a session of the phase that holds nothing else; `bufferReadIntervalSeconds` (300 s, at least 60) bounds how
often it runs and the measurement of task 21 sets the real figure (section 24). **R6 (totals, cheap)**: `SELECT * FROM pg_buffercache_summary()` and `pg_buffercache_usage_counts()`
(P8: no header lock) are read with every light probe and shown on the server page; they say how full and how hot the pool is, not what is in it.

**R7 (cheap loss detection)**: `SELECT relid, heap_blks_read, heap_blks_hit FROM pg_statio_user_tables WHERE relid = ANY($1)` and `SELECT indexrelid, idx_blks_read FROM pg_statio_user_indexes WHERE indexrelid = ANY($1)`.
See the keeper (section 12).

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

**The job.** `warmup.keeper` is a job of the manager leader's scheduler (K10), dormant unless `enabled && keeper.enabled` (rule 1, point 2), with `Every = keeper.probeSeconds` (a new setting, 10..600, default 30,
provisional). A pass of the job is one **tick**; a tick is cheap and a **warming pass of an instance** is what it starts.

**A tick** (in the order of cost):

1. Read the snapshot, the policies and `warm_observed` from the system database (one statement each). With no enabled policy the tick returns.
2. **Events.** For each instance of a policy's scope, the **light probe** (`POST /warmup/inspect` with `readBuffers: false` and no tables: `pg_is_in_recovery()`, `pg_postmaster_start_time()`, `pg_buffercache_summary()`
   if the extension exists, and the autoprewarm worker test) is compared with the last probe kept in memory of the leader:
   - **start**: the postmaster start time is newer than the last one seen (an instance that restarted or started);
   - **promotion**: `inRecovery` went from true to false;
   - **moveEnd**: a task of the kinds `rebalance`, `bucket.split`, `schema.move`, `server.drain`, `table.distribute`, `table.undistribute` or `table.alter` ended since the last tick (read from `kingres_cp.task`, the same
     read that `GiveWay` makes) for a database that has a policy;
   - **newPartition**: a task `partition.maintain` ended since the last tick with a created partition for a table of a policy, or the signature of the plan (`plan_signature`, md5 of the OIDs) differs at the next
     probe of the table (so a partition made by SQL is found within one `intervalSeconds` and not within one tick).
   Each event is a switch (`keeper.events.*`); an event that is off is not looked for. A new instance (first seen) counts as a start.
3. **Is a pass due?** An instance is due when `now >= next_pass_not_before` **and** one of: an event happened and `afterStartDelaySeconds` has passed since the start; or `intervalSeconds` passed since its last pass; or a
   suspected loss (below) was found. The instance is not due while the hours window is closed, while the autoprewarm worker runs on it (section 14), while it is not reachable, or while a run is already unfinished for the
   instance (the keeper never starts a second run: `warmup/cluster` is busy and the tick ends).
4. **Start.** The due instances become one run (`trigger = keeper`, `reason` the strongest event, `scope` the servers): `PrepareWarmupRun` and submit (section 9). If the subject is busy the tick ends and the
   instances stay due.

**What a pass does on an instance** (inside the child task, step `Warm instance`):

1. **Plan** (`inspect` with the tables of the policies, `exact` per the reading interval): R1, R2, R2b, R4 for every enabled policy that applies to the instance (a standby only when the policy or the cluster says
   `standbys`), the binding check on the anchor (`tableMissing`, `tableChanged`: no plan, state written). A policy is **applicable** when its `binding` is `ok` and the table is found here.
2. **Budget** (section 13): the policies in the order of priority (highest first, then `id`); each takes its whole size from the remaining budget, or is `overBudget` and is not planned. **Nothing is ever evicted**: a policy
   that does not fit is not warmed, whatever fits behind it is, and the state with the figures is written.
3. **Residency.** When an exact reading is due (`bufferReadIntervalSeconds` since the last, or an event, or a manual request, or a suspected loss) R5 runs once for the instance; otherwise R7 gives the counters.
   The share of a policy is `resident / expected`; below `targetPercent - hysteresisPercent` it needs warming and **only the relations below their own target are planned** (a relation whose share is at least the policy's
   target is skipped, which also avoids the usage-count increase of P3 for what is already warm).
4. **Warm** in slices (section 10) in the order of section 10.7, giving way (rule 6), until the plan is done or the budget of the pass (below) is spent.
5. **Record.** An exact reading after the pass (so that the page shows the result, not the intention), `warm_observed` rewritten, `consecutive_failures` reset or raised, `next_pass_not_before` set.

**The budget of one pass.** A pass reads at most `readLimit x passSeconds` where `passSeconds` is a cap of `keeper.maxPassMinutes` (new: 5..720, default 60); the rest waits for the next pass. This keeps one cold table of
terabytes from holding the instance's step for a day; the state `warming` with the progress is shown.

**How "has lost pages" is detected, cheaply and exactly.**

- *Exactly*: R5, at most every `bufferReadIntervalSeconds` per instance and on request. It costs P8.
- *Cheaply*, between two exact readings: R7. The baseline (`stats_baseline`) is stored at each exact reading: for every relation of the plan the `heap_blks_read` or `idx_blks_read` (blocks that were not in the shared buffers when a
  statement asked for them) and the time. At each tick of a warm policy the keeper reads R7 and computes the growth of the reads. **Suspected loss** when `growth x block_size >= hysteresisPercent / 100 x expected_bytes` of the
  policy (default 5 percent). A suspected loss brings the exact reading forward, at most once per `bufferReadIntervalSeconds / 5` per instance (so a table that is simply being scanned from disk does not make the keeper
  read the buffers in a loop). A counter that went **down** (a crash reset the statistics, `pg_stat_reset`) is treated as a suspected loss. The reads of our own warming are subtracted when P14 says they are counted.
  The cheap detection never changes a state to `belowTarget` by itself: only an exact reading does (rule 9). **[Needs verification]** T-P14, and the choice of 5 percent by task 21.

**Order of priority across servers.** Servers are independent (a child task each); inside a server instances go standbys first then primaries then the map group, which makes a failover less likely to land on a cold cache
before the primaries (the standby's cache matters at the moment of a failover, the primary's at every moment: the order is a tie-break and not a statement of value, **[Recommendation]** O12).

**Back-off after failures.** An instance whose pass failed `n` times in a row waits `min(intervalSeconds x 2^n, keeper.maxFailureBackoffMinutes)` before it is due again; a success clears `n`. An instance that is unreachable
is not a failure of the pass (the monitor already raises `serverDown`): it is `waiting: unreachable` and is looked at at the next tick.

**The interaction with a restart of an instance** (an administrator's restart, a preload restart, a failover): the tick sees the new start time (event `start`); the pass starts after `afterStartDelaySeconds` and not while
an autoprewarm worker is running (section 14); a pass that is running when the instance goes down ends its step with `waiting: instance restarting` and continues from its plan when the connection is back, up to `maxWaitMinutes`.

**The give-way function** (rule 6), evaluated by the leader before every slice, cheap (one read of `kingres_cp.task` per tick, cached 2 s, and `kingres.bucket_move_status` through the table service only for the tables
of the plan): returns the first of

1. the switch (a part or the master off: the task ends canceled);
2. the manual pause (`warm_run.paused`);
3. the hours window is closed;
4. an unfinished task of a kind in `giveWayKinds` whose scope covers the instance's group or the table of the plan: `rebalance` and `bucket.split` (cluster-wide), `schema.move`, `schema.distribute`, `schema.undistribute`, `table.distribute`,
   `table.undistribute`, `table.alter`, `table.setStorage`, `table.partition`, `table.export`, `table.import`, `database.export`, `database.import`, `partition.maintain`, `server.failover`, `server.drain`, `server.add`, `server.remove`, `server.leave`,
   `replication.restorePreferredPrimaries`, `standby.reconcile`, `preload.update`, `config.restart`, `instance.stop`, `instance.restart`, `instance.start`, `wal.move`, `ledger.upgrade`; the unit test of rule 6 makes the list exhaustive over the registered kinds;
5. a standby of the instance's group lags by more than `limits.maxStandbyLagBytes` (the lag the monitor already reads, `replication.go`; unknown lag counts as lagging);
6. the instance is in recovery after a promotion has begun but not finished (the group's failover state, `GET /failover/state`), or is not reachable.

## 13. Size report and memory advice

### What the report reads, per server and per instance

`POST /warmup/inspect` on each server (in parallel, bounded by the timeout of the request). For **each instance** the server runs: `SHOW` of `shared_buffers`, `effective_cache_size`, `maintenance_work_mem`, `work_mem`, `max_connections`,
`max_worker_processes`, `huge_pages`, `huge_pages_status`, `shared_memory_size_in_huge_pages`, `block_size`; the role and the group (the role file of the instance, `instance.Role`); R6; and for the tables of the policies R1 to R4 and, when `exact`,
R5. A server also reports its physical memory (`serverinfo`, K16), its quota (the managed settings of its own instance), the profile, the overrides of the three memory settings found in the override file, and `restartPending` (the
`pending_restart` count). Instances are the server's own primary instance, the standby instances it runs and a standby that was promoted (the primary of another group): **the report treats every running instance alike**.

### Arithmetic per instance

Let `block = block_size` (8192), `SB_i` the `shared_buffers` of instance `i` in bytes (from `SHOW`, so what runs now, or `pending` when the file differs: the report shows both).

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

The keeper computes the same arithmetic at every pass. A policy that no longer fits on an instance becomes `overBudget` there, is not warmed, is shown with the figures, and raises the alert `warmBudgetExceeded` (subject `server:<host>|instance:<id>`)
after one pass and clears it when the instance fits again. A bucket that arrives on a full node therefore costs a state and an alert, never an eviction.

### The memory advice (task 5)

**What the advice is.** For each server, the values of the quota, the profile and the memory of each of its instances with which `D_i` fits `Budget_i` for **every instance on that server**, never more than the machine can hold, or the plain statement that it
cannot be done. It is a read (`computeMemoryAdvice`) that changes nothing; `applyMemoryAdvice` writes it.

**How a server with several instances shares its memory (K2).** Today every instance of a server gets the whole quota's derived values, so the server's shared buffers are `k x quota/4` for `k` instances. The advice makes the division
explicit and keeps `balanced` unchanged for a server that is not given an advice:

- A new field `MemoryShareMB` in the managed settings of an instance (section 6). **When it is empty (every instance of every existing server) the instance uses the quota as its share `m_i`, and the derived values are those of 0.2.0 byte for byte.**
  When it is set, the instance derives its values from `m_i = MemoryShareMB` instead. The quota `Q_s` stays the number of the server: the memory that KingresDB may use on that server in total, the same on every instance of the server.
- The ratios are those of the **profile** `pi` of the server (`r_sb`, `r_ecs`, `r_mwm` of section 15).

**The computation for server `s` with instances `I_s`**, `f = budgetPercent_s / 100`, `P_s` the physical memory, `rho = osReservePercent / 100` (**new setting** `budget.osReservePercent`, 0..50, default 10: memory left to the operating system and to the connections), `c = budget.maxSharedFractionOfPhysical / 100`:

1. `Need_i = ceil(D_i / f)`: the `shared_buffers` with which the demand is `budgetPercent` of the pool.
2. `Base_i = r_sb(pi) x m_i(current)` (what the profile gives the instance now). **For an advice with the profile unchanged, `Target_i = max(Base_i, Need_i)`**: the advice never lowers a value. When the profile changes,
   `Base_i` is the new profile's value and `Target_i = max(Base_i, Need_i)` too (a change of profile does what the profile says).
3. `m_i* = ceil(Target_i / r_sb(pi))` in MiB (rounded up to a whole MiB): the share that gives that pool.
4. `M_s = sum over i of m_i*`; `S_s = sum over i of Target_i`.
5. **Fits** iff `M_s <= P_s x (1 - rho)` **and** `S_s <= c x P_s` **and** `M_s` is within the quota range (512..16777216). The proposed quota is `Q_s' = max(M_s, 512)` (a quota is never lowered below what the instances' shares need).
6. A server that does not fit is reported with `cannotFit` reasons and the figures (`needed`, `available`): `exceeds_physical_memory` (`M_s` over `P_s (1 - rho)`: the cases "more memory on this server"), `exceeds_shared_fraction`
   (`S_s` over `c P_s`: choose another profile or fewer tables), `single_instance_too_large` (`Target_i` of one instance over `c P_s`: **no profile helps; fewer tables, more memory, or more servers and a rebalance**), `unreachable`,
   `override_present` (an override of one of the three settings wins over the derived value, K5: the advice would change nothing; the page links to the parameter), `quota_range`.
7. For **the cluster** the summary says how much demand cannot fit in total and, when it is a matter of balance (some servers have room), that a rebalance would help (the existing `rebalance` plan is not computed here).

**Cases that cannot fit, said plainly.** (a) One instance's demand is larger than `c x P_s`: no profile or quota helps. (b) A hash-distributed table on few servers: the advice says that adding servers and rebalancing divides the demand. (c) A reference table is
whole on every instance: the demand is the full size on each, so it is the first thing to remove. (d) The standbys are counted: a table that fits on the primary's server may not fit on the server that holds its standby, and the figure shows it.
(e) A demand above the budget by estimate only (`expectedExact: false`) is shown with the estimate flagged and does not by itself make `cannotFit`.

**The apply (`memory.apply`).**

1. `PrepareMemoryApply` checks that `adviceId` is current (the `revision` is the md5 of the inputs: instances, sizes, settings, overrides; a different one is `advice_stale`), that no server is `cannotFit` among the chosen, that no
   override is present, and that no task of `preload.update`, `config.apply`, `config.restart` is unfinished.
2. **Per server, `Check the plan on server <id>`**: the server compares `Q_s'` with its machine (`exceeds_memory`, the check of K3) and renders the settings of every instance with `RenderManaged` to prove they are valid, **before anything
   is written anywhere**; a refusal on one server ends the task before any write step, so a quota the host cannot honour is refused before any restart (task 23).
3. **Per server, `Write the memory settings on server <id>`** (`POST /memory/apply`): for each instance the server writes the managed settings (`MemoryMegabytes = Q_s'`, `MemoryShareMB`, `Profile`), **deleting from `Extra` the three keys
   that the setup wrote** (`shared_buffers`, `effective_cache_size`, `maintenance_work_mem`, as `localsettings.Update` does, K3), renders `kingres-managed.conf` and **sends a reload** to a running instance. The reload is what makes
   `pg_settings.pending_restart` true for `shared_buffers` (K4, `PGC_POSTMASTER`), so that `POST /config/restarts` finds the instance, as the preload change does. It sets the restart token of the local settings (so This server shows "restart pending").
   **The price of the reload, said openly:** `effective_cache_size`, `maintenance_work_mem` and `work_mem` are not restart parameters, so after the reload they are already in force while `shared_buffers` waits for the restart; the instance runs
   with half of a change for the time until the restart. This is harmless (a planner estimate and a memory size for maintenance) and it is the only way the existing restart task sees the instance; the alternative (no reload, a new source of
   pending instances in `config.restart`) changes phase 13's code and is **[Recommendation]** O3.
4. The page then shows `restart pending` per server and offers `POST /config/restarts` through its existing dialog with the order and `acknowledgeDowntime` (rule 3). Nothing is restarted by the phase.

**A change of the quota alone on This server (`PATCH /this-server/settings`)** keeps working for a server that has no shares. For a server whose instances have shares it is answered 409 `memory_shares_present`
("set by the advice of the Warm-up page") and the page offers the request `{reset: true}` of `computeMemoryAdvice`, which proposes the removal of the shares and keeps the quota.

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
      - "The automatic prewarm has no budget and no priority: it loads the blocks of the list in the order of the relation files until the buffer pool has no free buffer. Right after a start it holds a lock on each relation it loads, so a DDL statement on a large table that is run in that time can wait."
```

`preloadRank: 40` is the next free rank (the existing ranks are 10, 20 and 30 and must be unique, `registry.go` 400-410); the library is last in the list. `needsPreload` is false because `CREATE EXTENSION pg_prewarm` and the
function work without the library being preloaded (the library is loaded by the first call); `settings` is empty (the library works with its defaults). There is no `files` list (contrib). The text "the library is not preloaded" is removed.
**[Needs verification]** (test 14.1): the registry validation (`registry.go` 378-410) accepts a preload entry with `needsPreload: false` (nothing in the code read forbids it) and `RemovalBlockers` (which looks at `needsPreload` entries only) never blocks the removal.

### The generated files and the rule of one line of work

`go generate ./internal/extregistry` rewrites `internal/extregistry/registry_gen.go` and `contrib/kingres_shard/src/ext_registry.h` (line 234 today: the class mask, the preload field `"pg_prewarm"`, `worker_slots` 2). The header is compiled into
`kingres_shard`, so **this is a change of that extension's source** (ADR 0047). It changes no behaviour of the extension (the fields are data for its checks of `CREATE EXTENSION`), but it needs the extension rebuilt and its tests that read the registry
(`t/` tests of the extension list) run on both majors, and it takes its turn with any other line of work on `contrib/kingres_shard` (section 25). The existing test that fails when a generated file differs from the YAML is the guard.

### Adding the library to the cluster

The Warm-up page, card "Automatic prewarm", shows `getAutoPrewarm`: whether `pg_prewarm` is in the extra list, whether each server has it loaded, the slots, the two settings and their values per server.

1. **Before anything: the slots.** The library needs two slots, and PostgreSQL does not stop a server that cannot register a background worker (it logs and starts without it), so a scratch start (`preload.check`) cannot catch it.
   **The registry records `workerSlots` but no code counts it today** (K6; `pg_cron` has 5 and nothing checks them; this corrects a sentence of the architecture section). The phase adds the count to `preload.check` and `PreparePreloadUpdate`:
   `max_worker_processes` of every instance (from `pg_settings`, and from the override when it is pending) must be at least `8 + sum of workerSlots` of the libraries in the new list (`8` is the floor of `Floor("max_worker_processes")`, K5). For a
   library that this change **adds** the rule is a refusal (409, code `preload_worker_slots` with the figures and the remedy); for libraries that were already in the list it is a warning in the plan (so the 0.2.0 clusters that run `pg_cron` on 8 are not refused
   retroactively). The remedy is the Configuration page: raise `max_worker_processes` (a restart parameter: a standby is restarted before its primary when the value goes up, K7 and the five-settings rule). **[Recommendation]** O4: because the library change restarts every instance anyway, the page
   offers the two in order, in one restart: first the push of `max_worker_processes` (pending), then `setPreloadLibraries` with `restart: true`.
2. `checkPreloadLibraries` and `setPreloadLibraries` with the list `extra + pg_prewarm` run as they do for `pgaudit` and `pg_cron` (K7): the check on every server, the write, the record, and with `restart: true` and `acknowledgeDowntime` the restart in the order of
   `RestartOrder(add)` (every standby first, then every primary, the map group last, one server at a time per group), and the rollback to the previous list for an instance that does not come back. With `restart: false` the lists are written and the instances show
   `restart pending` for the preload; the administrator starts the restart from the same page (a dialog that shows the order and asks for `acknowledgeDowntime`). The page never hides the restart (rule 3): the button says what it will restart.
3. **Nothing else changes.** Adding the library starts nothing by itself: no extension is created, no table is chosen, no run is made. After the restart each instance starts its autoprewarm leader (P6).

### The two settings

`pg_prewarm.autoprewarm_interval` (reload) and `pg_prewarm.autoprewarm` (restart) are pushed through the Configuration push of phase 13 (`PUT /config/changes`, cluster level) from the card, after the library is loaded (the parameter must exist in the
leader's `pg_settings`, K5; before the restart the card shows them disabled with the reason). `pg_prewarm.autoprewarm_interval = 0` means "only at shutdown". The default of `pg_prewarm.autoprewarm` is true, so the normal path needs no push at all.

### The order with the keeper after a restart

The keeper does not look at an instance for `keeper.afterStartDelaySeconds` after its start, and not while an "autoprewarm worker" backend exists on it (`pg_stat_activity.backend_type`; one per database loaded, never at the same time as another, P6; the
leader process stays resident and is **not** the signal). Without the library, or with `pg_prewarm.autoprewarm = off`, only the delay applies. This avoids two readers of the same blocks; if the test of the worker's type name fails the delay alone is the guard and a double read is harmless.
**[Needs verification]** T-A5: that the per-database worker appears in `pg_stat_activity` with a `backend_type` that starts with `autoprewarm`.

### Standbys, base backups, promotion (task 10; every item is a test on both majors)

- A standby instance starts its autoprewarm at `BgWorkerStart_ConsistentState` (P6) and loads the list it has. A new standby is made by `pg_basebackup`, which copies `autoprewarm.blocks` of its primary (P7), so a standby starts with the primary's list of that moment (test T-P7).
- After a promotion the worker keeps running: it dumps every interval and does **not** load again (`first_time` is only the creation of the shared state); the keeper's event `promotion` is what warms the new primary (test 14.2).
- A restart after a crash loads the last dump (at most `autoprewarm_interval` old). A clean stop writes a last dump.
- The load stops when the buffer pool has no free buffer (`have_free_buffer`): a test fills the pool and checks that the load ends quietly with the log line and that the keeper then works on the remainder under its budget (test 14.3). After a start the pool is empty, so the load runs until the list is read or the pool is full.
- The list is by relation file number, not by heat, so with a pool smaller than the list the first relations by file number win: the keeper brings the policies' relations back afterwards and the normal replacement does the rest. This is a limit and it is in `guide/limitations.md`.

### Switching off

`autoPrewarm.enabled = false` changes nothing in PostgreSQL (rule 2). To stop the automatic prewarm the administrator takes `pg_prewarm` out of the list (`setPreloadLibraries`, removal order: primaries first, then standbys; never blocked, K6) or sets `pg_prewarm.autoprewarm = off` and restarts. The file `autoprewarm.blocks`
stays (a stale list is harmless: relations that no longer exist are skipped by `try_relation_open`).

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
  The `Extra` entries that setup wrote stay and keep winning over the derived values (K1); a profile change deletes them (`memory.apply`, as `localsettings.Update` does).
- **At the setup and the join:** the form (section 18) offers the profile (when `profiles.enabled` is not yet known at setup: the form shows it under "Advanced" and stores `balanced` by default); the request field is `memoryQuota.profile` and `memoryQuota.custom`.
- **Later, one server:** `PATCH /this-server/settings` with `memoryQuota.profile` (local, never forwarded, K3). Like the quota it is written and not reloaded; the instance applies it at its next restart and `restartRequired` says so. For a server with shares (section 13) it is refused with `memory_shares_present`.
- **Later, the cluster or several servers:** `computeMemoryAdvice` with `profile`, then `applyMemoryAdvice` (section 13): the leader writes every instance and reloads, and the restart is the administrator's.
- A profile never changes a value of the Configuration page's override file; an override of one of the three settings wins and is reported (`memoryOverrides`).

## 16. Huge pages and host checks (part 4, task 19)

**What is reported** (`getHostReport`, the card on the server page, the step of the setup): per server and per instance, without root.

| Item | How it is read | Notes |
|---|---|---|
| `huge_pages` and `huge_pages_status` of each running instance | `SHOW` through the service session (P12) | `off` with `huge_pages = try` means "the host had no pages; PostgreSQL fell back and the server runs": shown as a warning, not an error |
| Pages the instance needs | `SHOW shared_memory_size_in_huge_pages` of a running instance; for a **planned** `shared_buffers`, `postgres -D <pgdata> -C shared_memory_size_in_huge_pages -c shared_buffers=<planned>` (prints and exits before the lock file, P12) | `-1` means the platform has no huge pages. **[Needs verification]** T-P12: the `-C` call is harmless beside a running instance on both majors |
| What the host has | `/proc/meminfo` (`HugePages_Total`, `_Free`, `_Rsvd`, `_Surp`, `Hugepagesize`) and `/sys/kernel/mm/hugepages/hugepages-<size>kB/nr_hugepages` | World-readable on Linux; **[Needs verification]** on the packaged distributions and in a container (where `/proc/sys` can be read-only) |
| Need over all instances of the server | the sum of the pages of the running instances; a restart needs no more, because an instance stops before it starts again | The recommended reservation is that sum plus one page per instance as slack (the documentation says that a larger value is appropriate when other programs use huge pages) |
| Transparent huge pages | `/sys/kernel/mm/transparent_hugepage/enabled`, `defrag` | Reported with the value the guide recommends. The PostgreSQL documentation of this tree does not give a recommendation for them, so the recommended value is **[Needs verification]** by task 21 (the guide's wording is settled with the measurements) |
| Swappiness | `/proc/sys/vm/swappiness` | the same |
| Overcommit | `/proc/sys/vm/overcommit_memory`, `overcommit_ratio` | the documentation does say `vm.overcommit_memory = 2` for a server that must not meet the OOM killer (`runtime.sgml:1388`); shown with that value as the recommended one and the reason |

The page lists for each item `current`, `recommended` and a sentence; nothing here is changed by `kingresd`.

**The root script of the package** (`kingres-memory-host.sh`, installed with the server package into its library directory, **[Needs verification]** the path with the deb and rpm layouts; run by an operator as root, never by `kingresd`):

- `check`: prints the same report as text (it needs no root).
- `reserve --pages N [--dry-run]`: writes `/etc/sysctl.d/90-kingres-hugepages.conf` with `vm.nr_hugepages = N` and applies it with `sysctl -p` of that file. **It refuses**: not root; `N` below the pages in use now (`HugePages_Total - HugePages_Free`, so a running instance does not lose its pages); `N x Hugepagesize` above 90 percent of `MemTotal`;
  a kernel without `nr_hugepages`; `/proc/sys` read-only (a container: it prints that the reservation belongs to the host); a second run with the same value does nothing (idempotent). It prints the exact commands it runs.
- `release`: removes the file and sets the value to what is in use, never below.
- It never touches PostgreSQL, `kingresd`, the configuration or the data, never restarts anything, and prints that the instances must be restarted to use the new pages (`huge_pages = try` then maps them).

**Why the parameter stays refused on the Configuration page.** `huge_pages = on` stops a server that cannot map the pages from starting (P12, `sysv_shmem.c` 639-730) and a pushed value is applied by a restart of every instance; the page already refuses
it (`startRisk`, K5). With the default `try` nothing needs to be set: what is missing is the reservation in the operating system. A cluster whose operator wants `on` sets it on each server by hand after `reserve`, knowing the consequence.
**Why the helper of phase 19 is not used:** it is root-owned and installs signed packages and nothing else ([ADR 0036](../adr/0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md)); widening it would put a second purpose into the one program that has root, for a
host setting that an operator makes once.

**The step of the setup** (M4, "a checked step"): the setup form shows the report of this machine for the chosen quota: how much memory it has, the huge pages that the chosen quota and profile would need (an estimate from `shared_buffers` plus a margin, because no instance exists yet to ask; **[Needs verification]** the margin, T-P12b), what the host has reserved, and the
command to run as root. It is informational: nothing blocks the setup, because with `try` a missing reservation is not an error. After the first instance exists the exact figure appears on the server page.

## 17. The WAL directory (part 4, task 20, M8)

### At the setup and at the join

The two refusals (`cluster/init.go` ~82, `cluster/join.go` ~74, K15) are replaced by one check, `walcheck.Check(dir, dataDir)`, also the body of the internal call `POST /wal/check`:

1. `validateDirectoryPath` (absolute, clean, at most 1024 bytes, no control characters; K15);
2. not the data directory, not inside it, not a parent of it, not `/`, not a symbolic link (a link hides where the WAL really is);
3. when it exists: a directory, **empty** (what `initdb --waldir` requires, P13: this is stricter than the check that the log directory has, K15), writable by `kingresd` (the test file of `checkDirectory`); when it does not exist: its parent exists and is writable, and `initdb` creates it (mode 0700, P13);
4. free space at least 2 GiB (twice the default `max_wal_size`) and, as a warning, under 16 GiB (**provisional**);
5. **the device**: `st_dev` of the directory (or of its parent) differs from the one of the data directory; when it is the same device the answer is ok **with a warning** ("the WAL is on the device of the data: a separate directory on the same device adds nothing for speed");
6. the SELinux context, where `getenforce` says `Enforcing` (the packaging has an SELinux test, `packaging/test`): the context type of the directory is the one of the data directory, else the answer is a refusal with `selinux_context` and the command that labels it. **[Needs verification]** T-W9 on the el9 image.

Each instance of the server gets its own subdirectory, `<walDirectory>/<instance directory name>` (the name is the one `Manager.Dir(id)` uses, K15), created by the manager with mode 0700, **empty or absent**: a leftover non-empty subdirectory is refused (never deleted). `Manager.Init` adds `--waldir=<that path>` to its
`initdb` arguments and `InitStandby` adds `--waldir=<that path>` to `pg_basebackup` (P13, both majors); the standby inherits `WalRoot` from the settings of the server's own instance like the other settings (K2), so a standby created later lands in the same directory. `ManagedSettings` gets `WalRoot string` and the
instance marker gets `WalPath` (what to remove with the instance). The contract field `dataPaths.walDirectory` (setup init and join, `LocalSettings`) becomes real; the join request reaches the new server through the field `walDirectory` of `wire.CreateInstanceRequest` (omitted when empty, so a mixed-version pair does not see it).
The internal protocol version stays 1.

### What else must follow the directory (task 20: backup, the standby base backup, the removal of a server, the reports)

| Place | What it does today | What changes |
|---|---|---|
| Base backup of a new or rebuilt standby (`InitStandby`, `RebaseStandby`) | `pg_basebackup` without `--waldir`, so the WAL of the standby is inside its data directory | `--waldir=<WalRoot>/<id>` (above). `pg_rewind` and the rebuild read `pg_wal` through the link and need no change (test T-W6) |
| Removal of an instance and of a server (`Manager.Remove`, `node/reset`, `leave-cluster`) | Removes the instance directory | Also removes `Marker.WalPath` after checking that `pg_wal` of the instance is a link to it; never the root `WalRoot`; a leftover is reported, not deleted |
| Disk reports and `diskSpaceLow` | `serverinfo.Resources(disks, quota)` takes the purposes and paths the caller names (K16) | The caller adds the purpose `wal` for `WalRoot` when it is set; the alert covers it. **[Needs verification]** the caller of `Resources` (not read in this task) |
| File-level backup | KingresDB has none of its own (the logical export is the project's; physical backup is the operator's) | The guide says that a file-level backup of an instance must include the WAL directory; a `pg_basebackup` taken by the operator follows `pg_wal` as PostgreSQL does |
| The monitor | Reads `pg_wal_lsn_diff` and the like, never the path | Nothing |

### Moving the WAL of an existing server: the task `wal.move` (the last task of the build, M8)

Started by an administrator (`moveWalDirectory`, `acknowledgeDowntime` required: **stopping an instance is an outage of its group unless the group has another running primary**, and for a standby of a group with synchronous durability its stop can stall the commits of that group until
the primary stops waiting for it, so the figure is shown first; **[Needs verification]** T-W5, how long). The subject is `server/<id>` (it excludes a failover, a drain and an instance start or stop of that server) and it is added to `unfinishedHazard`. **Order on a server:** standby instances first, then the server's own
instance, and a promoted standby (a primary of another group) last. **Order across a group:** the move is per server; the page shows the servers in the order "servers that hold only standbys, then servers that hold primaries" and, for a primary, offers the planned switchover first (`POST /servers/{id}/failover`, which exists) so that the stop is not an outage of the group. The task does not switch over by itself.

A state file `<instance directory>/wal-move.json` (written atomically, fsynced) holds `{task, phase, source, moved, target, startedAt}`; every step reads it first and does only what the state says is missing, so a step run again (a change of leader, a crash of `kingresd`) is safe.

| Step (per instance) | What it does, with the instance state | Interruptible | If it fails or is interrupted |
|---|---|---|---|
| `Check the plan` (once per server) | `POST /wal/check`; the free space for the copy (`1.25 x size of pg_wal + 1 GiB`); no unfinished task on the server; no backup in progress (`pg_stat_progress_basebackup` empty); the instance is not in a crash recovery | yes | nothing changed |
| `Pre-copy the WAL of instance <id>` (with `precopy`, default true) | **Instance running.** Creates `<new>/<id>` (0700), copies every file of `pg_wal` (including `archive_status` and `summaries`) that is not the newest segment; each copy is written to a temporary name, fsynced and renamed | yes | the instance has not been touched; the files created are removed by the task's cleanup (they are listed in the state file); the task fails |
| `Stop instance <id>` | A fast shutdown by the manager; then `pg_controldata` must say the cluster is shut down (a standby: shut down in recovery). State `copy`. From here the task is **committed** (`Task.Committed`) | no | not stopped within 5 minutes: the instance is still up and the task fails with nothing changed; stopped uncleanly: it is started again (crash recovery) and the task fails |
| `Copy the WAL of instance <id>` | **Instance stopped.** Makes `<new>/<id>` equal to `pg_wal`: a file is copied again when its name, size or modification time differs, a file that the source does not have is removed from the target; every file and the directory are fsynced; the segment of the last checkpoint's redo location is compared byte for byte. State `copied` | no | the old `pg_wal` is untouched; the step is run again, or the task is cancelled and the instance **started again from the old directory** (`CanceledNote`, `OnFail` do this) and the partial target is removed; the alert `walMoveIncomplete` is raised while the instance is down |
| `Switch the link of instance <id>` | `rename pg_wal -> pg_wal.kingres-moved-<task>`, `symlink <new>/<id> -> pg_wal`, fsync of the data directory. State `linked` | no | a crash between the rename and the link: the state says `copied` and `pg_wal` is missing; the next run makes the link when the target is complete, or renames the old directory back when it is not. The manager **never starts an instance that has a state file in `copy` or `copied`** (a guard in `Manager.Start`), so PostgreSQL does not meet a missing `pg_wal` |
| `Start instance <id>` | Starts, waits for connections, checks `SHOW data_directory`, that `pg_ls_waldir()` lists files, and for a standby that it streams again (`waitStreaming` of the preload code) and for a primary that its standbys do | yes (the waits) | a start that fails: **rollback**: stop if running, remove the link, rename the old directory back, start; the task pauses with `wal_move_rolled_back`; the old directory still exists because it is removed last |
| `Remove the old WAL of instance <id>` (`Irreversible`) | Removes `pg_wal.kingres-moved-<task>` and sets `WalRoot`, `Marker.WalPath` and the state to `done` | no | a failure to remove leaves the directory and a warning in the task detail; the instance is already running on the new directory |

The instances are done one after the other: the next starts only after the previous is `done`. A failure after the first stop **pauses** the task (committed) instead of failing it, so that an administrator sees "committed, in state X" and resumes or cancels. **What each failed state leaves behind** is the table: until the
last step the old directory exists, so every state before it can go back; after it the move is complete. `wal.move` is the one task whose recovery is by state file, because it is the one task that stops an instance and changes its files.

**Disk space.** A move needs the size of `pg_wal` in the new directory and, until the last step, in the old one too; `Check the plan` refuses when the new directory lacks `1.25 x` the size.

## 18. Console

New page `WarmupPage.vue` at the route `warmup` (name `warmup`), in the navigation next to Configuration (both are operator pages; the entry is shown to every role, the actions by role with the existing `GateButton`). The components are in
`components/warmup/`; the data is read by `composables/useWarmup.ts` in the style of `useTask.ts` (a 202 is followed to the task). The page calls `getWarmup` first and **nothing else while the feature is off** (rule 1).

### States common to the whole page

| State | What the page shows |
|---|---|
| **Off** (master switch false) | One panel: "Warm-up is off. While it is off KingresDB does nothing for it: no job, no task, no session, no change of a setting." and, for an administrator, **Switch on**. The confirmation says what switching on does (stores the switch and nothing else; every part still has its own switch; nothing restarts) and what it does not. Readers see the same panel without the button. No other request is made. |
| **On, a part off** | The tab of the part shows the part's panel with its switch and a sentence on what it does; the actions of that part are not shown |
| **Loading** | Skeleton rows; a server that does not answer within the timeout is a row `unreachable` with the last known figures and their time |
| **Empty** | Tables: "No table is kept warm. Choose a table." with the **Add a table** button (administrator). Runs: "No run yet." |
| **Error** | The problem's `title` and `detail` in the banner of the page and the `code` in small type; a field error is shown at the field (a 409 `warm_budget_exceeded` opens the table of figures, not a message) |
| **Restart pending** | A banner, whenever any server has `restartPending`: the servers, why (quota, profile, preload, WAL), and **Restart...** which opens the existing restart dialog of the Configuration page (the order, `acknowledgeDowntime`) |

### Tabs

1. **Overview.** The master switch; the five part switches each with one sentence ("Manual warm-up: reads the chosen tables into memory when you ask.", "Automatic prewarm: ...", "Warm tables: ...", "Memory advice: ...", "Memory profiles: ..."); the summary of what exists: policies, how many are warm, below target, over budget, waiting; the last run; open alerts of the feature; the restart banner.
2. **Tables.** The list (`listWarmTables`): table (link to its page), kind, priority, target, the state worst over the instances, and an expandable row per instance: server, role, a bar `resident / expected` with the numbers, the time of the reading and its source (**exact** or **estimated**, rule 9), the state chip (`warm`, `below target`, `over budget`, `waiting: <reason>`, `table missing`, `table changed`, `failed`), the last pass and why. Actions per table: **Edit**, **Warm now** (one-table run), **Pause** (`enabled` false), **Remove** (confirmation: "the table stays as it is; nothing is evicted"). **Add a table** is a dialog: a picker of database, schema and table (the existing table list), the options (indexes, TOAST, newest N partitions when the table is range-partitioned, priority, target, standbys), and **before it saves** the preview (`previewWarmPolicy`): the relations and the sizes per instance, the budget figures for every instance and the room that is left; a policy that does not fit shows the table of figures of the 409 and the suggestions, and cannot be saved. A `table changed` row shows the two identities side by side and **Adopt this table** or **Remove the policy**; `table missing` shows the old name and the same two choices.
3. **Servers.** One card per server: the quota, the profile, the physical memory, `restart pending`; under it one line per instance (server's own, standby instances, promoted ones): `shared_buffers`, budget, warm set, a bar `warm set / budget`, the state of the buffer pool (`pg_buffercache_summary`: used, dirty, pinned, average usage), the autoprewarm state; actions **Advise** and **Profile**; the cards **Huge pages and host** and **WAL directory** (below).
   - **Advise** opens the dialog of `computeMemoryAdvice`: a table with, per server, the current and the proposed quota, profile and per-instance memory, a green "fits" or a red "cannot fit" with the reasons in plain words and the figures ("this server needs 41 GiB and has 32 GiB: remove tables, add memory, or add servers and rebalance"), and a warning for a server that has an override on the Configuration page. **Apply** (for the servers that fit) shows the confirmation: "This writes the memory settings of N servers and reloads their instances. **Nothing restarts.** The servers will show restart pending; the new memory is used after you restart them." After it the restart banner appears.
   - **Profile**: a select (`balanced`, `cache`, `analytic`, `custom` with the ratios) with the formula table of section 15 and a note that the ratios are provisional; **Preview** is an advice with the profile set; the apply is the same dialog.
   - **Huge pages and host**: the report of section 16 with `current`, `recommended` and the sentence of each item, and the command `kingres-memory-host.sh reserve --pages N` to copy; "Refresh".
   - **WAL directory**: the directory of each instance, the free space, an unfinished move; **Move the WAL...** (administrator) starts the wizard: the new directory, `/wal/check` results (errors in red, warnings in amber), the order of the instances and what stops, the figure of the downtime, the check box "I understand that every instance of this server stops while its WAL is copied", the pre-copy option, **Start**; then the task's progress with the step names of section 17 and, for a paused (committed) task, the state and **Resume** or **Cancel and go back**.
4. **Runs.** The list (`listWarmupRuns`) with state, reason, who, times, totals; the detail (`getWarmupRun`) with the items per instance and, for a manual run, the relations with blocks and time; **Pause**, **Resume**, **Cancel** (the task cancel); **Start a run**: "all warm tables", "one table", "one server" with a sentence on the read limit, on what it gives way to, and that it never restarts anything.
5. **Automatic prewarm** (a card on the Overview and in Servers, and its own section in Settings): the state of `getAutoPrewarm` per server; **Add the library to the preload list...** which opens the dialog that runs `checkPreloadLibraries`, shows the worker-slot figures and the refusal if the slots are short (with the Configuration link), shows the restart order (standbys first, then primaries, the map group last), and has two buttons: **Write the list (restart later)** and **Write the list and restart in this order**, the second one behind the `acknowledgeDowntime` check box ("restarting a primary is downtime for its shard group unless it has a standby"). The two settings of the library are shown with their values; `pg_prewarm.autoprewarm` is shown as "changes with a restart".
6. **Settings.** Every setting of section 6 with its range, its default marked "starting value", and the unit; the per-server overrides in a table; **Save** (`updateWarmupSettings`); a change of a limit takes effect at the next slice and the page says so.

**Every action that leads to a restart**, and what the page does: (a) **Add or remove the library** with restart, (b) **Restart pending instances** (existing dialog), (c) **`pg_prewarm.autoprewarm` push** (offered only with the restart option), (d) **Move the WAL** (stops instances), (e) **Apply an advice or change a profile** (no restart by itself, the banner leads to (b)), (f) **This server: quota or profile** (the existing `restartRequired` text). Each confirmation names the instances that will restart or stop, the order, the effect on writes, and requires `acknowledgeDowntime` or the WAL check box; none is a default button.

### Additions to other pages

- **Table page** (`TableDetailPage.vue`): a card "Warm-up", shown only when `getWarmup` says enabled and the part is on: the state per instance as on the Tables tab, **Keep this table warm...** (the same dialog with the table fixed) or **Edit**; with the feature off the page shows nothing about it.
- **Server page** (`ServerDetailPage.vue`): a card "Memory": quota, profile, instances with `shared_buffers`, budget and warm set, the buffer state, huge pages status, the WAL directory, `restart pending`; a link to the Warm-up page. Shown when enabled.
- **This server** (`ThisServerPage.vue`, `LocalSettingsPanel.vue`): the profile select beside the quota; the WAL directory (read-only, with a link to the move wizard for an administrator); the text of the 409 `memory_shares_present`.
- **Setup form** (`SetupPage.vue`): the profile (under "Advanced", default `balanced`), the WAL directory field (accepted now) with the check of `checkSetupMemory` (the reasons and warnings of section 17 and the huge-page figures of section 16), nothing blocking except an error of the WAL check.
- **Router and navigation**: one new route and one navigation entry, appended; the page is lazy-loaded.
- **Mock** (`web/src/mocks`): fixtures for every new operation, so the page is built and tested before the backend exists.

## 19. kingres-cli

Every REST operation of the phase has a command (the project requires it, ADR 0047 consequences; `coverage.go` makes a command or an explicit reason mandatory). Names follow `commands_ext.go`; `Async` for a task; `Confirm` for what restarts or stops.

| Command | Operation | Notes |
|---|---|---|
| `warmup show` | `getWarmup` | |
| `warmup enable`, `warmup disable` | `updateWarmupSettings` (`enabled`) | `--part manual\|auto-prewarm\|keeper\|advice\|profiles` switches one part; `disable` confirms |
| `warmup settings` | `getWarmupSettings` | |
| `warmup set KEY=VALUE...` | `updateWarmupSettings` | keys are the dotted names of section 6, `--server ID` for the per-server overrides (`setServerWarmupSettings`) |
| `warmup report [--refresh] [--exact]` | `getWarmupReport`, `refreshWarmupReport` | a table per server and instance |
| `warmup tables [--state S]` | `listWarmTables` | paged |
| `warmup table add DB/SCHEMA.TABLE [--no-indexes] [--toast] [--newest N] [--priority P] [--target PCT] [--standbys on\|off]` | `putWarmPolicy` | `--preview` calls `previewWarmPolicy` and writes nothing |
| `warmup table show`, `warmup table remove`, `warmup table adopt` | `getWarmPolicy`, `deleteWarmPolicy`, `adoptWarmPolicy` | `remove` and `adopt` confirm |
| `warmup run [--table T]... [--server ID]...` | `startWarmupRun` | `Async`; follows the task |
| `warmup runs`, `warmup run-show ID`, `warmup run-pause ID`, `warmup run-resume ID` | `listWarmupRuns`, `getWarmupRun`, `pauseWarmupRun`, `resumeWarmupRun` | cancel is `task cancel` |
| `warmup advice [--profile P] [--budget PCT] [--reset]`, `warmup advice-apply ADVICE-ID [--server ID]...` | `computeMemoryAdvice`, `applyMemoryAdvice` | the apply prints that nothing restarts and that `config restart` does |
| `warmup autoprewarm` | `getAutoPrewarm` | the library is added by `preload set` (existing); the command prints the exact `preload set` line |
| `warmup hosts [--refresh]` | `getHostReport`, `refreshHostReport` | |
| `server wal show ID`, `server wal move ID DIR [--acknowledge-downtime] [--no-precopy]` | `getWalDirectory`, `moveWalDirectory` | `Async`; confirms |
| `this-server settings --profile P ...` | `updateThisServerSettings` | existing command gets the flags |

The setup commands that exist get the same new fields (`--wal-directory`, `--memory-profile`). Tests: the golden-output tests of `commands_test.go` for every command against the mock server, the coverage test, the error mapping of the new codes, and the packaging check that the manual page and the shell completion list the commands (`packaging/build/man-pages.sh`).

## 20. Alerts, metrics, audit, roles

### Alerts (new `AlertKind` members; one open alert per kind and subject; raised and cleared by the keeper job, so none exists while the feature is off)

| Kind | Severity | Subject | Raised when | Cleared when |
|---|---|---|---|---|
| `warmTableBelowTarget` | warning | `table:<db>.<schema>.<table>\|server:<host>\|instance:<id>` | an exact reading shows the share below `targetPercent` for longer than `alerts.belowTargetMinutes` while the policy is not `waiting`, `overBudget` or `off` | the share is at the target, or the policy is paused or removed |
| `warmBudgetExceeded` | warning | `server:<host>\|instance:<id>` | a policy is `overBudget` on the instance after a pass | every policy fits |
| `warmupFailing` | warning | `server:<host>\|instance:<id>` | three consecutive failed passes of the instance | a pass succeeds |
| `walMoveIncomplete` | critical | `server:<host>\|instance:<id>` | a `wal-move.json` exists for an instance that is stopped, or the task is paused in a committed state | the instance runs on its final directory (or on the old one after a rollback) |

The existing `memoryPressure` is unchanged. A missing extension is not an alert but the state `failed` with `extension_missing` and the action of the page.

### Metrics (Prometheus text of `kingresd`, as `kingres_partition_actions_failed_total`; registered by `warmup.Service.Start`, so absent while off)

`kingres_warmup_policies{state}`, `kingres_warmup_resident_ratio{database,table,server,instance}`, `kingres_warmup_warm_set_bytes{server,instance}`, `kingres_warmup_budget_bytes{server,instance}`, `kingres_warmup_bytes_read_total{server,instance}`,
`kingres_warmup_chunks_total{outcome}`, `kingres_warmup_gave_way_seconds_total{reason}`, `kingres_warmup_pass_seconds` (summary), `kingres_warmup_buffercache_read_seconds{server,instance}`, `kingres_warmup_runs_total{trigger,state}`. The cardinality is policies times instances, bounded by the budget of what an administrator chose.
The time series of the page of metrics (`/metrics/query`, the ring buffer of the monitor) are **not** fed by the keeper in this design: the Warm-up page reads `warm_observed` and the Prometheus text is the series. **[Needs verification]** whether the monitor has an ingest call that a job of the leader may use (not read in this task); if it has, `resident_ratio` is added to it at the exact readings only, never at the 10-second sampler.

### Audit

Each operation that changes or runs something is in `AuditAction` by its operation id (section 7); `warmupKeeperPass` is a non-operation event written once per pass that read at least one block, with `{reason, instances, blocksRead}`; it is never written by an idle keeper. The audit event of a task-started operation carries the task id. No audit event or task text contains a value, a row or a message of PostgreSQL (the rule of `api/README.md`).

### Roles (rule 10; **[Recommendation]** of the architecture section, adopted here)

| Role | Allowed |
|---|---|
| `kingres_readonly` | every `GET`, `previewWarmPolicy`, the Prometheus text where it is allowed |
| `kingres_ops` | the above, `startWarmupRun`, `pauseWarmupRun`, `resumeWarmupRun`, `refreshWarmupReport`, `refreshHostReport`, `computeMemoryAdvice`, the task cancel |
| `kingres_admin` | the above, `updateWarmupSettings`, `setServerWarmupSettings`, `putWarmPolicy`, `deleteWarmPolicy`, `adoptWarmPolicy`, `applyMemoryAdvice`, `moveWalDirectory`, and the existing preload and configuration operations |

## 21. Upgrade and compatibility

**A cluster upgraded from 0.2.0.** The migration adds tables and nothing else; there is no `warmup` key, so the feature is off; no instance's managed settings change (the new fields `Profile`, `MemoryShareMB`, `WalRoot` are absent and mean `balanced`, no share, no root); the preload list is unchanged; the contract is additive, so the 0.2.0 console and `kingres-cli` keep working and show nothing of
the phase. Test 3.2 runs on a snapshot of 0.2.0. **[Needs verification]** (test U-1): that a 0.2.0 `kingresd` reads the managed settings file (`saveSettings` JSON) written by the new code when it has the new optional fields, in case of a downgrade; if it rejects unknown fields, the release notes say that a downgrade after a profile, a share or a WAL move is not supported.

**Mixed versions during a rolling upgrade.** The leader decides: the keeper job and every action of the phase check the version of every server (`kingres_cp.server.version`, the `versionMismatch` alert's source). While a server has an older version the keeper is dormant with the state "servers on different versions", `startWarmupRun`, `applyMemoryAdvice` and `moveWalDirectory` are refused with the existing 409 `server_requirement_missing`
naming the server, and the new internal calls are never sent to it (an older server answers 404 to an unknown call; the check prevents the call). A REST request that a newer follower forwards to an older leader that does not know the path gets the older leader's 404 `not_found`; the page treats it as "the manager leader is not yet upgraded".

**PostgreSQL 18 and 19.** One source for both (ADR 0023). This phase has no C code except the regenerated header, so there is no compat-header case. Everything that touches PostgreSQL is SQL that was read in both trees: the same functions and columns of `pg_prewarm`, the view `pg_buffercache` and the two summary functions (P9), `pg_inherits`, `pg_class`, `pg_statio_*`, `SHOW`, `postgres -C`, `initdb --waldir`, `pg_basebackup --waldir` (P13). The
differences that exist are 19's version 1.7 of `pg_buffercache` (not used beyond 1.6's surface) and the streaming of its view (cheaper in memory, P8), and 44 changed lines of `autoprewarm.c`. Every cluster test of section 23 runs on both majors; the tests T-A (autoprewarm) run on 19 explicitly because of those 44 lines.

**The REST contract** is additive (section 7); no operation of the 0.35.0 contract changes meaning; the new members of closed enums are tolerated by clients ("clients must tolerate kinds they do not know" for alerts; the console and CLI of this release know them).

## 22. Failure modes

| What goes wrong | What the system does |
|---|---|
| An instance is unreachable or restarting during a pass | The step waits (`waiting: instance restarting` or `unreachable`) up to `maxWaitMinutes`, then skips; no failure count for a restart or a down server (the monitor alerts) |
| `lock_timeout` on a relation (an `ALTER` waits for it, or holds it) | Outcome `locked`: the relation goes to the back of the queue with a growing delay; the loop goes on; after five refusals it is skipped for the pass |
| `statement_timeout` ends a chunk | The chunk is halved and tried again once; then `timeout` and the relation goes to the back of the queue; the controller keeps chunks short afterwards |
| The relation was dropped, detached, swapped or its file replaced | R3 or the error check says `changed`; the plan is made again; no failure |
| The table was renamed, dropped and made again, or the database was re-created | `tableMissing` / `tableChanged`: nothing is warmed; the console shows both; an administrator adopts or removes (section 5) |
| A table that is not warmable (an index method or access method that is refused, a view) | The policy is refused at `put`; a table that became one by SQL gives `failed` with `table_not_warmable` for it only |
| `pg_prewarm` or `pg_buffercache` is not installed in a database or on a node | 409 `extension_missing` at the start with the database named; in a pass: state `failed` for that table with the code and the action of the page; other tables go on |
| The buffer pool is full | Warming evicts by the normal clock sweep (it must; see rule 7 below); the budget limits how much of the pool the warm set can claim; an alert, no escalation |
| A policy no longer fits after growth or a move | `overBudget` and `warmBudgetExceeded`; not warmed; nothing evicted on purpose |
| A standby lags | Give way (rule 6): no chunk for that group until it is back, up to `maxWaitMinutes` |
| Failover or switchover of a group during a run | The group's steps give way (the failover task is in `giveWayKinds`); after it the event `promotion` or `start` plans again from R1 |
| The manager leader changes | Parent and children are claimed by the next leader and run their step again; a running slice at the old leader's server ends by its deadline (at most 5 s); state is in the rows, so nothing repeats beyond one slice; the keeper's job starts on the new leader after its margin |
| `kingresd` on a server dies during a slice | The slice call fails; the leader's step retries on the next poll and the server's work ends by itself (no orphan) |
| The system database is unavailable | The job and the tasks cannot read or write rows: the pass ends with an error (a normal failed pass of the scheduler, logged); no session is opened without a plan; nothing happens to users |
| An advice is applied and then the quota is refused by a server (`exceeds_memory`) | Refused in the check steps before any write step; nothing written anywhere |
| An advice becomes stale between the compute and the apply | 409 `advice_stale`; compute again |
| An override of a memory setting exists on the Configuration page | The advice marks the server `override_present`; the apply refuses (`memory_override_present`) and names the parameter and the page |
| The reload after the write fails on an instance | The file is written, the instance is not pending; the task step fails for that server; run it again (idempotent) |
| `max_worker_processes` is too low for the library | Refused at the check with the figures (`preload_worker_slots`); never silently started without the worker |
| A restart of the preload change does not bring an instance back | The existing rollback of `preload.update` puts the previous list back (`preload_rolled_back`) |
| The WAL directory is wrong at the setup | Refused with the reasons (section 17), nothing is created |
| The disk of the new WAL directory fills during a move | The copy step fails; the instance is started again from the old directory; partial files are removed; the task is paused (committed) and the alert `walMoveIncomplete` stays until the instance runs |
| `kingresd` or the machine dies between the steps of the link switch | The state file says what is missing; the instance does not start (guard) until the step finishes; the task resumes by itself (section 17) |
| The new WAL directory has the wrong SELinux label or owner | The start step fails; the rollback puts the old directory back; `wal_move_rolled_back`; the check step reports the label beforehand where it can |
| A standby of a synchronous group is stopped by the move | The group's commits wait until the primary stops waiting for it; the confirmation says so beforehand (**[Needs verification]** T-W5, how long) |
| Autoprewarm worker cannot be started (slots) | It is refused beforehand; if it happens anyway (a value changed by hand) the report shows `loaded` with `workerRunning` never true and the card says so |
| The host report cannot read a file (a container) | The item is `unknown` with the reason; nothing else is affected |
| The feature is switched off in the middle of a run | The run ends canceled within one chunk; nothing else is changed (rule 2) |

*Rule 7 and a full pool, stated plainly.* Reading a relation into a full buffer pool takes buffers from other pages by the ordinary replacement; `pg_prewarm` cannot avoid it (P3, P6). The design's promise is the smaller one that can be kept: no function that evicts is called, the warm set of an instance is bounded by the budget, and a table that does not fit is not warmed at all. The pages of other tables that are displaced are the ones the clock sweep chose; the measurement of task 21 (E5, E6) says how much that costs.

## 23. Test plan

All cluster tests run on **both majors (18 and 19)**; unit tests run once. Tests are named by the section and number used in the text. "Rule n" tests are the tests of task 23.

**Unit (Go, no PostgreSQL).** The settings snapshot and ranges (every setting of section 6, each bound, the conflict of `chunkStatementTimeoutMs` below `chunkTargetMillis`); rule 1 (3.1) with the recording dialer, engine and scheduler; the scheduler additions (`Gate`, `Reconcile`, `Running`: dormant job never runs, becomes active on reconcile, stops on switch off, survives a change of term); `giveWayKinds` exhaustive over `task.Definition` kinds (3.14); the budget arithmetic (selection by priority, whole policy in or out, the refusal figures, skip-and-continue); the advice arithmetic (a table of cases: one instance, three instances, a server over physical memory, over the shared fraction, a profile change, an override, a reset); the slice controller (halving and doubling, the floor of 32 blocks, the token bucket); the "newest N" parser (dates, timestamps with time zone, integers, default partition, multi-column refused); the plan signature; the statement list of rule 4 (`sqlcheck`) refuses anything else; `MemoryPlan` for the four profiles and the byte-for-byte test of `balanced` (15.1) and the source test (15.2); `walcheck` on a table of directories (relative, `..`, link, non-empty, not writable, same device, little space); the WAL state machine (every state and every crash point of the link switch, driven by a fake file system); the AST check of rule 3 (3.10); the role matrix of every operation (3.18); the audit rows (3.19); the problem codes of section 7; `ValidatePreload` with `pg_prewarm`, the rank uniqueness and the worker-slot rule; the mapping of an error of a chunk to its outcome (55P03, 57014, 40001, 22023, XX000, connection loss).

**Against PostgreSQL (the pg tests of `internal/ops` and `internal/warmup`, one instance per major).** R1 to R7 on a plain table, a partitioned table, a hash-over-range tree built the way `kingres_shard` builds it, a columnar table, an index and TOAST relations; R-2 (no relation lock taken by R2: the `pg_locks` of the session during the query); the chunk against a concurrent `ACCESS EXCLUSIVE` request (3.4) with timings; the outcomes `locked`, `timeout`, `changed` produced on purpose; T-P3 (usage counts), T-P14 (statio counters count our reads or not), T-C1 (columnar scan after a warm-up shows shared hits), T-P12 (`postgres -C` beside a running instance and with `-c shared_buffers`), T-A5 (the worker's `backend_type`), the allowed statements seen in `log_statement = all` (3.11).

**Cluster tests (`internal/clustertest`, three servers, replica count 1, both majors).**

| Test | What it shows |
|---|---|
| 3.2, 3.3 | Rule 1: off means nothing, also after an upgrade from 0.2.0 and after switching on and off |
| 3.4, 3.5, 3.6 | Rule 5: an `ALTER`, a `DROP`, a detach, a bucket move, a shadow swap, a rename during a warm-up of a large table, on a primary and on a standby |
| 3.7, 3.8 | Rule 2: switching off ends a run within one chunk and changes nothing else; each switch alone |
| 3.9 | Rule 3: apply an advice, ten minutes later nothing restarted, the pending list has the instances, `POST /config/restarts` restarts them in order |
| 3.11 | Rule 4: statements and statistics unchanged |
| 3.12, 3.13 | Rule 6: a bucket move, a rebalance, a failover, a table operation, an export, an import, a lagging standby: no chunk while each is unfinished; the operation is not delayed |
| 3.15 | Rule 7: the refusal with figures; a bucket arrives on a full node: `overBudget`, alert, no warming of what does not fit |
| 3.16 | Rule 8: failures stay inside (killed session, restarted instance, refused connection): users unaffected, alert, back-off |
| 3.17 | Rule 9: the figure equals a direct query; below target and the alert follow an eviction |
| 14.2, 14.3, T-P7, T-P4 | The automatic prewarm: after a restart on a primary and on a standby; after a promotion; a new standby from a base backup loads its primary's list; a restart after a crash; the load stops when the pool is full; the order with the keeper; a replay conflict on a standby is bounded |
| 5.1 | The oid of a table across `ALTER`, `VACUUM FULL`, `CLUSTER`, the online operations of `kingres_shard`; `tableChanged` after drop and create; adopt; the re-bind after `table.alter` |
| Run | A run brings each kind of table (hash, user-partitioned, reference, distributed schema, plain, time-partitioned with newest N, columnar, ledger) to its target on every instance, standby instances included, and the share read from `pg_buffercache` equals the target within the hysteresis |
| Leader | A change of the manager leader during a run and during a keeper pass: parent and children resume, nothing is done twice beyond one slice |
| Advice | A quota that the host cannot honour is refused before any write (a fake memory size); the `reset` path; the override path |
| Profile | A new server with each profile; a profile change applied to a running cluster and restarted; `balanced` on an upgraded server unchanged |
| Preload | `pg_prewarm` added, the order standbys first; the worker-slot refusal; removal; the rollback of a restart that fails |
| WAL setup | A wrong directory refused at the setup and at the join; a good one: `pg_wal` is a link on the primary and on a standby made by base backup; a rebuild of a standby; removal of a server removes the subdirectory and not the root |
| WAL move | The task on a server with two instances: the happy path with the cluster under a write load (the downtime measured); a kill of `kingresd` at every phase (the fault-injection points of the state machine); a full target disk; a wrong label (el9 image, T-W9); a failover requested during the move is refused; T-W5 (commit stall of a synchronous group when its standby stops); T-W6 (`pg_rewind` and the rebuild through the link) |
| Mixed versions | A cluster of the new and the previous build: the keeper dormant, the actions refused with `server_requirement_missing` |

**Console tests (Vitest and the mock server).** Every state of section 18 per tab (off, part off, loading, empty, error, unreachable, restart pending); the role gating (a reader sees no button; a `kingres_ops` user sees the run buttons and not the settings); the add-a-table dialog with the preview, the over-budget table and the disabled save; the adopt dialog with both identities; the advice dialog with a "cannot fit" server and its sentences; every confirmation that restarts or stops requires its check box; the settings form ranges; the table page and the server page cards appear only when enabled and make no request when off; the setup form with the WAL check. The router test for the new route. A visual check at phone width of the page.

**CLI tests.** Golden output of each command of section 19 against the mock server, in table and JSON forms; the coverage test (every operation has a command or a reason); the error codes; the confirmation prompts of the commands that restart or stop; `--help` text; the completion and manual-page generation lists them.

**Documentation checks.** The relative links of every changed file; the contract check (`check-contract.mjs`) and the lint; the generated files current (`go generate` leaves no diff).

## 24. Measurement plan (task 21)

The measurements come **before the defaults are fixed**; their results go into the work log and the settings table is updated in the same commit. They run on dedicated hardware with a recorded description (CPU, memory, disk type and its measured sequential and random read rate, kernel, huge pages state), on both majors, on a three-server cluster with replica count 1 unless stated. The workloads are written for this phase (a small harness of SQL scripts and a driver in `kingres/test`); they are shared in spirit with phase 17 (which measures the cluster as a whole, after 0.3.0) and the phase does not wait for it.

| # | Experiment | What is measured | What it settles |
|---|---|---|---|
| E1 | Reads of a cold and of a warm table: point reads by key and scans, a hash-distributed and a reference table, heap and columnar, tables of 0.25x, 0.5x and 1x of the pool | latency p50/p95/p99, throughput, `shared hit` ratio, disk reads | The benefit (the case for the feature) and which kinds gain least (columnar scans of few columns, T-C1) |
| E2 | Warm-up time and read rate at `readLimitMegabytesPerSecond` of 16, 64, 256, 1024 and unlimited, on the disk | seconds per GiB, disk utilisation, chunk duration distribution | `readLimit` default, `chunkBlocks` and `chunkTargetMillis` (the chunk at the limit takes about the target) |
| E3 | A running warm-up against a write load (`pgbench` write-heavy, durability `async` and `sync`) and against the lag of the standbys | tps and p99 of the writes with and without warm-up, `replay_lag`, `flush_lag`, `wal` stalls | The default limit and the lag rule; whether `sync` needs a lower limit |
| E4 | The cost of reading `pg_buffercache` at 1, 4, 16, 64 GiB of shared buffers: R5 and R6 | seconds, private memory of the session (18 and 19), effect on a concurrent read load (p99) | `bufferReadIntervalSeconds` default and its floor; whether R5 can be run in a window |
| E5 | How long a warm table stays warm under memory pressure with and without the keeper: a working set 1x, 1.5x, 3x of the pool | the share over time, passes, bytes re-read | The value of the keeper, the hysteresis, the interval, the usage-count effect (T-P3) |
| E6 | The profiles against each other: `balanced`, `cache`, `analytic`, a custom 50 percent, with the operating system cache cold and warm, on read-heavy, scan-heavy and mixed loads | throughput, p99, OS page cache size, double buffering | **The ratios of the profiles (decision M-d)**; whether `cache` pays |
| E7 | The delay a chunk causes: an `ALTER TABLE` and a `LOCK TABLE ... ACCESS EXCLUSIVE` while a warm-up runs, 1000 repetitions | the wait of the `ALTER`, of the statement behind it | The ceiling and `lockTimeoutMs` defaults; the figure for the guide |
| E8 | Autoprewarm: load time for pools of 1 to 64 GiB, with a list of full size, on primary and standby; the lock time per relation | seconds, locks | The guide's statement on restarts; `afterStartDelaySeconds` |
| E9 | The cheap loss detection (R7): false positives and false negatives against R5 over E5's runs | rates | `hysteresisPercent` default and whether R7 is worth it |
| E10 | A WAL move under a write load: the downtime per instance with and without pre-copy, for `pg_wal` of 1, 4, 16 GiB | seconds stopped | The pre-copy default, the free-space rule, the figure shown in the confirmation |

**How the results set the defaults.** The read limit is the highest value of E2 at which E3 shows a p99 rise of at most 5 percent and a standby lag below `maxStandbyLagBytes`; `chunkBlocks` is the number of blocks that take `chunkTargetMillis` at that limit; the exact-reading interval is the shortest at which E4's cost is under 0.1 percent of one core of the instance and causes no p99 rise; the hysteresis is the value
at which E9 has no more than 5 percent false negatives; the profile ratios are the ones that E6 shows pay without loss in the other cases, and if `cache` does not pay it is removed or documented as such: **the owner decides M-d on these figures**. The defaults of this document stay marked "starting value" until then.

## 25. Build order

Each step ends with its tests passing on both majors (the "Test only what changed" rule: after a fix only what it touches is retested), a commit with documents updated, and the wiki after the push. **Steps that can be built side by side** are marked `||`.

| # | Step | Delivers | Verified by | Depends on |
|---|---|---|---|---|
| 1 | **The contract** (section 7) into `openapi.yaml` as one revision, the generated types of the console (`schema.d.ts`), the mock fixtures, the problem codes, the new enum members, the CLI commands as stubs for the coverage test | A reviewed contract and a console and CLI that can be built against the mock | `check-contract.mjs`, lint, `go build`, the console type check | the review of this document |
| 2 `||` | **System database and settings**: the migration, the stores (memory and PG), the `warmup` settings document and `Snapshot`, the switches, `requirePart`, the scheduler's `Gate`/`Reconcile`/`Running`, the dialer that refuses when off | Rule 1 in code, with 3.1 | unit tests, the migration test of both stores | 1 |
| 3 `||` | **Memory formula in one place** (`MemoryPlan`, profiles, the new `ManagedSettings` fields, setup and join plumbing of `profile`) | `balanced` byte for byte; new servers can choose a profile | 15.1, 15.2, the setup tests | 1 |
| 4 `||` | **The registry entry, the generated files, the worker-slot check** | `pg_prewarm` is a preload library; the slot rule | 14.1, the registry tests, the `kingres_shard` build and its registry tests on both majors | 1; the line of work on `contrib/kingres_shard` is free |
| 5 `||` | **The host report and the root script**; `checkSetupMemory` | Section 16 | the unit tests, the script's tests in a container, T-P12 | 1 |
| 6 | **`warmup/local`**: R1 to R7, the chunk, the slice, the stop flag, the internal calls | The server side of everything | the pg tests of section 23, 3.4 on one instance, 3.11, R-2, T-P3, T-P4, T-P14, T-C1 | 2 |
| 7 | **Policies, binding, budget, report, preview** (REST) | Tasks 4, 7, 11, 16, 17 without a keeper | 5.1, 3.15, 3.17 (manual reading) | 2, 6 |
| 8 | **The tasks `memory.run` and `memory.warm`, the supervisor, give-way, the manual run, pause and resume** | Task 6 | 3.5 to 3.8, 3.12, 3.13, Run, Leader | 6, 7 |
| 9 | **The keeper** (job, events, back-off, alerts, metrics) | Tasks 12 to 15, 17 | the keeper cluster tests, 3.16, 3.3 | 8 |
| 10 | **Advice and apply** (`memory.apply`, `POST /memory/apply`, overrides, the reload, `memory_shares_present`) | Task 5 and 18's apply | Advice, Profile, 3.9 | 3, 6, 7 |
| 11 | **Automatic prewarm in the page and the order with the keeper** | Part 2 end to end | 14.2, 14.3, T-P7, T-A5, Preload | 4, 9 |
| 12 `||` | **The console and the CLI**, each tab as its backend lands (they start at step 1 against the mock) | Task 22 | the console and CLI tests | 1, then each step |
| 13 | **The WAL directory at the setup and the join**, `--waldir` for `initdb` and `pg_basebackup`, removal and the disk report | Task 20 without the move | WAL setup | 1, 3 |
| 14 | **Measurements** (E1 to E10) and the defaults; the owner's M-d | Task 21; the table of section 6 updated | the work log with the figures | 8, 9, 10 |
| 15 | **Documentation**: the guide page on memory, `limitations.md`, the release notes, the wiki; `docs/dev/testing.md` for the new tests | Task 24 | the link check | all |
| 16 | **The WAL move (`wal.move`)**, **last** (M8) | Task 20's move | WAL move (including the fault points) | 13 and a stable rest |

Steps 2, 3, 4 and 5 are independent and can be built at the same time by different writers; 6 follows 2; 7 and 8 are sequential; 10 can run beside 8 and 9; 12 runs through the whole.

### Taking turns with phase 19

Phase 19 is built by another session for the same release 0.3.0 and touches the same parts. The shared, serial resources and the rule for each:

| Resource | Rule |
|---|---|
| REST contract revision | One revision per merge. Whoever merges first takes the next number (0.36.0); the other rebases onto it and takes the following one (0.37.0). Each side adds only its own paths and schemas, and appends to the enums (`TaskKind`, `AlertKind`, `AuditAction`) at the end. The generated `schema.d.ts` is regenerated after each rebase, never merged by hand |
| System database migration | The same: the next free number at the merge (0047 to the first, 0048 to the second); a migration is rebased by renaming its file and nothing else |
| `internal/internalapi/internalapi.go` and `internal-api.md` | Each adds its own block of calls at the end of the table; no existing line is edited |
| `internal/ops/fanout.go` (`ApplyLocal`) | This phase adds **no** kind (section 8), so there is no conflict to resolve there |
| `internal/ops/ext_preload.go` | This phase adds `memory.apply` to the `ActiveFor` list and `wal.move` to `preloadHazardKinds`, one line each, and the worker-slot check; phase 19's package-install kinds go to the same lists: the two lines are merged by hand at the rebase |
| `kingres/extensions/extensions.yaml` and the generated files | This phase edits the `pg_prewarm` entry only; the generated files are regenerated (never merged) after each rebase |
| `web/src/router/index.ts`, the navigation component, `ServerDetailPage.vue`, `ExtensionsPage.vue` | New route and navigation entry appended; both phases edit `ServerDetailPage.vue` (a new card each), so the cards are separate components and the page gets one line each |
| `internal/cli/commands*.go` | Each phase has its own new file of commands; the registry that lists them gets one line each |
| `contrib/kingres_shard` | The header of the generated registry (step 4) is the only change of this phase; it takes its turn with any other line of work on the extension (the rule of ADR 0047) |
| The work log and the wiki | Each session adds its own entry; the entries are merged in date order |

Each side announces in the work log the revision and migration numbers it takes before it merges, and after a merge the other runs only the tests that the rebase touched.

## 26. Open points

### Needs the owner's decision (each with the recommendation and the alternative)

| # | Question | Recommendation | Alternative |
|---|---|---|---|
| O1 | How the keeper is "no job" while off (rule 1) | A dormant job: the scheduler gains `Gate`, `Reconcile`, `Running`; no goroutine and no timer while off | Register the job always and let it return at once when off (no code change in the scheduler; one timer and an in-memory test per tick, **which is a job running**, so rule 1 would hold in spirit only) |
| O2 | Whether the host report and the WAL move are under the master switch | Yes: while off they answer 409 `warmup_disabled`; only the setup field of the WAL directory is exempt | Always available (they start nothing by themselves), at the price of a weaker reading of rule 1 |
| O3 | How an applied advice becomes "restart pending" | Write the managed file and **reload**, so that `config.restart` finds the instance (the price: `effective_cache_size`, `maintenance_work_mem` and `work_mem` take effect before the restart) | No reload and a new source of pending instances in `config.restart` (a change in phase 13's code and tests) |
| O4 | The worker-slot rule and the order of the two restarts | A refusal for a library that the change adds (a warning for the others); the page offers one restart for `max_worker_processes` and the library | A warning only (a server that cannot register the worker runs without the automatic prewarm, silently) |
| O5 | Parent task with a child per server | Parent `memory.run` and a child `memory.warm` per server, so servers warm in parallel and can be seen and cancelled one by one | One task with a step per server, run one after another (simpler, N times slower on N servers) |
| O6 | A manual run while the keeper's run is unfinished | The manual start cancels the keeper's run and starts | Refuse with `warmup_run_in_progress` until it ends |
| O7 | Recognising a table: the oid on the map group primary; no automatic adoption even when the columns are the same | As designed (section 5) | Adopt automatically when the signature is equal (fewer clicks, risk of warming a table that is a different thing with the same shape) |
| O8 | Refuse an unlogged table for a policy | Yes | Accept it (it is warmed and lost at a crash) |
| O9 | The read limit counts the blocks asked, not the blocks read from disk | Yes (safe, simple; a mostly warm table is re-read slower than the disk could) | Count the reads from the statistics (faster re-warm; depends on P14) |
| O10 | The order inside a policy: indexes, then heap, then TOAST; newest partition first | Yes | Heap first |
| O11 | "Newest N" only for a range partitioning on one column of a date, timestamp or integer type | Yes, refuse otherwise (`newest_not_supported`) | Order by the name or by the oid of the partition (wrong for a table that is not created in order) |
| O12 | The order of instances on a server: standbys first | Yes (tie-break; section 12) | Primaries first |
| O13 | The division of a server's memory among its instances (`MemoryShareMB`), `osReservePercent` 10 and `maxSharedFractionOfPhysical` 40 | As designed; `balanced` unchanged for a server without shares | Keep the quota per instance everywhere (K2) and make the advice raise the quota only (a server with `k` instances then multiplies the advice by `k`) |
| O14 | Installing `pg_prewarm` and `pg_buffercache` in a user database | Not automatic: the first run or policy on a database that lacks them answers `extension_missing` and the page offers the two registry installs in one click (an administrator's consent to objects in a user database); `pg_buffercache` is read once per instance from any database that has it | Install them when the feature is switched on for a database without asking (the architecture's wording of task 3) |
| O15 | New settings beyond the architecture table: `chunkTargetMillis`, `chunkStatementTimeoutMs`, `maxWaitMinutes`, `keeper.afterStartDelaySeconds`, `keeper.hysteresisPercent`, `keeper.maxFailureBackoffMinutes`, `keeper.probeSeconds`, `keeper.maxPassMinutes`, `runRetentionDays`, `budget.maxSharedFractionOfPhysical`, `budget.osReservePercent` | Accept (rule 5 and 6 need them, M5 asks for every limit to be a setting) | Fix them as constants |
| O16 | The four new alert kinds and the `warmupKeeperPass` audit event | Accept | Fewer kinds |
| O17 | The WAL move: pre-copy on by default, a refusal below `1.25 x` the WAL size of free space, a minimum of 2 GiB at the setup | Yes | No pre-copy (longer stop) |
| O18 | The contract and migration numbers (section 25) | The next free at the merge | Reserve numbers now |
| O19 | A policy is in or out as a whole (no partial warming of a table) | Yes | Warm a prefix of the relations by the order of section 10.7 up to the budget |

### Needs verification (each names the test that settles it; none is presented as fact above)

P3 the usage count of an already resident block under `pg_prewarm` (T-P3); P4 the replay conflict on a standby (T-P4); P7 the base backup copies `autoprewarm.blocks` (T-P7); P12 `postgres -C` beside a running instance and the planned figure (T-P12), and the margin of the setup estimate (T-P12b); P14 whether our own reads count in the `statio` counters (T-P14); K13 the columnar scan after a warm-up (T-C1); R2 no relation lock taken by the tree query (R-2); the oid kept by plain `ALTER`/rewrites and changed only by the listed online operations (5.1); the registry accepts a preload entry with `needsPreload: false` (14.1); the autoprewarm worker's `backend_type` (T-A5); the autoprewarm behaviour on 19 (T-A); a 0.2.0 `kingresd` reading new optional fields of the managed settings (U-1); the packaged path of the root script and the readability of `/proc`/`/sys` in containers and on the distributions; the caller of `serverinfo.Resources` for the `wal` purpose; whether the monitor has an ingest call for series; the SELinux label of a new WAL directory (T-W9); the stall of a synchronous group when its standby stops (T-W5); `pg_rewind` and a standby rebuild through the link (T-W6); the thresholds of the host report (transparent huge pages, swappiness) by task 21.

### In the requirements, said plainly

1. **Rule 5 cannot be met in the literal words.** No statement waits behind a chunk for more than the chunk itself (a ceiling of one second by default, typically a quarter of that); a pure "never" would need warming without a lock, which PostgreSQL does not offer. The design makes the wait bounded, measured and small, and says so (section 3).
2. **Rule 7, "never evicts anything on purpose",** holds for the functions called, not for the effect: reading into a full pool displaces other pages (section 22).
3. **Rule 1 and the scheduler:** the scheduler as it is cannot start a job after `Run`, so "starts no job" needs the small scheduler change of O1.
4. **Rule 3 and "restart pending":** the existing restart task sees only instances that PostgreSQL itself marks pending, which needs a reload, which applies part of a memory change early (O3).
5. **The memory quota is per instance today (K2)**, not per server, so "a server divides its memory among its instances" is not what the product does now; the design adds the division and keeps today's values for servers that do not use it.
6. **The architecture section's remark that the registry counts worker slots is not true of the code** (K6): no code reads `workerSlots`.

## 27. Differences from the architecture section

Corrections made in `architecture.md` (the reading of the code showed the sentence to be wrong), and decisions of this design that go beyond or differ from the section.

| Where | What the section said | What the code says | What was done |
|---|---|---|---|
| "What exists today", first bullet | The memory quota of a server sets `shared_buffers` to a quarter of the quota | Every instance of the server, standby instances included, gets that quarter (K2); the quota is per instance in effect | corrected in the section, with the design linked |
| Task 9 | The check counts the worker slots "as the registry does for `pg_cron`" | The registry records `workerSlots` and no code counts it (K6) | corrected; the design adds the check (section 14) |
| Task 20 | The checks of the log directory include "empty" | `validateDirectoryPath` and `checkDirectory` test an absolute clean path, existence, directory and writability (K15); "empty" is new, and is `initdb`'s rule (P13) | corrected |
| Task 3 | `pg_buffercache` is needed in each database to name its relations | The view is instance-wide (P8); one read per instance from any database that has the extension serves all databases | not a statement of fact; the design differs (O14) |
| Task 6 | "one durable task with a step per server" | The engine runs steps in sequence | the design uses a parent task with a step per server that waits for a child task per server, so the servers work in parallel (O5) |
| Task 13 | The events start a pass | There is no event hook in the control plane; the events are found by a probe at each tick (section 12) | design decision; the delay is the probe interval |
| Task 16 | "warms by the order of priority up to the budget" | Whole policies | design decision (O19) |
| Task 15 | "Ledger tables and their history tables are ordinary tables" | Confirmed (K13) | no change |
| Settings table | 16 settings | The design adds those of O15 | listed for the owner |
