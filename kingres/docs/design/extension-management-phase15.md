<!-- SPDX-License-Identifier: AGPL-3.0-only -->
# Extension management: design of phase 15

Status: accepted, 2026-11-28 ([ADR 0029](../adr/0029-third-party-extensions-come-from-a-registry-and-are-installed-cluster-wide.md)). Revised 2026-11-23: extensions are **bundled** with the KingresDB packages; **the no-overlap rule** (no extension that duplicates a KingresDB component, so Citus, TimescaleDB and pg_partman are refused) and the escape hatch in a configuration file are the owner's decisions. The owner decided the open questions on 2026-11-25 (see "Open questions"); the contract revision of this work is **0.35.0** and the sysdb migration is 0046 (the numbers in this text, 0.20.0 and the like, are those of the time it was written).
Phase 15 comes **after the first release** ([architecture.md](../architecture.md), "Phase 15"). It is not part of the scope that
the project owner fixed on 2026-11-15, so no beta waits for it.
Builds on the sharding extension ([`contrib/kingres_shard/README.md`](../../../contrib/kingres_shard/README.md): "Objects of extensions",
"DDL on distributed and reference tables", "Security notes"), on the configuration of phase 13 ([config-phase13.md](config-phase13.md): the managed
list, the restart order), on the extensions of phase 12 ([analytics-phase12-storage.md](analytics-phase12-storage.md): installing `kingres_sketch` and
`kingres_columnar` across servers, the preload fix) and on the one-source rule for PostgreSQL 18 and 19
([ADR 0023](../adr/0023-one-extension-source-for-several-majors.md)). It revises the REST contract by one additive minor revision (written here
as **0.20.0**; the contract is 0.19.0 on the staging branch today, and the number is taken when the work is merged, as in the earlier designs).

The goal: an operator can use third-party PostgreSQL extensions (pgvector, PostGIS, pg_cron, pgaudit and the like, the kind
that the Pigsty catalogue lists) on a KingresDB cluster, with the system saying, before anything is written, what works, where, and what is refused and why.

## Sources read

| Source | What it settled |
|---|---|
| `contrib/kingres_shard/src/schema_ddl.c` (`T_CreateExtensionStmt`), file header | `CREATE EXTENSION ... SCHEMA <distributed schema>` is refused ("The objects of the extension would exist on this node only"); a statement that the hook's list does not know is run on this node only |
| `contrib/kingres_shard/README.md` "Objects of extensions" | The compiled-in list (`shippable_extensions` in `src/shippable.c`, today `kingres_sketch` 1.0), the rules of `ext_object_ok`, the marker `ext=name:version`, the probe that asks every group for the extension, `KS001` for a version difference, the limit "the schema of the extension" |
| `contrib/kingres_shard/README.md` `add_node`, "Security notes", "DDL on distributed and reference tables" | `add_node` makes the extension on the new node (the five KingresDB extensions), the schema `kingres` is shared, every function pins its `search_path`, the checks that run as the bootstrap superuser force `search_path` |
| `kingres/control-plane/internal/instance/render.go` (`PreloadLibraries`), `configfile.go` | The fixed list `kingres_shard,kingres_ledger,kingres_columnar`, `preloadList` (drops `kingres_columnar` when the file is missing), `EnsureConfig` |
| `kingres/control-plane/README.md`, [analytics-phase12-storage.md](analytics-phase12-storage.md) "Preload" | `*preload*` parameters are managed by name; the remedy for a library that is not loaded is "restart the instance" |
| [config-phase13.md](config-phase13.md) | One task with a step per server, `config.restart` and its order, the managed file, history and revert |
| `kingres/docs/reviews/2026-11-14-kingres-shard-0.1.md` (S-A, S-B), `README.md` "Security notes", `t/252_extension_search_path` | A `SECURITY DEFINER` function or a bootstrap-superuser check that resolves a name through a path that a user controls is a privilege escalation; `pg_temp` must be last or the path forced |
| [ADR 0022](../adr/0022-the-complete-scan-stays.md) | The complete scan stays; pushdown is an addition and must give the same answer |
| `kingres/api/openapi.yaml` 0.19.0, `kingres/api/README.md` | Roles (`kingres_admin`, `kingres_ops`, `kingres_readonly`, `kingres_stats`), tasks and dotted kinds, alerts, audit actions |
| `contrib/kingres_shard/src/kingres_shard.h` | The SQLSTATE class `KS` (`KS001` stale map, `KS002` stale term, `KS004`, `KS005`) |

Facts below that no source in this repository states are marked **[Needs verification]**; they concern behaviour of the third-party extensions
and are settled by the matrix tests of increments 7 to 9, not by this text.

## Facts found in the code (verified)

1. `CREATE EXTENSION` runs on one node. In `schema_ddl.c` the hook refuses only the form with `SCHEMA <distributed schema>`; every other
   `CREATE EXTENSION`, `ALTER EXTENSION` and `DROP EXTENSION` falls into "run on this node only, as before". An extension that is created on the node
   that the user is connected to exists on that node only, with its types, operators and index access methods.
2. `kingres.add_node` creates `kingres_shard` on the new node (and tolerates `kingres_columnar` and `kingres_ledger` already being there). It copies nothing else.
   A distributed table whose column has the type of another extension cannot be made on the new node.
3. The preload list is the constant `PreloadLibraries` ("kingres_shard,kingres_ledger,kingres_columnar"); `kingres_columnar` is left out only when its library file
   is missing. `shared_preload_libraries` and every parameter with `preload` in its name are managed by `kingresd` and cannot be set from the configuration API.
4. The shippable list is compiled into the library (`shippable_extensions[]`, one entry) and accepts exact versions. `kingres_shard.shippable_extensions` only narrows it.
   The rules of `ext_object_ok` allow every `IMMUTABLE` C function of a listed extension; that is safe for `kingres_sketch` because KingresDB wrote it,
   and is **not** a safe rule for code that someone else wrote (see "Pushdown").
5. A function of an extension that is not on the list is correct on a distributed table through the complete scan (rows move to the originating node), and slow.
6. The packages and the image contain KingresDB's own extensions only. The first release adds `pg_stat_statements` (a separate piece of work).

## Goals and non-goals

Goals:

1. Classify third-party extensions by how they interact with sharding, and give each class a rule for local, reference and distributed tables.
2. A registry (allowlist) that says, per extension and major, what is supported, with a test matrix; everything else refused with a clear SQLSTATE.
3. Install, upgrade and remove an extension on every server of a database as one operation, with version agreement checked, standbys and `add_node` covered, and a way back.
4. A preload allowlist that an operator edits from the console, applied safely (library check, restart order).
5. Pushdown for pgvector's distance operators and the main PostGIS functions, with proofs, behind the complete scan.
6. Packages and images for a curated set on both majors, and a documented way to build any other allowlisted extension against KingresDB's `pg_config`.
7. Security: only reviewed code is loaded; supply chain checked.
8. A console page.

Non-goals: running any extension that the registry does not list, except through the escape hatch of the configuration file ("The escape hatch"); an extension "store" or any download at run time (the tested extensions are bundled in the KingresDB packages, see "Delivery: bundled with KingresDB"); a new sharding strategy for an extension's data (an extension's
own tables stay local, the rules say when that is allowed); making an extension that overlaps a KingresDB component work (the no-overlap rule).

## Compatibility classes

An extension belongs to one or more classes. The registry stores the classes; the **strictest rule of its classes applies** to each use.
Three kinds of table are named in each rule: a *local* table (it exists on one node and is not registered in `kingres.dist_table`), a *reference* table
(a full copy on every node, kept equal by the write path), and a *distributed* table (hash buckets over shard groups, or a table of a distributed schema,
which lives in one group and exists as an empty shell on the others).

Two cluster-wide invariants hold for every class, and the rest of this section is what each class adds:

- **I1, one definition everywhere.** The extension is installed in the same version and the same schema on every node that holds a table that uses it
  (placement "everywhere", below), because the leaves of a distributed table, the copies of a reference table, and the fragments sent to groups all name the
  extension's types, operators and access methods.
- **I2, the complete scan is never lost.** A statement that uses an extension's objects that are not shippable is answered by the complete scan, as today.

### Placement

The registry gives each extension a placement:

| Placement | Meaning | Examples |
|---|---|---|
| `everywhere` | Installed on every node of the database, in one transaction | pgvector, PostGIS, citext, hstore, ltree, pg_trgm, btree_gist, btree_gin, intarray, pgcrypto, uuid-ossp, fuzzystrmatch, unaccent |
| `map-group` | Installed on the primary of the map group only; its state replicates to that group's standbys | pg_cron (the scheduler runs once per cluster, see class G) |
| `per-node` | Installed on every node, each node's copy independent (its tables are local, its output is about that node) | pgaudit, pg_stat_statements, auto_explain, pgstattuple, pg_buffercache, pg_prewarm, pg_stat_kcache |

`map-group` and `per-node` extensions may not own the type of a column, the access method of an index, or a default of any distributed or reference table
(refused by `create_distributed_table`, `KE005`). Their objects are used from local tables and from sessions.

### Class A: pure types and functions (no library state, no hooks, no workers)

Types, operators, functions and aggregates, in SQL or in C, with no preload. Examples: citext, hstore, ltree, pg_trgm (functions), intarray, cube, isn, uuid-ossp, pgcrypto, fuzzystrmatch, unaccent, pg_hashids, ip4r.

