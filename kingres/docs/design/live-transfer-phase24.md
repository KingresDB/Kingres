<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Live transfer of a database, in and out: design of phase 24

Status: written 2026-11-29 and revised the same day after an independent review (three blockers, eight major and eleven minor findings, all checked against the source; the changes are marked "review B1" and so on); **awaiting the owner's review**; nothing of it is built. It implements the requirements of the section "Phase 24: live
transfer of a database, in and out" of [architecture.md](../architecture.md) (the tasks 1 to 12 and the open decisions T-a to T-f) and adds the open
decisions T-g and T-h that the facts below make necessary. What is marked **[Recommendation]** is a proposal that needs the owner's decision (collected in
"Open points"); what is marked **[Needs verification]** was not settled by reading and names the test that settles it. The contract revision is written
as **0.NN.0** and the migration as **00NN**: the numbers are taken at the merge (section "Build order", "Taking turns with other phases"). Every number
of a default is provisional until the measurements of section "Measurement plan".

The phase builds on the data transfer of phase 14 ([data-export-import.md](data-export-import.md), [ADR 0027](../adr/0027-transfers-are-staged-encrypted-files-run-as-the-requesting-role.md),
[ADR 0028](../adr/0028-ledger-tables-are-carried-as-data-and-restart-their-chain.md)), on the bucket moves of
[`contrib/kingres_shard/README.md`](../../../contrib/kingres_shard/README.md) (the only logical replication the product runs today), on the task engine and
the scheduler of the manager leader, and on the network rules of the control plane. It does not change PostgreSQL ([ADR 0001](../adr/0001-thin-fork-with-extensions.md)).

## Sources read

| Source | What it settled |
|---|---|
| `src/backend/replication/logical/worker.c`, `relation.c`, `tablesync.c`, `src/backend/catalog/pg_subscription.c`, `src/include/catalog/pg_subscription.h` | What an apply worker does with a change for a partitioned table (executor, no planner), as which role it runs, how it finds its target table and what it does when the table was replaced, the form of the initial `COPY`, where the connection string is stored |
| `src/backend/commands/publicationcmds.c`, `subscriptioncmds.c`, `src/backend/replication/pgoutput/pgoutput.c`, `src/include/replication/logicalproto.h` | Row filters, column lists, `publish_via_partition_root`, the options of a subscription, the protocol versions |
| `src/backend/replication/logical/slotsync.c`, `src/backend/replication/slot.c`, `walsender.c`, `src/backend/utils/misc/guc_tables.c`, `src/include/catalog/pg_proc.dat` (and the 19 variants by `git show origin/kingres-19:<path>`: `logicalctl.c`, `sequencesync.c`, `subscriptioncmds.c`) | What a slot needs to follow a failover, the walsender timeout, `idle_replication_slot_timeout`, `max_slot_wal_keep_size`, what differs on 19 (dynamic logical decoding, replication of sequences) |
| `src/backend/executor/execReplication.c` | What a publication does to a writer of a table without a replica identity |
| `contrib/kingres_shard/src/planner.c`, `row_router.c`, `fanout.c`, `kingres_shard.c`, `recovery.c`, `node_conn.c`, `forward_auth.c`, `hashing.c`, `bucket_move.c`, `kingres_shard--0.10.sql`, `README.md` | The hooks, the places where a write to a distributed table is refused for a replica session, `kingres_shard.enable_routing`, the names and options of the publication, slot and subscription of a bucket move, the guards on a published table, `create_restore_point`, the online table operations |
| `kingres/control-plane/internal/instance/render.go`, `manager.go`, `managed.go`, `internal/ops/network.go`, `internal/api/network.go`, `internal/clientproxy/destination.go`, `internal/standby/agent_ops.go`, `internal/pgconfig/policy.go` | How `pg_hba.conf` is generated and how the network rules are stored and applied, what the client entry point reaches, how a standby is connected (no database name), the floors of slots and senders |
| `internal/task/task.go`, `internal/scheduler/scheduler.go`, `cmd/kingresd/internal.go`, `internal/sysdb/migrations/0016`, `0041`, `0042`, `0045`, `0046` | Steps, subjects, `RunNow`, `SubmitHeld`, pause and skip, `Committed`, the jobs of the leader, the exclusion triggers and the last code used (KX009), the table of staged files |
| `internal/ledgeranchor/creds.go`, `credsync.go`, `egress.go`, `internal/staging/keys.go`, `internal/ops/dbexport_dump.go`, `internal/transfer/settings.go`, `internal/httpapi/transfer_relay.go`, `internal/extguard/extguard.go` | How the project stores credentials for other systems, how it limits outgoing connections, how `pg_dump` is run with a password file, the settings and the gate of phase 14, the schema trust check |
| `kingres/docs/design/data-export-import.md`, `adr/0027`, `adr/0028`, `kingres/extensions/extensions.yaml`, `kingres/api/openapi.yaml` 0.35.0, `internal/cli/`, `kingres/web/src/router/index.ts`, `kingres/docs/design/memory-warmup-phase20.md` | What the import refuses, the private database and its rename (V8), the ledger rules, the refusal of `postgres_fdw` and `dblink`, the conventions of the contract, how a command and a page are added, the shape of a design |

## Contents

1. Scope, decisions, what the phase does not do
2. Facts checked
3. The rules: mechanism and test
4. The choice of method: T-a, T-b
5. Pieces and where they live
6. Data model (system database)
7. Settings
8. REST contract draft
9. Internal API
10. Tasks and the keeper
11. The incoming transfer
12. The outgoing transfer
13. The shape checks
14. Connections, TLS, credentials and access rules
15. Cluster operations, failover, upgrade and leader change
16. Console
17. kingres-cli
18. Alerts, metrics, audit, roles
19. Upgrade and compatibility
20. Failure modes
21. Test plan
22. Measurement plan
23. Build order
24. Open points
25. Differences from the architecture section

## 1. Scope, decisions, what the phase does not do

**What it delivers.** Two directions of a live copy of one database, each a guided procedure of the console and of `kingres-cli`, off until an administrator
switches `liveTransfer.enabled` on:

- **In.** KingresDB connects to another PostgreSQL (the source), reads one database and rebuilds it as a new database of the cluster: structure first,
  then the rows, then the changes that happen on the source, until the administrator cuts over. The source gets nothing but a publication and a slot, both
  removed when the transfer ends or is abandoned.
- **Out.** Another PostgreSQL (the target) receives one database of the cluster live: one publication and one slot per shard group, the access rules and a role
  that may replicate only what is published, the statements the target runs (pull) or `kingresd` runs on the target (push), a consistent cutover.

**Decisions it implements** (the ids are those of the architecture section):

| # | Decision | Where |
|---|---|---|
| T-a | The method of an incoming transfer into distributed tables: this design lays out three methods and **recommends the applier of the control plane (M2)**, subject to the throughput spike S1 | section 4 |
| T-b | Pull, push or both for the outgoing transfer: **pull first**, push designed, built second | sections 4, 12 |
| T-c | The versions of the other side: the majors that the PostgreSQL project still maintains, with a floor stated per direction | sections 11, 12, 24 |
| T-d | Structure changes on the source: detected and reported, the source is never required to freeze | sections 11, 12 |
| T-e | User publications and subscriptions: not restricted; observed and alerted | sections 15, 24 |
| T-f | The release | section 24 |
| T-g | **New.** Whether the slots of an outgoing transfer follow a failover (a cluster setting that changes the settings of the standbys) | sections 15, 24 |
| T-h | **New.** What an outgoing transfer does to bucket moves and rebalances | sections 15, 24 |
| T-i | **New.** Whether a `REPLICATION` credential that can drop, advance and create any slot of the group may be handed to another server's administrator | sections 18, 24 |
| T-j | **New, conditional on V4.** Whether the structure of an incoming database may run as the service role if the router does not carry `SET ROLE` | sections 11, 24 |

**What it does not do.**