- **Local table:** allowed.
- **Reference table:** allowed. Every node computes the stored generated columns, defaults and check constraints with its own copy of the function, so the
  existing rule applies: the extension trusts the declaration of `IMMUTABLE` (README, "stored generated column"). The registry therefore lists each extension
  with a statement of whether its `IMMUTABLE` declarations are known to be true across nodes; `check_cluster` (`reference_table_differs`) finds a copy that differs.
  A function that depends on a setting, on the time zone or on a data file (unaccent's rules file, a dictionary) is `everywhere` only when the file is part of the package and
  its digest is in the registry (the package check compares it).
- **Distributed table:** allowed. A column of an extension type that is not the distribution column needs nothing but I1. A column of an extension type that **is** the
  distribution column additionally needs a **default hash operator class and an extended hash function** (as `create_distributed_table` already requires for built-in types),
  and the hash must be the same on every node: a type whose hash depends on a collation (citext), on a locale or on an object identifier is allowed as a distribution column only when
  the registry says `distributionKey: true` and the matrix test of the extension proves equal buckets on nodes with different `lc_*` settings. Today the registry
  marks no third-party type as a distribution key in the first revision except `citext` with a deterministic collation **[Needs verification]**; every unmarked type is refused with `KE005` and the
  hint "use a column of a built-in type, or a surrogate key".
- **kingres_shard refuses:** a distribution column whose type has no extended hash function or is not marked; `DROP EXTENSION` while a table on any node has a column, default, index or
  constraint that depends on it (the check reads the dependencies of every leaf, not only the parent); `ALTER EXTENSION ... SET SCHEMA` and `ALTER EXTENSION ... UPDATE` unless run as the cluster operation.

### Class B: extensions with index access methods (GiST, GIN, SP-GiST, BRIN, HNSW, IVFFlat, bloom, rum)

The extension adds an access method or an operator class to an existing method (btree_gist, pg_trgm's GIN and GiST classes, PostGIS's GiST and SP-GiST
classes, pgvector's `hnsw` and `ivfflat`).

- **Local table:** allowed. The index is built and used on that node.
- **Reference table:** allowed. Each node builds its own copy of the index (the DDL propagates `CREATE INDEX` to every node as for built-in methods). A reference table is small by definition; the registry may limit
  an access method to a maximum row count for reference tables when the build is expensive (HNSW).
- **Distributed table:** allowed. `CREATE INDEX ... USING hnsw` on the parent is propagated to every leaf on every node. Rules:
  1. The access method must write WAL that a standby can replay: its own resource manager is not allowed; generic WAL and the built-in `XLOG_*` paths are. pgvector, PostGIS, bloom and rum qualify **[Needs verification per version]**; an extension with a custom resource manager (a library that must be preloaded on the standby before the primary writes the WAL) is class C and the preload order rule applies.
  2. **A unique or exclusion constraint through the method** is refused (`create_distributed_table` already requires unique indexes to contain the distribution column; a GiST exclusion constraint cannot be checked across buckets). Only btree and hash enforce uniqueness on a distributed table.
  3. **Bucket moves** copy rows and rebuild the index at the destination from the table (the leaf is created with its indexes and filled). A move of a table with an expensive index (HNSW, large GiST) is slow and uses `maintenance_work_mem` at the destination. The move task reports the build as its own step; the rebalance estimate (phase 10) counts index size.
  4. **Ordering operators.** An index that serves `ORDER BY a <-> b` (distance operators of GiST, HNSW, IVFFlat) is used on each node for the per-group query. The merge of the answers is in "Pushdown".
  5. **Session parameters of the access method** (`hnsw.ef_search`, `hnsw.iterative_scan`, `ivfflat.probes`, `gist.*`, `pg_trgm.similarity_threshold`) change the answer of a shipped fragment. The registry lists them as `forwardedSettings`; the sender applies them on the remote session for the duration of the fragment, exactly as `search_path` and the transmission modes are applied today ("Session settings"). Without it the groups use their defaults and a recall setting made by the user is silently ignored.
- **kingres_shard refuses:** an access method on a distributed or reference table that is not in the registry (`KE005`, "the access method X is not supported on distributed tables"); a table access method that is not `heap` or `kingres_columnar` (see class F); an index with a custom resource manager when a standby of any group lacks the library.

### Class C: extensions that need preload (`shared_preload_libraries`)

pg_stat_statements, pgaudit, pg_cron, auto_explain, pg_stat_kcache, pg_hint_plan (hooks, class D), set_user, passwordcheck, pg_failover_slots and the like.

- **Local, reference, distributed tables:** the rule for the *tables* is the rule of the other classes the extension belongs to; preload adds a rule for the *server*.
- **The library must be loaded on every server, and on every standby, before the extension is created**, because a promoted standby that lacks the library runs without the hook or the worker and its `CREATE EXTENSION` state is already replicated. The registry says `preload: [pgaudit]` and `needsPreload: true`; `CREATE EXTENSION` (through the hook and through the API) is refused with `KE004` when `pg_settings.shared_preload_libraries` of any server (read through the probe) lacks the library. The remedy text is "add it on the Preload page, then restart the servers" (phase 13 already says the remedy for a library that is not loaded is a restart).
- **Order.** The three KingresDB libraries stay first and in their fixed order. Extra libraries follow in the order of the registry's `preloadRank` (a number per library, so the order does not depend on the order in which an operator added them). See "Preload allowlist".
- **kingres_shard refuses:** `CREATE EXTENSION` of a `needsPreload` extension when the library is not loaded on all nodes, and a removal of a library that an installed extension needs.

### Class D: extensions with planner, executor or utility hooks

pg_stat_statements, auto_explain, pgaudit (executor and utility), pg_hint_plan, pg_qualstats, hypopg, pg_stat_monitor, pg_show_plans, set_user, and extensions that wrap `ProcessUtility`.
`kingres_shard` itself installs a planner hook, a `ProcessUtility` hook and a set of custom scan nodes. Hooks are a chain: the library loaded **last** is called **first**.

- **Observers** (pg_stat_statements, auto_explain, pgaudit, pg_stat_kcache): allowed, class `observer`. They do not change a plan or a statement. Facts to document and to test: a shipped fragment is an ordinary statement on the remote node, so it is counted and logged there as a statement of its own (the audit log of a group's node shows the fragments, with the remote session's role and the marker comment; the text that the user typed is in the log of the node they connected to). pgaudit's session logging therefore logs on several nodes; the registry notes it. An observer that normalizes a query text must not choke on the marker comment `/* kingres:... */`; the matrix test covers it.
- **Rewriters** (pg_hint_plan, anything that changes the plan tree or the parse tree): `local-only`. They act on the plan of the statement on the node that planned it; they can replace the custom scan that `kingres_shard` put in, or hint a join order that changes what the router can push down. Allowed for local tables and for sessions that work on local tables; **on a distributed table the answer is still correct** (the complete scan and the placement check run in executor nodes and are not in a plan the hook can drop, **[Needs verification]**), but the registry marks the extension `rewriter` and the console shows the warning "plan hints may turn off pushdown". If the matrix test finds a case where the hook changes the answer, the extension moves to the refused list.
- **Takers** (an extension that replaces the planner or `ProcessUtility` and does not chain: TimescaleDB, Citus, pg_duckdb's executor takeover, orioledb's hooks): refused (class F, the no-overlap rule).
- **Utility hooks that rewrite DDL** (the extensions that add `CREATE ... WITH` options): refused for distributed schemas; `kingres_shard` must see the original statement to propagate it.
- **Hook order rule:** the kingres libraries are first in `shared_preload_libraries`, so they are the **innermost** hooks and every extension that is loaded after them sees the statement before it reaches `kingres_shard` and after `kingres_shard` has produced its plan nodes. The registry's `preloadRank` puts the observers after the three kingres libraries; a rewriter's matrix test is run in that order only. **[Needs verification]** against the actual hook installation in `kingres_shard.c` (`_PG_init`): the first increment of the matrix prints the hook chain of a started instance and pins it.
- **kingres_shard refuses:** nothing at table creation; the check is at `CREATE EXTENSION` and at preload edit (the registry decides). `check_cluster` reports `hook_order_differs` when two servers have another preload order.

### Class E: extensions that use logical decoding or logical replication

wal2json, decoderbufs, pgoutput consumers (Debezium and similar through a slot, not an extension), pglogical, pg_failover_slots, pg_logical_emit_message users, pgl_ddl_deploy, and anything that creates replication slots, origins or publications.

The sharding extension already uses logical decoding for bucket moves and for the columnar tables (`wal_level = logical` on every node, slots and subscriptions with names of its own).

- **Local table:** allowed. The slot of the extension reads the node's WAL.
- **Reference table:** allowed with a warning: every write to a reference table is applied on every node, so a consumer that reads the slots of all nodes sees the row n times. A consumer reads one node's slot.
- **Distributed table:** `local-only` for the decoder plugins (wal2json, decoderbufs, test_decoding): the slot of a node shows the rows that the node holds, **including the rows that a bucket move inserts at the destination and deletes at the source**. The registry says so, and the console says it on the extension's page. The move's own writes are marked with a replication origin (`kingres_shard.move_*` subscriptions) **[Needs verification]**; a consumer that filters by origin can skip them. The increments do not build a cluster-wide change stream (a possible later phase).
- **Refused:** pglogical, BDR, spock and other multi-master logical replication: they claim `max_replication_slots`, replication origins and DDL replication that the move and the phase 5 failover use, and a second replicator would apply rows to a distributed table behind the router. `KE002`.
- `wal_level = logical`, `max_replication_slots` and `max_wal_senders` must be enough for the moves **plus** the extension's slots; the install check reads the settings and the number of free slots (phase 13's `config/check`) and refuses with `KE004` and the numbers.

### Class F: refused extensions (the no-overlap rule)

**The no-overlap rule** (the project owner's decision of 2026-11-23, [ADR 0029](../adr/0029-third-party-extensions-come-from-a-registry-and-are-installed-cluster-wide.md)): **no extension that duplicates a function of KingresDB is ever added to the registry**, whatever its quality. The functions are the components of the project: sharding and distribution (`kingres_shard`), time partitioning (`kingres_timepart`), the tamper-evident ledger (`kingres_ledger`), columnar storage (`kingres_columnar`), sketches and approximate aggregates (`kingres_sketch`), and failover and high availability (`kingresd`). Two implementations of one function in one database would race (two creators of partitions, two sets of hooks on the same statements, two placements of one row) and would split the tests, the documentation and the guarantees. The class is called **refused (overlaps `<component>`)**; the registry entry has `status: refused`, `reasonClass: overlap` and `overlaps: <component>`, and the refusal is `KE002` with the message "extension X is not supported: it overlaps kingres_shard". Citus and TimescaleDB are in this class: **both are refused, with no later path** (an earlier draft planned TimescaleDB under a two-way lock after the first release; the owner replaced that with this rule).

The rule is about *duplication*, not about *conflict*. An extension that does not duplicate a component but cannot live next to a KingresDB feature on the same table (a table rewriter, a DML trigger) stays admissible and gets a **two-way lock** ("Feature sets and mutual locks"). The table has the refused entries; each has a reason in the registry and the console shows the reason:

| Extension | Overlaps | Rule |
|---|---|---|
| Citus, `citus_columnar` | `kingres_shard` (sharding, distribution, metadata, topology, and the same planner and `ProcessUtility` hooks) and `kingres_columnar` | Refused, `KE002` |
| TimescaleDB | `kingres_timepart` (time partitioning and retention), `kingres_shard` (distributing hypertables), `kingres_columnar` (compression); it also takes the planner and utility hooks and has its own workers and licence terms for the parts that matter (TSL, a DBaaS clause) | Refused, `KE002` |
| pg_partman | `kingres_timepart` (it creates and drops partitions by its own functions and worker) | Refused, `KE002` |
| Hydra columnar, pg_mooncake, orioledb, pg_duckdb table storage and other table access methods | `kingres_columnar` (storage format) | Refused, `KE002` |
| postgresql-hll, tdigest, pg_topn (`topn`), Apache DataSketches bindings and similar sketch types | `kingres_sketch` | Refused, `KE002` |
| Extensions that add an immutable, append-only or hash-chained table | `kingres_ledger` | Refused, `KE002` |
| pg_auto_failover (`pgautofailover`), repmgr and the like | failover and high availability of `kingresd` | Refused, `KE002` |

Refused for conflict without duplicating a function:

| Extension | Why | Rule |
|---|---|---|
| pglogical, BDR, spock, pgactive | They take the replication slots and origins that moves and failover use and would apply rows behind the router | Refused, `KE002`, reason class `conflict` |
| Extensions that change the transaction or commit protocol (pg_tle hooks, 2PC emulators) | They conflict with the commit protocol (`dtx_log`, prepared transactions) | Refused, `KE002`, reason class `conflict` |

Not refused, listed here because the question is asked: postgres_fdw and dblink to other nodes of the same cluster bypass the router and the placement checks; they are allowed on local tables with a warning (amber) and refused as the target of a distributed table's data. pg_cron is not a conflict (class G).

Before the registry exists, the safe default for **every extension that is not in the registry** is the same: refused (see "Allowlist and registry").

### Class G: extensions with background workers

pg_cron, pg_squeeze, pg_repack (client side, no worker), pgsodium, pg_stat_monitor, pg_prometheus and others. A worker needs a free `max_worker_processes` slot, starts only when the instance is a primary (most workers check `RecoveryInProgress()` **[Needs verification per extension]**), and connects to one database.

- **Local table:** allowed.
- **Reference table:** allowed; a job that writes it must write through the router (the write is propagated like any other write from a session; a job that runs `SET kingres_shard.*` off is not supported).
- **Distributed table:** a worker's job is an ordinary session, so its statements are routed as any session's. Jobs are **per cluster**, not per node, in the operator's mind: therefore pg_cron is placed `map-group`, so there is exactly one scheduler, on the primary of the map group, whose state (tables in `cron.*`) replicates to that group's standby and survives a failover (the worker starts on the promoted node). `cron.database_name` names **one** database; a cluster with several KingresDB databases offers pg_cron in one of them, and the registry says so. Jobs run as the role that scheduled them with `cron.use_background_workers` set as the registry requires.
- **Budget check:** the install check counts `max_worker_processes` against the workers that the instance already uses (the kingres workers, parallel workers, logical replication) plus the extension's, and refuses with `KE004` and the numbers when it does not fit.
- **kingres_shard refuses:** nothing at table level; `CREATE EXTENSION` of a worker extension whose library is not preloaded, or on a node in recovery (`KE004`).

### Summary table

| Class | Local table | Reference table | Distributed table | Refused at table creation (`KE005`) | Refused at `CREATE EXTENSION` |
|---|---|---|---|---|---|
| A pure | yes | yes (immutability declared true) | yes; as distribution column only with `distributionKey` | distribution column without extended hash; unmarked type | unlisted version |
| B index AM | yes | yes (row limit for costly builds) | yes, WAL-replayable AM only, no unique/exclusion through it | AM not in the registry; unique or exclusion constraint through the AM | AM with custom WAL when a standby lacks the library |
| C preload | per its other classes | per its other classes | per its other classes | - | library not loaded on every server and standby |
| D hooks | observers yes; rewriters local tables | as local | observers yes; rewriters warn | - | takers; DDL-rewriting hooks |
| E logical decoding | yes | warn (n copies) | decoders: local-only semantics, includes move traffic | - | multi-master replicators; not enough slots or `wal_level` |
| F refused | refused (no-overlap rule) | refused | refused | table AM not `heap`/`kingres_columnar` (reachable only through the escape hatch) | the overlap and conflict entries of class F |
| G workers | yes | yes | jobs are sessions; one scheduler (`map-group`) | - | no worker slot; library not loaded; node in recovery |

## Allowlist and registry

### One source, two uses

The registry is **one file**, `kingres/extensions/manifest.yaml`, reviewed like code. A generator (`kingres/extensions/gen`) produces two outputs that a test compares with the source:

- `contrib/kingres_shard/src/ext_registry.h`, compiled into the library: the hook at `CREATE EXTENSION` runs inside PostgreSQL, where `kingresd` is not available. It holds names, versions per major, placement, classes, refusal codes and reasons, the shippable function list (see "Pushdown"), and the forwarded settings.
- `kingres/control-plane/internal/extregistry/registry_gen.go`, embedded in `kingresd`: the same data, plus the package digests (which the library does not need), the preload data, and text for the console.

A mismatch between the two is a unit test failure and `check_cluster` finding `registry_differs` (the version of the generated header is in `kingres.extension_registry_version()`).

An entry has: `name`, `status` (`supported`, `local-only`, `refused`), `classes`, `placement`, `versions` (a list per major: `{major: 18, versions: ["0.8.1"], packageDigests: {amd64: sha256..., arm64: ...}}`), `schema` (a fixed schema name, or `any`; relocatable extensions are allowed only with a name that matches the safe character set of the marker), `trusted` (what the control file says; the registry records it but the policy below decides), `preload` and `preloadRank`, `needsWalLevel`, `workerSlots`, `distributionKey` (types), `forwardedSettings`, `shippable` (see below), `requires` (other extensions, installed first), `tests` (the matrix id), `reason` and `sqlstate` for refused ones.
Entries of bundled extensions also have `bundled: true`, the exact tested `version` per major, and `files: [{path, sha256}]` per major and architecture (see "Delivery: bundled with KingresDB"). The registry holds **only entries that the user approved**. A refused entry has `reasonClass` `overlap` (with `overlaps: <component>`), `conflict` or `unsafe.

### Refusals

A `CREATE EXTENSION` in a database where `kingres_shard` is installed runs the check **in the utility hook**, on the node where it is typed, before PostgreSQL does anything:

| SQLSTATE | Meaning | Message form |
|---|---|---|
| `KE001` | The extension, or this version of it, is not in the registry | `extension "X" is not in the list of supported extensions` ; hint: the list (`SELECT * FROM kingres.supported_extensions`), "ask an administrator to add it" |
| `KE002` | The extension is refused, with the reason | `extension "X" is not supported: <reason>`; detail names the class |
| `KE003` | The nodes do not agree on its version or files | `node host:port has X 1.2 and this node has X 1.3` ; hint: finish the package upgrade on every server |
| `KE004` | A prerequisite of the server is missing: library not preloaded, library file missing or of another build, not enough worker slots, replication slots or `wal_level`, node in recovery | names the server and the setting |
| `KE006` | Switching on is refused: the database uses a feature the extension conflicts with | `extension X cannot be switched on: this database uses feature F (12 distributed tables)`; hint: the remedy |
| `KE007` | A KingresDB action is refused: the feature is locked in this database by an extension | `feature F is locked in this database by extension X`; hint: switch X off first |
| `KE008` | Switching off is refused: objects depend on the extension (never cascaded) | `extension X is used by N objects`; the list |
| `KE005` | The use is refused: an object of the extension in a place its class does not allow (distribution column type, access method, table access method, partman parent) | names the object |
| `KE009` | A file of a bundled extension on a server differs from the tested build (missing or another SHA-256) | `a file of extension X on server S differs from the tested build`; hint: reinstall the KingresDB package on that server |

The class `KE` is new (like `KS`); the codes are defined in `kingres_shard.h` next to `KS001`. None of them is retryable by the client: the same statement gives the same answer until the cluster or the registry changes, so, unlike `KS001`, the hint never says "repeat".

**The escape hatch** (kept by the project owner's decision of 2026-11-23; **provisional**, pending the final word). The setting `kingres_shard.allow_unlisted_extensions` is **off by default** and:

- **is in two parts** (as built in `kingres_shard` 0.10 and `kingresd`; this replaces the first text, which made the extension's setting a postmaster setting of a hand-written file): the key `extensions-allow-unlisted` of the configuration file of `kingresd` (file only, a restart changes it) lets a request past the registry check of `kingresd`; the setting `kingres_shard.allow_unlisted_extensions` of the extension is `PGC_SUSET` (only a superuser sets it, by `SET`, `ALTER ROLE ... SET` or in the file, on one node), and `kingresd` never sets it. Neither the configuration API nor the console can set it (the phase 13 validator lists it as refused);
- **lets an untested extension past the allowlist and nothing else**: `KE001` becomes a warning for an extension that is not bundled (the administrator has installed its files by hand, on every server). The extension is recorded in `kingres.extension_registry` with `state = 'unmanaged'`, is run on this node only, is not propagated, not upgraded by the cluster operation and not shipped;
- **never overrides** the `refused` class (`KE002`, the no-overlap entries included), the **feature locks** (`KE006`, `KE007`), and in particular the **ledger integrity locks** (an extension that rewrites a ledger table, or adds triggers or DML hooks to it, is refused);
- **is audited at every use**: the node logs a `WARNING` for each unlisted `CREATE EXTENSION`, `kingresd` records an audit event (`extension.unsupported`, with the server, the database, the extension, the version and the role when known) the first time it sees the extension, and a continuing alert `unsupportedConfiguration` stays while the setting is on;
- **is shown in the console** as a red banner, "unsupported configuration", on every page, and the extension is marked "not tested, installed by hand". `check_cluster` reports `extension_unmanaged` for as long as it exists.

The files of such an extension are the administrator's: the digest check (`KE009`) does not apply to them, and KingresDB does not support them.


**Databases that already have extensions** when phase 15 is installed (`ALTER EXTENSION kingres_shard UPDATE`): nothing is dropped and nothing is refused; the update records every installed extension, with `state = 'unmanaged'` for those not in the registry and `state = 'managed'` for the listed ones whose versions agree on all nodes, and `check_cluster` reports the rest.

### The catalog

A table in the shared catalog (map group, replicated to every node's copy in the usual way): `kingres.extension_registry(name, version, schema, state, installed_on_nodes, installed_at, installed_by)` with `state` in `managed`, `unmanaged`, `partial` (a failed operation that left some nodes behind), `pending-removal`. It is the record that `add_node`, `check_cluster` and the console read. It is written by the operations below, in the same transaction as the extension's own DDL.

### Test matrix

Every registry entry points to a matrix id. The matrix is a set of TAP tests and Go integration tests, **one run per extension, per supported version, per PostgreSQL major**:

| Row | What the test proves |
|---|---|
| install | `CREATE EXTENSION` on a three-group cluster with a standby per group: every node and standby has the same version and schema |
| local / reference / distributed use | Each of the extension's classes' rules above, with a refused case per refusal code |
| `add_node` | A node added later gets the extension at the registry's version before any table; a node with another version is refused (`KE003`) |
| standby and failover | The extension works on a promoted standby (preload, worker start, an index scan on a leaf) |
| upgrade | `ALTER EXTENSION UPDATE` from the previous supported version, with data and indexes; a failing node leaves the cluster unchanged (rollback) |
| removal | `DROP EXTENSION` is refused while a table depends; allowed after |
| bucket move | A distributed table with the extension's types and indexes moves a bucket under load; rows and index answers equal before and after |
| backup and restore | `pg_dump` and restore, physical restore point (phase 5), data export/import ([data-export-import.md](data-export-import.md)): the extension's objects come back or the import refuses with a named reason |
| hook order (class D) | The hook chain printed and pinned; a statement that the extension sees equals the one without it |
| failure injection | A node down during install, a library missing on one node, a standby behind |
| pushdown equivalence (if shippable) | See "Pushdown" |

A cell is **supported** when its row passes on a clean machine of the CI (the project runs checks locally, not on a hosted service). A version enters the registry only with a passing matrix on both majors, or with a recorded reason for one major (the `majors` list of the version). The first revision of the registry, to be filled in as the matrix passes: pgvector, PostGIS, pg_cron, pgaudit, pg_stat_statements, pg_trgm, btree_gist, btree_gin, citext, hstore, ltree, intarray, uuid-ossp, pgcrypto, unaccent, fuzzystrmatch, auto_explain, pg_hint_plan (`rewriter`), pg_partman (local tables). Everything else the Pigsty catalogue names is `KE001` until someone submits a matrix.

### Refused list (first revision)

The refused entries of the first revision are those of "Class F: refused extensions (the no-overlap rule)", plus the untrusted procedural languages (`plpython3u`, `plperlu`, `pltclu`, `plsh`), `adminpack` (it reads and writes server files outside the transfer layer), and `file_fdw` and `pg_read_*`-style file extensions (the data-transfer layer of phase 14a owns file access). Each has a reason in the registry and the message says it. A change of the list is a change of a reviewed file, not a setting.

### Candidates (approved on 2026-11-25 with the conditions below)

**The registry holds only entries that the owner approved**, and **nothing goes into a package before that approval.** The owner decided on 2026-11-25: the first list is **pgvector, pg_cron and pgaudit**; every other row is approved only where it does not conflict with sharding or the ledger (the matrix of the entry decides, and a row that conflicts stays out until the lock design is applied to it); PostGIS is a separate package pinned to the exact KingresDB version, the rest ship in the main package. A row marked "held" conflicts and is not approved. "Tested version" is the version that the matrix would test first: it is the latest release known when this was written, and it is fixed by the matrix when it passes, not by this document **[Needs verification]**. Licences are the upstream's, read from memory of the projects and to be checked against the source archive at the time of the recipe **[Needs verification]**. The "Class" column is the proposed compatibility class (A to G) and placement.

*Note of 2026-11-29 (status of the first list):* pgvector and pgaudit are bundled in 0.2.0. pg_cron was built, tested and packaged and was taken out of 0.2.0 by the owner: the release gate showed that its required settings (`cron.use_background_workers`, `cron.max_running_jobs`, `cron.database_name`) are hidden parameters that the configuration API refuses and that the cron database and the grant on the schema `cron` have no supported route. The registry lists it as `refused` with that reason for this release only (planned to return as a supported entry; the work is on the branch `cron-enable`).

| # | Name | Tested version (first) | Licence | Purpose | Overlap or conflict | Proposed class | Status |
|---|---|---|---|---|---|---|---|
| 1 | pgvector (`vector`) | 0.8.x | PostgreSQL | Vector types, distance operators, HNSW and IVFFlat indexes | none | A and B, `everywhere`; pushdown (increment 8) | approved, first list |
| 2 | PostGIS (`postgis`) | 3.5.x | GPL-2.0-or-later (ships GEOS, PROJ as separate libraries) | Geometry and geography types, spatial indexes and functions | none; check the licence mix with AGPL-3.0-only **[Needs verification]** | A and B, `everywhere`; pushdown (increment 9); optional second package | approved, separate package pinned to the exact KingresDB version |
| 3 | pg_cron | 1.6.x | PostgreSQL | Job scheduler inside the server | none (the project's own schedulers are in `kingresd`) | G, `map-group` | approved, first list; **not part of 0.2.0** (2026-11-29: built and packaged, then taken out because it cannot be switched on through the control plane yet; listed as `refused` for that release, planned to return) |
| 4 | pgaudit | the release for the major | PostgreSQL | Session and object audit logging | none (the ledger is tamper evidence of data, not an audit log of statements) | C and D observer, `per-node` | approved, first list |
| 5 | pg_stat_statements | contrib of the server | PostgreSQL | Statement statistics | none | C and D observer, `per-node` (the first release adds it separately) | approved (in the first release, as its own record) |
| 6 | auto_explain | contrib of the server | PostgreSQL | Logs plans of slow statements | none | C and D observer, `per-node` | approved if it passes the matrix without a conflict |
| 7 | pg_hint_plan | the release for the major | BSD-style (PostgreSQL-like) **[Needs verification]** | Plan hints | none; can turn off pushdown | D rewriter, amber | approved if it passes the matrix without a conflict |
| 8 | pg_trgm | contrib | PostgreSQL | Trigram similarity and indexes | none | A and B, `everywhere` | approved and listed (2026-11-28) |
| 9 | btree_gist, btree_gin | contrib | PostgreSQL | Scalar types in GiST and GIN | none | B, `everywhere` | approved and listed (2026-11-28) |
| 10 | citext | contrib | PostgreSQL | Case-insensitive text | none | A, `everywhere`; distribution key only with a deterministic collation | approved and listed (2026-11-28) |
| 11 | hstore, ltree, intarray, cube, seg, isn, earthdistance | contrib | PostgreSQL | Key-value, tree paths, integer arrays, geometry cubes, ranges, product numbers, earth distance | none | A (and B for the indexes), `everywhere` | approved and listed (2026-11-28) |
| 12 | uuid-ossp | contrib | PostgreSQL (needs a system UUID library) | UUID generation | none | A, `everywhere`; libraries must be on every server | approved and listed (2026-11-28) |
| 13 | pgcrypto | contrib | PostgreSQL (needs OpenSSL) | Hashes and encryption functions | none | A, `everywhere` | approved and listed (2026-11-28) |
| 14 | unaccent, fuzzystrmatch, tablefunc | contrib | PostgreSQL | Text normalisation, fuzzy matching, crosstab | none | A, `everywhere` (unaccent: rules file in the digest list) | approved and listed (2026-11-28) |
| 15 | bloom | contrib | PostgreSQL | Bloom index access method | none | B, `everywhere` | approved and listed (2026-11-28) |
| 16 | pg_buffercache, pgstattuple, pg_prewarm, pg_visibility, pg_freespacemap, amcheck, pageinspect, pg_walinspect | contrib | PostgreSQL | Inspection and maintenance of one node | none | `per-node`, superuser tools | amcheck, pgstattuple, pg_buffercache, pg_visibility and pg_prewarm approved and listed (2026-11-28); pg_freespacemap, pageinspect and pg_walinspect are not listed |
| 17 | pg_stat_kcache | the release for the major | PostgreSQL | OS-level statistics per statement | none | C and D observer, `per-node` | approved if it passes the matrix without a conflict |
| 18 | postgres_fdw, dblink | contrib | PostgreSQL | Foreign data and remote queries | bypasses the router when pointed at the cluster | amber, local tables only | refused by the owner (2026-11-28): they reach other servers around the router (overlaps sharding) |
| 19 | pg_repack | 1.5.x | BSD-style **[Needs verification]** | Online table reorganisation | rewrites tables; the ledger forbids it | lock (two-way, per ledger table), amber | refused by the owner (2026-11-28): the ledger and the moves forbid the rewrite |
| 20 | pg_ivm | the release for the major | PostgreSQL **[Needs verification]** | Incrementally maintained views | adds DML triggers; the ledger forbids them on a ledger table | lock (two-way, per ledger table), amber | refused by the owner (2026-11-28): the ledger forbids its triggers |

**The decision of 2026-11-28 on the standard modules.** Listed in the registry as supported, bundled contrib (shipped by the main package, no list of files, no preload): pgcrypto, uuid-ossp (the product build has libuuid; a development installation without it has no module to test), citext, hstore, pg_trgm, btree_gin, btree_gist, fuzzystrmatch, unaccent, intarray, ltree, cube, earthdistance (needs cube), isn, seg, tablefunc, bloom, tsm_system_rows, tsm_system_time and dict_int on every node, and lo (large objects belong to one node) and the read-only tools amcheck, pgstattuple, pg_buffercache, pg_visibility and pg_prewarm with the placement per-node (a copy on every node, each about its own node). **Not listed** (a request is `KE001`, and only the escape hatch lets it through): file_fdw, adminpack, pageinspect, pg_surgery, refint, autoinc, insert_username, moddatetime, tcn. **Refused** (`KE002`, the escape hatch never lets them through): postgres_fdw and dblink (overlap sharding: they reach other servers around the router, the bucket map and the two-phase commit), pg_repack and pg_ivm (conflict with the ledger and the moves: a rewrite of a ledger or bucket table, and triggers on a ledger table).

Not candidates (refused, so they are not up for approval): the extensions in the tables of "Class F". Candidates that a user may propose later are added to this table, approved, and only then get a recipe.

## Feature sets and mutual locks

Some extensions do not duplicate a KingresDB function but cannot live next to a KingresDB feature on the same table or in the same database (a table rewriter, a DML trigger). They are **not** refused under the no-overlap rule; they are admitted **under a lock**: switched on only where the features they conflict with are not in use, and while on, those features are
locked out where they would clash. The lock is enforced in `kingres_shard` (SQL level), in `kingresd` (task level) and shown in the console; the console is never the only guard. An extension that **duplicates** a component is not here: it is refused (class F).

### The feature set

A **feature** is a named capability of KingresDB that a database may use. The list is fixed by the code (the registry's `features`):

| Feature | What it covers | "In use" in a database means |
|---|---|---|
| `sharding` | Distributed tables, reference tables, distributed schemas, the router, DDL propagation | A row in `kingres.dist_table` or `kingres.dist_schema` |
| `moves` | Bucket moves, rebalance, split, drain (logical decoding of the leaves) | A running or recorded move of a table of the database |
| `timepart` | Time partition policies (`kingres_timepart`) | A row in its policy table |
| `columnar` | `kingres_columnar` tables | A table with `relam = kingres_columnar` |
| `ledger` | `kingres_ledger` tables | A row in the ledger catalogue |
| `sketch` | Approximate aggregates and their pushdown (`kingres_sketch`) | `kingres_sketch` installed and the setting on |
| `pushdown` | Shipped statements with objects of extensions | `shippable_extensions` not `none` and a shippable extension installed |

The **feature set of a database** is a view, `kingres.feature_set`, with one row per feature: `state` (`free`, `in_use`, `locked`), `in_use_count`, `in_use_objects` (names, at most 20) and `locked_by` (the extension).
*In use* is computed from the live catalogues each time (nothing is stored that could go stale). *Locked* is read from `kingres.extension_registry`, whose row for a managed extension carries `locks text[]` (the features it locks in this database, copied from the registry entry when it is switched on) and `lock_reason`.
Both sides, the extensions and the KingresDB features, read the same view through two functions that take the feature name: `kingres.feature_in_use(feature)` and `kingres.feature_locked(feature)` (the extension name or null). Both are node-local reads of the replicated catalogue,
with `SET search_path = pg_catalog, kingres, pg_temp`, and neither is `SECURITY DEFINER`.

### The conflict matrix

Each registry entry has `locks` (features the extension locks out while it is on) and `needsFree` (features that must not be in use when it is switched on; usually the same list). A feature action that needs a feature locked by an extension is refused; an extension whose `needsFree` feature is in use cannot be switched on.

| Extension (under the lock) | Locks out while on | Needs free before it is switched on | What stays allowed |
|---|---|---|---|
| Extensions with DML hooks or row triggers that rewrite or add writes (`dml-modifier`: pg_ivm, temporal_tables, audit-trigger style extensions) | `ledger` **per table**: `ledger_enable(table)` is refused on a table where the extension has a trigger, rule or maintained view; the extension's trigger or maintained view is refused on a ledger table | checked per table when the extension is attached to a table, not at switch-on | Everything else |
| Table rewriters (pg_repack and the like) | `ledger` **per table**: a rewrite of a ledger table is refused (the chain assumes the heap it was written to); the extension is refused on a ledger table | checked per table when the extension is attached to a table | Everything else, including distributed tables where the extension's own rules allow it |
| Hook rewriters (pg_hint_plan) | nothing locked | nothing | amber only: it can turn off pushdown (a limit, not a lock) |
| Multi-master replicators (pglogical, BDR, spock) | not allowed under a lock: **refused outright** (they take the replication slots and origins that moves and failover use) | - | - |

The matrix is data in the registry, not code, and each row is a test of the matrix of "Allowlist and registry", in both directions (switch-on blocked by a feature in use; feature action blocked by the lock).

### The colour of the console

The registry gives each extension a **static** compatibility, and the database adds a **dynamic** blocker:

| Colour | Meaning | Source |
|---|---|---|
| **green** | Fully compatible: every KingresDB feature keeps working, with pushdown where a shippable list exists | static |
| **amber** | Works with limits; each limit is a line of text from the registry's `limits`: "works on distributed tables, but its functions run by the complete scan (no pushdown)", "plan hints may turn off pushdown", "a decoder slot sees the traffic of bucket moves", "installed on the map group only", "index build is slow on a bucket move" | static, plus limits that depend on the installed version |
| **red** | Conflicts with a KingresDB feature (a row of the matrix above). Red does not always mean refused: it means that switching it on has a price, the locked features, stated in the row. A red entry whose status is `refused` has no switch | static from the matrix |

Whether a red extension can be switched on **now** depends on the database: only if every feature in its `needsFree` list is `free` there.

### Switching on

`kingres.switch_extension_on(name, version, schema)` (the function that the SQL hook and the REST task both call; it replaces the bare install call of the earlier sections) does, in the same
distributed transaction and under an exclusive lock on the catalogue row `kingres.feature_lock` (feature actions take a **share** lock on it, so a `create_distributed_table` that runs at the same time waits or fails, and never slips between the check and the lock):

1. the registry check (`KE001`, `KE002`);
2. for every feature in `needsFree`, `feature_in_use`: any in use gives **`KE006`**, "extension X cannot be switched on: this database uses feature F (12 distributed tables)", with the hint that names the remedy ("undistribute them first", the phase 9 operation; "turn the policy off"; "convert the table back to a heap table") and the objects (up to 20 names);
3. the install as before (packages, preload, version agreement);
4. the registry row with `locks`, so the features are locked from the commit on.

### Refusal while locked

Every KingresDB action that uses a feature asks `kingres.feature_locked(feature)` first and refuses with **`KE007`**, "feature F is locked in this database by extension X: <reason>", hint "switch X off first (the dependents list is in the console)". The entry points:

| Feature | Refused entry points |
|---|---|
| `sharding` | `create_distributed_table`, `create_reference_table`, `create_distributed_schema`, `set_sharding_mode` to a mode that uses it, `CREATE TABLE` in a distributed schema, `CREATE EXTENSION kingres_shard` when Citus is on |
| `moves` | `move_bucket`, `rebalance`, `split_bucket`, `drain_node` and the matching tasks of `kingresd` |
| `timepart` | the policy functions of `kingres_timepart` and the REST operations of time partitioning |
| `columnar` | `ALTER TABLE ... SET ACCESS METHOD kingres_columnar`, `CREATE TABLE ... USING kingres_columnar`, the storage operation of phase 12 |
| `ledger` | `ledger_enable` on a table that the extension touches; the creation of the extension's trigger on a ledger table |
| `sketch`, `pushdown` | The settings that turn them on (`count_distinct_mode`, `enable_sketch_pushdown`) and the phase 12 operation `configureApproximateAggregates` |

`kingresd` repeats the check **before** it starts a task (409, problem code `featureLocked`, naming the extension and carrying the SQLSTATE), so the user gets the reason at once and not after the first step fails.
The SQL check stays the authority, since a person with `psql` never goes through `kingresd`.

### Switching off

`kingres.switch_extension_off(name)` succeeds only when **nothing depends on the extension**: no column, index, default, view, function, trigger or maintained object of the extension is used on any node (the dependency check of "Rollback", on the leaves). Otherwise **`KE008`**, "extension X is used by N objects", with the list (up to 50). **There is no CASCADE**, in SQL or in REST: `DROP EXTENSION ... CASCADE` of a managed extension is refused by the hook with `KE008`. After the commit the locks go with the registry row.

`KE006` (switch-on refused: a conflicting feature is in use), `KE007` (a KingresDB action refused: locked by an extension) and `KE008` (switch-off refused: dependents) are not retryable until the cluster changes, like the other `KE` codes.

### The no-overlap rule and the refused extensions

The rule and the table of refused extensions are in "Class F: refused extensions (the no-overlap rule)". What this section adds:

- **Citus and TimescaleDB are refused with the same code and the same weight as every other overlap.** Neither has a path to a later release. The catalogue lists each as "Refused (overlaps `<component>`)" with the reason, and no switch.
- **The escape hatch cannot admit them** (it lets an untested extension past the allowlist and nothing else, see "The escape hatch"), and the ledger integrity locks and the refused class are checked before the setting is looked at.
- **Preload is cluster-wide**, so a lock per database could not contain an extension that takes the planner and utility hooks in every backend. That is one more reason that overlapping extensions are refused and not "allowed under a lock".
- **Licence.** TimescaleDB's TSL features cannot be redistributed in a package under AGPL together with a managed service (the DBaaS clause of the Timescale License); this is a reason in its registry entry, not the reason for the refusal, which is the overlap.
- **Adding a candidate that overlaps a component needs a new ADR** that supersedes this rule; a registry entry cannot do it.

## Cluster-wide install, upgrade and removal

### The model

An operation on an extension is a **cluster operation of one database** and is done in one distributed transaction (the two-phase commit that DDL propagation uses today), so the nodes either all have the change or none does. Two entrances, one implementation:

1. **SQL** (`CREATE EXTENSION`, `ALTER EXTENSION ... UPDATE`, `DROP EXTENSION` typed by an authorised role): the hook of `kingres_shard` runs the registry check, then runs the statement on every node of the placement in one transaction, in the order the registry's `requires` gives. This replaces "run on this node only" for registered extensions and changes nothing for the five KingresDB extensions (they keep their current path).
2. **REST** (the console): a task that, per server, first checks the packages (outside PostgreSQL), then calls the SQL form once through the map group primary, and finally checks every server again.

The SQL form is the primary mechanism, so a person using `psql` gets the same safety as the console.

### The seams: what the control plane calls in `kingres_shard`

The control plane (`kingres/control-plane/internal/ops/ext_tasks.go`, the interface `clusterExt`, and `ext_state.go`) is built against these objects of the sharding extension; the `kingres_shard` increments (2 and 3b) must provide them with these names and shapes. Each is called through the map group primary, as the service role, and answers in one distributed transaction.

| Object | Shape | Used by | Source |
|---|---|---|---|
| `kingres.switch_extension_on(name text, version text, schema text)` | `version` and `schema` may be NULL (the registry's default and schema); runs the registry check, the version agreement, `CREATE EXTENSION` on every node of the placement and the `extension_registry` row; refuses with `KE001` to `KE007` | task `extension.install` | named in "Switching on" |
| `kingres.switch_extension_off(name text)` | no cascade; `KE008` while objects depend on it | task `extension.remove` | named in "Switching on" |
| `kingres.update_extension(name text, version text)` | **seam, new in this design (not named before):** `ALTER EXTENSION ... UPDATE TO version` on every node in one transaction, with the same registry, version and file checks as the install; refuses with `KE001` (a version the registry does not list), `KE003` (the nodes disagree on the files) or `KE004`; the extension must be installed and managed | task `extension.update` | this section |
| `kingres.create_restore_point(name text)` | a coordinated restore point of every group (phase 5) | task `extension.update`, before the update | phase 5 |
| `kingres.feature_set` (view), `kingres.feature_in_use(feature)`, `kingres.feature_locked(feature)`, `kingres.extension_registry` (table) | as in "The feature set" | `getDatabaseFeatureSet` (until then derived from the catalogues, `source: catalogues`) | "Feature sets and mutual locks" |

`kingresd` detects the three functions with `to_regprocedure` (`switch_extension_on(text,text,text)`, `switch_extension_off(text)`, `update_extension(text,text)`); while any is missing, the three extension tasks answer 422 `unsupported_operation`, so the extension side provides them together.

### Version agreement

- The registry names exact versions. `CREATE EXTENSION x VERSION v` with a `v` that the registry does not list is `KE001`; without `VERSION` the registry's default for the major is used (not the control file's default, which may be newer than what was tested).
- Before the transaction starts, the sender asks every node (the probe that already exists for `KS001`, extended) for `pg_available_extension_versions` of the extension, the digest of its library file and the extension's `kingres.extension_fingerprint`. A node that lacks the version or has another digest gives `KE003` naming the node, and **nothing has been done** on any node.
- The **fingerprint** is the data that decides whether two nodes behave alike: version, schema, the registry's package digest, and for extensions that depend on a system library the version string of it (`postgis_full_version()` carries GEOS, PROJ and GDAL versions; pgvector has none). It is compared in the shipped-statement marker as well (see "Pushdown").
- During a rolling package upgrade the nodes have different **files** for a while; the cluster's installed version does not change until `ALTER EXTENSION UPDATE` is run as the cluster operation, so the difference is allowed and reported (`extension_files_differ`, warning) and not an error until someone asks for the update, which then refuses with `KE003`.

### `add_node` and standbys

- **`add_node(host, port, group, 'primary')`**: after it creates `kingres_shard` and before it makes any schema or table, it reads `kingres.extension_registry` of the map group and, on the new node, runs the probe, then `CREATE EXTENSION` of every `managed` extension with `placement` `everywhere` or `per-node` at the registry's version, in dependency order, in schemas as recorded. A node that cannot (library missing, other version, preload missing) makes `add_node` fail with `KE003` or `KE004` before it has changed anything but its own extension list; the 2PC of `add_node` is the rollback. A `map-group` extension is not installed on a new group's node. An `unmanaged` extension is reported, not copied, and `add_node` refuses when a distributed table depends on an unmanaged extension, since the new node would not have it.
- **`add_node(..., 'standby')`**: a standby gets the extensions by physical replication. Registration does the **package check** instead: every library and control/script file of every `managed` extension of its group exists and has the registry's digest, and every preload library in the primary's list is in the standby's list. Otherwise `KE004`/`KE003`. (A standby that lacks a library would start but fail at promotion.)
- **Standbys on upgrade:** the order is files first on every server including standbys, then the SQL on the primary, which replicates the catalog change. The package check runs before the SQL and refuses when a standby of any group is behind.
- **A server added in `kingresd`** (`server.add`) reaches `add_node` after the control plane has checked the preload list of the new instance against the cluster's, so the instance starts with the same libraries (see "Preload allowlist").

### Rollback

- **Install** and **remove** are one transaction: any failure before commit leaves every node as it was. A failure **after** the commit of the 2PC (a node unreachable while it commits) is the recovery worker's: the prepared transaction commits when the node returns, and `check_cluster` reports `extension_partial` until it does. The registry's `state = 'partial'` is set in the same transaction and cleared when `check_cluster` finds the nodes equal.
- **Upgrade:** `ALTER EXTENSION UPDATE` is a script that runs inside the transaction; a failure rolls it back. A *successful* upgrade that turns out to be wrong cannot be undone by PostgreSQL (most extensions ship no downgrade script). Therefore the upgrade task, before it starts:
  1. refuses when the registry has no tested path from the installed version to the target;
  2. takes a **coordinated restore point** on every group (phase 5, `kingres.create_restore_point`) and records its name in the task, so that a point-in-time recovery of the cluster is possible and documented as the only way back for an extension without a downgrade script;
  3. for extensions whose registry entry lists a tested downgrade script, offers `downgrade` as the same task with the versions reversed.
- **Removal** is never cascaded across tables: `DROP EXTENSION` without `CASCADE` fails when a column, index, default, view or function depends on it, on any node (the coordinator reads the dependencies of the leaves). The REST operation has `dryRun=true` that returns the list of dependents, and no `cascade` parameter in this revision (a removal that drops tables is a different decision, taken by the operator with SQL).

### What `check_cluster` reports

New finding kinds (names are the rows of `check_cluster()`, written in the same style as `server_major_differs`):

| Kind | When |
|---|---|
| `extension_version_differs` | A `managed` extension has another version or schema on a node |
| `extension_missing` | A node of the placement does not have it |
| `extension_files_differ` | A server's library or script digest differs from the registry's (warning) |
| `extension_partial` | `state = 'partial'`, a node waits to commit or abort |
| `extension_unmanaged` | An extension that the registry does not list (or that was made with the escape hatch) |
| `extension_conflict` | A refused combination exists: a table access method other than the allowed ones |
| `extension_library_not_loaded` | The extension needs a library that `shared_preload_libraries` of a server does not have |
| `preload_differs` | The preload lists of two servers differ (`hook_order_differs` when the same set is in another order) |
| `registry_differs` | The generated registry in the library differs from the one `kingresd` embeds |

`kingresd` turns these into alerts (kinds `extensionDiffers`, `extensionUnmanaged`, `preloadDiffers`) in the phase 13 style, and the dashboard shows the count.

## Preload allowlist

### What is configured

Today the list is the constant `PreloadLibraries`. The new setting `preload.extra` (cluster level, in `kingres_cp`, never per server or per group, because a promoted standby and a moved bucket must find the same hooks everywhere) is an ordered set of library names, every one of which is in the registry with `preload`. The effective list that `render.go` writes into `kingres-managed.conf` is:

    kingres_shard,kingres_ledger,kingres_columnar,<registry libraries of preload.extra in preloadRank order>

`kingres_columnar` is still dropped when its file is missing (`preloadList`); an extra library whose file is missing is **not** silently dropped: the change is refused (below). `preload.extra` is empty by default, so an existing installation renders the same list.

### The check before anything is written (library-exists check)

For each server of the cluster, standbys included, `kingresd` asks the server's agent (the internal API call, `POST /internal/v1/apply` operation `preload.check`) to:

1. find `<library>.so` (and `.dll` name rules are not needed: Linux only) in `pg_config --pkglibdir` of the instance's installation; absent: `missing` with the server named;
2. compare the file's SHA-256 with the registry's digest for this extension, version and major; another digest: `digestDiffers`;
3. **start a scratch instance** (a throwaway `initdb`'d directory under the instance's own data root, a private port, `shared_preload_libraries` set to the **new full list**, `max_worker_processes` as the live instance has it) and wait until it accepts a connection or reports an error; a failure carries the first lines of the log. This is the only test that is faithful: it is the same code path as the restart (`PG_MODULE_MAGIC` check, `_PG_init` in the postmaster, shared memory requests, worker registration). A library that cannot be loaded (wrong major, wrong ABI, a missing system library) is found **before** the live instance is touched. The scratch instance is deleted after the check;
4. read the setting values the registry names as requirements (`wal_level`, `max_worker_processes`, `shared_buffers` headroom for libraries that request shared memory).

No file is written until all servers answer `ok`.

### Safety rules

1. Only libraries of the registry; only one list for the whole cluster; the three kingres libraries are not removable and stay first.
2. A library cannot be **removed** while an extension that `needsPreload` it is installed in any database (the registry's dependency), and cannot be **added** twice or in another order.
3. A change touches `shared_preload_libraries` only through this operation; the configuration API keeps refusing to set it (phase 13), and the manual edit of the managed file is overwritten as today by `EnsureConfig`.
4. The list is written for every server in **one task**; a server that is not reachable keeps the task `waiting` (phase 13's `onServer`), and the final step "all servers have the same list" is checked from `pg_settings` of the running instances (pending restart is shown, as phase 13 does).
5. The restart is a separate, explicit confirmation in the console (`restart: true` on the task or the existing restart operation): writing the file is safe, restarting is an outage for the server.

### Restart order

The order depends on direction, because of what a library does to the WAL and to promotion:

- **Adding a library:** standbys first, then primaries, group by group, the map group last (phase 5's restart order of `config.restart` is reused, with the standby-first rule it already has). A standby that loads the new library before its primary is harmless: a library does nothing without its settings. A primary that loads it first could write WAL that a standby cannot replay only for a library with its own WAL resource manager (class B, rule 1), and the standby-first order makes that impossible.
- **Removing a library:** the extension that needs it is removed first (rule 2), then **primaries first, standbys after**, so that no node keeps writing records that the others no longer understand.
- A server is restarted only when its group has a standby that is `streaming` and not behind more than the phase 5 limit, or when the group has no standby (a restart is then an outage, and the console says it); one server at a time per group, a failed start rolls the file back (below) and stops the task.

### Standbys that are copied while the list changes (after 0.2.0)

The restart order above is made when the request is accepted, from the catalog, so it names no standby that is being copied or is not registered yet. The task therefore does not trust it: the last step (`Read back`) reads every instance of every server (each server reports its instances through the internal call `POST /preload/instances`; the standby records of the system database name the copies that have not begun on their server) and restarts the instances that run another list, with the same order rule (standbys first when a library is added, the map group last) and once per instance and task; a copy is waited for up to 30 minutes, and then the task is paused naming the instance (it is neither done nor failed: the list is written and recorded everywhere; the operator resumes it with `resumeTask`, or cancels it and repeats the request, after the copy; the read back never starts an instance that an operator stopped on purpose or whose server's service is being stopped, it pauses and names it). The write of the list skips an instance directory that is a copy in progress (no data directory or no managed configuration yet), and so does the rollback; a standby reads the list after its copy (part i). A request is refused with 409 `operation_in_progress` while a standby record is creating or rebuilding. The state page lists the instances, and the alert `preloadDiffers` is raised per instance. A task started without `restart` restarts nothing and does not wait for a copy.

### Rollback

The previous list is stored in the task. A server that does not come back within the start timeout after its restart gets the previous list written and is restarted again; the task ends `partial` with the server named. Because the scratch instance has already started with the new list, this is expected to be rare, and is caused by the live instance's differences from the scratch (memory, a library's conflict with data in the live cluster).

## Pushdown for selected extensions

### Why the current rule is not enough

`ext_object_ok` allows every `IMMUTABLE` C function of a listed extension. For `kingres_sketch` the author knows the functions are deterministic across nodes. For pgvector and PostGIS the statement "immutable" is the extension author's declaration, and three things can make it wrong across nodes: **machine-dependent floating point** (pgvector and GEOS use CPU-dependent code paths), **data a function reads outside its arguments** (PostGIS `ST_Transform` reads `spatial_ref_sys` and the PROJ library's data), and **library versions** (GEOS, PROJ). So the new rule for third-party extensions is a **curated function list**, not a class of functions.

### The shippable entry

An entry in the registry's `shippable` section lists, per extension version and major:

- `types`: the base types that may cross the wire, with the form (text form, hex EWKB for geometry);
- `functions`, `operators` and `aggregates`: each by its exact signature (`regprocedure` text and operator `schema.name(left,right)`), with the expected `provolatile`, `proparallel`, `proisstrict`, language and `prokind` and, for aggregates, the partial and final forms;
- `forwardedSettings` (class B rule 5);
- `behaviourId`: what the fingerprint must contain (below);
- `orderingOperators`: operators whose result may serve as a sort key for the merge.

`ext_object_ok` is then: the object is a member of the extension (a `pg_depend` row of type `e`) **and** its signature and properties are in the entry, **and** the other conditions that exist today (not `SECURITY DEFINER`, no `SET` clause, argument and result types built in or on the list). A function in the extension that is not in the entry is not shipped, even if it is `IMMUTABLE`.

### Proofs required before an object enters a list

1. **`IMMUTABLE` correctness, by reading.** The function's source is read; it does not read a table, a setting, the clock, a random source, the locale or an environment variable. Result in the registry as a comment per function (a review file in `kingres/docs/reviews`, like the others).
2. **`IMMUTABLE` correctness, by test.** A differential test runs each function on random inputs (property-based, with the edge cases: NaN, infinity, zero vectors, empty and invalid geometries, collections, SRIDs) on **different machines or different CPU feature masks** (`GLIBC_TUNABLES`, `OPENBLAS_CORETYPE`, or a forced `-mno-avx512` build for the x86 case, plus an arm64 node) and requires **identical bytes** for integers, text, and geometry output in a fixed encoding, and a documented bound for floating point. Where it is not identical, the function is shippable only if the answer is used in a way that tolerates the difference (an ordering by distance, below), never for equality, grouping, a distribution column, or a unique key.
3. **Version and schema agreement.** The extension is `everywhere`, has a fixed schema (the control file's `schema` or the registry's `schema:`), and the probe compares the **fingerprint** (name, version, schema, library digest, system-library versions). The marker of the shipped statement changes to `ext=name:version:schema:behaviourId` with the same character-set rules as today (letters, digits, `_`, `.`, `-` per part, ASCII, `:` and `,` as separators). A group whose catalog says anything else gives `KS001` ("extension postgis is at 3.5.1 here and 3.5.0 at the node that sent the statement"; "does not have the same GEOS/PROJ build"). The change of the marker needs every node at the new `kingres_shard` version, which the version handshake (`internal_check_node_versions`) already enforces. This closes the limit that README "Objects of extensions" records ("the schema of the extension") for relocatable extensions.
4. **The KS001 probe test.** The existing tests (`t/176_extension_list_format.pl` and the version-difference cases) are repeated for each entry: a node with another version, none, another schema, another behaviour id, a node that is a standby behind: each gives the documented `KS001` and **no partial result**.
5. **Equivalence with the complete scan** (ADR 0022). For every shipped object, on a cluster of three groups and a fixed data set (a few thousand rows, plus a random one of a few hundred thousand), run the same statement with `kingres_shard.shippable_extensions = 'none'` (the complete scan) and with it on, and compare. Exact types must be byte-equal; floating point equal within the bound of proof 2; a top-k answer equal as a set of ids with ties tolerated and the k-th distance equal. The statements per object are generated from the registry (a template per kind: filter, projection, order, aggregate, join to a local table, prepared statement with a generic plan).
6. **Escape.** `SET kingres_shard.shippable_extensions = 'none'` turns the whole thing off for a session without changing an answer (as today). An extension can also be narrowed in the registry's version list (a version found wrong is removed from `shippable` and shipped objects of it stop at the next library update, and it is `KS001`-free because nothing is shipped).

### pgvector

Shippable (first list, versions to be fixed by the matrix; names are those of pgvector 0.8 **[Needs verification per version]**):

- types `vector`, `halfvec`, `sparsevec`, and `bit` (built in);
- operators `<->` (L2), `<=>` (cosine), `<#>` (negative inner product), `<+>` (L1), and the functions behind them (`l2_distance`, `cosine_distance`, `inner_product`, `l1_distance`, `vector_norm`, `l2_normalize`, `vector_dims`, `subvector`, `binary_quantize` and the casts);
- aggregates `avg(vector)` and `sum(vector)` as partial aggregations (the state is a vector sum and a count; the combine function is vector addition, but floating point addition is not associative, so they are shippable **only** with the tolerance of proof 2 and are marked `inexact` in the registry; a query that uses them while `kingres_shard.require_exact_aggregates = on` takes the complete scan). Whether this setting exists is **[Needs verification]**; if not, the aggregates are left out of the first list;
- `forwardedSettings`: `hnsw.ef_search`, `hnsw.iterative_scan`, `hnsw.max_scan_tuples`, `ivfflat.probes`, `ivfflat.iterative_scan`.

**Top-k across shards.** The statement

    SELECT id FROM items WHERE tenant = 7 ORDER BY embedding <-> $1 LIMIT 10;

is planned as a **sort and limit pushdown** of phase 2b: every group runs `SELECT id, embedding <-> $1 AS ks_key FROM items_leaves WHERE ... ORDER BY ks_key LIMIT 10` (the index with `<->` as ordering operator is used on that group, so the cost is an index scan, not a sort of every row), and the originating node **merges the groups' sorted streams on the shipped key** (`MergeAppend` over the fragments or a `Sort` over at most `groups * k` rows) and applies `LIMIT 10`. Properties:

- The key crosses as `float8` in the exact text form (`extra_float_digits = 3`, as for other floating-point values), so the merge compares what each group computed. A near tie may be ordered differently on two clusters with different CPUs (proof 2), but the **set** of the k results is the one the groups' own distances give; that is the same freedom an approximate index has.
- The statement is correct for any `k` because every group returns its own top `k`: the global top `k` is contained in the union. An `OFFSET` makes each group return `k + offset` rows.
- **Approximate indexes.** With an `hnsw` or `ivfflat` index each group returns the top `k` of its **approximate** search; the union is at least as good as the single-node answer at the same `ef_search` or `probes`. The setting is forwarded so the user's recall choice is kept. A **filtered** search (`WHERE` with an approximate index) can return fewer than `k` rows per group; the iterative scan settings (forwarded) cure it and the registry's note says so. **A group's answer shorter than `k`** is accepted (the merge returns what exists).
- The planner must find the **ordering key as a shippable expression**: an `ORDER BY` on a `shippable` ordering operator with a parameter or a constant; a distance between two columns of the same table is also shippable; a sort on an expression that mixes a non-shippable function stays on the complete scan.
- **Colocated joins and subqueries**: a join of the table with a table colocated on the distribution column is pushed down as in phase 2b when both sides' objects are shippable; other joins use repartitioning or the scan, as today.
- **Merge at the coordinator:** the work at the originating node is at most `groups * k` rows plus the planner's own limit node; no custom executor node is added (the existing sort/limit pushdown is used). If the existing phase 2b node cannot take an ordering key that is a resjunk expression, the first step of increment 8 is to allow it, with a test; that is the only change to the executor side.

### PostGIS

The first list is curated, not "all immutable" (a list of about 40 functions and 4 operators; the exact list is the registry's):

- types `geometry`, `geography`, `box2d`, `box3d`, with the hex EWKB form for `geometry` and `geography` (the text form of the type crosses as the type's own output, which is hex EWKB);
- predicates and measurements: `ST_Intersects`, `ST_Contains`, `ST_Within`, `ST_Covers`, `ST_CoveredBy`, `ST_DWithin`, `ST_Distance`, `ST_Area`, `ST_Length`, `ST_Perimeter`, `ST_X`, `ST_Y`, `ST_Z`, `ST_NPoints`, `ST_SRID`, `ST_IsValid`, `ST_GeometryType`, and the operators `&&`, `<->`, `<#>`, `@`, `~` (index-support operators);
- constructors and outputs: `ST_MakePoint`, `ST_SetSRID`, `ST_Point`, `ST_MakeEnvelope`, `ST_AsText`, `ST_AsEWKT`, `ST_AsGeoJSON`, `ST_AsBinary`, `ST_Centroid`, `ST_Envelope`, `ST_Buffer`;
- aggregates: `ST_Extent` as a partial aggregation (box union, exact: min and max of doubles). **Not** shipped in the first list: `ST_Union`, `ST_Collect`, `ST_MakeLine` aggregates (the result depends on the order of input; a partial aggregation reorders), `ST_Transform` (reads `spatial_ref_sys` and the PROJ data), `ST_Simplify` variants whose result depends on GEOS version. `ST_Transform` joins later with a probe of a checksum of the used rows of `spatial_ref_sys` and of the PROJ version, which is part of the behaviour id.
- `behaviourId` of PostGIS is `postgis_full_version()` reduced to the parts that decide results (PostGIS, GEOS, PROJ, library major); `ST_DWithin` on `geography` also needs the spheroid setting and is shipped only with `kingres.postgis_spheroid` equal (a registry-defined check).
- `forwardedSettings`: `postgis.gdal_enabled_drivers` is **not** forwarded (raster is not in the first revision, no `postgis_raster`, no `postgis_topology`).
- The spatial index is class B (GiST, SP-GiST, BRIN); a spatial join (`ST_Intersects(a.geom, b.geom)`) between two distributed tables that are not colocated on a spatial key is not pushed down (distribution is by hash of a key, not by space): the complete scan or the repartition of phase 12 runs it. A reference table of regions joined to a distributed table of points **is** pushed down (the reference copy is on every node). This is the main PostGIS pattern and the first one the matrix proves.

### Equivalence test plan (both)

| Test | Content |
|---|---|
| `ext_pushdown_equiv` (per extension) | Generated statements per shippable object (filter, projection, aggregate, order+limit, join with reference table, join with colocated table, prepared and generic plan, cursor), complete scan vs pushdown on three groups, compare per type rules |
| `ext_pushdown_probe` | Each `KS001` case of proof 4 |
| `ext_pushdown_cpu` | The differential run across CPU masks and an arm64 node (the lanes of the project's test machines; skipped with a reason when only one architecture is available) |
| `ext_topk_merge` | Top-k with k from 1 to 1000, offset, ties, empty groups, a group with fewer than k rows, filters with iterative scan, `ef_search` forwarded (a session that sets it low gets fewer correct results than one that sets it high, proving it reached the groups) |
| `ext_pushdown_off` | `shippable_extensions = 'none'` equals the complete scan and sends no marker |
| `ext_unlisted_function` | An immutable function of the same extension that is not on the list is not shipped (the statement runs by the complete scan and is correct) |
| fuzz | A generator of vectors and geometries (random, degenerate, huge, NaN) through the shipped functions, compared with the local evaluation on the originating node; run with a cap on time and memory, as the other fuzzers (the WSL overload note) |

## Packaging

### ABI agreement

A C extension is compiled against the server's headers and checked at load by `PG_MODULE_MAGIC`: the major version, `FUNC_MAX_ARGS`, `INDEX_MAX_KEYS`, `NAMEDATALEN` and `FLOAT8PASSBYVAL`. KingresDB is a fork with four small core patches (see [architecture.md](../architecture.md), "Fork and rebrand") and the same major numbers, so the magic block of a module built on stock PostgreSQL 18.7 would **pass**. The check is not enough, and the rule is: **no extension binary built by someone else is loaded.** Reasons:

1. The magic block does not cover struct layouts, inlined macros, or compile options that change them (`--with-blocksize`, `--with-segsize`, `USE_ASSERT_CHECKING`, `--enable-cassert`, `--disable-spinlocks`, JIT bitcode). A PGDG or Pigsty build is made with options that KingresDB does not promise to equal.
2. The patches of KingresDB must not change a struct that extensions see. This is a claim that the build proves: the build of an extension in the recipe runs an **ABI guard** that compares the layout of the headers' main structs (`PlannerInfo`, `Query`, `Plan`, `EState`, `TupleTableSlot`, `RelationData`, `IndexAmRoutine`) with a pinned digest per major, produced from the headers by `kingres/dev/abi-digest.sh`. A core patch that changes one fails the guard in the same change. **[Needs verification]** the digest script is part of increment 7.
3. Packages of PGDG and Pigsty depend on their own package names (`postgresql18-server`), install under their own prefix (`/usr/pgsql-18`, `/usr/lib/postgresql/18`), link against the distribution's libraries (LLVM for JIT bitcode, GEOS, PROJ, GDAL, OpenSSL), and carry control files and scripts whose `module_pathname` and `$libdir` resolve to the paths of the package that installed them. They would install, but not into KingresDB's `pkglibdir`, and would not have a digest in the registry.
4. The version string of the server is `PostgreSQL 18.7 (KingresDB ...)`; some extensions parse it. A rebuild against KingresDB's `pg_config` finds the real value, and the matrix runs on it.

Therefore the registry's digests are of **KingresDB-built** files; the package check compares them; a file with another digest is `KE003`.

### Delivery: bundled with KingresDB

Decided by the project owner on 2026-11-23. Only the **tested versions** of the curated extensions ship, and they ship **inside the KingresDB packages** (the deb and the image), in one folder for extensions: `<pkglibdir>/kingres-ext/<name>/<version>/` for the libraries and the control and script files are installed beside the server's own files in `extension/` under names that carry the version (`pgvector--0.8.1.sql`), so the server finds them without a path setting and several tested versions can sit side by side for an upgrade path. They are installed together with KingresDB and switched on and off from the console. The rules:

1. **Nothing is downloaded at run time**, by `kingresd` or by the server. A new extension or a new version of one is a new KingresDB release; there is no extension store.
2. **Each registry entry carries** `bundled: true`, the exact tested version (per major), and the **SHA-256 of each file** (`files: [{path, sha256}]`, per major and architecture). The digests are produced by the build (increment 7) and compared by a test with the files of the package.
3. **`kingresd` checks the digests before it switches an extension on**, on every server of the placement (the `extension.package-check` call): a file that is missing or has another digest is refused with **`KE009`** ("a file of extension X on server S differs from the tested build"), and the task stops before any SQL is run. The check is repeated by `check_cluster` (`extension_files_differ`, now an error for a bundled extension) and when the extension is updated.
4. **The extension is installable only at its bundled version.** `CREATE EXTENSION x VERSION v` with another version is `KE001`; `ALTER EXTENSION UPDATE` goes along the paths of the bundled versions only.
5. A release that raises the bundled version of an extension raises it on every server by the package upgrade; the cluster operation `ALTER EXTENSION UPDATE` then runs as before, with the restore point.
6. The size of the package grows with the set. PostGIS, with GEOS and PROJ, is the largest piece; it may be a second, optional package in the same repository that installs into the same folder, if the owner wants the base package small. This design assumes one folder, filled by the package or the optional package, and the same digest check.

### Where the extensions live: `kingres/extensions/`

A folder beside the project's own code holds the curated extensions that KingresDB can run. **Nothing in it is a binary**; it holds the data that builds them:

    kingres/extensions/
      manifest.yaml                the registry (see "Allowlist and registry"); only approved entries
      <name>/
        source.yaml                the pinned upstream source: URL, tag or commit, SHA-256 of the archive,
                                   the signature or tag fingerprint where upstream publishes one
        recipe.yaml                the build recipe, one section per major (18 and 19): build system,
                                   dependencies, flags, regression tests to run, the files installed
        NOTICE                     the licence notice of the extension (SPDX id, copyright, the text
                                   that must travel with the binaries)
      gen/                         the generator of ext_registry.h and the Go package from manifest.yaml

- **No vendored binaries and no vendored upstream source in git.** The build fetches the archive at the pinned URL, checks the SHA-256 and the signature, and refuses on a mismatch. A change of version is a change of `source.yaml` in a reviewed commit.
- **Only approved entries** are in `manifest.yaml`. A candidate that is not approved has no folder.
- The build (`kingres/packaging/build-extension.sh <name> <major>`, increment 7) runs the recipe against KingresDB's own `pg_config`, and installs the result into the **extensions directory of the installed layout**: `<pkglibdir>/kingres-ext/<name>/<version>/` for libraries, the control and script files in the server's `extension/` directory under versioned names. The deb and the image contain it, so the extensions are **installed together with KingresDB**, **digest-checked** by `kingresd` before a switch-on, and **switched on and off from the console**.
- The licence notice of each extension is installed with it (`/usr/share/doc/kingresdb/extensions/<name>/NOTICE`) and listed in the SBOM.
- The paths in earlier drafts of this design (`kingres/registry/`, `kingres/packaging/extensions/`) are replaced by this folder.

### Build

Two supported ways, one recipe:

1. **The bundled set, built by the project.** A recipe per extension, `kingres/extensions/<name>/recipe.yaml` (with `source.yaml` and `NOTICE` beside it): upstream URL, version, **SHA-256 of the source archive**, upstream signature or tag fingerprint where upstream publishes one, licence (an SPDX id), build system (PGXS, CMake, autotools), build dependencies, the matrix id, and the files it installs. `kingres/packaging/build-extension.sh <name> <major>` runs in the project's build container: fetch with checksum, verify the signature, `make PG_CONFIG=<prefix>/bin/pg_config` (or CMake with the same), `make install DESTDIR`, run the ABI guard, run the extension's regression tests against a private install (a private `cp -a` copy of the prefix), and print the per-file digests that go into the registry. The output goes into the **folder for extensions** of the KingresDB package (below), not into a package of its own. The curated set for the first revision: pgvector, pg_cron, pgaudit, pg_partman, pg_hint_plan, PostGIS (its own recipe, with GEOS, PROJ and a pinned system library set; the largest piece) and the contrib extensions. Both majors from one recipe, as ADR 0023 does for the project's own extensions; a version that fails on one major is bundled for the other only.
2. **By hand, for the escape hatch only.** An operator who wants an extension or a version that is not bundled builds it against the development package of KingresDB (`pg_config`, headers, `pgxs.mk`: `make PG_CONFIG=... && make install`, see `kingres/docs/dev/building-extensions.md`, written in increment 7) and installs the files on every server by hand. KingresDB does not support it, does not test it, and accepts it only when `kingres_shard.allow_unlisted_extensions` is set in the configuration file (see "The escape hatch"). The earlier idea of an overlay file that adds `supported` entries is dropped: a supported entry is a bundled, tested one, and only a release adds it.

### Docker image

`kingresdb:<major>` contains the folder of bundled extensions, as the deb does: one image, the same files and digests. There is no separate "extensions" image and nothing is added at run time. A user who needs an extension that is not bundled uses the escape hatch and installs its files by hand (`FROM kingresdb:<major>-build`, which has headers, `pg_config` and a compiler, is for building those files). The image carries `SBOM` (CycloneDX) and the digests of its extension files, so the digest check works for containers too.

## Security

1. **Loaded code is server code.** A C extension runs inside the postmaster's processes with the server's privileges and can read any data. There is no sandbox. Therefore: **superuser-only install**, no exceptions in the registry for third-party code, and `LOAD`, `dynamic_library_path`, `CREATE FUNCTION ... LANGUAGE C` stay superuser-only as PostgreSQL has them. The registry's `trusted` field records what the control file says; the **policy** is: a `trusted` extension (pure SQL or constrained, a database owner may install it in plain PostgreSQL) may be installed by the owner of the database **only** when the registry says `trustedOk: true` (reviewed, class A). All others need `kingres_admin` in the console and a superuser in SQL. The propagation to the other nodes runs as the caller, as other DDL does, so a role that has no right on a node fails on that node and the 2PC aborts everywhere.
2. **The registry is the allowlist.** An unlisted extension is `KE001`. A library is loaded only if its name is in the registry and the file's digest matches: a swapped file on one server is found by the package check and by `check_cluster` (`extension_files_differ`).
3. **Untrusted languages** (plpythonu, plperlu, pltclu) and file-system extensions (adminpack, file_fdw) are refused (list above).
4. **`search_path` hardening.** The reviews of the sharding extension ([2026-11-14-kingres-shard-0.1.md](../reviews/2026-11-14-kingres-shard-0.1.md), S-A and S-B) found that a `search_path` without `pg_temp` last, or with an unqualified name in code run as a privileged role, lets any role run code as the owner. The same class of problem arrives with extensions, from three directions, and the rules are:
   - **The extension's own scripts** are run by PostgreSQL with the `search_path` set to the extension's schema, then `pg_temp`. An extension script that calls an unqualified function or operator can resolve it to an object in a schema that an untrusted role can create in. Rule: **`CREATE EXTENSION` is refused (`KE005`) with `SCHEMA s` when any role other than the installer and superusers has `CREATE` on `s`** (checked by `has_schema_privilege` for every role that is not a superuser, including `PUBLIC`). `public` is allowed because PostgreSQL 15 and later revoke `CREATE` from `PUBLIC` on it; a database where it was granted back is refused with the hint. Extension schemas of the registry are fixed names (`vector` objects in `public` by default; the registry may demand `extensions`).
   - **Shipped statements** name every object of an extension schema-qualified (as the marker's schema now says) and the remote session runs a fragment with a `search_path` of `pg_catalog, pg_temp` (the transmission mode for DDL and data already forces the path of the session; for a fragment that names an extension's operator, the operator is written `OPERATOR(schema.<->)`, not relying on the path). The new test `t/252` variant plants an operator and a function with the same name in a schema earlier in the path and in `pg_temp` and fails if it is called by a shipped fragment.
   - **Our own code** that runs as the bootstrap superuser (the hook's registry check reads `kingres.extension_registry`, `pg_extension`, `pg_depend`) forces `search_path = pg_catalog, pg_temp` for the block and qualifies every operator (`OPERATOR(pg_catalog.=)`), as the README requires for the other checks. A new function of the phase has `SET search_path = pg_catalog, kingres, pg_temp` and the `security` regression test (which fails if a function lacks it) covers it. No function of phase 15 is `SECURITY DEFINER`.
5. **Supply chain.**
   - Sources are fetched by **commit or tag with a pinned SHA-256 of the archive** and, where upstream publishes a signature (a signed tag or a detached `.asc`), it is verified with a key whose fingerprint is in the recipe. The recipe is reviewed code. A source change is a change of the recipe's digest in a reviewed commit.
   - Builds are made in the project's container from pinned base images, offline after the fetch (no network at build time except the declared fetch), so the same recipe gives the same files; the digest of each output file goes into the registry and the SBOM.
   - Licences are recorded per recipe with an SPDX identifier; the build refuses a recipe with no licence or one marked "no redistribution". A licence that conflicts with AGPL-3.0-only distribution of the combined image (a source-available licence) is not packaged.
   - The bundled files are signed with the project's repository key (the same one as the project's packages), and installed by the package manager together with KingresDB. `kingresd` installs nothing and downloads nothing; it **checks the digest of every bundled file** against the registry before it switches an extension on (`KE009`), and the **package check** is the second line: every server reports the digests of the files of installed extensions, and a difference between servers or from the registry is `KE003` / `extension_files_differ`.
   - A dependency review per recipe: what the extension fetches or loads at run time (some extensions download data, call out to the network, or load other libraries by name); a recipe whose extension does so must say it, and the registry records `network: true` and shows it in the console.
6. **Audit.** Install, update, removal, preload change and use of the escape hatch are audit events of `kingresd` (closed enum, new actions `extension.unsupported`, `extension.install`, `extension.update`, `extension.remove`, `preload.update`) with the role, the database and the versions, and, for SQL typed by a user, a `LOG` line of the node (the audit table of `kingresd` records what it ran itself).

## Console

### Pages and places

- **Cluster, "Extensions" under Settings** (`/settings/extensions`; role `kingres_readonly` can read, `kingres_admin` can change): three tabs.
  1. **Catalogue.** Every registry entry: name, summary, classes, placement, status (`supported`, `local-only`, `refused` with the reason), versions per major, whether the package is on every server (green when every server's digest matches), a link to the notes of the class (what is allowed on local, reference, distributed tables). Search and a filter by class and status. An entry that is not installed on a server shows which server lacks the files and the command to run there (the package name).
  2. **Preload.** The ordered list: the three fixed libraries (locked), then the extra ones with a drag handle disabled (the order is the registry's rank, shown as order), an "Add library" dialog that lists only registry libraries whose file exists on every server (the others are shown disabled with "missing on server X"), a preview of what changes where, the result of the check per server (library found, digest, scratch start ok or the log lines), and a **Restart** panel that shows the order (standbys first, then primaries; reversed for a removal), one server at a time, with progress from the task. "Pending restart" is shown per server as in phase 13.
  3. **History.** Installs, updates, removals and preload changes with who and when, from the audit trail, with a link to the task.
- **Database page, "Extensions" tab** (the Databases detail page of phase 4): the extensions of **this database**, one row each: name, installed version and schema, the registry's target version (an "Update" action when one is available and tested), state (`managed`, `unmanaged`, `partial`), nodes that have it (a row per server with a tick or the difference), the tables that depend on it. Actions: **Install** (a dialog: pick from the catalogue; the dialog shows the checks as they run: the packages on every server, the preload library, the slots and workers, the version; nothing is written until all pass; a refusal shows its SQLSTATE and message), **Update** (shows the restore point that will be taken and the path of versions), **Remove** (starts with the dependents list from `dryRun`; the button is disabled with the list when dependents exist). Each action is a task with the usual progress and a step per server.
- **Dashboard:** a card "Extensions" with counts: managed, unmanaged, differing; and the alerts `extensionDiffers`, `extensionUnmanaged`, `preloadDiffers` in the Alerts page.
- **Table detail page** (phase 9): a table that depends on an extension shows it, and the "Distribute" dialog's checks name the refusals of `KE005` before the task starts (distribution column type, access method).
- **Workbench** (`EXPLAIN`): a shipped fragment that uses an extension shows the marker's extensions and the behaviour id, so a user sees why a query was or was not pushed down.

The console never offers to bypass a refusal, and it has no control for the escape hatch: the key of `kingresd` is a line in a configuration file and needs a restart, and the setting of the extension is a statement of a superuser (see "The escape hatch"); the console only shows the banner.

### The catalogue with switches

The first tab of the Extensions page (cluster) and the Extensions tab of a database show **the catalogue as a list of switches**: one row per registry entry for the selected database. The cluster page shows the cluster-wide ones (the preload libraries) with the same rows.

| Column | Content |
|---|---|
| Switch | On or off. Off when not installed in this database. Disabled, with the reason shown inline and in a tooltip, when the operation is refused now |
| Name and version | Name, installed version, and the registry's target (a mark "newer version tested") |
| Servers | "on every server" (all servers of the placement have the same version and digest), or the servers that lack it with the package name to install; standbys are counted |
| Compatibility | A colour chip, **green**, **amber** or **red**; for amber and red, one line per limit or conflict ("works on distributed tables, but runs by the complete scan, no pushdown"; "locks out distributed tables, bucket moves and time partitions in this database") |
| Scope | `database`, or `cluster` for a preload library (one list for the cluster) |

Behaviour of a switch:

- **Turning on.** The switch opens a plan (the read-only `planDatabaseExtensionSwitch`): the checks (packages on every server, preload library, worker and slot budget, version), the **locks that will apply** ("while on, these actions are disabled in this database: Distribute, Move bucket, Time partitions"), and the **blockers**. With a blocker the switch is disabled and the dialog gives its reason and remedy, for example "This database has 12 distributed tables. Undistribute them first", with a link to the Tables page filtered to them. Nothing is written until the user confirms.
- **A preload extension** shows the **restart plan** in the same dialog before it is switched on: the preload list before and after, the check per server (library found, digest, scratch start), the order of restarts (standbys first, then primaries, one server at a time per group, the map group last), which restarts are an outage (a group with no standby), and the expected duration of the checks. The switch has two steps: "Add the library (restart needed)", which needs the confirmation of the plan, then "Install in the database", disabled with "library not loaded on server X" until every server runs it.
- **Turning off.** Enabled only when nothing depends on the extension; otherwise disabled with the list of dependents (tables, indexes, views, up to 50, with links) and no cascade option. A preload library that no database needs shows "Remove library" with the reverse restart plan (primaries first).
- **After it is on.** The actions that it locks are disabled in the console with the reason, naming the extension: the Distribute button of a table says "Locked by pg_ivm in this database", the same for Move, Split, Rebalance, the storage format, time partitions and the approximate-aggregates switch. The console reads `getDatabaseFeatureSet` for this. The SQL level refuses the same actions with `KE007`, so a disabled button is a courtesy and never the guard.
- A refusal that comes back from the server (`KE006`, `KE007`, `KE008`) is shown with its message, detail and hint, never as a generic error.

Colours: green when the entry's static compatibility is green; amber when it has limits; red when it has a row in the conflict matrix (see "Feature sets and mutual locks"); a red entry with status `refused` has no switch.

An entry with status `refused` (Citus, TimescaleDB, pg_partman and the others of class F) is listed in the catalogue with a **Refused (overlaps `<component>`)** chip and the reason ("a second sharding system that clashes with kingres_shard over planner and DDL hooks, metadata and topology") and no switch. A bundled extension that has not been switched on shows its bundled version; a file whose digest does not match shows a red "files differ from the tested build" and a disabled switch (`KE009`).

**The unsupported-configuration banner.** While the key `extensions-allow-unlisted` is on in the configuration file of any server, every page of the console shows a red banner, "Unsupported configuration: untested extensions are allowed on server X", with a link to the Extensions page, where each extension installed that way is marked "not tested, installed by hand". The banner cannot be dismissed and the setting cannot be changed from the console.

## Descriptions and conflicts between extensions (release 0.3.0)

Status: decided by the project owner on 2026-12-02; built in release 0.3.0 (it is not part of the patch release 0.2.2). Two new fields of the registry, shown in the console and in `kingres-cli`. They add no behaviour of the server: nothing is allowed or refused because of them, and no entry and no status of the registry changes.

**Why.** The catalogue says `summary`, one line. A person who meets `btree_gist`, `lo` or `pg_cron` in the list cannot tell from that line what it is for, what it needs in KingresDB (sharding on in the database, a superuser, a preload library and a restart, settings, which nodes have it) or what it must not be used for. The `conflicts` lines of an entry are about a feature of KingresDB (a row of the conflict matrix) and never about another extension. The two fields close the gap.

### The fields

| Field | Type | Meaning |
|---|---|---|
| `description` | text | A short paragraph in plain English, printable ASCII, one paragraph (no blank line), at most 1500 characters. What the extension is, what it does, its typical uses, and what it needs and forbids in KingresDB. Required for every entry whose status is `supported`, `local-only` or `refused`. |
| `extensionConflicts` | list of `{name, text}` | Other extensions **of the registry** that this one conflicts or overlaps with, and how. Optional, empty for most entries. |

What the `description` says, only what is true for this entry (the classes, `placement`, `trustedOk`, `preload`, `settings`, `locks`, `accessMethods` and `limits` of the entry are the source, so the text never contradicts them):

1. **What it is and what it does**, as the documentation of PostgreSQL or of the project says it, in one or two sentences, and its typical uses.
2. **What it needs in KingresDB.** Every extension is switched on per database and needs **sharding on in that database** (the registry is applied through the sharding extension). A database owner can switch on an entry with `trustedOk: true`; any other entry needs a superuser (an administrator of KingresDB does it through the console or the REST operation, which `kingresd` runs). An entry with `preload` needs its library in the preload list of every server and a restart first; an entry with `settings` needs those settings set before the switch-on. Where the extension lives (`placement`): on every node, on the primary of the map group only, or per node with independent copies.
3. **What is not allowed or not shipped.** For an entry that is not on every node (per node, map group): that its types, defaults and index methods cannot be used in distributed or reference tables (`KE005`); for an entry with index methods, which methods a distributed table may use; and any limit that the entry already lists.
4. For a **refused** entry: what it is, and in a plain sentence that it is refused and which component of KingresDB it overlaps. `reason` and `overlaps` keep their meaning; the description does not replace them.

`extensionConflicts` is for **real** relations between two entries of the registry and nothing else: a fact that the documentation of PostgreSQL or of the project states, or an overlap that KingresDB states about itself (its own component does the same job):

- two extensions that **solve the same thing**, so that only one should be used (two columnar engines, two creators of partitions for which KingresDB offers kingres_timepart, two ways to reach another PostgreSQL server);
- two extensions that **need the same hook or the same place** in the preload list, so that they cannot both do their job (both ask to be first in `shared_preload_libraries`).

A dependency is **not** a conflict: an extension that needs another one first (earthdistance needs cube) says so in `requires`, which exists already, and the console shows it. A conflict with a **component of KingresDB** stays in `conflicts` (the matrix, with a feature). Nothing is listed on a guess: when the relation is not documented by PostgreSQL or by the project, it is left out.

**A conflict is mutual.** If entry A lists B, then B lists A (the text can differ, it is said from each side). The generator checks this, so the console never shows the warning on one side only.

### The generator and the contract

- `Validate` (so the generator and every test that parses the file) fails when a `supported`, `local-only` or `refused` entry has an empty `description`, when a description is not printable ASCII, has a line break, a doubled space or a space at an end, or is longer than 1500 characters (the check of the descriptions is in the generator and not in `Validate`, so that a hand-made file of a test need not carry one; the check of the conflicts is in `Validate`), and when an `extensionConflicts` line names the entry itself, a name that is not an entry of the registry, the same name twice, has an empty text, or is not mutual. A test of the generator fails on each of these.
- Both fields are part of the registry file, so they are in the revision (the digest) of the registry. They are written into the Go form (`registry_gen.go`). They are not written into the C header, apart from the revision constant that follows the digest: the sharding extension does not read texts.
- REST, additive: `ExtensionCatalogEntry` and `DatabaseExtensionCatalogueEntry` get `description` (string) and `extensionConflicts` (a list of `{name, text}`), both always present (the list can be empty). The contract revision is taken from the table of [releases-0.3-0.4-integration.md](releases-0.3-0.4-integration.md), section 2. No operation changes.

### What the console and `kingres-cli` show

- **Catalogue (Settings, Extensions) and the Extensions tab of a database.** The four pairs that the registry lists today are between refused entries, so the warning for an installed extension shows only for one that was installed by hand (the escape hatch); the catalogue shows the lines for all of them. Under the summary of each extension, a control "What it is" opens the description (collapsed by default, a real button that works with the keyboard and tells a screen reader whether it is open). Each line of `extensionConflicts` is a warning line that **names the other extension**: "Conflicts with citus: ...". A refused entry shows its lines too. In the Extensions tab, when the other extension is **installed in the same database** (the catalogue of the database says `installed`), the line is shown in full, in the warning colour and **before the switch** of the extension, because adding this one next to the installed one is what the line warns about. The switch is not disabled by it (a conflict between two registry entries is information; the guards are `locks`, `needsFree` and the refusal of an entry, and the server stays the guard).
- **A database whose sharding is off.** Today every switch of the tab is disabled with the blocker `unsupportedHere` and no word about the cause. The tab says it in one notice above the list: "Extensions need sharding on in this database. Turn sharding on to add one." (the blocker `unsupportedHere` also covers a sharding extension that is too old to install cluster-wide, so the text says that too) with a button that opens the edit dialog of the database, where sharding is a setting. When sharding is on the notice is not shown. Nothing changes in what the server refuses.
- **`kingres-cli extension show NAME`** prints, after the fields it prints today, the `description` as wrapped text and the `extensionConflicts` as one line each ("conflicts with NAME: text"). `--json` carries both fields as the server sends them. `extension catalog` keeps its columns.

### Tests

The generator tests of the rules above (each rule has a file that breaks it and the message that it must give); a test that every entry of the shipped registry has a description and that its conflicts are mutual; a test that the catalogue and the catalogue of a database carry both fields; the contract check; the console tests (the description is collapsed and expands, the warning names the other extension, the prominent warning when the other one is installed, the notice and the button of a database without sharding, in the mock too); the CLI test of `extension show` (description, conflicts, `--json`).

## REST contract revision 0.20.0 (additive; numbered 0.35.0 when it was merged)

No operation, field or enum value of 0.19.0 changes meaning. New:

| Operation | Method and path | Role | Task kind (subject) |
|---|---|---|---|
| `listExtensionCatalog` | `GET /extensions` | `kingres_readonly` | - |
| `getExtensionCatalogEntry` | `GET /extensions/{extensionName}` | `kingres_readonly` | - |
| `getExtensionPackages` | `GET /extensions/packages` | `kingres_readonly` | - (reads the digests of files from every server; partial answer when a server is down, as other read operations) |
| `listDatabaseExtensions` | `GET /databases/{databaseName}/extensions` | `kingres_readonly` | - |
| `installDatabaseExtension` | `POST /databases/{databaseName}/extensions` (`name`, `version?`, `schema?`) | `kingres_admin` | `extension.install` (`database` / name) |
| `updateDatabaseExtension` | `PUT /databases/{databaseName}/extensions/{extensionName}` (`version`) | `kingres_admin` | `extension.update` |
| `removeDatabaseExtension` | `DELETE /databases/{databaseName}/extensions/{extensionName}` (`dryRun?`) | `kingres_admin` | `extension.remove` |
| `getPreloadLibraries` | `GET /cluster/preload` | `kingres_readonly` | - |
| `setPreloadLibraries` | `PUT /cluster/preload` (`libraries`, `restart`) | `kingres_admin` | `preload.update` (`cluster` / `preload`) |
| `checkPreloadLibraries` | `POST /cluster/preload/check` (`libraries`) | `kingres_admin` | `preload.check` (a read-only task, because the scratch start takes seconds) |
| `getDatabaseExtensionCatalogue` | `GET /databases/{databaseName}/extensions/catalogue` | `kingres_readonly` | - (every registry entry with `installed`, `version`, `servers[]`, `compatibility {colour, limits[], conflicts[]}`, `scope` and `switch {canTurnOn, canTurnOff, blockers[]}`) |
| `planDatabaseExtensionSwitch` | `POST /databases/{databaseName}/extensions/{extensionName}/switch-plan` (`state`: `on` or `off`) | `kingres_readonly` | - (read-only: the checks, the locks that would apply, the blockers `{code, reason, remedy, count, objects[]}`, and for a preload extension the restart plan per server) |
| `getDatabaseFeatureSet` | `GET /databases/{databaseName}/features` | `kingres_readonly` | - (the rows of `kingres.feature_set`: state, in-use count and objects, `lockedBy`) |

Schemas: `ExtensionCatalogEntry` (name, status, classes, placement, reason, versions per major, preload libraries, notes), `DatabaseExtension` (name, version, schema, state, nodes), `ExtensionPackages` (per server: library digest, versions, matches), `PreloadLibraries` (fixed, extra, effective, pending restart per server). Problem codes: `extensionNotListed` (409 for the KE001 case, 422 on a body that names an unlisted extension), `extensionRefused`, `extensionVersionDiffers`, `serverRequirementMissing`, `extensionFilesDiffer` (KE009), `extensionHasDependents`, each carrying the SQLSTATE in `detail`. New alert kinds `extensionDiffers`, `extensionUnmanaged`, `preloadDiffers`, `unsupportedConfiguration`. New audit actions as above. The settings `preload.extra` is a cluster setting, readable and written only through these operations.

Internal API (`POST /internal/v1/apply`, closed set): `extension.package-check` (digests of the files of an extension on this server, the library check), `preload.check` (the scratch start and the requirements), `preload.write` (the managed list, atomically, and the previous list for rollback), `extension.sql` (a fixed set of statements run by the map group primary through the sharding extension's SQL function, not free text).

### Task steps

`extension.install`: (1) check the registry entry, version, and the role; (2) per server, package check (files, digests); (3) per server, requirements (preload loaded, `wal_level`, workers, slots, not in recovery); (4) one step "create the extension on every node in one transaction" (`kingres.install_extension(name, version, schema)`, a SQL function that the hook uses too); (5) per server, read back version and schema; (6) record in the registry and audit. Idempotent and resumable like the other tasks; a failed step 4 leaves nothing; a step 5 that finds a difference ends the task `partial` and `check_cluster` says which. `extension.update` adds the restore point step before step 4 and the version path check. `extension.remove` adds the dependents check and `DROP EXTENSION` in one transaction. `preload.update` follows "Preload allowlist": check, write, optional restarts in order, read back.

## Increments

Each increment builds on both majors, passes its own tests, and keeps the contract checker passing. Sizes are small (S, about a few days of one writer), medium (M, about a week) and large (L, about two weeks or more, with a review round). The project gives no person-month estimates (architecture.md), so the sizes are relative.

| # | Increment | Size | Depends on |
|---|---|---|---|
| 1 | **Registry and refusal.** `kingres/extensions/manifest.yaml` (the no-overlap entries as refused, with `overlaps`), the generator, `ext_registry.h`, `KE001` to `KE005` and `KE009`, the hook check at `CREATE EXTENSION` (still on this node), `allow_unlisted_extensions` (a postmaster setting read from the configuration file only), `kingres.supported_extensions`, `kingres.extension_registry`, the grandfathering update, `check_cluster` kinds `extension_unmanaged` and `registry_differs`; tests of the refusals and of the generator-versus-Go equality | M | - |
| 2 | **Cluster-wide `CREATE`, `ALTER ... UPDATE` and `DROP EXTENSION`** in the hook: the probe and fingerprint, one 2PC across the placement, dependency order, `map-group` and `per-node` placements, the dependents check on the leaves, `add_node` (primary and standby) integration, `extension_*` findings of `check_cluster`, `KE003` | L | 1 |
| 3 | **Table-level rules of the classes.** `create_distributed_table` and `create_reference_table` checks: distribution column type, access method, table access method, unique and exclusion through an AM; `forwardedSettings` carried to the remote session; the `search_path` rules (schema privilege check, fully qualified marker names) and the new `t/252` variant | M | 1 |
| 3b | **Feature sets and locks.** `kingres.feature_set`, `feature_in_use`, `feature_locked`, `feature_lock`, the registry's `locks`, `needsFree` and `limits`, `switch_extension_on` and `switch_extension_off`, `KE006` to `KE008`, the check at every entry point of the lock table (sharding, moves, timepart, columnar, ledger, sketch, pushdown), the race test (a `create_distributed_table` at the same time as a switch-on), a test of each row of the matrix in both directions | L | 2, 3 |
| 4 | **Control plane.** Package check, `preload.check`, the five tasks, internal operations, the extension catalog and database endpoints, contract 0.20.0, alerts, audit, the problem codes, the generated operation table, contract tests; integration tests on a cluster of three servers with a standby | L | 2 |
| 5 | **Preload allowlist.** `preload.extra`, `render.go` and `configfile.go` (an ordered list with the fixed head, the missing-file rule only for `kingres_columnar`), the scratch instance, standby-first and primary-first restart orders in the restart task, rollback, `preload_differs`, tests of both orders and of a failed start | M | 4 |
| 6 | **Console.** The Extensions page (three tabs), the database tab, the dashboard card, table checks, the workbench marker, the types, the mock, component tests and browser tests | M | 4, 5 |
| 7 | **Packaging of the bundled, tested set (central).** The folder `kingres/extensions/` (manifest, `source.yaml`, `recipe.yaml`, `NOTICE` per extension; only entries the owner approved, so **no recipe is written before the approval of its row in "Candidates"**), the recipe format, `build-extension.sh`, the ABI guard and its digest script, SBOM, signatures, the folder for extensions in the deb and in the image, the per-file digests and the `bundled` data of the registry, the digest check of `kingresd` (`KE009`), `building-extensions.md` (for the escape hatch only); **pgvector, pg_cron, pgaudit** first on both majors, the matrix of increments 1 to 5 run on them, then pg_partman, pg_hint_plan, the contrib set and PostGIS (increment 9) | L | 1 (the registry file format only) |
| 8 | **Pushdown for pgvector.** The curated `shippable` format in `ext_object_ok` and in the generator, marker v2 (`name:version:schema:behaviourId`), the probe, the forwarded settings, the ordering key for the top-k merge in the sort and limit pushdown, the equivalence, probe, top-k and CPU tests | L | approved and listed (2026-11-28) |
| 9 | **PostGIS.** Packaging with GEOS and PROJ pinned, the matrix, the curated list and `ST_Extent` partial aggregation, the reference-table join pattern, the equivalence tests; `ST_Transform` only if the checksum probe is ready | L | approved and listed (2026-11-28) |
| 10 | **Documentation and closing.** Operator guide ("Extensions"), the READMEs of the control plane, the sharding extension, the contract and the console, the work-log entry, the report of what ran, and the review fixes | S | approved and listed (2026-11-28) |

Increments 1, 3 and 3b touch `contrib/kingres_shard`; as the roadmap says, **only one line of work changes that extension at a time**, so 1, 2, 3, 3b, 8 and 9 are sequential; 4 and 5 (control plane), 6 (console) and 7 (packaging) can run beside them once their dependencies are merged.

**Increment 7 is central and is moved earlier.** Since the extensions are bundled (see "Delivery: bundled with KingresDB"), the packaged and tested set is what every other increment installs and tests. Increment 7 needs only the registry file format of increment 1 (not its hook), so it starts as soon as that format is fixed and runs beside increments 1 to 3; increments 2, 4, 5, 8 and 9 take the bundled files and digests it produces as their test input. Nothing in 7 changes `contrib/kingres_shard`.
### Status of the increments (merged into kingres-18 after release 0.1.0, 2026-11-28)

- **Built** (`kingres_shard` 0.10, REST contract 0.35.0, sysdb migration 0046): 1 (registry compiled into the library, KE001 and KE002 at CREATE EXTENSION before any script runs, the escape hatch, kingres.supported_extensions,
  kingres.extension_registry, the grandfathering update), 2 without the standby package check (cluster-wide create, update and drop in one transaction with the probe and KE003, add_node of a primary, the findings
  of check_cluster), 3b without the entry points outside kingres_shard (feature set, locks, KE006 to KE008, the guard at the entry points of sharding and moves, the race), the three seam functions, the
  mapping of the KE SQLSTATEs in kingresd, the layout of the extensions folder and the stage check; 4 (the control plane: the registry and its generator, the catalogue and database endpoints, the three extension tasks, the
  alerts and the audit actions); 5 (the preload allowlist, its check, its restart order and its rollback); 6 (the console: the Extensions page, the database tab, the dashboard card). Every read of the schema kingres
  from the control plane goes through extguard first. Tested with pure SQL fixtures only: no real extension is in the registry, so none of pgvector, pg_cron or pgaudit can be switched on yet.
- **Built later (branch p15-rest):** 3 (the table-level rules of the classes, the forwarded settings, the schema rule of CREATE EXTENSION and the t/320 variant of t/252; the marker keeps its form name:version and the object names of a shipped statement are schema qualified by the deparse, the marker v2 with schema and behaviour id belongs to increment 8), the lock enforcement of timepart, columnar, ledger, sketch and pushdown in their own extensions, the standby package check at registration (version available, same library files as the registering node, preload list; the registry digests are checked by kingresd), extension_library_not_loaded, preload_differs and hook_order_differs in check_cluster, KE004 at CREATE EXTENSION on this server, and the operator guide chapter (10).
- **Not built:** 7 (packaging of real extensions: the recipes, the build, the digests, the folder in the packages and the image), 8 and 9 (pushdown of pgvector
  and PostGIS), the closing review of 10, the table rules for the tables of a distributed schema, and KE004 for the other servers at CREATE EXTENSION (they are reported by check_cluster). Increment 11 (TimescaleDB under a lock) is **not planned**: the owner refused TimescaleDB on 2026-11-25 because it duplicates time partitioning.
- **Changes against the text above:** the registry check is in the ProcessUtility hook (nothing of the extension has run); the cluster operation and the record are in event triggers of the extension; the guarded functions keep
  their body under internal_<name>_body; switch_extension_on takes the version and schema as optional; the escape hatch is kingres_shard.allow_unlisted_extensions; the overlay table of the design is not built
  (the fixtures of the tests use the developer setting kingres_shard.fixture_extensions).

### Risks

- A third-party extension can be wrong in a way the matrix does not see (an `IMMUTABLE` that is not). The mitigation is the curated list, the differential tests, and the escape `shippable_extensions = 'none'`.
- The hook chain with other extensions' hooks is the least known part (`[Needs verification]` above). The first matrix step prints and pins it; a rewriter that breaks an answer moves to the refused list.
- Upgrade has no way back for extensions without a downgrade script; the restore point is the answer and it is disruptive. The console says so before it starts.
- A registry that is code means a new extension needs a project release. The escape hatch of the configuration file is the relief valve for untested extensions and cannot override a refusal or a lock.
- Two copies of the registry (library and `kingresd`) can drift; they are generated from one file and compared by a test and by `check_cluster`.

## Open questions

All four are decided. The owner's decisions of 2026-11-23 and 2026-11-25:

1. **Who puts the files on the servers?** The project's own operating-system packages (and the image) carry the tested extensions; kingresd installs nothing and only verifies the files against the digests of the registry
   (KE009). See "Delivery: bundled with KingresDB".
2. **Citus and TimescaleDB are refused**, as instances of the no-overlap rule. TimescaleDB is refused for good (it duplicates time partitioning), so the later admission under a lock that an earlier text planned
   (increment 11) is not planned.
3. **The list.** The first list of real extensions is **pgvector, pg_cron and pgaudit**. Any other extension is added only where it does not conflict with sharding or the ledger; a candidate that conflicts stays out. No
   extension that duplicates a KingresDB component is ever added. PostGIS is a **separate package, pinned to the exact KingresDB version** (it brings GEOS and PROJ); every other extension is in the main package.
4. **The escape hatch is kept as designed:** off by default, set only in a configuration file and needing a restart, every use audited, a red "unsupported configuration" banner in the console; it never overrides a
   refused entry or a lock of the ledger.

## Tests (summary)

TAP tests of `kingres_shard` (the refusals, the cluster-wide transaction with a node down at each step, `add_node` with a missing or different extension, standby registration, `check_cluster` kinds, the search_path plant, the table-level rules); pg_regress for the registry views and the security test; Go unit tests (registry generator equality, preload rendering with an ordered extra list, the restart ordering function for add and remove, the policy checks) and integration tests on three servers with standbys (install, update with a restore point, remove with dependents, preload change with the scratch start and both restart orders, a server with a missing library); the contract tests of 0.20.0; component and browser tests of the console; the matrix of "Allowlist and registry" per extension and major; the pushdown tests of "Equivalence test plan". Each increment runs the full gate that the project already uses, the lanes side by side, on both majors.