- It does not reopen phase 15: `postgres_fdw` and `dblink` stay refused ([extensions.yaml](../../extensions/extensions.yaml), reason "reach other servers around the
  router"). A transfer is a task of an administrator with connections of its own, made by `kingresd`; no SQL of any role can make the cluster connect anywhere.
- It does not carry changes of structure, roles, grants, large objects, functions, triggers or the history of a ledger (section 13).
- It does not give a global snapshot: during the stream the target of an outgoing transfer is consistent per shard group, not across groups (rule R6).
- It is not a backup (phase 22 answers B-d: a copy that is left running is the outgoing transfer of this phase, and phase 22 has no such repository).
- It does not change PostgreSQL, install an extension on the source, or write anything on the source except one publication and one slot (rule R2).
- It does not read the distribution of an incoming database from a catalog of the source: the source is any PostgreSQL, and the distribution is chosen by the
  assistant (section 11). A KingresDB on the other side is just a PostgreSQL of a supported version, whose distributed tables are seen as the plain tables
  the export of phase 14 also makes of them.
- It does not replace the import and export of phase 14, which stay as they are (files, closed archives, no connection to another server).

**What this narrows from the owner's request** (both directions, live), said before anything else, with what the owner gains and loses:

- **In.** The source must run `wal_level = logical` (a restart of the source, which the transfer never asks for), a role with `REPLICATION`, and either ownership of the tables or a publication made by the source's own administrator. Refused: tables without a key (unless excluded or declared append-only), functions, triggers, rules, row-level security, large objects (unless acknowledged lost), unlogged tables, columnar tables with updates. An interrupted copy restarts per table; any structure change on the source restarts the whole transfer; a failover of the source restarts it unless the source made a failover slot. The owner **gains** a transfer that never touches the source beyond one publication and one slot, and that works for tables of every kind; **loses** a hands-off migration of an arbitrary database.
- **Out.** Delivered as **pull**: the other server's administrator creates the structure and one subscription per shard group and runs the sequences and the comparison; the target is consistent only at a cut; `TRUNCATE` and changes of structure are not carried; a failover of a group ends the transfer unless T-g is on; manual moves and rebalances of the database are refused while it runs (T-h); the credential handed to the target is a `REPLICATION` role that PostgreSQL cannot narrow (section 18, T-i). Push (KingresDB sets everything up) is second. The owner **gains** an outgoing path that needs no credential of the other server; **loses** the one-click, fully verified move until push exists.
- **Both.** "Live" means a stream with a manual, confirmed cutover; it is not a seamless switch of the application, which must stop its writers at the cutover.

## 2. Facts checked

### PostgreSQL (18.7 in this tree; the 19 variant read with `git show origin/kingres-19:<path>`)

| # | Statement | Source |
|---|---|---|
| P1 | The apply worker runs with `session_replication_role = replica`, set at its start with source `PGC_S_OVERRIDE` | `worker.c:4702` (`InitializeLogRepWorker`) |
| P2 | The apply worker does not plan a statement. An insert builds an executor state by hand (`create_edata_for_relation`), and for a partitioned table calls `ExecSetupPartitionTupleRouting` and `ExecFindPartition` on the node's own partitions; a row with no partition on this node is an error of the worker | `worker.c:2405-2480` (`apply_handle_insert`), `worker.c:3004-3060` (`apply_handle_tuple_routing`), `worker.c:640-690` |
| P3 | The initial copy of a table (tablesync worker) is `COPY (SELECT cols FROM [ONLY] t [WHERE filters]) TO STDOUT` on the publisher for anything but a plain table without row filter, which is `COPY t (cols) TO STDOUT`; the rows are read into the subscriber's table by `BeginCopyFrom` and `CopyFrom`, which for a partitioned target route in the executor | `tablesync.c:1171-1220`, `tablesync.c:1271-1280` |
| P4 | The subscriber finds its table **by name** when the relation is opened or its cache entry is invalidated (`RangeVarGetRelid`), and keeps the state `ready` of the entry as long as the worker lives; a worker that starts again asks `pg_subscription_rel` by the OID of the table, which is `SUBREL_STATE_UNKNOWN` for a table that replaced the old one, and the apply worker ignores the changes of a table that is not `ready` | `relation.c:349-420`, `relation.c:492-496`, `pg_subscription.c:384-410`, `worker.c:460-483` (`should_apply_changes_for_rel`) |
| P5 | A row filter may use columns, constants, built-in operators, built-in types and collations and **immutable built-in functions**; no user-defined function or operator. A filter on a partitioned table needs `publish_via_partition_root = true` | `publicationcmds.c:585-682`, `publicationcmds.c:731-733` |
| P6 | With `publish_via_partition_root = true` the changes of a partition are published under the identity of the topmost ancestor that the publication names; with `false` under the identity of the partition itself, and a publication that names the root publishes nothing for it | `pgoutput.c:2205-2250` |
| P7 | A publication that publishes updates or deletes makes `UPDATE` and `DELETE` of a table **without a replica identity fail for the writer** ("cannot update table ... because it does not have a replica identity and publishes updates") | `execReplication.c:935` |
| P8 | The connection string of a subscription is stored in `pg_subscription.subconninfo`, in clear, readable by superusers only; it is written to the WAL and so to every standby and every physical backup | `pg_subscription.h:39`, `pg_subscription.h:83` |
| P9 | A slot follows a failover only if it was created with `failover = true` (the fifth argument of `pg_create_logical_replication_slot`, or the option `failover` of the subscription that creates it); the standby then needs `sync_replication_slots = on`, `hot_standby_feedback = on`, `primary_slot_name` and a database name in `primary_conninfo`; the primary should list the physical slots of its standbys in `synchronized_standby_slots`, so that the logical walsender does not send a change that a standby has not received | `slotsync.c:1056-1080`, `slotsync.c:1091-1140`, `slot.c:86-170`, `walsender.c:1755`, `subscriptioncmds.c:302-308`, `698`, `810`, `pg_proc.dat:11474-11480`; the same on 19 (`subscriptioncmds.c:335-342`, `pg_proc.dat:11629-11637`) |
| P10 | `wal_sender_timeout` is 60 s; the logical walsender sends a keepalive after half of it when it is waiting; the slot's `confirmed_flush_lsn` moves on the subscriber's feedback. `max_slot_wal_keep_size` (default unlimited) and `idle_replication_slot_timeout` (18 and 19, default 0 = never) are the only limits on the WAL that a slot holds | `walsender.c:128`, `walsender.c:1624-1652`, `guc_tables.c:3093-3123` |
| P11 | The protocol of `pgoutput` has versions 1 (changes of committed transactions), 2 (streaming of large transactions in progress), 3 (two-phase), 4 (parallel apply); a client asks for a version with the option `proto_version` | `logicalproto.h:40-43` |
| P12 | **19 only.** Logical decoding can be switched on by the existence of a logical slot while `wal_level = replica` (`logicalctl.c`); sequences are replicated by `CREATE PUBLICATION ... FOR ALL SEQUENCES` and `ALTER SUBSCRIPTION ... REFRESH SEQUENCES` (a sequence sync worker); a subscription may name a foreign server (`SERVER`) and has `retain_dead_tuples` and `max_retention_duration`. None of it is on 18 | `git show origin/kingres-19:src/backend/replication/logical/logicalctl.c`, `sequencesync.c`, `src/backend/commands/subscriptioncmds.c` |
| P13 | `CREATE PUBLICATION ... FOR TABLE` is done by the owner of the tables; `FOR ALL TABLES` (and on 19 `ALL SEQUENCES`) needs a superuser; a role that makes a replication connection needs `REPLICATION` (or is a superuser) and `LOGIN`. For a **logical** (database) walsender `pg_hba.conf` is matched on the database name and `all`; only a physical walsender matches the keyword `replication` (`hba.c:1001-1010`); so the node rules `hostssl all all <cidr> cert` already admit the slot-sync worker of a standby (it is a database walsender) and no rule change is needed for T-g (test V8 confirms the whole rule end to end) | `publicationcmds.c` (19: "must be superuser to create a FOR ALL TABLES or ALL SEQUENCES publication") |

### KingresDB (this tree)

| # | Statement | Source |
|---|---|---|
| K1 | The router sits in the **planner hook** (`planner_hook`, with `set_rel_pathlist_hook`, `create_upper_paths_hook`, `ExecutorStart_hook` and `ProcessUtility_hook`); the hook does nothing when `kingres_shard.enable_routing` is off. A write that names a bucket partition is refused **in the planner** ("cannot write a bucket partition of a distributed table directly") | `planner.c:123-176`, `planner.c:3716-3772` (the pass-through at `3771`), `planner.c:2870-2935`, `fanout.c:189` |
| K2 | `kingres_shard.enable_routing` is `PGC_SUSET`: with it off a `SELECT` of a distributed table reads **the local partitions only** and a `TRUNCATE` clears the node only | `kingres_shard.c:181-187`, README line 1080 |
| K3 | A write to a distributed table that spans several shard groups, and any write to a reference table, is **refused while `session_replication_role` is not `origin`** (S6-04), in the planner and in the row router. So the apply worker (P1) cannot write through the router even if it were planned; and a session of the control plane that writes through the router runs with `origin` | `fanout.c:316-341`, `fanout.c:472`, `fanout.c:716`, `row_router.c:674`, `row_router.c:1053`, `recovery.c:1485-1515`, README lines 1432 and 2688 |
| K4 | A distributed table is a hash-partitioned parent on **every** node and a bucket partition `<table>_bNNNN` on the group that owns the bucket only; the bucket is `compute_partition_hash_value(key) % bucket_count`, the value PostgreSQL itself computes for `PARTITION BY HASH`; the parent has no partition for a bucket of another group | `hashing.c:1-12`, README lines 60-80, 600-625, 844-846 |
| K5 | Reference tables are whole on every node and every write to one is run on every node by the router; a table of a distributed schema (phase 11) is held by one group, the others hold an empty shell that no plan may read | README lines 73-80, 2535-2556, `planner.c` (`check_plan_schema_shells`) |
| K6 | The router reads a bucket partition named directly "as it is, the rows of that bucket on this node", and `COPY <distributed table> TO` is run as `COPY (SELECT ...) TO` through the router across all groups | README lines 1394-1395, data-export-import.md F9 |
| K7 | A bucket move makes **its own** publication, slot and subscription named `ks_move_<id>`, in this shape: a publication on the bucket partitions and a marker table with `publish = 'insert, update, delete, truncate'` and `publish_via_partition_root = false`; a slot created by a function on the source; a subscription with `connect = true, create_slot = false, copy_data = true, synchronous_commit = 'local', streaming = 'off', binary = false, origin = 'any', disable_on_error = false`; the target copies into standalone tables that are attached at the switch. The move proves it is level by a marker row, not by the slot position | `kingres_shard--0.10.sql:1731-1792`, `2385-2430`, README lines 2890-2935 |
| K8 | The slot of a bucket move **does not survive a failover** of its source; a move whose source primary is replaced is undone. The standbys of KingresDB are connected with a physical `primary_conninfo` **without a database name** (`ReplicationConninfo(..., "")`), `primary_slot_name` and `synchronous_standby_names` are managed, and no code sets `sync_replication_slots`, `hot_standby_feedback` or `synchronized_standby_slots` | README lines 3148-3150, `internal/standby/agent_ops.go:69`, `internal/instance/managed.go:60-100` |
| K9 | A publication that publishes a table makes `table_change_report` refuse every table operation on it with the blocker `dependent_object` ("publication ... publishes the table"), and a publication that includes a distributed schema or one of its tables is refused for the schema. `check_cluster()` reports leftover objects of **moves** only (names matching `^ks_move_[0-9]+$`) | `kingres_shard--0.10.sql:6518-6525`, `14690-14708`, `3055-3075`, README lines 711, 737, 903, 2554 |
| K10 | The online table operations (`create_distributed_table_concurrently` and the others) capture changes with a trigger `ENABLE ALWAYS`, copy and replay, and swap the table in one transaction; the DDL guard refuses `ALTER TABLE`, `TRUNCATE` and the rest on the table of a running operation | README lines 942-1010, 804-842 |
| K11 | `kingres.create_restore_point(name)` returns `(node_id, group_id, restore_lsn)` for every primary; it raises a barrier, waits (at most `node_timeout`) until no distributed transaction is between its first `PREPARE` and the end of its second phase, creates the restore point on every primary and lowers the barrier, which falls with its caller | README lines 564, 3807-3850 |
| K12 | The roadmap text says that `kingres_shard` does not intercept `CREATE PUBLICATION` or `CREATE SUBSCRIPTION` of a user. Read: no hook of the extension names them (`utility.c` and `planner.c` do not mention them); the one reference is the `DROP` list of the schema guard | `grep` of `src/utility.c`, `src/planner.c`; `src/schema_ddl.c:1005-1006` |
| K13 | `wal_level = logical` is written for every instance made by `kingresd` (an instance made before the setting existed needs a restart, `render.go:262-264`, so the preflight reads the **real** value of every primary); the floors of `max_wal_senders` (4 + replicas) and `max_replication_slots` (2 + replicas) are what its own standbys need; `max_slot_wal_keep_size` is a refused parameter ("a small value invalidates the slot of a standby") | `internal/instance/render.go:262-266`, `internal/pgconfig/policy.go:129`, `policy.go:287-300` |
| K14 | The rules of `pg_hba.conf` are rendered from the stored network rules: `hostssl`, `host` or `hostnossl`; database and role **names or `all`**, each name rendered **in double quotes**, so a name can never be the keyword `replication`; address a CIDR or `all`; method `scram-sha-256`, `cert` or `reject`. The rule set is one list with a revision, replaced as a whole (`PUT /settings/network-access`) by a task, applied to every instance of every server with a reload; the node rules of the cluster come first | `instance/render.go:51-64`, `101-170`, `ops/network.go:93-160`, `api/network.go`, `instance/manager.go:537-560` |
| K15 | The client entry point of a server forwards a PostgreSQL connection byte for byte to **the primary instance of this server, else the entry point of the next server in a ring**; it cannot be told which shard group to reach, so it is no address for a stream that belongs to one group's slot | `clientproxy/destination.go:84-170` |
| K16 | A task has one unfinished instance per subject, runs on the manager leader, and `RunNow` and `SubmitHeld` run a task in the caller's goroutine with in-memory secrets that are dropped at its end (a restart loses them); a step that was running when the lease was lost runs again unless `NonIdempotent`; a task can pause itself (`task.Pause`) and be resumed; `Committed` makes the engine pause instead of failing after a point of no return | `task/task.go:366-422`, `638-660`, `1382-1403`, `192-210` |
| K17 | The exclusion triggers of the system database look at **tasks** (`kingres_cp.task`): a rebalance, a server operation, a failover, a database creation and an import exclude each other by kind; the last code used is `KX009`. A fact that is not a task (a transfer record) excludes nothing until a trigger reads it | `migrations/0016` lines 20-65, `0041`, `0045`, `0046` |
| K18 | The leader's jobs are registered with `scheduler.Add(Job{Name, Every, Run})`, run one pass at a time with the term the leader holds, and end the leadership if a pass returns `ErrDeposed`; a long-lived goroutine of the leader is started by the code that starts the engine on the leader | `scheduler/scheduler.go:57-64`, `255-300`, `cmd/kingresd/internal.go:267-294` |
| K19 | Credentials for another system already have a pattern: a sealed file per target on every holder (AES-256-GCM under a key from a passphrase file, optional), a generation counter, a job that keeps the holders level, and an outgoing-connection rule (`Egress`) that refuses a name resolving to a loopback, link-local, unspecified or multicast address and connects to the address it checked. The staged files of phase 14 are sealed under a master key of **one server** and are not adopted by another leader | `ledgeranchor/creds.go:1-60`, `credsync.go:1-30`, `egress.go:17-60`, `staging/keys.go`, ADR 0027 decision 4 |
| K20 | `pg_dump` for the export runs from the binary directory of the instance, with fixed arguments (`--schema-only --no-owner --no-tablespaces --no-publications --no-subscriptions --no-privileges --section=... --snapshot=...`), the connection in the environment and the password in a file of mode 0600 that is removed afterwards; it must be of the major of the server and at least `MinDumpMajor` | `ops/dbexport_dump.go:28-110` |
| K21 | The import creates its database under the private name `kingres_import_<task id>`, installs the extensions, runs the structure statements as the requesting role after the shape grammar, recreates the distribution while the tables are empty, loads, sets the sequences on every node, enables the ledger, and renames the database as the last step; `ALTER DATABASE ... RENAME` was verified on three servers (V8, passed). The private database is left out of every walk that changes a catalog, and the import excludes rebalances and server operations for its whole duration (migration 0045) | `data-export-import.md` lines 909-963, 2006-2012, `migrations/0045` |
| K22 | `dataTransfer.enabled` gates **every operation of the tag** of phase 14 (403 `data_transfer_disabled` while off); its other settings are about staged files (retention, size, quota). A live transfer stages no file | `internal/transfer/settings.go:33-37`, `internal/httpapi/transfer_relay.go:50-61` |
| K23 | The last contract revision is 0.35.0 with 194 operations; the last migration is 0046; the audit action list ends with `planPreloadLibraries`; alert kinds and task kinds are closed enums | `kingres/api/openapi.yaml:4`, `internal/sysdb/migrations/`, `internal/contract/operations_gen.go:205` |
| K24 | Ledger tables are local tables with capture triggers and a history table, never partitioned and so never distributed; a restored or copied database has the chain identity of its origin until it diverges; ADR 0028 carries ledger tables as data and starts a new chain | README of `kingres_ledger`, ADR 0028 |
| K25 | There is an automatic rebalance mode (alert `rebalanceFailed`: "the last automatic rebalance failed and the mode is suspended"), and a start of a rebalance is refused by the system database while a server operation or an import is unfinished | `openapi.yaml` alert kinds (0.15.0), `startRebalance` (line 3203) |

### Consequences of the facts that decide the design

1. **No native subscription can write into a distributed table of the cluster** (P1, P2, K3, K4). The apply worker is a replica session that never reaches the
   planner, so it cannot be routed, and the parent holds partitions of one group only, so a row of another bucket is an error of the worker. A native
   subscription is usable only where the table lives on one node: a local table, a table of a distributed schema on its owner group, or a table that is landed
   on one group first. This is **[Needs verification]** by test V1 (it is read from the source, not run).
2. **A native subscription spreads the password of the other server** (P8): into the catalog of a group primary, its WAL, its standbys and its backups, or
   into a password file on every server that may host that primary. The standing rule of the project is credentials stored encrypted and never shown again.
3. **A swap of a subscribed table is not safe** (P4): the online distribution of a table that a subscription feeds would work while the worker lives and
   silently drop the changes after its next restart. So a table is never made distributed while a native subscription feeds it.
4. **The outgoing stream of a distributed table has to read the local partitions only** (K1, K2, K6, P3): the tablesync of the target runs
   `COPY (SELECT ... FROM <root>)` on the group's walsender, where the hook would otherwise run a distributed scan and send every group's rows from every
   group. The replication role of the target needs `kingres_shard.enable_routing = off` (section 12). **[Needs verification]** by test V2.
5. **A slot does not follow a failover today** (K8, P9), so an outgoing transfer or a bucket move dies with its source primary unless the standbys are set up
   for it (T-g). The incoming direction has the same problem on the other server: its main slot lives on a source that fails over like any server, and a slot made without `FAILOVER` (a source of 17 or later can make one, `CREATE_REPLICATION_SLOT ... FAILOVER`, P9; the transfer asks for it when the source is 17 or later and its standbys are set up for it, which the transfer cannot check or change) is lost with the old primary, so the copy restarts (F6). Older sources lose it always.
6. **There is no object that excludes a rebalance for days** (K17): the exclusions are by task, and a transfer that lasts days is not a task that runs for
   days (K16).

## 3. The rules: mechanism and test

The rules are the owner's standing conditions applied to this feature, and the lessons of the review of phase 20. Each has a mechanism that does not depend on
a person remembering it and a test that fails if the mechanism is removed.

| # | Rule | Mechanism | Test |
|---|---|---|---|
| R1 | **Off means nothing.** With `liveTransfer.enabled` off there is no transfer record in an active state, no job, no goroutine, no connection, no slot, no publication, no rule in `pg_hba.conf` and no statement of this feature | The switch is read from the system database **at the moment of every decision** (a request, a step, a keeper pass, a connection to be opened); it is never cached in memory, so a new manager leader cannot act on a stale value. A value that cannot be read stops new work and closes nothing. The switch cannot be turned off while a transfer is in an active state (409 `transfer_in_progress`): the administrator finishes or abandons first, so off really is empty. The keeper registers no job while off (the job is registered at start and its pass returns at once when off, and the metrics are registered only when on) | unit: every entry point refuses with 403 `live_transfer_disabled`; cluster test: off, then no extra sessions, no extra rows in `pg_hba.conf`, no goroutine of the service in a goroutine dump; the switch refuses to go off with an active transfer |
| R2 | **The source is touched as little as possible.** On the other server an incoming transfer makes one publication and one slot named `kingres_xfer_<transfer id>_<8 hex>` (plus the temporary slots of the table copies, which PostgreSQL drops with the connection) and nothing else; it runs no DDL on the source, sets no replica identity, installs no trigger or event trigger | The names are written to `live_transfer_remote` **before** the create call (state `planned`), set to `created` after, and to `dropped` after the drop. Abandon, failure, cutover and a janitor pass that finds a transfer in a terminal state with an object not `dropped` all run the same removal (idempotent: `DROP PUBLICATION IF EXISTS`, `pg_drop_replication_slot` after a check that it is inactive, with `pg_terminate_backend` of its walsender only for a pid that the slot names). A statement that would change the source is never sent: the preflight prints it for the administrator instead (a table without a key: section 13) | cluster test: kill `kingresd` at each point of the creation and of the removal; after the janitor the source has no `kingres_xfer_` object and no slot; the log of statements of the source shows nothing but the allowed set |
| R3 | **Connections are made by `kingresd`, as a task or the keeper, never by SQL.** No role can make the cluster connect to another server; `postgres_fdw` and `dblink` stay refused | The only code that opens a connection to another server is in `internal/livetransfer` and `internal/transferconn`, and it is reached from tasks and from the keeper of the leader, which read the record of the transfer. The address is checked by the egress rule of K19 (the name is resolved once, a loopback, link-local, unspecified or multicast address is refused unless the administrator typed that very address, and the connection is made to the address that was checked, passed to `libpq` tools as `hostaddr`) | unit: the egress rule with the four classes of address and a name that resolves to two; a cluster test that a role cannot make the control plane connect anywhere (no REST operation takes an address except the connection test and the transfer) |
| R4 | **Credentials for the other server are stored encrypted, never shown again, never logged, never sent to another server in clear.** | The password, the client key and the client certificate go through `internal/credstore` (extracted from `ledgeranchor/creds.go`, K19): a sealed file per connection on every server, AES-256-GCM under a key from a passphrase file when the server has one, a generation counter, and a leader job that keeps the holders level. The record in the system database holds no secret, only the id of the file and a digest. Every message that can carry a connection error passes the redactor for the connection's secrets; the text of an error of the other server is never copied into a task, a problem, the audit log or the log (the rule DXR-03 of phase 14: SQLSTATE and a mapped sentence only). `GET` of a connection returns `hasPassword: true`, never the value; a change of the password is a `PUT` with a new value | unit: a fuzz of error texts against the redactor; a test that no operation of the contract returns a field named like a secret; cluster test: password of the source in the process list, in the environment of the `pg_dump` child (it is in a password file of mode 0600 that is removed afterwards, K20), in the log, in the audit log, in the system database |
| R5 | **The cluster's own work comes first.** A transfer never holds up a failover, an upgrade, a table operation or (unless the owner decides T-h otherwise) a rebalance | The incoming side gives way by throttling: the applier stops taking new source transactions while a rebalance, a server operation or a failover task is running (it finishes the transaction it has, keeps reading into the bounded spool, then waits), and every write it makes is a short ordinary transaction that the router already knows how to fail with `KS001` and repeat. The outgoing side has no work to give way: a failover of a group is not excluded, and what it does to the transfer is stated in section 15. The tasks of this feature are in the exclusion triggers like `database.create` (excluded by a failover and excluding it, K17) because they change catalogs node by node | cluster test: a transfer under load while a rebalance, a drain of a server, a failover and an upgrade run; none is delayed by more than one transaction of the applier; the transfer resumes by itself |
| R6 | **What is consistent is said, and no more.** In: the target equals the source at the cutover (the administrator stopped the writers, the stream is level, the counts and checksums agree); before it, a read of the target may show a state that never existed at the source (tables are copied at different instants, and the stream applies a transaction of the source as one transaction of the cluster, which is atomic across groups but which other transactions may overtake in a read, [ADR 0009](../adr/0009-two-phase-commit-no-global-snapshot.md)). Out: each group's stream is in the commit order of that group; there is no order across groups; the target is consistent only at a cut (below) | The console says it on the page of every transfer and the report of a cutover names the cut. The cut of an outgoing transfer is `kingres.create_restore_point(name)` (K11): its `restore_lsn` per group, taken when no distributed transaction is half-way through its commit. The transfer is "level at the cut" when every group's slot has confirmed at least its `restore_lsn`; with the writers stopped that is equal to the end | cluster test: a distributed transaction that writes two groups, a stream that is held back on one group, a read of the target that shows one half (documented), and at the cut no half |
| R7 | **A cutover is never automatic and an abandon never loses anything at the source.** Until the end the source is a database in use and is untouched | The state machine has no edge from `streaming` to `cutover` that a keeper takes; only a request of an administrator (`kingres_admin`) with the confirmation text starts it. `abandon` is allowed in every state before `finished`, drops what R2 lists, drops the incoming database if it is not final (R10) and leaves the outgoing role and rules removed | unit: the state machine has no automatic edge to the cutover; cluster test: abandon in every state leaves the source unchanged (compared by checksum before and after) |
| R8 | **A stream never fills a disk.** Neither the WAL that a slot holds on the source, nor the WAL that an outgoing slot holds on a group, nor the spool of the receiver | `liveTransfer.maxRetainedWalBytes` per slot (default 20 GiB, provisional): the keeper reads `pg_replication_slots` (`restart_lsn`, `confirmed_flush_lsn`, `wal_status`) of every slot of every transfer each pass; at 50 percent an alert `liveTransferSlotBehind` (warning), at 100 percent the transfer is stopped by the keeper: the slot is dropped, the transfer goes to `broken`, the alert is `critical`. On KingresDB's own groups the keeper also drops an outgoing slot that has been idle (no walsender) for `liveTransfer.maxIdleSlotMinutes` (default 1440, counted for a pull transfer from the moment the statements were shown), so a target that never connects does not hold WAL for ever. The receiver's spool is a bounded queue of the staging store (quota of `liveTransfer.spoolQuotaBytes`); when it is full the receiver stops reading and the retention cap does its work | unit: the arithmetic of the caps; cluster test: a target that never connects; a source with the applier stopped while writes continue; the slot is dropped at the cap and the instance never reports less than its own reserve of free WAL space |
| R9 | **The incoming stream is applied exactly once.** After a crash, a leader change, a failover of a group or a lost connection no change is applied twice or skipped | The applier writes the commit end LSN of the source transactions it applies in the **same cluster transaction** as the changes (a row of `kingres_transfer.progress` in the incoming database, section 11), and the transaction is **fenced** (review B2): its first statement is `SELECT commit_lsn, term FROM kingres_transfer.progress WHERE transfer_id = $1 FOR UPDATE`, which waits for an in-doubt two-phase transaction of an earlier applier (a plain read would not: it is an MVCC read and would see the old value) and aborts the transaction unless the first source transaction it carries is above `commit_lsn` and `term` is not newer than its own; its last statement is `UPDATE ... SET commit_lsn = $new WHERE transfer_id = $1 AND commit_lsn = $prev AND term = $mine`, and **zero rows aborts the transaction**. A new leader raises `term` in a committed transaction of its own before it starts an applier, so a deposed leader's applier that is still running fails at its next fence and stops. A deterministic error of the applier (a unique violation, a refused statement) is not repeated for ever: after three tries the transfer stops with the code (`paused`). A cluster transaction that spans several groups is a two-phase commit, so the row and the changes commit together or not at all. The slot is acknowledged only up to what is recorded. After a restart the receiver asks the slot again from its `confirmed_flush_lsn` (which is never ahead of the progress row) and skips every transaction whose commit LSN is not above the row. The copy of each table has its own consistent point, and a change of a table is applied only if its commit LSN is above that point (section 11) | unit: the applier against a model with a crash injected after every statement, **with a second applier running at the same time, a stale `term`, and an in-doubt two-phase commit that is resolved late**; cluster test: a kill of the leader, a failover of a group and a lost connection in a stream of random changes; the target compared row by row with the source at the end |
| R10 | **The incoming database is all or nothing.** Nobody sees half a database under its final name | It is made under the private name `kingres_transfer_<id>` with the comment `kingres-transfer:<id>` (the mechanism of phase 14c, K21), nobody but the service role connects to it until the transfer is finished, and the last step renames it (verified, V8). An abandoned or failed transfer drops only a database that carries its own marker and is owned by the service role; a database that has no user object and no marker is never dropped by this feature | cluster test: leader change and failure at every step; a database of the same name made by a role with `CREATEDB` is left alone |
| R11 | **No code of the source runs as a superuser.** The structure comes from a source that may be hostile, and so does a table's name | The structure is the schema-only dump of the source taken by `pg_dump` and normalised by the code of phase 14b (`internal/dumpnorm`), checked statement by statement by the shape grammar (`internal/sqlshape`), and run **as the requesting role**, never as the service role (ADR 0027). Functions, triggers, rules, event triggers, row-level security, publications, subscriptions, foreign data wrappers and servers and every other kind that the import refuses are refused (section 13). The rows are data only. The applier's session is the service role's session after `SET ROLE <the requesting role>` while it writes **[Needs verification]** by test V4 (the router opens its node connections as the current user, `node_conn.c:980` and `1018`, and the receiving node proves the session user, `forward_auth.c:236`; if `SET ROLE` is not carried the fallback is stated in section 11) | the corpus of hostile structures of phase 14 against the live path; a test that a function in the source is refused before any database exists |
| R12 | **One transfer per database name, and a bounded number at once.** | The subject of every task of a transfer is `transfer/<database name>`, which the unique index of the task engine makes exclusive; it is not the subject of a failover, a rebalance or a server operation, so none of them is blocked by the subject. `liveTransfer.maxActive` (default 2) bounds the transfers in an active state of the cluster; a request over it is 409 `too_many_transfers` | unit and cluster tests of the 409s |
| R13 | **A failed transfer leaves the cluster as it was, or says exactly what it left.** | Every object a step creates is written to the transfer record before it is created (the remote objects, the incoming database, the outgoing role, the rules, the slots on the groups) in `live_transfer_object`. The report of a failed or abandoned transfer lists each object with `removed` or `left` and the statement that removes it by hand | cluster test of every step with a fault; the report is compared with the real state of both sides |
| R14 | **Every operation is audited and needs a role.** | Section 18 | contract test: the audit actions of the closed enum |
| R15 | **Nothing restarts a server, fails over or changes a running instance by itself.** | The feature never restarts anything. The one change of a running server that it can cause is the reload of `pg_hba.conf` for an outgoing transfer (the rules of the transfer role), which the administrator starts explicitly with the preview of the rules shown and which uses the same apply path as the network settings (K14); the settings of the standbys that T-g would change are a cluster setting of their own, off by default, applied only when the administrator switches it on, and never by a transfer | cluster test: a full transfer in both directions with the restart counter of every instance unchanged |
| R16 | **Both PostgreSQL majors, from one source.** | No extension code changes. The code reads `server_version_num` of both sides and decides by `pgconfig.MajorOfVersionNum`; differences between 18 and 19 are listed in section 19 | every test of section 21 on 18 and 19 |
| R17 | **Data arrives unchanged, or the transfer stops loudly; never silently.** (Review B3, M6, m6.) | Every connection that reads data from the other server (the stream, the copiers, the verification, the read of a full row) is opened with `options=-c datestyle=ISO -c intervalstyle=postgres -c extra_float_digits=3` and `client_encoding` set to the database's, as PostgreSQL's own walreceiver does (`libpqwalreceiver.c:218-227`), whatever the DateStyle of the source's role or database; after the connection is made the code **checks** the values the server reports (`DateStyle`, `IntervalStyle` as parameter status, `extra_float_digits` by `SHOW`) and refuses to read if they differ. The applier writes only to the relations of `live_transfer_table`: a `Relation` message is mapped through that list, an unknown relation, an unknown column or type or a changed column set stops the applier (`relation_not_selected`, `structure_changed`) and never skips a change; every name in an applier statement goes through `quote_ident` and is schema-qualified. Statement order of the source is kept: only **consecutive** statements of the same table and kind merge into one statement. A publication that the source's administrator made is read and checked (section 11): a filter, a column list or a missing action is a blocker | cluster test 1 with a source whose database and role have `DateStyle = 'SQL, DMY'`, `IntervalStyle = sql_standard`, `extra_float_digits = 0` and every type of the type list, compared row for row; unit: a hostile publication that names `kingres_transfer.progress`; the order test of V7 |
| R18 | **The cluster's own slots are watched, because a `REPLICATION` role cannot be narrowed.** (Review B1.) | Section 18, "What the role of an outgoing transfer can do": every keeper pass checks the standbys' physical slots, the slots of running moves and of other transfers, and the slot headroom; a missing one is a critical alert at once; the role's life, address and connection limit are bounded; the owner decides whether to hand such a credential to a third party (T-i) | cluster test: a role of a transfer drops a standby's slot, a move's slot and another transfer's slot, advances one, and fills the slots: each is seen by the next pass, the alert names it, and the residual damage is the documented one |

## 4. The choice of method: T-a and T-b

### T-a: an incoming transfer into distributed tables

The three methods of the architecture section, with the evidence of section 2 for each. **A table that is not distributed** (a local table, a reference table, a table of
a distributed schema) is the easy case of every method; the methods differ for a hash-distributed table.

**M1. Land on one group, distribute at the end.** A native subscription (publication and slot on the source, `CREATE SUBSCRIPTION` on the primary of one group, the tables
ordinary there) copies and follows; at the cutover `create_distributed_table` moves the rows to their groups.

- Costs: the whole database must fit on one group (the group that is chosen, plus the second copy that the distribution makes, K10 "about twice the size"); the cutover
  waits for the distribution, whose rows all pass through the session of the map group primary (README "Limits of this increment"), so **the writers of the source are
  stopped for a time proportional to the size of the database**. The online variant (`create_distributed_table_concurrently`) cannot run under the subscription: the swap
  replaces the table the subscription feeds, and after the next restart of the worker the changes are skipped (P4, consequence 3).
- Risks: the password of the source is stored in `pg_subscription.subconninfo` or in a password file on every server that may host the primary (P8, consequence 2); the
  subscription connects from the servers of the group, so the source must admit all of them; the slot of the source is kept by a worker that the control plane only observes.
- What it is good for: small databases and everything that stays local, with the least new code.

**M2. An applier of the control plane.** `kingresd` holds one replication connection to the source, reads the stream of `pgoutput` (version 1: committed transactions), and
writes the changes through ordinary sessions, so the router routes them: the rows are copied by routed `COPY` while the tables are empty and distributed (the order of
phase 14c), and the changes are applied as transactions of the cluster.

- Costs: a decoder of the `pgoutput` protocol and an applier, which are new code in the control plane (the protocol is documented and has four versions, P11; the replication
  commands of the wire protocol are available in the driver that the project already uses, `pgx`, through the `replication` connection parameter **[Needs verification]** V6; a
  small module such as `pglogrepl` (MIT, by the author of `pgx`) would be a new dependency under the policy of `DEPENDENCIES.md`, and the part that is needed is small enough to
  write in the standard library); a throughput that is the throughput of the routed statements of one process (the spike S1 measures it); a copy that restarts per table after a
  leader change.
- Risks: the correctness of the applier is ours and not PostgreSQL's (types, `TOAST` columns that are not sent, `TRUNCATE`, replica identity, generated columns), which the
  tests of section 21 attack with a model; a session of the role `origin` fires the triggers of the target, so triggers are refused in the structure (section 13).
- What it gives: **one slot and one connection on the source**, whatever the number of groups; the password stays in the control plane (R4); the connection comes from the
  manager leader only; no database has to fit on one group; no distribution at the cutover; the same path for every kind of table; the target is a normal database of the cluster
  from the first row (rebalances, moves, failovers and server operations see it as any other).

**M3. A subscription per group, filtered by bucket on the source.** Each group's primary subscribes with a row filter on the source's publication that keeps the rows of
the buckets that group owns; the apply worker writes into the parent of the distributed table on that group, where only those buckets exist (P2, K4).

- Costs: a row filter can use only immutable built-in functions (P5), so the filter of group `g` would be a list of buckets written in terms of the extended hash function of the
  type of the key (`hashint8extended(key, 8816678312871386365)` and its kin; the seed and the combination are those of `compute_partition_hash_value`, K4), for every key type,
  built by the control plane and tested against `kingres.bucket_for`; the number of buckets of a group is large, so the filter is a modulus expression over the group's
  residues, which a placement made by moves does not keep short **[Needs verification]** V3 (does a placement after rebalances give a filter that the publication accepts and that
  evaluates in time); the source needs PostgreSQL 15 or later (row filters); the apply worker of each group runs in the replica role and bypasses the router and its guards (P1, K1),
  which is fine for a hash table but not for a reference table (K3, K5: every group would copy it whole from its own subscription).
- Risks: **N slots and N walsenders on a server the project does not control**, each decoding the whole of the source's WAL and filtering afterwards, so the load on the source grows
  with the number of groups; the password is in N subscriptions (P8); a rebalance, a move or an added server while the transfer runs invalidates the filters, so the cluster's own
  operations must be excluded for days; an error in a filter either stops a worker loudly (a row of another bucket reaches a group, P2) or loses rows quietly (a bucket in no filter), which
  only the comparison at the cutover finds.
- What it gives: PostgreSQL's own apply and copy, with the parallelism of the groups.

**Not a method: trigger forwarding.** A landing table whose `ENABLE ALWAYS` trigger inserts into the distributed table would make the apply worker's backend run the router. It cannot:
the router refuses the write in the replica role (K3). Noted so that it is not proposed again.

**[Recommendation] M2, decided after the spike S1.** M1 and M3 spread the password of the source and cannot be made to follow the cluster's own operations; M3 puts a load on the
source that grows with the cluster; M1 stops the application for as long as the distribution takes and needs the disk of one group for the whole database. M2 costs the most to
build and is the only one that is correct for every table kind, leaves the other server with one slot, and keeps the credential in the place the project already protects. Its
risk is the throughput of a single process; the spike S1 decides it before anything else is built:

- **S1 gate (provisional numbers).** On a three-group cluster of the developer machine, an applier fed from a pre-recorded stream of 1,000,000 transactions of three row changes each
  (an insert, an update by key and a delete by key on tables of different shapes, half of them touching two groups) keeps up at **2,000 transactions a second** (the draft's 5,000 was not credible for one serial applier; review M5) with no more than two
  routed round trips of waiting per transaction, and a routed `COPY` of one table reaches **50 MB a second** per table with four tables in parallel. A result under half of that means:
  M2 is built for the copy and for the stream of small databases only, and M1 is the method for the tables that are too big for it to catch up; the owner decides again with the numbers.
- **Fallback.** M1 for databases below `liveTransfer.landingMaxBytes` (default 200 GiB), with the cutover time estimated and shown before the transfer starts. **What a failed S1 costs the owner** (review M5): the application is stopped for the whole length of the distribution at the cutover (all rows pass through the session of the map group primary), and the database must fit on one group; the owner decides again with the numbers.

The owner's question is T-a. This document builds M2 in sections 11 and 12 and does not design M1 and M3 further than the table above.

### T-b: pull, push or both for the outgoing transfer

| | Pull (the other server connects by itself) | Push (`kingresd` connects to the other server and sets it up) |
|---|---|---|
| Credentials of the other server in KingresDB | none | stored encrypted (R4), one more place to protect |
| Who runs the statements on the other server | its administrator, from statements the console prints (structure, subscriptions, the sequences at the end) | `kingresd`, as a role the administrator names on the other server |
| What KingresDB can observe | its own side: slot activity, `confirmed_flush_lsn`, lag in bytes, the cut | everything: the subscription state, the tables copied, the counts and checksums on the target, errors |
| The comparison of the data at the cutover | the administrator runs a query that the console prints and enters the result (or runs `kingres-cli`'s helper), the console compares | `kingresd` runs it and compares |
| What the other server needs to admit | connections from the other server to **every** server that may host a group primary: `pg_hba.conf` rules (section 14) | connections from the servers that run `kingresd` (the manager leader) to the other server, and from the other server to the groups as in pull (the subscription still pulls the WAL) |
| Built | first | second; adds the one-call setup and the verification |

Push still has the other server pull the WAL (a subscription is always a pull of the subscriber), so the access rules of section 14 are needed in both; push only adds the stored
credential and the automation. **[Recommendation]** pull first, as the architecture section says: it needs nothing of the other server's credentials, and the observation that the
cutover needs (the slots reaching the cut) is entirely on KingresDB's side. The comparison of the data in pull is the weak point (it relies on a person), and is the reason push is
second. The owner's question is T-b.

## 5. Pieces and where they live

| Piece | Where | What it is |
|---|---|---|
| The service and keeper | `kingres/control-plane/internal/livetransfer` (new) | The state machine of a transfer, the store of its records, the keeper (the leader's job that reconciles every transfer each pass), and the goroutines it owns while it leads: the receiver of a stream, the copiers and the applier of an incoming transfer, the observer of an outgoing one. Started with the engine on the leader (K18), stopped when the term ends |
| The decoder | `internal/pgoutput` (new) | The messages of `pgoutput` version 1 (begin, commit, relation, type, insert, update, delete, truncate, origin) and the replication commands (`IDENTIFY_SYSTEM`, `CREATE_REPLICATION_SLOT`, `START_REPLICATION`, standby status update) over a `pgx` connection with `replication=database` **[Needs verification]** V6. The decoder is pure (bytes in, values out) and fuzzed |
| The connections | `internal/transferconn` (new) | The record of a connection to another server, the egress rule, the building of the connection parameters and of the environment of `pg_dump`, the probes of the connection test and of the preflight (versions, `wal_level`, privileges) |
| The credential store | `internal/credstore` (extracted from `ledgeranchor/creds.go` and `credsync.go`) | The sealed file per secret on every holder with its generation counter and the job that keeps holders level (K19). `ledgeranchor` becomes its first user, with its tests unchanged; the transfer is the second |
| The operations and tasks | `internal/ops/livetransfer*.go` (new) | Preflight, the step lists of the tasks, the outgoing role, publications and slots on the groups, the cut |
| The access rules | `internal/instance/render.go`, `manager.go` (changed) | `RenderHBAWithNodes` takes a second list, the **transfer rules**, which it writes after the node rules and the service rules and **before** the rules of the administrator (section 14). `WriteHBA` and `cluster.HBARules` carry it. Nothing else of the renderer changes |
| The structure | `internal/dumpnorm`, `internal/sqlshape`, `internal/importdb` (reused) | The normaliser, the shape grammar and the creation steps of phase 14b and 14c, reached by a function that takes a schema dump instead of an archive. **A change to them that serves this phase is made in them, with the tests of phase 14 unchanged** |
| The contract, the CLI and the console | `kingres/api/openapi.yaml`, `internal/api`, `internal/httpapi`, `internal/cli`, `kingres/web` | Section 8, 17 and 16 |
| The extension | `contrib/kingres_shard` | **No change in this phase.** Everything the transfer needs from it exists: `create_restore_point`, `bucket_for`, `check_cluster`, the catalog. The publications, slots and roles on the groups are made by the service role with ordinary SQL |

## 6. Data model (system database)

One migration, **00NN** (the number is taken at the merge; the last at the time of writing is 0046), applied in one transaction like the others. Names are prefixed `live_` because
`kingres_cp.data_transfer` of migration 0042 is the table of staged files (K22) and stays what it is.

```sql
-- the other server, as an administrator described it; no secret is in this row
CREATE TABLE kingres_cp.transfer_connection (
    connection_id   bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name            text   NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9_-]{0,62}$'),
    host            text   NOT NULL,           -- a name or an address, checked by the egress rule at every use
    port            int    NOT NULL CHECK (port BETWEEN 1 AND 65535),
    database_name   text   NOT NULL,
    user_name       text   NOT NULL,
    sslmode         text   NOT NULL CHECK (sslmode IN ('verify-full', 'verify-ca', 'require')),  -- see section 14: below require is not offered
    ca_digest       text,                      -- sha-256 of the root certificate pinned for it (the certificate itself is a sealed secret)
    secret_id       text,                      -- the id of the sealed file of the credstore: password, client key and certificate, root certificate
    secret_generation bigint NOT NULL DEFAULT 0,
    created_by      text   NOT NULL,
    created_by_oid  bigint NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    last_test_at    timestamptz,
    last_test_code  text,                      -- a code of section 8, never a text of the other server
    last_test_version int                      -- server_version_num that the last test saw
);

CREATE TABLE kingres_cp.live_transfer (
    transfer_id     bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    direction       text   NOT NULL CHECK (direction IN ('in', 'out')),
    database_name   text   NOT NULL,           -- in: the final name of the new database; out: the database that is poured out
    state           text   NOT NULL CHECK (state IN ('draft', 'preflight', 'ready', 'preparing', 'copying', 'streaming', 'waiting_target',
                                                      'cutover', 'finishing', 'finished', 'paused', 'broken', 'abandoning', 'abandoned', 'failed')),
    state_detail    text,                      -- a code and a short sentence, never a text of the other server
    mode            text   CHECK (mode IN ('pull', 'push')),   -- out only
    connection_id   bigint REFERENCES kingres_cp.transfer_connection (connection_id),   -- in: the source; out, push: the target; out, pull: null
    private_name    text,                      -- in: kingres_transfer_<id>, recorded before the database is made (R10)
    options         jsonb  NOT NULL,           -- the request: tables, distribution, acknowledgements, limits; no secret
    preflight       jsonb,                     -- the report of section 13, with the digest of the input it was made for
    progress        jsonb,                     -- a summary for lists; the truth is in the tables below and in the keeper
    created_by      text   NOT NULL,
    created_by_oid  bigint NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    cutover_requested_at timestamptz,
    finished_at     timestamptz
);
CREATE UNIQUE INDEX live_transfer_one_active ON kingres_cp.live_transfer (database_name)
    WHERE state NOT IN ('finished', 'abandoned', 'failed');            -- R12: one active transfer per database name

CREATE TABLE kingres_cp.live_transfer_table (
    transfer_id     bigint NOT NULL REFERENCES kingres_cp.live_transfer ON DELETE CASCADE,
    schema_name     text   NOT NULL,
    table_name      text   NOT NULL,
    kind            text   NOT NULL CHECK (kind IN ('local', 'reference', 'distributed', 'schema')),
    distribution    jsonb,                     -- in: the column, the colocation, the bucket count the administrator chose
    state           text   NOT NULL CHECK (state IN ('pending', 'copying', 'copied', 'excluded', 'failed')),
    copy_lsn        pg_lsn,                    -- in: the consistent point of the table's copy (section 11)
    rows_copied     bigint NOT NULL DEFAULT 0,
    rows_applied    bigint NOT NULL DEFAULT 0,
    last_code       text,
    PRIMARY KEY (transfer_id, schema_name, table_name)
);

-- everything a transfer creates, written before it is created (R13)
CREATE TABLE kingres_cp.live_transfer_object (
    transfer_id     bigint NOT NULL REFERENCES kingres_cp.live_transfer ON DELETE CASCADE,
    side            text   NOT NULL CHECK (side IN ('source', 'cluster', 'target')),
    kind            text   NOT NULL CHECK (kind IN ('publication', 'slot', 'subscription', 'database', 'role', 'access_rule', 'setting')),
    name            text   NOT NULL,
    node_id         int,                       -- the instance, for an object on a group (a slot, a publication)
    state           text   NOT NULL CHECK (state IN ('planned', 'created', 'dropped', 'left')),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    object_id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY
);
CREATE UNIQUE INDEX live_transfer_object_name ON kingres_cp.live_transfer_object (transfer_id, side, kind, name, COALESCE(node_id, 0));

-- out: one row per shard group of the database
CREATE TABLE kingres_cp.live_transfer_group (
    transfer_id     bigint NOT NULL REFERENCES kingres_cp.live_transfer ON DELETE CASCADE,
    group_id        int    NOT NULL,
    slot_name       text   NOT NULL,
    publication     text   NOT NULL,
    cut_lsn         pg_lsn,                    -- restore_lsn of the cut (K11)
    confirmed_lsn   pg_lsn,                    -- what the slot has confirmed at the last pass
    retained_bytes  bigint,
    last_seen_at    timestamptz,
    PRIMARY KEY (transfer_id, group_id)
);

-- out: the rules of pg_hba.conf of the transfer role, rendered by the instance manager (section 14)
CREATE TABLE kingres_cp.live_transfer_access (
    transfer_id     bigint PRIMARY KEY REFERENCES kingres_cp.live_transfer ON DELETE CASCADE,
    role_name       text   NOT NULL,           -- kingres_xfer_<id>
    rules           jsonb  NOT NULL,           -- [{type, database, address, method}], the same shape as NetworkAccessRule
    revision        bigint NOT NULL            -- the revision of the transfer rules as a whole (one counter per cluster, like network_revision)
);
```

The same migration adds one table of one row for the revision of the transfer rules (`live_transfer_access_revision`), the check of the closed enums of section 18, and the exclusion
triggers of section 15 (a function of its own, as 0041 and 0045 did, so that it does not depend on the text of the earlier ones). **Secrets are not in the database at all** (R4).
A transfer that ends (`finished`, `abandoned`, `failed`) keeps its rows for `liveTransfer.retentionDays` (default 30) as the record of what was done, then the keeper deletes them.

## 7. Settings

The cluster settings, in the block `liveTransfer` of `GET` and `PATCH /settings/cluster` (additive, like `dataTransfer`), read from the system database at the moment of use (R1). **None needs a restart
and none changes a running instance.** The ranges are validated; a value outside them is 422 with the field.

| Name | Type | Range | Default | Level | A change applies |
|---|---|---|---|---|---|
| `liveTransfer.enabled` | bool | | `false` | cluster | at the next decision; cannot go off while a transfer is active |
| `liveTransfer.paused` | bool | | `false` | cluster | at the next batch of the receiver, applier and copiers (they stop at a transaction boundary; slots stay; the retention cap still runs, R8) |
| `liveTransfer.maxActive` | int | 1 to 8 | 2 | cluster | at the next start of a transfer |
| `liveTransfer.copyWorkers` | int | 1 to 16 | 4 | cluster, and per transfer in its options | at the next table |
| `liveTransfer.copyMaxMBps` | int | 0 (no limit) to 10000 | 200 | cluster, per transfer | at the next chunk |
| `liveTransfer.applyMaxTps` | int | 0 (no limit) to 100000 | 0 | cluster, per transfer | at the next transaction |
| `liveTransfer.applyBatchRows` | int | 1 to 10000 | 500 | cluster | at the next transaction: consecutive inserts of one table in one source transaction are sent as one statement of at most this many rows |
| `liveTransfer.giveWay` | bool | | `true` | cluster | at the next transaction (rule R5; `false` makes the applier ignore the cluster's own operations, for a short, supervised window) |
| `liveTransfer.maxRetainedWalBytes` | int64 | 1 GiB to 1 TiB | 20 GiB | cluster, per transfer | at the next keeper pass (R8) |
| `liveTransfer.maxIdleSlotMinutes` | int | 5 to 10080 | 1440 | cluster | at the next keeper pass; for a pull transfer the idle time is counted from the moment the statements were first shown, since a person sets the target up by hand (review m7) |
| `liveTransfer.maxTransactionBytes` | int64 | 64 MiB to 64 GiB | 8 GiB | cluster | at the next transaction (section 13, very large transactions) |
| `liveTransfer.spoolQuotaBytes` | int64 | 256 MiB to 1 TiB | 10 GiB | cluster | at the next write of the spool; never below what is held |
| `liveTransfer.lagWarnSeconds` | int | 10 to 86400 | 300 | cluster | at the next keeper pass (alert `liveTransferBehind`) |
| `liveTransfer.connectTimeoutSeconds` | int | 2 to 120 | 10 | cluster | at the next connection |
| `liveTransfer.retentionDays` | int | 1 to 365 | 30 | cluster | at the next keeper pass |
| `liveTransfer.copyChunkBytes` | int64 | 16 MiB to 2 GiB | 256 MiB | cluster | at the next chunk |
| `liveTransfer.slotWaitSeconds` | int | 30 to 3600 | 300 | cluster | at the next temporary slot |
| `liveTransfer.spoolMemBytes` | int64 | 1 MiB to 4 GiB | 64 MiB | cluster | at the next transaction |
| `liveTransfer.applyGroupTx` | int | 1 to 1000 | 100 | cluster | at the next cluster transaction of the applier (the number of source transactions it joins, with a 50 ms limit) |
| `liveTransfer.cutoverWaitMinutes` | int | 1 to 1440 | 30 | cluster | at the next cutover |
| `liveTransfer.maxOutDays` | int | 1 to 90 | 14 | cluster | at the next outgoing start (the `VALID UNTIL` of the transfer role) |
| `liveTransfer.failoverSlots` | bool | | `false` | cluster | **only when an administrator sets it** (decision T-g, section 15): it asks `kingresd` to make the standbys of every group carry the logical slots of outgoing transfers; it is applied by a task that the administrator starts and that reloads the standbys one at a time; it never restarts one |

`liveTransfer.landingMaxBytes` (the limit of method M1) exists only if the spike S1 fails and the owner decides for M1 (section 4).

## 8. REST contract draft

Additive, revision **0.NN.0**; a new tag `LiveTransfer`; every operation follows the conventions of `openapi.yaml` (`x-required-role`, the closed problem codes, 202 with a task for work that
takes more than a request). Every operation of the tag answers 403 `live_transfer_disabled` while the switch is off (R1), except `getLiveTransferSettings` through the cluster settings.

| Operation | Method and path | Role | Result |
|---|---|---|---|
| `listTransferConnections` | `GET /transfer-connections` | `kingres_ops` | the connections (no secret) |
| `createTransferConnection` | `POST /transfer-connections` | `kingres_admin` | 201; the body has `password`, `clientKey`, `clientCertificate`, `rootCertificate` as write-only fields |
| `getTransferConnection`, `updateTransferConnection`, `deleteTransferConnection` | `GET`, `PUT`, `DELETE /transfer-connections/{connectionId}` | `kingres_ops`, `kingres_admin`, `kingres_admin` | a delete is refused (409 `connection_in_use`) while an active transfer uses it |
| `testTransferConnection` | `POST /transfer-connections/{connectionId}/test` | `kingres_admin` | 200 with the checks of section 14 (reachable, TLS, version, `wal_level`, role attributes, the rights); never a text of the other server |
| `listLiveTransfers`, `getLiveTransfer` | `GET /live-transfers`, `GET /live-transfers/{transferId}` | `kingres_ops` | the records, the state, the summary of progress |
| `createLiveTransfer` | `POST /live-transfers` | `kingres_admin` | 201 `draft`; the body is `LiveTransferCreate` (below); no connection is made |
| `preflightLiveTransfer` | `POST /live-transfers/{transferId}/preflight` | `kingres_admin` | 202 with a task `transfer.preflight`; the report is in the transfer when it ends (section 13) |
| `startLiveTransfer` | `POST /live-transfers/{transferId}/start` | `kingres_admin` | 202 with a task (`transfer.in.prepare` or `transfer.out.prepare`); the body has `acknowledgements` that the report names and `confirm` (the database name); for an outgoing transfer the **one-time secret of the transfer role** is in the response body and is not shown again |
| `getLiveTransferProgress` | `GET /live-transfers/{transferId}/progress` | `kingres_ops` | per table: state, rows copied, rows applied; per stream: lag in bytes and in seconds, retained WAL; the cut |
| `getLiveTransferStatements` | `GET /live-transfers/{transferId}/statements` | `kingres_admin` | out, pull: the statements for the other server, in order (structure, subscriptions, then at the cutover the sequences and the verification queries), with no secret in them (the password is a placeholder) |
| `submitLiveTransferDigests` | `POST /live-transfers/{transferId}/digests` | `kingres_admin` | out, pull: the counts and checksums that the administrator got from the target; the answer says which tables agree |
| `pauseLiveTransfer`, `resumeLiveTransfer` | `POST /live-transfers/{transferId}/pause`, `.../resume` | `kingres_admin` | 200; the stream stops at a transaction boundary, the slot stays (R8 still runs) |
| `cutoverLiveTransfer` | `POST /live-transfers/{transferId}/cutover` | `kingres_admin` | 202 with the task `transfer.in.cutover` or `transfer.out.cutover`; the body has `confirm` (the text the console shows: "the writers of the source are stopped") |
| `finishLiveTransfer` | `POST /live-transfers/{transferId}/finish` | `kingres_admin` | out only: after the comparison the administrator accepts; 202 with the task that removes the slots, the role and the rules |
| `abandonLiveTransfer` | `POST /live-transfers/{transferId}/abandon` | `kingres_admin` | 202 with the task `transfer.abandon` (R7, R13) |
| `rotateLiveTransferSecret` | `POST /live-transfers/{transferId}/secret-rotations` | `kingres_admin` | out only: a new password for the transfer role, shown once (a lost response of `startLiveTransfer`); the verifier replaces the old one on every primary |

**Schemas (in brief).** `TransferConnection` (`connectionId`, `name`, `host`, `port`, `databaseName`, `userName`, `sslmode`, `hasPassword`, `hasClientCertificate`, `rootCertificateDigest`, `lastTest`).
`LiveTransferCreate`: `direction`; `databaseName`; for `in`: `connectionId`, `sourceDatabase` (the connection already names one; the field lets a connection serve several), `tables` (selection: all, or a list with the choice per
table: `kind` and `distribution {column, colocateWith, bucketCount}` or `excluded: true`), `acknowledgements` (a closed list of the ids the report names), `limits`; for `out`: `mode`, `connectionId` (push), `targetAddresses` (the networks the
target connects from, for the access rules), `tables`. `LiveTransfer` (the record), `LiveTransferProgress`, `LiveTransferPreflight` (section 13), `LiveTransferStatements`, `LiveTransferDigest`, `ConnectionTest`. A secret is
never a field of a response. The text of the other server never is either.

**Problem codes added (all additive; the existing codes are reused where they fit: `large_objects_present`, `schema_unrecognised`, `ledger_restart_not_acknowledged`, `function_owner_not_superuser`, `operation_in_progress`, `failover_in_progress`).**

| Code | Status | Meaning |
|---|---|---|
| `live_transfer_disabled` | 403 | the switch is off |
| `transfer_in_progress` | 409 | a transfer of that database is active; also what a rebalance, a bucket move, a split, a schema move or a removal of a server answers while an outgoing transfer of the database is active (T-h), with `endTransfers` (below) to override |
| `too_many_transfers` | 409 | `liveTransfer.maxActive` |
| `connection_in_use` | 409 | |
| `transfer_connection_failed` | 422 | the test failed: `detail` is one of `unreachable`, `address_refused`, `tls_failed`, `auth_failed`, `no_database`, never a text of the other server |
| `source_version_unsupported` | 422 | outside the supported range (T-c), or newer than this cluster's `pg_dump` |
| `source_not_ready` | 422 | `wal_level` below `logical`, no free slots or senders, the role lacks `REPLICATION` or `CREATE` on the database |
| `tables_without_key` | 422 | names the tables; resolved by exclusion or by an acknowledgement for insert-only tables (section 13) |
| `transfer_not_ready` | 409 | the state does not allow the operation (the state is in the problem) |
| `preflight_stale` | 409 | the report is older than its input (the structure or the selection changed) |
| `acknowledgement_missing` | 422 | an item of the report needs an acknowledgement that the request lacks |
| `transfer_stream_broken` | 409 | the slot was lost or the stream cannot continue; the transfer is `broken` and the message says what to do (section 20) |
| `cutover_not_level` | 409 | the stream has not reached the point; the answer carries the lag |
| `verification_failed` | 422 | counts or checksums differ at the cutover; names the tables |

An existing operation gets one additive field: `startRebalance`, `splitBucket`, `moveSchema`, `removeServer`, `drainServer` and `undistributeSchema` accept `endTransfers: true` (T-h, section 15) and answer 409
`transfer_in_progress` without it while an outgoing transfer of an affected database is active.

## 9. Internal API

New calls of the mutual-TLS API between servers (the internal version stays 1, as the relay of phase 14 did; each call has the policies of the others: from the manager leader or from a member of the cluster, a body limit, and the fence of the task where it is not idempotent):

| Call | From to | What it does |
|---|---|---|
| `POST /transfer/credential/offer` | leader to every holder | hands the sealed file of a connection with its generation (the pattern of the anchor credentials, K19) |
| `POST /transfer/credential/report` | leader to every holder | the holder says which generations it holds (for the level-keeping job) |
| `POST /transfer/access/apply` | leader to every server | the existing apply call of the network rules (K14) with the **transfer rules** and their revision as a second list; the server renders `pg_hba.conf` with both lists and reloads each instance, as for the network settings |
| `POST /transfer/group/observe` | leader to the server of a group primary | none is needed: the keeper reads `pg_replication_slots` of a group primary with the service role over `ServiceConnAt`, as the rebalance reads `check_cluster`; the call is listed so that it is not added later by habit |

There is **no call that connects to the other server from a server other than the manager leader**. A follower that receives a request forwards it to the leader like every mutating request (K16 and the forward of ADR 0027 point 1); the long reads (the stream, the copy) never pass through a forward.

## 10. Tasks and the keeper

### The shape: short tasks around a long stream

A transfer lasts hours or days, and a task is a run that holds a lease and, by the unique index of its subject and the exclusion triggers, holds other operations up (K16, K17). So the transfer is a **record with a state** (section 6) and
two kinds of work:

- **Tasks**, short, each a list of steps with a clear end: `transfer.preflight`, `transfer.in.prepare`, `transfer.in.postcopy`, `transfer.in.cutover`, `transfer.in.finish`, `transfer.out.prepare`, `transfer.out.cutover`,
  `transfer.out.finish`, `transfer.abandon`. A task changes the state of the record at its end and releases the subject. While the stream runs there is **no unfinished task of the transfer**, so nothing is held up by its subject.
- **The keeper**, a job of the manager leader (`scheduler.Add`, every 5 s with a jitter), whose pass is not a task. It reads the records, starts and stops the goroutines that the service owns
  (receiver, copiers, applier, observer) so that they match the records, reads the slots and the lag, writes the summary of progress, raises and clears the alerts, and applies the caps of rule R8. A pass is short and returns
  `ErrDeposed` when its term is over; the goroutines stop with their context when the term ends.

The service starts with the engine of the leader (K18). Everything it needs to resume is in the record and in the credential store; **nothing is adopted from the memory of a former leader**, and a leader that is deposed loses
nothing but the goroutines, whose in-flight cluster transaction is either committed together with its progress row or rolled back (rule R9).

### The task kinds

All tasks have the subject `transfer/<database name>` (R12), are in the exclusion triggers as stated in the last column, and run steps that are idempotent except where marked. `Cancel` of a task that is not `Cancellable` is refused with the
state in the problem. Every step first re-reads the switch (R1), the record, and the role (as phase 14: a role that was demoted or dropped stops the task, DXR-23).

| Kind | Steps | Cancel, pause | A change of leader | What a failure leaves | Exclusion triggers |
|---|---|---|---|---|---|
| `transfer.preflight` | 1 read the record and the connection; 2 connect (egress rule) and probe the other server; 3 in: read the catalog of the source (tables, keys, sizes, large objects, extensions, versions, publications, free slots); in: `pg_dump` of the structure, the normaliser and the shape grammar; out: read the catalog of the cluster, the groups, the replica identities, the settings of section 12; 4 build the report of section 13 with the digest of its input and store it in `live_transfer.preflight` | cancellable at every step; a pause only by cancel | the new leader runs the task again from step 1 (read only) | nothing; `live_transfer.state` back to `draft` with the code | none (read only); not excluded by a failover |
| `transfer.in.prepare` | 1 re-check the report digest (`preflight_stale`); 2 plan, then create, the **remote objects** (publication unless the source's administrator made it, section 11) and the **slot** with `NOEXPORT_SNAPSHOT` (and `FAILOVER` when the source is 17 or later), record its consistent point `C0`; 3 plan and create the private database and install the extensions (as phase 14c step 4 and 5, strict creation, comment marker); 4 run the pre-data statements as the requesting role; 5 create the distribution while the tables are empty; 6 create `kingres_transfer.progress` and its first row (`C0`); 7 state `copying` | cancellable until step 7; `Interruptible` for the waits; the slot step is **`NonIdempotent`** with a `Recover` that asks the source whether a slot of that name exists (exists: the step is done) | the new leader runs it again; steps 2 to 6 check what exists | `OnFail` runs the removal of R2 and R10: remote objects dropped, private database dropped if it carries the marker | excluded by a failover and excludes it (like `database.create`, K17); it also needs the rebalance-free window of the creation of a database on every server |
| `transfer.in.postcopy` | 1 create the secondary indexes (through the router, so they propagate); 2 state `streaming` (the foreign keys are not made yet: section 13) (the keeper starts the receiver and the applier) | cancellable; an index build is `Interruptible` | runs again, checking what exists | the transfer stays `copying` with the code; the administrator retries or abandons | as `table.distribute`: excluded by a failover |
| `transfer.in.cutover` | 1 state `cutover`; the applier goes on; 2 wait until **level** (section 11): bounded by `liveTransfer.cutoverWaitMinutes` (default 30), `Interruptible`; on the bound the task pauses with the lag and is resumed by the administrator; 3 stop the applier at the level; 4 create the foreign keys `NOT VALID` and validate them one at a time (the time is downtime and the preflight estimates it; a violation names the constraint and blocks the finish until it is acknowledged or fixed, review M1); 5 verify (counts, optional checksums); 6 state `finishing` | cancellable until step 4 completes (the transfer goes back to `streaming`: the receiver and applier start again); a pause at the bound | runs again from step 2 | `streaming` again, with the code | none: it only reads and waits |
| `transfer.in.finish` | 1 check that the foreign keys are valid (they were made and validated in the cutover); 2 sequences on every node (`setval(greatest(source, max(column)))`, K21 step 11); 3 ledger tables enabled and verified, time-partition policies as the import does (disabled); 4 materialized views refreshed; 5 **rename** the database to its final name (V8: sessions of the database ended, retried on 55006); 6 drop the remote objects (R2) and `kingres_transfer.progress`; 7 state `finished` | **not cancellable** after step 5 (`Committed` is set by step 5: the engine pauses a failure instead of ending it); before it, cancellable as the cutover | runs again; step 5 checks the final name | before step 5: `streaming`-equivalent state `cutover` with the code; after: paused as committed, with the list of what is not done (the removal of the remote objects, which the janitor repeats) | as `database.import`'s rename: excluded by a failover; excludes server add, remove and leave while it runs (a short window) |
| `transfer.out.prepare` | 1 re-check the report; 2 plan and create the **role** on every primary, its grants and its settings (section 12); 3 plan and write the **transfer rules** (`live_transfer_access`), apply them (the internal call, a reload of each instance); 4 plan and create a **publication** on each group's primary and, after it, the **slot** (a function of the service role, bounded by `5 x node_timeout` for the wait of the slot's creation, as a move's); 5 write the statements for the target; 6 state `waiting_target` (pull) or, for push, connect to the target and run the statements, then `waiting_target` | cancellable until step 6; the slot creation is `NonIdempotent` with a `Recover` (the slot exists) | runs again | `OnFail` removes the slots, publications, rules and the role (R2, R13) | excluded by a failover (it creates objects on every group) and excludes it; a rebalance is refused while it runs |
| `transfer.out.cutover` | 1 check the confirmation, that no prepared transaction is left on any primary (waits, bounded), and report the sessions that still hold a write transaction (no freeze helper in the first release, section 12); 2 `kingres.create_restore_point('kingres_xfer_<id>_cut')`, store `cut_lsn` per group; 3 wait until every slot has confirmed its `cut_lsn` (section 12); 4 state `waiting_target`: the statements for the sequences and the verification queries are ready | cancellable (the freeze is lifted); a pause at the bound | runs again from step 2 with a new cut | the transfer stays `streaming` | none |
| `transfer.out.finish` | 1 check the digests (pull: submitted; push: run) agree, or the acknowledgement; 2 drop the slots and publications; 3 drop the transfer rules (reload); 4 drop the role on every primary; 5 state `finished` | not cancellable after step 2 | runs again | paused with the list of what is not removed; the janitor repeats | none |
| `transfer.abandon` | 1 state `abandoning`; the keeper stops the goroutines; 2 drop what R2 and R13 list, side by side; 3 in: drop the private database (marker checked); out: drop slots, publications, rules (reload) and the role; 4 state `abandoned` | not cancellable (a second abandon is a no-op) | runs again | **never fails the transfer**: a step that cannot finish pauses with the objects `left` listed, and the janitor of the keeper retries every pass until they are gone | none; it gives way to everything |

### The keeper pass, by state

| State | In | Out |
|---|---|---|
| `copying` | run up to `copyWorkers` copiers (one table each, section 11); read the retention of the source slot and `maxRetainedWalBytes`; when every table is `copied`, submit `transfer.in.postcopy` | not used |
| `streaming` | keep the receiver and the applier running; read lag; raise the lag alerts and apply the caps of R8 | read each group's slot: active, `confirmed_flush_lsn`, retained bytes, idle time; compare the structure digest of each published table; **check the cluster's own slots (R18): every standby's physical slot, every slot of a running move, every slot of another transfer, and the free-slot headroom**; alert and apply the caps |
| `waiting_target` | not used | pull: wait for the first walsender on every group's slot (the target connected), then `streaming`; the idle cap of R8 runs |
| `paused`, `broken`, `abandoning` | do nothing but the caps of R8 and, for `abandoning`, the janitor | the same |
| `finished`, `abandoned`, `failed` | delete the rows after `retentionDays`; the janitor retries any object not `dropped` | the same |

## 11. The incoming transfer

### What the source must have, and what is read first (the preflight, task 3)

All reads are in sessions with `default_transaction_read_only = on`, `statement_timeout` 30 s and `application_name = 'kingres-transfer'`, through the egress rule. The report of section 13 has, for the source:

- **Version and settings**: `server_version_num` within the range of T-c (**[Recommendation]** the majors the PostgreSQL project still maintains, 15 to 19 on 2026-11-29, **tested** each way; this is a test policy and not a technical need of M2, which uses only `pgoutput` version 1 and a logical slot, both available from PostgreSQL 10, so older sources from 12 are possible subject to V6 and are the owner's option in T-c; and no newer than this cluster's `pg_dump`, K20); `wal_level = logical`
  (else `source_not_ready` with the statement `ALTER SYSTEM SET wal_level = logical` and the note that it needs a restart of the source, which the transfer never asks for itself); free replication slots (`max_replication_slots` minus the used,
  at least `1 + copyWorkers`) and free senders; **on the groups of the cluster for an outgoing transfer, the free slots beyond what a standby build and a bucket move need (R18)**; `wal_sender_timeout` and `max_slot_wal_keep_size` of the source, shown because a slot that is held there may be invalidated by it.
- **The role**: `rolreplication` or superuser (else it cannot create the slot); `LOGIN`; `SELECT` on every selected table and `USAGE` on its schema; ownership of the tables **or** a publication made by the source's own administrator. `CREATE PUBLICATION ... FOR TABLE` needs ownership of each table (the
  documented rule), so when the role does not own them the report offers the statement `CREATE PUBLICATION kingres_xfer_<id> FOR TABLE ...` for the source's administrator to run, and the transfer takes the publication by its name (`options.sourcePublication`); it then drops only the slot at the end and prints the `DROP PUBLICATION`. **A publication that the source's administrator made is not trusted unchecked** (review M6): the preflight reads `pubinsert`, `pubupdate`, `pubdelete`, `pubtruncate`, `pubviaroot`, `puballtables` and, for every selected table, `prqual` and `prattrs`; a row filter, a column list or a missing `insert`, `update` or `delete` is a **blocker** (the changes would be lost silently), `FOR ALL TABLES` is accepted only because the applier writes to the selected tables alone (R17), and the report lists the tables the publication names that were not selected. The same checks run again when the stream starts, against the publication as it is then.
- **The tables, keys, sizes and the rest of section 13**, with the structure change of the source recorded as a digest per table (names, types, order, key columns), which the stream is compared with.

### The structure

The structure is the schema-only dump of the source, taken by `pg_dump` run by `kingresd` from the binary directory of the instance with the arguments of K20 and the connection in the environment (host as `hostaddr` from the checked address, password in a file of mode 0600 that is removed
afterwards). It must be of a major not older than the source's. The normaliser of phase 14b and the shape grammar of 14c then decide what is accepted; a refusal names the kind, the position and a fingerprint of the statement, never its text. The statements run as the requesting role in the private database (R11), in the order of 14c: types, domains, sequences, tables and their primary and unique keys,
then the distribution (below), then, in `transfer.in.postcopy`, the other indexes. **The foreign keys are made at the cutover**, with the writers stopped and the stream level: the applier runs as `origin`, so a key made earlier is checked on every replayed row, and a replay of history (tables are copied at different instants) can meet a parent that the copy of the parent, taken later, no longer has (review M1). Views are made at the finish, after distribution, as in 14c step 8; materialized views `WITH NO DATA`.
The database is made with the encoding and the `LC_COLLATE` and `LC_CTYPE` of the source (DXR-19), refused with the missing locale named if the servers lack it.

**The distribution assistant.** The cluster has no catalog to read the distribution from, so the report proposes, per table, a kind and the administrator confirms or changes it:

- a table with a primary key whose size is above 1 GiB: `distributed`, on the first primary key column whose type has an extended hash function (the same test as `kingres.bucket_for`), colocated with the tables that it references or that reference it through that column; the proposal shows the bucket count and the number of groups;
- a table of at most 64 MiB that a foreign key of a distributed table points at: `reference`;
- everything else: `local` (an ordinary table on the group of the map primary), which the administrator can change later with the existing table operations.

The distribution is created **while the tables are empty**, so each call is the cheap one (K21 step 7); it is a decision for the whole transfer and the console says so (a later change is the online `alter_distributed_table_concurrently`, and happens on the finished database).

### The copy

For each table, a copier does the following, up to `copyWorkers` at a time:

1. On the source, a replication connection (`replication=database`) opens `BEGIN READ ONLY ISOLATION LEVEL REPEATABLE READ`, then `CREATE_REPLICATION_SLOT <temporary name> TEMPORARY LOGICAL pgoutput (SNAPSHOT 'use')`, which waits for the transactions running on the source (bounded by `liveTransfer.slotWaitSeconds`, default 300, then the table is `failed` with the code and retried
   later) and returns the **consistent point** of the table's snapshot, `copy_lsn`. This is what PostgreSQL's own table synchronisation does (P3), and it needs one temporary slot per table in copy, which the preflight counts. The session sets fixed formats (`DateStyle ISO`, `IntervalStyle postgres`, `extra_float_digits 3`, `bytea_output hex`, `TimeZone UTC`, `client_encoding UTF8`).
2. The table is read in **chunks** of about `liveTransfer.copyChunkBytes` (default 256 MiB): `COPY (SELECT cols FROM t WHERE key > last ORDER BY key LIMIT n) TO STDOUT` on the same connection and snapshot (a table without a key is one chunk, refused above 2 GiB, section 13). Each chunk is written into the cluster by a routed `COPY ... FROM STDIN` in a transaction of its own that also advances
   `rows_copied` and the last key in `kingres_transfer.progress` (the batch design of phase 14, DXR-01, now with its marker), so no chunk is applied twice.
3. At the end the table is `copied` with its `copy_lsn` recorded in `live_transfer_table`.

A copier that is interrupted (a leader change, a lost connection, a restart) cannot resume: the snapshot belongs to the session. Its table is emptied (a routed `TRUNCATE` of an empty-to-everybody table) and copied again with a new `copy_lsn`. This is a limit of the first version, shown in section 24. A long copy holds a transaction open on the source, which holds back its vacuum; the report says so, and
`liveTransfer.copyMaxMBps` bounds the speed.

**The stream waits for the copy.** The receiver does not read the main slot until every table is `copied` (and the postcopy is done): the main slot, created in `transfer.in.prepare` at `C0`, holds the WAL from `C0` on the source (rule R8 watches it). When the stream starts it reads from `C0` and the applier applies a change of table `T` only if its transaction's commit LSN is above `copy_lsn(T)` and above the progress row. A change at or below `copy_lsn(T)` is in the copy already; a change above it is not. No change is skipped and none is applied twice. The wait costs
retained WAL on the source for the length of the copy, which is the same cost as a native subscription's, and which the cap of R8 limits.

### The stream and the applier

The receiver asks `START_REPLICATION SLOT <main> LOGICAL <C0> (proto_version '1', publication_names '<p>')` (version 1: whole committed transactions; P11), decodes with `internal/pgoutput`, and answers the keepalives. It hands transactions in commit order to the applier through a bounded queue; a transaction larger than `liveTransfer.spoolMemBytes` (default 64 MiB) is written to
the spool (sealed segments of the staging store, quota `spoolQuotaBytes`) as it arrives and read back at its commit. The receiver acknowledges to the slot only up to the progress row that the applier has committed (rule R9).

The applier groups source transactions into one cluster transaction (`liveTransfer.applyGroupTx`, default up to 100 source transactions or 50 ms; the lever that the spike S1 tunes) and applies, in the order of the source (only **consecutive** statements of the same table and kind merge into one statement, so delete-then-insert of one key and the statement order of V7 are kept), with the statements of a group sent in **pipeline mode** (one round trip for the group, not one per statement):

- inserts: `INSERT INTO t (cols) OVERRIDING SYSTEM VALUE SELECT ... FROM unnest($1::text[], ...)`, the batch form of the router (**[Needs verification]** V3 of phase 14: that the router accepts it for a reference table; fallback multi-row `VALUES` with typed parameters), at most `applyBatchRows` rows a statement;
- updates: for a run of updates of the same columns, `UPDATE t SET <changed columns> = u.<columns> FROM unnest($1::text[], ...) AS u(...) WHERE t.<key> = u.<key>` (the key is the primary key or the identity index of the Relation message; the batch form of the inserts, review M5); a column that the source did not send (TOAST value unchanged, marker `u`) is left out of the `SET`; an update that changes the distribution column is refused by the router or run as a delete and an insert **[Needs verification]** V7, and if it is the latter and a needed column is `u`, the applier reads the full row from the source by key on a read connection;
- deletes: for a run, `DELETE FROM t USING unnest($1::text[], ...) AS u(...) WHERE t.<key> = u.<key>`, the key being the primary key or identity index that the Relation message names (a table with `REPLICA IDENTITY FULL` is not carried in the first version, section 13);
- truncates: `TRUNCATE t` through the router, with the confirmation that it empties the table on every group;

then `UPDATE kingres_transfer.progress SET commit_lsn = <last>`, and `COMMIT`. The statements run in the session of the service role after `SET ROLE <requesting role>` (R11, V4), `session_replication_role = origin`, `synchronous_commit = on`, `statement_timeout = 0`, `lock_timeout` of a few seconds and `search_path` forced to the schema-qualified names the applier writes in every statement (the lessons of phase 20: no unqualified name, typed parameters, the extension schemas pass `extguard`). A `KS001` or a lost connection repeats the cluster transaction (it never committed, or its progress row says it did and the replay skips it).

The progress row lives in the incoming database, in schema `kingres_transfer`, as a table on the map group's primary (a plain local table: the cluster transaction that writes it and the distributed tables is one two-phase transaction, ADR 0009). It holds the transfer id, the main slot, `commit_lsn` (the commit end LSN of the last applied source transaction), `term` (raised by every new leader before its applier starts, R9), the copy rows and the structure digest. It is dropped at the finish and never carried to the
final database. **Fallback if `SET ROLE` is not carried by the router (V4):** the applier writes as the service role into tables that the requesting role owns, which the design avoids by default (R11); the fallback is to make every object of the private database owned by the service role during the transfer and to give it to the requesting role in the finish (`ALTER ... OWNER TO`), accepting that the structure statements then run as a superuser. That is a weaker bound than ADR 0027's and is
**the owner's decision T-j if V4 fails**; it is listed in section 24 and in the questions file.

**Structure changes.** Every `Relation` message is compared with the digest the preflight stored for the table. A difference stops the applier at that transaction boundary (the whole stream: order across tables is kept), the state becomes `paused` with the code `structure_changed` and the table named, the alert `liveTransferStructureChanged` is raised, and the receiver goes on reading into the spool until its quota is full, after which it stops and R8 limits the retained WAL. The administrator's choices: **restart** the transfer from the beginning with the same options (one click; the old one is
abandoned), or make the source's change undone. Adopting a change on the target (an `ADD COLUMN`) and a resynchronisation of one table are designed as increments after the first release (section 23), because a table that other tables reference by a foreign key cannot be rebuilt alone.

### Level, the cutover and the finish

**Level** means: the administrator has said the writers of the source are stopped (the confirmation text, R7); `kingresd` reads `pg_current_wal_flush_lsn()` of the source, `F`, on a separate connection; the receiver has seen a keepalive or a commit with a WAL end of at least `F`; every received transaction is applied and recorded. On a quiet source the walsender's keepalive after half of `wal_sender_timeout` (30 s by default, P10) is the only wait. A write that reaches the source after `F` (a session that was not stopped) shows up as a later commit; the task
reads `F` again before it accepts the level, and the verification below catches the rest.

**Verification** has three modes in the request: `counts` (default: `count(*)` per table on both sides, in parallel, each side in one transaction of its own), `checksums` (also `sum(hashtextextended(ROW(cols)::text, 0))` per table on both sides under the fixed formats; the same query on the source and, through the router, on the cluster; **the time is the time to read the whole database twice, which the console estimates and which is
downtime**) and `none` (an acknowledgement that the administrator will compare by other means). A difference is `verification_failed` naming the tables; the transfer stays in `cutover`, the writers can be restarted on the source, and the administrator may abandon, or wait and ask again.

**The finish** (`transfer.in.finish`) checks that the foreign keys are valid (they were made and validated in the cutover), sets the sequences, enables the ledger tables the administrator marked (their history starts here; `acknowledgeLedgerRestart` is required in the request, as phase 14c asks), refreshes materialized views, renames the database and removes the objects of the source. The sequences: for each sequence owned by a column, on **every node**, `setval(seq, greatest(source last_value, max(column)))` (the rule of the import, F18 of phase 14); a sequence the source has that no column owns is set from the source's value
without the maximum. After the rename the applications connect to the cluster under the final name. The source is untouched, and its administrator drops the publication that they made (the statement is printed).

### Abandon and failure

`transfer.abandon` removes, in this order: the remote slot (after a check that no walsender uses it, terminating only the backend that the slot names), the remote publication if the transfer made it, then the private database (the marker is checked: owned by the service role, comment `kingres-transfer:<id>`, no other name), then the rows of the record are kept for `retentionDays`.
A leader that is lost in the middle leaves objects that `live_transfer_object` lists, and the janitor removes them at the next pass of a leader; the console shows `left` objects until then. A transfer database of an unfinished transfer is marked in the console as incomplete and carries the word in its name.

## 12. The outgoing transfer

### What the cluster must have, and the preflight

The report (section 13) has, for the cluster: the database's tables by kind; the groups and their primaries and standbys, the addresses of every instance (host and port; a standby's port is the PostgreSQL port plus 1000 plus its number, K15 aside); `wal_level = logical` (always, K13); per group the free replication slots and senders against the need, which is
**per target subscription, one slot and one sender plus up to `max_sync_workers_per_subscription` (2 by default on the target) temporary ones during the copy**, so the preflight asks the administrator for the target's number and computes `groups x (1 + sync workers)` per group; `max_slot_wal_keep_size` and the free space of the WAL volume of every group primary (R8); whether the failover-slot setting
is on (T-g) and, if not, the sentence that a failover of a group ends the transfer; that **no leaf of any table lacks a replica identity** (checked on the leaves of every group, section 13, review M3) (P7: a publication that publishes updates would make the application's `UPDATE` and `DELETE` of such a table fail, so the transfer refuses it, and prints
`ALTER TABLE ... REPLICA IDENTITY FULL` for the administrator to decide; the transfer never runs it); the access preview (section 14); the operations of the cluster that are running (a rebalance in progress refuses the start, T-h); the tables that other publications publish (`dependent_object` of K9 is about table operations, and a user publication of the same tables is not a problem, only a note).

### Which publication on which group

| Table kind | Where it is published | Why |
|---|---|---|
| hash-distributed (also with user partitions) | on **every** group's primary, as the parent, with `publish_via_partition_root = true` | each group holds the rows of its buckets; the changes of its bucket partitions come out under the name of the root the target sees (P6); the bucket hash level is the cluster's own and is not in the target's structure |
| reference | on **one** group's primary (the group of the map primary, recorded at the prepare) | every group holds all of it and every write runs on every group (K5): one stream, or the target would get N copies of every row |
| a table of a distributed schema | on its **owner** group only | the other groups hold an empty shell (K5) |
| local (an ordinary table on one node) | on the group that holds it | |

Every publication has `publish = 'insert, update, delete'` and **no `truncate`**: a `TRUNCATE` of a distributed table runs on every group, and the streams of the groups are not ordered with each other, so a truncate that arrived late on one stream would delete rows that the target had received from another group after its truncate. The report says that `TRUNCATE` is not carried and the cutover's count check finds a table that was truncated meanwhile. A row that moves to another bucket (an update of the distribution column) is a delete on one group and an insert on another with different keys (the key includes the distribution column, K4), so the two streams do not conflict.

The names are `kingres_xfer_<id>` for the publication and the role, and `kingres_xfer_<id>_g<group>` for each slot and each subscription; none matches the `ks_move_` pattern that `check_cluster` polices (K9), and the keeper lists its own.

### The role and the settings the tablesync needs

The role `kingres_xfer_<id>` is made on every primary (and so on every standby by the WAL): `LOGIN REPLICATION`, a random password of 32 characters stored as a SCRAM verifier, `CONNECTION LIMIT` from the number of groups and sync workers, `VALID UNTIL` the end of the transfer's maximum duration (`liveTransfer.maxOutDays`, default 14), `CONNECT` on the database, `SELECT` on the published tables and no table privilege else (but **it is a `REPLICATION` role, with the consequences of section 18**: it can drop, advance and create slots of the group). **`ALTER ROLE ... SET kingres_shard.enable_routing = off`** is its setting: the initial copy of the target runs `COPY (SELECT ... FROM <root>) TO STDOUT` on the walsender (P3), and with routing on the planner
would run a distributed scan and send every group's rows from every group (K1, K6); with it off the query reads the local partitions, which is what a per-group stream needs (K2). The parameter is `PGC_SUSET`, and **no `GRANT SET ON PARAMETER` is needed or made** (review m2): the settings of `pg_db_role_setting` are applied at login at the `SUSET` level (`pg_db_role_setting.c:256`, "the right to insert an option was checked when it was inserted"), and a grant would let the remote role switch routing on again. The setting applies at the login of the walsender session
**[Needs verification]** V2 (that a role setting of a `SUSET` parameter is applied to a replication connection of a non-superuser, on 18 and 19, and that the planner then reads local partitions only; if not, the fallback is to publish the **bucket partitions** under their own names and let the target rename, which loses the root name of the roadmap and is a decision for the owner).
The password is generated **in the request** of `startLiveTransfer`, only its SCRAM verifier goes into the task input (a new leader that re-runs the task cannot lose it, which an in-memory secret would, K16), and the password is returned **once** in that response and is never stored in clear (R4); a lost response is answered by the operation `rotateLiveTransferSecret` (a new password and verifier on every primary; the target's subscriptions need `ALTER SUBSCRIPTION ... CONNECTION`). The role and rule names pass the validator of `RenderHBA` (`render.go:51-68`) in the preflight before anything is stored, because a bad name stored in `live_transfer_access` would break every later apply of the network settings (review m4). Before the password is shown the console says in plain words what the role can do to the group's slots (section 18, T-i).

### The statements for the target (pull)

`getLiveTransferStatements` returns, in order, for the target's administrator: (1) the structure, from the normaliser of phase 14b, **without the bucket level**, as plain tables with their user partitions (the file may be large: it is a staged download); (2) for each group, one `CREATE SUBSCRIPTION kingres_xfer_<id>_g<group> CONNECTION '<hosts> dbname=... user=kingres_xfer_<id> password=<placeholder> sslmode=verify-full sslrootcert=...' PUBLICATION kingres_xfer_<id> WITH (create_slot = false, slot_name = '...',
copy_data = true, streaming = 'parallel', synchronous_commit = 'off'` (the target's own choice), `failover = ...)` where `<hosts>` is the list of the group's instances (`host=a,b,c port=p1,p2,p3 target_session_attrs=primary`, so that after a failover the subscription finds the new primary; **[Needs verification]** V5 that a logical walsender connection honours `target_session_attrs`); the root certificate of the cluster as PEM; the notice that the target needs at least the PostgreSQL major in T-c
and that its tables must exist before the subscriptions are created (a subscription whose table is missing fails). At the cutover, (3) the `setval` statements and the verification queries of section 11's checksum, with values.

### The cut, level, and the comparison

R6's cut: `kingres.create_restore_point('kingres_xfer_<id>_cut')` on the map group primary (K11) returns `restore_lsn` per group, with no distributed transaction half-way through its commit; stored in `live_transfer_group.cut_lsn`. "Level at the cut" is `confirmed_flush_lsn >= cut_lsn` for **every** group. The `confirmed_flush_lsn` of a slot moves on the subscriber's feedback; a restore-point record is no change of a published
table, so the position reaches it by the keepalive and the idle feedback of the apply worker, after half of `wal_sender_timeout` at most **[Needs verification]** V9 (a test with no published change after the cut, on 18 and 19, that the slot confirms the cut's LSN within that bound; if it does not, the cut is followed by one row written to a marker table that the publication includes, as a bucket move does, K7).
With the writers stopped before the cut, level at the cut is the whole database; with the writers running, it says that the target holds everything up to a state of the cluster that never had a half-committed distributed transaction, and may hold more (so no comparison of the data is exact; the cutover task refuses to compare without the writers' stop confirmed).

The comparison is the digests of section 11 (counts, optionally checksums): on the cluster the task reads each table through the router in a transaction of its own; on the target the administrator runs the printed queries and enters the rows in the console (`submitLiveTransferDigests`), or push runs them. `finishLiveTransfer` is accepted when every selected table agrees, or with an acknowledgement. The sequences' `setval` statements carry the values read at the cut,
which with the writers stopped are final.

**No freeze helper in the first release (review M7).** The draft offered `ALTER DATABASE ... SET default_transaction_read_only = on` before the cut. That setting applies to every session that connects afterwards, the router's node sessions, the ledger anchor, the time-partition jobs and the move bookkeeping included, and it was not shown that `create_restore_point` and `check_cluster` work under it. The cutover therefore only **checks and reports** (sessions that still hold a write transaction, prepared transactions) and asks the administrator to stop the writers; the console prints the statement for a person who wants to set the database read-only by hand. A helper may come after a test on a three-group cluster that runs ledger and time-partition jobs (a build step, section 23), and then records the setting in `live_transfer_object` (kind `setting`) before it is made, so that the janitor lifts it.

### Push (built second)

`kingresd` connects to the target with a stored connection (R4, section 14), runs the structure and the subscriptions as the role the administrator named there, reads `pg_stat_subscription` and `pg_subscription_rel` of the target for the tables copied and the lag, runs the digests, and at the end drops the subscriptions (`ALTER SUBSCRIPTION ... DISABLE`, `SET (slot_name = NONE)`, `DROP SUBSCRIPTION`, so that the drop does not reach back for a slot that
the cluster removes itself). The same egress rule applies; the same rule of R2 applies to the target: only the subscriptions and the structure that the statements list, recorded in `live_transfer_object` with `side = 'target'` before they are made, removed or listed as `left`. The target's administrator can always do it by hand with the statements of pull, and the transfer says so when push fails.

## 13. The shape checks

The import of phase 14 refuses a database that it cannot carry without loss ("What the archive does not carry", `data-export-import.md` lines 707 to 725) and a structure that its shape grammar does not recognise. A live transfer carries the same things and loses the same things, so **the refusals of the import apply to the structure of an incoming transfer unchanged (they are the same code), and the export's refusals apply to an outgoing one**; what a stream adds is in the right columns. The report of the preflight lists
every item with its severity: **blocker** (the transfer cannot start), **acknowledge** (it can start if the request names the id of the item), **note**.

| Item | In (the source is another PostgreSQL) | Out (the source is a database of the cluster) |
|---|---|---|
| **Tables without a key** | `tables_without_key`: the stream cannot find the row of an `UPDATE` or `DELETE`. Two ways, each the administrator's: exclude the table (it is then not carried at all); or the table is declared append-only (`acknowledge: insert_only:<table>`), carried by copy and inserts, and a later `UPDATE` or `DELETE` of it on the source stops the applier with `change_not_carried` and the state `paused`. A table without a key above 2 GiB is refused (one chunk). **`REPLICA IDENTITY FULL` is not offered in the first version** (review M2): the old row as a key deletes every duplicate (PostgreSQL's own apply deletes one), never matches a `NULL` column without `IS NOT DISTINCT FROM`, and is undefined for types without an equality operator (`json`, `point`, `xml`); it needs a one-row delete that the router can route, which is a later increment | **blocker** `replica_identity_missing` (P7: the application's updates and deletes would fail once the table is published). The check is made **on the leaves**, per group (review M3): the preflight reads `relreplident` and the usable index of every bucket partition and leaf on every group, because the default identity is the primary key only, a table may be distributed with a unique index over `NOT NULL` columns instead of a primary key (README line 742, 946), and distribution does not carry a replica identity that the user set before it (README line 619, 713). It names each leaf and prints a statement per leaf; the transfer never runs it. So a distributed table can meet this too |
| **Columnar tables** (`kingres_columnar`) | the source has none | inserts are decoded from `kingres_columnar` 0.2 on, need `wal_level = logical` and the library, write about twice the WAL, have no `UPDATE` or `DELETE`, and the order of the changes of different tables in one transaction is not statement order (`contrib/kingres_columnar/README.md:691-719`); the preflight lists them as an acknowledgement `columnar_order`; the structure for the target says no `USING columnar` unless the target is stated to have it |
| **Very large transactions** | protocol version 1 makes the source decode a whole transaction (spilling at `logical_decoding_work_mem`) before it sends it, and the applier then applies it as **one cluster transaction of any size**, prepared on every group; streaming (version 2) needs `Stream*` messages that the first version does not decode. The limit is in the guide; a transaction above `liveTransfer.maxTransactionBytes` (default 8 GiB) stops the applier with a code instead of trying | not applicable |
| **Sequences** | the values are read from the source at the finish and set on every node (section 11); between the copy and the finish the cluster's sequences are behind and nothing uses them (the database is private) | the values are in the statements of the cutover; node-local sequences are per group (F18 of phase 14), so the statement uses the largest value over all groups and the column. **19 only:** a target of major 19 may take them by `FOR ALL SEQUENCES` replication (P12); the transfer does not use it, because the sequences of KingresDB are per node |
| **Large objects** | counted from `pg_largeobject_metadata`; **blocker** `large_objects_present` unless `acknowledgeLargeObjectsLost`, then in the report | the same, from every group |
| **Changes of structure during the transfer** | detected by the stream (section 11), the applier stops, the code `structure_changed`; the source need not be frozen (T-d) | detected by the digest of each published table at every pass; **the target stalls** on the next row that carries a column it lacks, and resumes when its administrator makes the same change; nothing is lost, the retention cap of R8 protects the group. The alert names the table. A table operation of the cluster on a published table is refused by K9 (`dependent_object`) |
| **Functions, procedures, triggers, rules, event triggers, row-level security and policies, publications, subscriptions, foreign data wrappers and servers, extended statistics, collations of its own, security labels** | **refused** with `schema_unrecognised` and the kind (the same list as the import, ADR 0027 decision 3: code of the source is never run) | not in the statements; listed as **not carried** |
| **Roles, grants, ownership, tablespaces, `ALTER DATABASE ... SET`** | not carried: the new database is owned by the requesting role; the report lists the roles that the source's objects had | not carried; the statements make the tables owned by the role the target's administrator runs them as |
| **Ledger tables** | the source has none. The administrator may mark a table to become a ledger table at the finish; its history **starts there** (ADR 0028); `acknowledgeLedgerRestart` is required | carried **as data**: the rows of the ledger table, not its history table, not the chain; the console says "the copy has no history that proves the data was not changed before" (ADR 0028). The tables `kingres.ledger_*` are never published |
| **Partitioned source tables** | the publication on the source is made with `publish_via_partition_root = true` when any selected table is partitioned or has partitions, so the rows arrive under the root's name; the target is recreated from the structure (user partitions by the phase 9 call) | `publish_via_partition_root = true` (P6) |
| **Generated columns, identity columns** | a stored generated column is not sent (the target computes it from the expression, which the grammar limits to built-in immutable functions); an identity `ALWAYS` column is written with `OVERRIDING SYSTEM VALUE` | the same on the target |
| **Unlogged and temporary tables, materialized views, views** | unlogged and temporary tables are not on a stream and are **refused**; views are made at the finish after distribution; materialized views are made `WITH NO DATA` and refreshed at the finish | views and materialized views are in the structure, not published |
| **Extensions** | only the closed list of the import (K21, F16) and `kingres_*` that the import recreates; any other is a refusal (`extension_not_supported`) | the list is printed for the target; the target must have them |
| **Encoding and locale** | the new database gets the source's (K21); a missing locale refuses | the target's database must have the same encoding; printed |
| **Column lists and row filters** | not offered: a table is carried whole | not offered |
| **Foreign keys** | created **at the cutover** (writers stopped, stream level), `NOT VALID` then validated; the time is downtime and is estimated in the preflight; never during the stream, because the applier runs as `origin` and would check the key on replayed history; a violation (the tables were copied at different instants) is reported with the constraint's name and blocks the cutover until the administrator acknowledges `not_valid_constraints:<name>` or fixes the source | in the statements, after the data |
| **A table that the cluster refuses to distribute** | `table_not_eligible` with the blockers of `table_change_report` (K9's kin: a unique key without the distribution column, a function of a non-superuser owner, a dependent view) shown **in the preflight**, before anything is made | not applicable |
| **Time-partition policies of `kingres_timepart`** | not on the source | not carried (they are the cluster's own) |
| **Size and space** | the sum of the sizes of the selected tables, against the free space of the data nodes with the margin of the import (DXR-15) and against `liveTransfer` limits; the estimate of the copy time at `copyMaxMBps` | the sum of the sizes, the WAL that the slots will hold at the current write rate of the database (`pg_stat_database` and the WAL position over the last minutes of the keeper's own samples) |

The preflight report has the fields `{ input digest, blockers[], acknowledgements[], notes[], tables[], estimates, source or cluster facts }` and is valid only for its input digest (`preflight_stale` otherwise).

## 14. Connections, TLS, credentials and access rules

### The connection record and its test

A connection holds host, port, database, user, `sslmode`, and the sealed secrets (password, client key and certificate, root certificate). **`sslmode` is one of `verify-full`, `verify-ca`, `require`**: the modes below `require` (`disable`, `allow`, `prefer`) send the password or the data in clear and are not offered. `verify-full` is the default and needs the root
certificate when the source's certificate is not signed by a public authority; `require` is accepted with the note "the server's identity is not checked". Channel binding is `prefer`. The client certificate is optional (`cert` authentication on the source). The test (`testTransferConnection`) checks, in this order, and names the first that fails with a code and no text of the other server: the address (egress rule), the TCP connection within `connectTimeoutSeconds`,
TLS and the certificate, the login, the database, the version, `wal_level` (in), the attributes of the role, and the rights of section 11. Its result is kept in the record (`last_test_*`).

### Where the connection is made from

**In (M2): from the manager leader only.** The single replication connection, the copier connections and the structure dump all come from the server that is the manager leader at the time, which changes with a failover of the map group (K18, ADR 0018). The source's firewall and `pg_hba.conf` must therefore admit **every server of the cluster that can become the leader**, which is every server; the console lists their addresses, taken from the catalog, and says so in the first step of the assistant. (M1 and M3 would need the servers of the groups too, and the password on each of them: consequence 2 of section 2.)
**Out: the other server connects to every instance that can be a group primary**, directly to the instance's PostgreSQL port (not the client entry point, which cannot choose a group, K15). **Push** adds a connection from the leader to the target.

### Credentials

R4 in mechanism: the sealed file per connection (`internal/credstore`), the generation counter, the leader job that keeps every server level, so that a **new leader can resume without a person**; a passphrase file protects the key of the seal on a server that has one (K19). A secret is entered in the console or `kingres-cli` over the TLS session, travels in a request body that is not logged (the problem and audit code of phase 14, DXR-03), reaches the leader (a follower forwards the
body, which is small), and is never returned. The password that the **outgoing transfer's role** gets is generated by the leader, shown once, and stored only as a SCRAM verifier in the cluster's roles.
The sealed file survives only as long as a transfer or a saved connection needs it: a delete of a connection removes it on every holder, and the removal is part of the janitor.

### The access rules for an outgoing transfer

`pg_hba.conf` is rendered by `RenderHBAWithNodes` from the node rules, the rules of the service role and the administrator's list (K14); names are quoted, so a rule can name the database and the role exactly, and the keyword `replication` (which would match a physical connection only) cannot be written by accident. For a logical walsender the **database field is the database name** (P13, V8). The rules of a transfer are:

```
hostssl  "<database>"  "kingres_xfer_<id>"  <address of the target>  scram-sha-256        (one per address the administrator listed)
```

They are held in `live_transfer_access`, rendered **after the node rules and the service role's rules and before the administrator's list**, so that a general `reject` earlier in the administrator's list cannot silently stop a transfer that the administrator started, and so that the rule can match nothing but its own role and database. They are applied to **every instance of every server**, standbys included (so that the stream can reconnect to a promoted standby), by a reload that the
internal call of section 9 triggers. The address list refuses `all` and prefixes shorter than `/24` (IPv4) or `/64` (IPv6) unless `acknowledge: wide_target_network`; `method` is `scram-sha-256` only (`cert` is possible with a map and is left to the next increment). TLS is required when the cluster has `tlsRequired`, and `hostssl` is the only type written regardless. The same check as the network settings' `wouldLockOut` is written for this case, `acceptsTransferRole(rules, database, role, address)`: the preview in the
preflight evaluates the whole rule list against each target address and says which rule would match first, so a transfer is never started into a rule set that would turn it away.

The rules and the role are removed by `transfer.out.finish` and `transfer.abandon` in this order: slots first (so the stream stops), then the rules (reload), then the role.

### What this does not reopen

Nothing in this section is reachable from SQL. No role can ask the cluster to connect to an address; the only operations that carry an address are the connection record and the transfer, both of `kingres_admin`, both behind `liveTransfer.enabled`, both audited, and the address goes through the egress rule at every use. `postgres_fdw` and `dblink` stay refused for the reason the registry gives (K12 and [extensions.yaml](../../extensions/extensions.yaml)): they reach other servers from SQL, around the router and the bucket map. A transfer is the opposite in each respect: a task, with an owner, a record, a cap and a way out.

## 15. Cluster operations, failover, upgrade and leader change

### How `dataTransfer.enabled` and ADR 0027 relate (the question of the architecture section)

**A separate switch, `liveTransfer.enabled`, with ADR 0027's other rules kept where they still fit.** Reasons: `dataTransfer.enabled` gates the **tag** of phase 14 (K22) and its settings are about staged files (retention, size, quota); a live transfer stages no data file and has a different risk, the one thing phase 14 never did: **a connection from the cluster to a server it does not control**, which is why it is its own switch and why turning one on does not turn the other on. The rules of ADR 0027 that carry over: `kingres_admin` is needed (decision 2); the PostgreSQL privileges
bound what the role can read and write (decision 3, by `SET ROLE`, R11); no server text reaches a task, a problem, the audit log or the log (DXR-03). The rules that do not carry over, with the reason: "a leader change ends a transfer" (decision 4) cannot hold for a transfer of days that a rolling upgrade moves the leader under, so the record, the credential store and the progress row replace the files and the role connection that kept it on one leader; and the role's own connection, which exists only on the
server where the role signed in (F3 of phase 14), is replaced by the service session's `SET ROLE` (V4, with the fallback and its cost in section 11). A new ADR records the departure (section 23, task 1).

### The table

| Operation | Incoming transfer | Outgoing transfer |
|---|---|---|
| **Failover of a shard group** | not excluded. A statement of the applier that meets it fails with `KS001` or a connection error and is repeated; the progress row makes it exactly once (R9). The tasks of the transfer that create catalogs (`transfer.in.prepare`, `transfer.in.postcopy`, `transfer.in.finish`) are excluded by and exclude a failover like `database.create` (K17) | **not excluded, and it ends the stream of that group unless the slots follow (T-g).** Without T-g the slot of the failed primary is gone (K8): the transfer becomes `broken` with `transfer_stream_broken`, an alert, and the statement list for the target's administrator to drop the subscriptions; the administrator then **restarts** the transfer (one click, a new transfer with the same options; the target's tables are to be emptied first, and the statements say how). With T-g on, the slot is synced to the standbys and the target's subscription reconnects to the new primary through its host list; every change is delivered once **[Needs verification]** V5 on 18 and 19 |
| **Bucket move, split, rebalance (manual), schema move, drain or removal of a server** | not excluded; the incoming database is an ordinary database of the cluster (its name does not match the private name that the import's walks skip, and the transfer must not match it either), so its buckets are rebalanced like any; the applier throttles while the operation runs (R5, `giveWay`) and its writes see the switch of a move as `KS001` and repeat | **T-h.** A move changes the group that a bucket's changes come from, and the stream of the old group may still hold changes the stream of the new group would overtake, so the target could end with an old row over a new one; and a copy that meets a move may copy a bucket from neither or both groups. **[Recommendation]**: a manual operation of this list on a database with an active outgoing transfer is refused with 409 `transfer_in_progress` and the id of the transfer; the request may carry `endTransfers: true` and a confirmation, which **abandons** the transfer (in the same transaction of the system database, so the two are one decision) and
  then proceeds. The **automatic** rebalance skips such a database and reports it as skipped (the report already has skipped moves, K25). This is the owner's decision T-h, because the rule "a task gives way and never holds one up" can be read to forbid even a refusal |
| **Table operations** (`create_distributed_table`, `alter`, `undistribute`, online variants, partition operations) | on the private database none is possible (nobody connects); after the finish it is an ordinary database | refused by the extension for a published table (`dependent_object`, K9). The preflight lists the tables that are published, and a plain `ALTER TABLE ... ADD COLUMN` is not refused (section 13) |
| **Server add** | not excluded; the new server gets the private database like any | allowed; the console says that the host list of the subscriptions is now incomplete (`liveTransferConnectionHint`, an alert of `info` kind) and prints `ALTER SUBSCRIPTION ... CONNECTION` for each group. **With T-g on, a server add, a removal and a standby rebuild also change `synchronized_standby_slots`** (the list is maintained where `synchronous_standby_names` is, section 15) |
| **Upgrade (phase 19) and restart of any server** | the leader restarts last by the upgrade's own order; the leader change resumes the transfer (section 10); the transfer never asks for a restart. A mixed-version cluster runs the keeper only on a leader that has the migration; the switch cannot be turned on until every server has the capability (a check in the setter) | a restart of a group primary is a failover of it, as above |
| **Leader change** | resumes from the record: the keeper starts the goroutines; the receiver asks the slot from its `confirmed_flush_lsn`; tables in `copying` are emptied and copied again (a limit of the first version) | the keeper resumes observing; nothing is lost, nothing is in the leader's memory |
| **Configuration restart of an instance (`config.restart`)** | as a failover of that group | as a failover of that group |
| **Extension update (`kingres_shard`, `kingres_ledger`)** | not blocked: the private database is an ordinary database, updated like any; the applier's statements are schema-qualified and typed, so they do not depend on the extension's version | the update is a task that already takes `create_restore_point`; it is unaffected |
| **A user's own publication or subscription (T-e)** | not applicable (a subscription on a group primary is the user's own) | a user publication of the same tables adds a slot; not restricted. **[Recommendation]** observe only: the keeper lists every logical slot that is not a bucket move's or a transfer's, with its retained bytes, and raises `foreignSlotRetainsWal` (a new alert kind, warning) above the same cap as R8 without ever dropping a slot it did not make; what the extension already refuses stays refused (K9, K12) |

### T-g in mechanism: slots that follow a failover

The cluster setting `liveTransfer.failoverSlots` (off by default) is a request to `kingresd` and is **not** applied by a transfer. When an administrator switches it on, a task `transfer.failoverslots.apply` (subject `cluster/failover-slots`, excluded by and excluding a failover) does, for each group and **one standby at a time**: writes `primary_conninfo` with a database name (`postgres`; `ReplicationConninfo` takes the database it is given, K8: today it is called with an empty one), `hot_standby_feedback = on` and
`sync_replication_slots = on` into the managed settings of the standby and reloads it (all three are `SIGHUP`; the change of `primary_conninfo` restarts that standby's WAL receiver, never the instance, and the task waits until the standby streams again); on the primary, `synchronized_standby_slots` with the physical slot names of its standbys. Slots of outgoing transfers are then created with `failover = true` (P9; `pg_proc.dat:11474`); the standbys created or rebuilt later carry the settings
(the builder's conninfo and defaults read the cluster setting). **Costs the owner must know (review M4):** (a) `synchronized_standby_slots` (SIGHUP, `guc_tables.c:4959`) makes the walsender of a failover slot **wait for every listed standby**, so a listed standby that is down, being rebuilt or removed **stalls the stream of every transfer of its group**; the list therefore holds only standbys that are streaming and synchronous, and is **maintained wherever `synchronous_standby_names` is maintained** (add, remove, rebuild, failover), not only by the switch-on task; (b) `hot_standby_feedback = on` lets a long query on a standby hold back the vacuum of the primary, a cluster-wide effect of this opt-in setting; (c) a standby that lags is skipped by the task, and its slots are not failover-safe. Switching it off reverses the order and drops nothing that a running transfer needs. Until the task has finished for a group, a transfer that starts is told that its slots for that group are **not** failover-safe. Each standby needs `wal_level >= logical` (it has it, K13). The PostgreSQL 19 variant is the same (P9) and `idle_replication_slot_timeout`
(18 and 19, default 0) must stay 0 on the primaries for a slot that the target uses rarely; the keeper's own caps (R8) do that job. Not applied on a standby that lags: the task skips it with the reason and tells the administrator, since a synced slot of a standby that is behind is not usable (the `slotsync.c` comment: such a slot is marked temporary until the primary catches up).

## 16. Console

A new page **Transfers** (`/transfers`, the router entry `{ path: 'transfers', name: 'transfers' }`, a card in the navigation next to Rebalance), visible to `kingres_ops` and above, actions for `kingres_admin`. It is built with the components of the existing pages (the settings panel pattern of phase 14's data transfer card, the task progress of the Rebalance page).

- **Off state.** The page says what the feature is, that it is off, and gives the switch to an administrator (with the sentences of R1 and the warning that it connects this cluster to other servers). For other roles it says who can switch it on. Nothing else is shown and no request except the settings is made.
- **Connections tab.** A table of saved connections (name, host, database, user, `sslmode`, last test and its code); "Add a connection" is a dialog with the fields of section 14, the secrets as write-only inputs, the **list of cluster server addresses that the source must admit** shown on the same dialog, a "Test" that shows each check with its code and no server text. Deleting is refused while in use.
- **New transfer, an assistant.** Step 1, **In or out**. *In:* choose a connection; run the preflight (a task with progress); the report with its blockers, acknowledgements (each a checkbox that names its id) and notes; the table list with the kind and distribution proposed for each table, editable; the estimates (size, copy time, retained WAL); the limits. *Out:* choose pull or push, the networks the target connects from, the tables; the report; the access preview with the rule that would match;
  the failover warning (T-g) and the note that rebalances will be refused. Step last: "Start", which asks to type the database name. The outgoing start shows the **one-time password** with a copy button and the sentence "this is not shown again".
- **The transfer page.** The state, in words (copying 3 of 14 tables, streaming, lag 2 s, waiting for the target to connect); per table: state, rows copied, rows applied; per group (out): slot, retained bytes, confirmed position, idle time; the **statements** for the target with copy buttons (pull); the structure download; the alerts of this transfer; **Pause**, **Resume**, **Cutover** (a dialog: "the writers of the source are stopped" must be typed; the option for verification and the list of sessions that still write), **Abandon** (a dialog that lists what will be removed on each side, in the words of R13). After the cutover: the verification result, and for out the digests table where the administrator pastes the target's results (pull) with a per-table match mark.
  The page says in one box what is consistent (R6) and, for out, that a failover ends the stream unless failover-safe slots are on, with a link to that setting.
- **Error and empty states.** An unreadable switch (no system database) shows "cannot read the setting; nothing was started"; a lost leader shows the last record with its age; a `broken` transfer shows the one next action the problem names; an empty list shows the assistant button.
- **Elsewhere.** The Rebalance page and the confirm dialogs of a move, a split, a schema move and the removal of a server show the 409 `transfer_in_progress` and the "end the transfer and continue" confirmation (T-h). The Settings page has the `liveTransfer` card with the settings of section 7. The page of a database shows a badge while an outgoing transfer of it is active and "incomplete, being transferred in" on the private database. The Tasks and Alerts pages show the new kinds.

## 17. kingres-cli

Every operation of section 8 is a command (the table of `internal/cli/commands.go`, with the `Op` name, flags and the `Async` mark for the 202 ones); a test of the table checks that each operation of the tag has a command (the existing coverage test, `coverage.go`).

| Command | Operation | Notes |
|---|---|---|
| `kingres-cli transfer connection list`, `show NAME`, `delete NAME` | `listTransferConnections`, `getTransferConnection`, `deleteTransferConnection` | |
| `kingres-cli transfer connection add NAME --host H --port P --database D --user U --sslmode verify-full [--password-file F] [--root-cert-file F] [--client-cert-file F --client-key-file F]` | `createTransferConnection` | the secrets come from files or the terminal prompt (`x/term`, as the login does), never from a flag value; `--password-file -` reads standard input |
| `kingres-cli transfer connection test NAME` | `testTransferConnection` | prints the checks |
| `kingres-cli transfer connection set NAME ...` | `updateTransferConnection` | the same flags |
| `kingres-cli transfer create --in --connection NAME --database DB [--table T ...] [--distribute T=COLUMN ...] [--reference T ...] [--exclude T ...]` and `--out --database DB --mode pull [--target-network CIDR ...]` | `createLiveTransfer` | a plan file (`--plan FILE`, JSON of `LiveTransferCreate`) replaces the flags |
| `kingres-cli transfer preflight ID [--wait]` | `preflightLiveTransfer` then `getLiveTransfer` | prints blockers, acknowledgements, notes; non-zero exit when blockers exist |
| `kingres-cli transfer start ID --confirm DB [--acknowledge ITEM ...]` | `startLiveTransfer` | for `--out` prints the one-time password once, with a warning, to the terminal only (not to a pipe unless `--print-secret-to-stdout` is given) |
| `kingres-cli transfer progress ID [--watch]`, `list`, `show ID` | `getLiveTransferProgress`, `listLiveTransfers`, `getLiveTransfer` | `--output json` for scripts |
| `kingres-cli transfer statements ID [--save-dir D]` | `getLiveTransferStatements` | writes the structure file and the numbered statements |
| `kingres-cli transfer digests ID --file F` | `submitLiveTransferDigests` | the file is the output of the printed queries |
| `kingres-cli transfer rotate-secret ID` (`rotateLiveTransferSecret`), `kingres-cli transfer pause ID`, `resume ID`, `abandon ID --confirm DB` | | |
| `kingres-cli transfer cutover ID --confirm-writers-stopped [--verify counts\|checksums\|none]` | `cutoverLiveTransfer` | |
| `kingres-cli transfer finish ID` | `finishLiveTransfer` | out only |
| `kingres-cli settings live-transfer show`, `set --enabled true ...` | `getClusterSettings`, `updateClusterSettings` | the existing settings command gains the block |
| `kingres-cli rebalance start --end-transfers` (and the other commands of the list in section 8) | `startRebalance` ... | the added flag |

The documentation (`kingres/docs/guide`, a chapter "Migrating into KingresDB" and one "Moving out of KingresDB", the page of `limitations.md`, the wiki) and the packaging (the command's completion files) are part of the same change as the command. Tests: golden output of each command, the flag-to-body mapping, the refusal to print a secret to a pipe, and the exit codes.

## 18. Alerts, metrics, audit, roles

**Alerts** (new `AlertKind` members of the closed enum; one open alert per kind and subject; the manager leader's monitor raises and clears them):

| Kind | Subject | Level | Raised when |
|---|---|---|---|
| `liveTransferBehind` | transfer id | warning, critical at ten times | lag above `lagWarnSeconds`, in the transfer's stream or for a group |
| `liveTransferSlotBehind` | transfer id and group or `source` | warning at 50 percent of `maxRetainedWalBytes`, critical at 100 | R8 |
| `liveTransferBroken` | transfer id | critical | the slot is lost or the stream cannot continue (state `broken`) |
| `liveTransferStructureChanged` | transfer id and table | warning | section 13 |
| `liveTransferWaiting` | transfer id | warning | an outgoing transfer waited more than `maxIdleSlotMinutes / 2` for the target to connect |
| `liveTransferCleanupLeft` | transfer id | warning | an object of R13 is `left` after three janitor passes |
| `liveTransferConnectionHint` | transfer id | info | the instances of a group changed after the statements were printed |
| `foreignSlotRetainsWal` | server and slot | warning | T-e |
| `clusterSlotMissing` | server and slot | critical | a physical slot of a standby, a slot of a running bucket move or a slot of another transfer is not there (R18) |
| `slotHeadroomLow` | server | warning | the free replication slots or senders of a primary fall under what a standby build and a move need (R18) |

**Metrics** (Prometheus text of `kingresd`, registered when the service starts, so absent while off, R1): `kingres_live_transfers{direction,state}`, `kingres_live_transfer_lag_bytes{transfer}`, `kingres_live_transfer_applied_transactions_total`, `kingres_live_transfer_rows_copied_total`, `kingres_live_transfer_retained_wal_bytes{transfer,group}`, `kingres_live_transfer_errors_total{code}`. The label `transfer` is the numeric id, never a name of a database or a host.

**Audit** (new actions of the closed enum, each with the transfer id and the codes, never a secret, a host name of the other server beyond its saved connection name, or a value of data): `createTransferConnection`, `updateTransferConnection`, `deleteTransferConnection`, `testTransferConnection`, `createLiveTransfer`, `preflightLiveTransfer`, `startLiveTransfer`, `pauseLiveTransfer`, `resumeLiveTransfer`, `cutoverLiveTransfer`, `finishLiveTransfer`, `abandonLiveTransfer`,
`submitLiveTransferDigests`, `updateLiveTransferSettings`, `liveTransfer.completed`, `liveTransfer.broken`, `liveTransfer.cleanup`, and the system events of the keeper (`liveTransfer.slotDropped` with the reason R8).

**Roles.** `kingres_admin`: connections, create, start, cutover, finish, abandon, the digests, the statements, and the settings; `kingres_ops`: list and read (the record, the progress, the connections without secrets); `kingres_readonly`: nothing of the tag (the records name tables and hosts). No fifth cluster role (ADR 0027's alternative stays rejected). The PostgreSQL privileges of the requesting role bound what an incoming transfer reads of its own choice: it needs `CREATEDB`, as the import does (F22).

### What the role of an outgoing transfer can do, said plainly (review B1, m2, m3)

The roadmap asks for "a role that may replicate only what is published". PostgreSQL does not give that, and the first draft of this design understated what it costs. Facts, read in the tree:

- Every operation on a replication slot needs the `REPLICATION` attribute and **nothing more**: `CheckSlotPermissions` checks only `has_rolreplication` (`slot.c:1556-1564`), and it is the only check of `pg_drop_replication_slot` (`slotfuncs.c:218-229`), of the slot-creation, copy and advance functions (`slotfuncs.c:79, 185, 524, 624, 901`) and of the walsender commands. The check does not look at who owns a slot or at which database it belongs to.
- The hba rule of section 14 admits the role's database connections, and a database walsender accepts SQL (`hba.c:1001-1010`: a database walsender matches database names). So whoever holds the password can, from the admitted address, **drop, advance or create any slot of the group primary**: the physical slot of a standby (`standby.SlotName`, `agent_ops.go:62`; its loss makes the primary recycle WAL and the standby must be rebuilt), a slot of a bucket move (`ks_move_<id>`; the move is undone), a slot of **another outgoing transfer** of the same database (a drop ends it; an advance makes that target miss changes **silently**), and it can create slots until `max_replication_slots` is exhausted (the floor is only 2 plus the replicas, K13), which blocks standby builds and bucket moves. `CONNECTION LIMIT` does not bound slots.
- It can also decode the changes of every table of the database with a slot and an output plugin of its own (the publication is chosen by the client; the decoding code checks no table privilege), connect through `PUBLIC`'s `CONNECT`, read `pg_catalog` and the extension's catalog tables (the bucket map), and open ordinary SQL sessions. `SELECT` is granted on the published tables and governs the **copy**, not the stream. Which output plugins the packages install is **[Needs verification]** V10.
- The role cannot write rows (no `INSERT`, `UPDATE` or `DELETE` privilege), but "writes nothing" is not true of slots.

**What cannot be narrowed.** There is no PostgreSQL setting that limits a `REPLICATION` role to its own slots, and no way to do it without a patch of the core (ADR 0001). A password for such a role is a credential that can damage the replication of the group. **What the cluster does about it** (rule R18): the role exists only for the transfer (`VALID UNTIL`), is admitted from the listed addresses only, and has a connection limit; every keeper pass checks that every physical slot of every standby, every slot of a running bucket move and every slot of every other transfer **exists**, with a critical alert `clusterSlotMissing` the moment one does not; the pass raises `slotHeadroomLow` when the free slots of a primary fall under what a standby build and a move need, and `foreignSlotRetainsWal` (T-e) for any slot that is not the cluster's own; the preflight demands that headroom before it starts. These **detect and limit**: they do not prevent a malicious or careless holder of the password from dropping a slot, and a dropped standby slot costs a standby rebuild. The owner decides whether this credential may be given to a third party at all (question T-i); the console and the guide say the sentence in plain words before the password is shown.

## 19. Upgrade and compatibility

- **From the previous release.** The migration is additive (new tables and a new function and trigger; nothing of an existing table changes) and runs with the others at the start of the manager leader. The new operations are additive in the contract (revision 0.NN.0); a client that does not know them is not affected. The five operations that gain `endTransfers` accept the absence of it as before.
- **Mixed versions during an upgrade.** The switch cannot be turned on while any server runs a version without the feature (the setter asks every server for its capability through the existing members call; unreachable servers count as without). The keeper and the service run only on a leader that has the migration; the upgrade of phase 19 restarts the leader last, so the old leader never meets a transfer record it cannot read. A cluster that is rolled back leaves the new tables in place and unused; an active transfer
  at the time of a rollback is `abandoned` by the administrator first (the console and the upgrade's preflight say so: phase 19's run refuses to start while a transfer is active **unless** the administrator names it; this is the one place where this feature may hold up an upgrade, and the reason is that the new leader may be the old software).
- **PostgreSQL majors.** One source for 18 and 19 (R16). The differences that the code handles: on 19 `wal_level` may be `replica` with a logical slot present (P12; the cluster still writes `logical`, K13, so nothing changes); the column names of `pg_stat_subscription_stats` differ (the move code reads through `to_jsonb`, K7, and this feature reads the **other** server's catalogs by the same rule); `FOR ALL SEQUENCES` and the sequence sync exist on 19 and are **not used**; `retain_dead_tuples` and `max_retention_duration` are subscription options of a 19 target
  that the printed statements do not set. The **other side's** majors are T-c: in the incoming direction the source's `server_version_num` must be at least the floor of T-c (**[Recommendation]** 15; an option goes down to 12) and no newer than this cluster's `pg_dump`; in the outgoing direction the target's subscriptions are standard from 15 on (`streaming = 'parallel'` needs 16; the statements choose the option by the target's version, which the connection test or the administrator states).
- **Moving between two KingresDB clusters.** It works as a transfer between a PostgreSQL and a cluster, with the limits of section 13: the distribution of the source is lost in the structure the other side sees and chosen again by the assistant; the ledger chain is not carried.

## 20. Failure modes

| # | Failure | What happens | What it leaves, and what the administrator does |
|---|---|---|---|
| F1 | The leader changes during an incoming copy | the new leader's keeper starts the goroutines; tables in `copying` are emptied and copied again with a new `copy_lsn`; tables `copied` stay | nothing; the transfer is slower. The main slot kept its WAL; R8 watches it |
| F2 | The leader changes during the stream | the receiver asks the slot from `confirmed_flush_lsn`, which is never ahead of the progress row; the applier skips what the row covers | nothing |
| F3 | A group of the cluster fails over during an incoming transfer | the statement fails (`KS001` or a connection error) and is repeated; if its cluster transaction committed, the progress row says so | nothing |
| F4 | The connection to the source drops | the receiver reconnects with backoff (1 s to 60 s); the slot waits; lag grows; `liveTransferBehind` | nothing, unless the cap of R8 is reached (F5) |
| F5 | The slot on the source holds more than `maxRetainedWalBytes` | the keeper drops the slot and sets `broken`, critical alert | the private database is complete up to the last applied change and is not final; the administrator restarts the transfer (a new slot and a copy) or abandons |
| F6 | The slot of the source is invalidated or dropped by someone, **or lost because the source failed over** (a slot that is not a failover slot is gone on the new primary) | the stream fails with the PostgreSQL code mapped to `transfer_stream_broken` | as F5; a source of 17 or later whose standbys are set up keeps a slot made with `FAILOVER`, which the transfer asks for but cannot check |
| F7 | The source's administrator drops the table or changes it | `structure_changed` (change) or the stream's `relation` error (drop): the applier stops at a boundary, `paused` | restart the transfer |
| F8 | Disk of the source fills for another reason | the source's problem; the transfer's slot is one cause the keeper reports | the transfer may be abandoned, which drops the slot |
| F9 | The cluster has no room (a group's disk fills during the copy) | the copy's `COPY` fails; the table is `failed` with `no_space`; the keeper pauses the transfer before the next table | free space or abandon |
| F10 | A hostile structure | refused by the grammar in the preflight (`schema_unrecognised`) | nothing is created |
| F11 | The requesting role is dropped or demoted | the next step fails with the role's code (DXR-23); the stream's applier stops at a boundary | the private database is kept; an administrator abandons or an administrator with the same role name resumes |
| F12 | Outgoing: the target never connects | `waiting_target`, the alert at half of `maxIdleSlotMinutes`, then the slots are dropped and the transfer is `broken` | the role, rules and publications are removed by abandon; the statements stay valid for a restart |
| F13 | Outgoing: the target is slow or stopped | the slots retain WAL on the groups; `liveTransferSlotBehind`, then at the cap the keeper drops that group's slot, `broken` | restart; the target's tables are emptied first (the statement is printed) |
| F14 | Outgoing: a group fails over | as section 15: `broken` without T-g; resumes with T-g | as there |
| F15 | Outgoing: a standby is rebuilt or a server is added | the host list of the statements is incomplete; `liveTransferConnectionHint`. With T-g **off** the stream is unaffected; with T-g **on** a standby that is down or being rebuilt and is still in `synchronized_standby_slots` **stalls the stream** until the list is updated (section 15) | the printed `ALTER SUBSCRIPTION ... CONNECTION`; the alert `liveTransferBehind` names the group |
| F27 | The role of an outgoing transfer (or anybody holding its password) drops, advances or creates a slot of the group | the next keeper pass finds a missing standby, move or transfer slot (`clusterSlotMissing`, critical) or too few free slots (`slotHeadroomLow`); an advanced slot is **not visible** to the cluster, and that target misses changes silently | R18 detects and limits and does not prevent; the verification at the cutover (counts) finds a target that missed changes; a standby whose slot was dropped is rebuilt; T-i |
| F28 | The source's session settings differ (`DateStyle`, `IntervalStyle`, float digits) | the connection is opened with the fixed options and the server's report is checked (R17); a difference refuses to read | none |
| F16 | Outgoing: the pg_hba rule is turned away by an earlier rule | prevented in the preflight (`acceptsTransferRole`); if the rules change later, the target's log shows the refusal | the administrator edits the rules |
| F17 | Outgoing: a table of the stream is truncated or dropped on the cluster | a truncate is not carried (the count check finds it); a drop of a published table is refused by PostgreSQL while the publication exists (the owner must drop the publication, which the DDL does not) | `dependent_object` explains |
| F18 | A manual rebalance, move or removal during an outgoing transfer | 409 `transfer_in_progress`; with `endTransfers`, the transfer is abandoned in the same decision | as an abandon |
| F19 | The keeper's term ends in the middle of dropping objects | `live_transfer_object` lists what is `planned` or `created`; the next leader's janitor drops them | `liveTransferCleanupLeft` after three passes |
| F20 | `kingresd` is killed between creating a remote object and recording `created` | the row says `planned`; the janitor looks the object up by name on the source and drops it | none |
| F21 | The switch is turned off | refused while a transfer is active (R1); if the system database is unreadable, nothing new starts and nothing running is closed | |
| F22 | The password of the source is changed by its owner | the connection fails (`auth_failed`); the transfer is `paused` with the code | `updateTransferConnection` with the new password; resume |
| F23 | The cutover is asked with writers still running | the level check finds a later commit and does not accept; the verification finds a difference | the writers must be stopped; the task pauses or returns to `streaming` |
| F24 | The cutover's verification fails | `verification_failed`, the tables named; the transfer stays in `cutover`; nothing is renamed | abandon, or fix and ask again |
| F25 | The rename fails (a session of the database that does not end) | retried as V8's code does (55006, up to 40 times); then the task pauses as `Committed` has not been set yet: it fails back to `cutover` | the administrator asks again |
| F26 | The rows of the system database are lost with the map group (a restore) | the records are gone; the objects on both sides remain | a documented procedure lists the slots and publications by name pattern `kingres_xfer_` and removes them; the keeper's janitor also looks for the pattern on the groups of the cluster; on a source it cannot, without a record, so the console says to drop them by hand |

## 21. Test plan

**Spikes that decide the design, run first and written into the document with their results (as phase 14 did):**

| # | Question | How | Decides |
|---|---|---|---|
| V1 | An apply worker of a native subscription: into the parent of a distributed table on a group, with a row of another group's bucket; with a bucket partition named; into a reference table | three-group cluster, 18 and 19: a subscription from a plain PostgreSQL; read the worker's errors | consequence 1 of section 2, the rejection of M1b and M3's claims |
| V2 | The role of the outgoing transfer: `ALTER ROLE ... SET kingres_shard.enable_routing = off` is applied to a replication connection; a target's tablesync of a distributed root reads only local rows; with routing on it reads all | cluster of three groups, a target of 15 to 19 | the whole of section 12; the fallback (publish bucket partitions) |
| V3 | The router accepts the batch insert form for a reference table (phase 14's V3); a partitioned table with the form | as phase 14 | section 11, applier |
| V4 | `SET ROLE` of the service session is honoured by the router's node connections, the forwarded proof and the guards | cluster test: a role that owns a distributed table, a routed insert from a service session after `SET ROLE`, with the log of each node's `current_user` | R11; its fallback is an owner decision (T-j). **Note (review m11):** the router opens its node connections as the current user, so the requesting role must be able to **connect to the private database on every node**; this is the one exception to R10's "nobody but the service role connects", limited to the applier's sessions and to that role, and it must be shown by this test that the role has no interactive path (no login from clients: the hba rules of the private database name only the service role and the nodes) |
| V5 | Failover-safe slots on KingresDB's standbys on 18 and 19: the settings of section 15, a failover of a group, a target of 15 to 19 with a host list: the slot survives, the target resumes, every change once; and `target_session_attrs` on a logical walsender | cluster test with write load and a model | T-g and section 15 |
| V6 | `pgx` replication connections: `IDENTIFY_SYSTEM`, a temporary slot with `SNAPSHOT 'use'` inside a transaction, a `COPY (SELECT ...)` on it, `START_REPLICATION` with `proto_version 1`, standby status updates, on sources 15 to 19 | a Go test against five servers | section 5, 11; whether a module is added |
| V7 | An update of the distribution column through the router: refused or a delete and an insert; the effect on the applier | cluster test | section 11 |
| V8 | A logical walsender is matched by `pg_hba.conf` on the database name; the rule of section 14 admits it and the keyword is not needed; a client with `hostssl` and a wrong role is refused | two servers | section 14 |
| V9 | The slot of a group confirms the LSN of a restore point with no published change after it, within `wal_sender_timeout / 2` | cluster test, 18 and 19 | the cut of section 12; the marker fallback |
| V10 | Which output plugins the packages install | package listing | the limit above |
| S1 | The throughput of the applier and of a routed copy | section 22 | T-a |

**Unit tests (Go, no database).** The decoder of `pgoutput` with a corpus of captured streams of every message kind and a fuzzer; the applier against an in-memory model of a table with a crash injected after every statement (R9); the state machine of a transfer (every edge, no automatic edge to the cutover, R7); the egress rule; the redactor over the texts of PostgreSQL errors (R4); `acceptsTransferRole` against the rule renderer (the same cases as `wouldLockOut`); the renderer with the second rule list (the order, the quoting, the refusal of a bad name); the round trip of `live_transfer` records with the closed enums; the preflight classification (every row of section 13); the cap arithmetic (R8); the contract operation table, the CLI coverage test and the audit enum.

**Cluster tests, each on PostgreSQL 18 and 19 and from the sources and to the targets of T-c (15, 16, 17, 18 and 19 each way; 12 to 14 too if the owner takes that option):** tests 13 to 15 below were added after the review.

13. *Unchanged data* (R17): a source whose role and database have `DateStyle = 'SQL, DMY'`, `IntervalStyle = sql_standard`, `extra_float_digits = 0`; every type of the type list; the target equals the source row for row, and a connection that cannot be forced refuses to read.
14. *The fence* (R9): two appliers at once, a stale term, an in-doubt two-phase commit resolved late, a leader change between prepare and commit, a group failover in the middle: no change twice, none lost, the old applier stops at its next fence.
15. *The slots of the cluster* (R18, F27): a transfer role drops a standby's slot, a move's slot and another transfer's slot, advances one, fills the slots; the keeper's next pass names each; the damage is the documented one; and a source publication with a row filter, a column list or no `delete` is a blocker (M6).

1. *In, the whole path*, under a write load on the source, three groups: every table kind (local, reference, distributed, user-partitioned, distributed schema, a table with an identity column, a TOAST column that an update leaves unchanged, a table of every type in the type list, a `NULL`-heavy table), a cutover, the target compared **row for row** with the source (R6, the standard of the roadmap's task 11).
2. *In under faults*: kill of `kingresd` (leader) at every step, a leader change in the copy and in the stream, a failover of each group, a lost connection, the source's restart, a slot dropped by hand, a source with a long transaction while the temporary slot waits; in each case the final target equals the source or the transfer ends `broken` with nothing lost silently (R9).
3. *In, abandon at every state*: the source has no `kingres_xfer_` object and no slot (R2), compared by the log of statements the source received; the private database is gone; a database of the same name made by another role is untouched (R10).
4. *Out, the whole path* under a write load on a three-group cluster, to every target major: pull with the printed statements run by the test, a cutover with `create_restore_point`, the digests compared, the sequences; a distributed transaction across two groups with a stream held back on one (R6); the target equals the cluster at the cut.
5. *Out under faults*: a failover of a group with T-g off (the transfer is `broken` and the message is right) and on (V5); a target that never connects and one that is stopped (R8: slots dropped, disk never below reserve); a group primary's restart; a rebalance requested (409; `endTransfers` abandons); a standby rebuilt.
6. *The access rules*: the rules are in `pg_hba.conf` of every instance; a client from another address is refused; a rule earlier in the administrator's list that rejects does not stop the transfer; the rules and the role are gone after finish and abandon (reload counted); the rule list never admits `all`.
7. *Off means nothing* (R1): with the switch off, no extra session, rule or goroutine; the setter refuses off with an active transfer; an unreadable switch starts nothing and closes nothing.
8. *Giving way* (R5): a rebalance, a drain, a failover and an upgrade during an incoming transfer are not delayed by more than a transaction; with `giveWay` off the applier is not throttled.
9. *Credentials* (R4): no secret in the system database, the audit log, the log, the process list, the environment of `pg_dump`, or any response; a new leader resumes a transfer that was started before the old leader died.
10. *The roles*: every operation's role, a `kingres_readonly` refusal, a `kingres_ops` read, the 403 while off.
11. *A hostile source*: the corpus of hostile structures of phase 14 and a source with objects the grammar refuses; nothing runs as a superuser (R11).
12. *Mixed versions*: the switch refuses to go on; a transfer survives the upgrade of phase 19's run.

**Console tests** (unit tests of the components and an end-to-end run against a test server): the assistant steps, the off state, the one-time password shown once, the cutover dialog's confirmation, the 409 dialogs of other pages. **CLI tests**: section 17.

## 22. Measurement plan

Numbers are provisional until measured; a result is written into this document and into the defaults.

| # | What | How | Gate or use |
|---|---|---|---|
| M1 | The applier's throughput by `applyGroupTx` and `applyBatchRows` | the recorded stream of S1, groups of 1, 10, 100, 1000 source transactions, single-group and cross-group transactions | **S1 gate:** 2,000 transactions a second with batched statements and pipeline mode; if it fails, the levers are N appliers split by a hash of (table, key), each with its own progress row and term (order matters per key, not across keys), and a lower gate shown to the owner; sets the defaults |
| M2 | A routed copy's speed per table and in parallel | tables of 10 GB of three shapes (narrow, wide, TOAST-heavy), 1, 2, 4, 8 workers | 50 MB/s per table at four tables; sets `copyWorkers` |
| M3 | The cost on the source of one slot and the copy's snapshot | a source under pgbench: CPU of the walsender and of the temporary slots, the horizon held by the copy's snapshot | the report's warning; `copyMaxMBps` |
| M4 | The cost on a group of an outgoing slot per target subscription | a three-group cluster under write load: WAL retained, CPU of walsenders, with one and four subscriptions per group | the preflight's numbers |
| M5 | The level wait of an outgoing cut | the time for `confirmed_flush_lsn` to reach a restore point on a quiet and on a busy group | V9, `cutoverWaitMinutes` |
| M6 | The verification time | counts and checksums of 100 GB on both sides | the estimate in the console |
| M7 | The leader-change gap | the time from the kill of the leader to the first applied transaction of the new one | R5, the documentation |

## 23. Build order

Each step ends with what it delivers and how it is verified. The REST contract revision (0.NN.0) and the migration (00NN) are **taken at the merge**, in turn with phases 19, 20 and the others that add to both (21 to 23 also add operations): this phase writes its contract part and its migration against the last revision on the branch when it merges, never against a number written here, and adds only; a conflict is a rebase, not a renumbering of the others.

| # | Step | Delivers | Verified by |
|---|---|---|---|
| 0 | The spikes V1, V2, V3, V4, V6, V7, V8, V9, V10 and S1 | answers, written into this document; the owner's T-a, T-b, T-g, T-h are decided with them | the tests of section 21, spike list |
| 1 | An ADR for the decisions (the separate switch and the departure from ADR 0027's leader-change rule, T-a, the transfer rules in `pg_hba.conf`); the contract draft and the migration against the last numbers | reviewed documents; the first task of the phase, as ADR 0016 asks | the review |
| 2 | Extract `internal/credstore` from `ledgeranchor`; `ledgeranchor` uses it | no change of behaviour | the existing tests of `ledgeranchor` unchanged and passing |
| 3 | The migration, the store of `live_transfer*`, the switch and settings, the connection records and their test, the egress rule, the contract part for connections and settings, the CLI and console for them | an administrator can switch the feature on and save and test a connection | unit tests, the connection test against five source majors, R1's and R3's tests, R4's tests |
| 4 | The access rules: `RenderHBAWithNodes` with the second list, the apply call, `acceptsTransferRole`, the preview | the rules of a transfer can be written, applied and removed | unit tests, test 6 of section 21 |
| 5 | **Out, pull**: the preflight (cluster side), `transfer.out.prepare`, the role, publications, slots, the observer and the caps of R8, the statements and the structure file, the cut, the digests, finish and abandon; the console and CLI; V5's result decides T-g's setting here | an outgoing transfer to a target of 15 to 19, from the console and the CLI | tests 4, 5, 6, 7, 9, 10, 15 of section 21 |
| 6 | The decoder `internal/pgoutput` and its corpus and fuzzer; the replication helpers over `pgx` (or the module, if V6 says so) | the pure part of the incoming side | unit tests |
| 7 | **In**: the preflight (source side), `transfer.in.prepare`, the copier, `transfer.in.postcopy`, the receiver, the applier with its progress row, the keeper's pass, the fence and the fixed formats of R9 and R17 | a transfer that copies and follows | tests 1, 2, 3, 8, 9, 11, 13, 14 |
| 8 | **In**: the cutover, verification, finish, abandon, the janitor; the console and CLI of the incoming assistant | a transfer that ends | tests 1 to 3 again, test 12 |
| 9 | Documentation: the guide chapters, the limits, the wiki; the guide's page on the access rules | | the documentation rules of `dev/documentation.md` |
| 10 | If decided: **push** for out; **T-g's task** if not done in step 5; a freeze helper only after the test that section 12 names | | their tests |
| 11 | After the first release, if the owner asks: resume of a copy by table (a chunk marker with a snapshot that outlives the connection is not possible, so it means copying by key ranges at a **new** `copy_lsn` per range), adopting a change of structure, a resynchronisation of one table, the landing method M1 for tables too big for the applier if S1 failed | | their tests |

## 24. Open points

### Needs the owner's decision (each with the recommendation and the alternative; the same list is in the questions file)

| Id | Question | Recommendation |
|---|---|---|
| T-a | The method of an incoming transfer into distributed tables: M1 (land on one group, distribute at the end), M2 (an applier of the control plane that writes through the router), M3 (one subscription per group, filtered by bucket on the source) | M2, after the spike S1; M1 as the fallback for small databases |
| T-b | Pull, push or both for the outgoing transfer | pull first, push second |
| T-c | Which PostgreSQL majors count as the other side | the majors the PostgreSQL project still maintains on the day of the release (15 to 19 today), tested each way; a test policy, not a technical need of M2, so an option "also older sources from 12, subject to V6" is the owner's |
| T-d | Whether the source must freeze its structure for the time of an incoming transfer | no: detect, stop, report; restart on a change |
| T-e | Whether users' own publications and subscriptions are restricted | no; observe and alert on a foreign slot that holds WAL |
| T-f | The release | after phase 22, in the release that has the access rules and the credential store; out first |
| T-g | Whether outgoing slots follow a failover, which changes the settings of the standbys when an administrator switches it on | a cluster setting, off by default; without it a failover of a source group ends an outgoing transfer, and the console says so; with it a down standby can stall the streams and `hot_standby_feedback` is switched on (the question says both) |
| T-i | Whether a `REPLICATION` credential that can drop, advance and create any slot of the group may be given to the administrator of another server | only to a trusted operator, with the detection of R18 and the plain warning; or pull outgoing is not offered until push exists |
| T-j | Conditional on V4: if the router does not carry `SET ROLE`, whether the structure of an incoming database may run as the service role (weaker than ADR 0027) | decided after the test; the owner is told now |
| T-h | What an outgoing transfer does to a manual rebalance, move, split, schema move or removal of a server | refuse with a way to end the transfer; the automatic rebalance skips the database |

Conditional decision **T-j**: **if V4 fails** (the service session's `SET ROLE` is not carried by the router), whether the structure of an incoming database may run as the service role (weaker than ADR 0027) or the applier needs another way to write as the role. It is in the questions file now so that the owner knows the possible outcome; the answer is used only if the test fails.

### Needs verification (each names the test; none is presented as fact above except where marked)

V1 (a native apply worker into distributed tables), V2 (role setting applied to a replication connection; the root name), V3 (batch insert form for reference tables), V4 (`SET ROLE` through the router), V5 (failover-safe slots and `target_session_attrs`, on 18 and 19), V6 (`pgx` replication commands on sources 15 to 19), V7 (update of the distribution column), V8 (the hba rule end to end; the matching of a database walsender is read from `hba.c`), V11 (a freeze helper, only if one is built: `create_restore_point`, `check_cluster`, the ledger and time-partition jobs under a read-only database default), V9 (the slot confirming a restore point's LSN), V10 (decoding plugins in the packages), S1 (throughput). Also: where the cluster's root certificate is exposed for the statements (read from the pki directory by `kingresd`; there is no download operation in 0.35.0).

### In the requirements, said plainly

- "A role that may replicate only what is published" is **not possible** in PostgreSQL (section 18, "What the role of an outgoing transfer can do"): the role can read the changes of every table of the database **and can drop, advance and create any slot of the group**; the design bounds its life, address and rights, **detects** a missing slot (R18) and does not prevent the damage; T-i asks the owner.
- "Publications on every group with the root name the target sees" depends on V2: with routing on, the target's initial copy would read every group's rows from every group.
- "Whether slots follow a failover on 18 and on 19": they can, with settings the cluster does not make today (K8); T-g.
- "Pull needs no credentials of the other server" is true, and costs the comparison at the cutover, which then depends on a person (T-b).
- "A bucket that moves during a transfer changes its source": the design refuses moves, which conflicts with "a task gives way to bucket moves" (T-h); on the incoming side the transfer does give way.
- The roadmap's "cutover, never by itself: ... compares counts and checksums": a checksum of a large database is downtime; the request chooses the mode and the console estimates.
- "A table that a publication publishes cannot be distributed": precisely, `table_change_report` refuses every table operation on a published table with `dependent_object` (K9); the plain `CREATE PUBLICATION` of a user is not intercepted (K12).

### Limits of the first version, said in the guide

A copy that is interrupted restarts per table; a change of structure on the source needs a restart of the transfer; `TRUNCATE` is not carried out; a transfer is whole tables; the target of an outgoing transfer is consistent only at a cut; a failover of a source group ends an outgoing transfer unless failover-safe slots are on; a rebalance is refused while an outgoing transfer of its database runs; no data larger than the cluster's free space; the ledger history is not carried either way.

## 25. Differences from the architecture section

| Point of the architecture section | What this design says | Why |
|---|---|---|
| "Preflight ... from which servers of the cluster the other server must be reachable" | an incoming transfer is made from the manager leader, so the source must admit every server that can become it, which is every server | M2; consequence 2 |
| "Connections ... stored encrypted, tested before use" | the pattern of the anchor credentials (a sealed file per connection on every holder), extracted into `internal/credstore` | a new leader must resume without a person |
| "a setting ... as `dataTransfer.enabled` is for phase 14" | a separate switch, `liveTransfer.enabled`, and a departure from ADR 0027's rule that a leader change ends a transfer | section 15 |
| "an outgoing transfer: a role that may replicate only what is published" | cannot be enforced; bounded | section 18 |
| "Two ways ... pull or push" | both designed; pull built first | T-b |
| "Cutover ... waits until the target is level, brings the sequences over, compares counts and checksums" | level by the slot's confirmed position reaching the cut of `create_restore_point` (out) or the source's WAL position (in); checksums are a mode with an estimate | rule R6; section 11 and 12 |
| "Abandon and failure: what is removed on both sides; a target database of an unfinished incoming transfer is marked as incomplete" | the private database name and marker of phase 14c, the list of objects written before they are made, the janitor | R2, R10, R13 |
| "Structure changes on the source during a transfer: detected and reported" | as written, and for an incoming transfer the transfer stops and is restarted; an outgoing target stalls and resumes by itself when its structure is the same | section 13 |
| "Limits: copy workers, bandwidth, and giving way to the cluster's own operations" | in: gives way by throttling; out: cannot give way to a move and asks the owner (T-h) | sections 7, 15 |
| Not in the architecture section | `TRUNCATE` is not published; the cut by `create_restore_point`; the failover-slot setting (T-g); the hold of an outgoing transfer on rebalances (T-h); the keeper and the short tasks; the exclusion by record | sections 10, 12, 15 |
